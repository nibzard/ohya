package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const settledCutoffSQL = "(CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000"

const settledCompanion = "ohya-synthetic:rel-companion"

var settledViews = []struct {
	name, column string
}{
	{"events_settled", "s.last_event_at_ms"},
	{"sessions_settled", "last_event_at_ms"},
}

func viewDefinition(t *testing.T, db *sql.DB, view string) string {
	t.Helper()
	var definition string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'view' AND name = ?`, view).Scan(&definition)
	if err != nil {
		t.Fatalf("read the definition of %s: %v", view, err)
	}
	return strings.Join(strings.Fields(definition), " ")
}

func assertSettledViewDefinition(t *testing.T, db *sql.DB, view, column string) {
	t.Helper()
	definition := viewDefinition(t, db, view)
	if want := "(" + column + " > " + settledCutoffSQL + ") IS NOT 1"; !strings.Contains(definition, want) {
		t.Errorf("the definition of %s does not filter with %q:\n%s", view, want, definition)
	}
	_, where, found := strings.Cut(definition, " WHERE ")
	if !found {
		t.Fatalf("the definition of %s has no WHERE clause:\n%s", view, definition)
	}
	if strings.Contains(where, " OR ") || strings.Contains(where, "IS NULL") {
		t.Errorf("the WHERE clause of %s still joins two cases:\n%s", view, where)
	}
}

func mustQueryStrings(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

type settledSession struct {
	id, nativeID string
	last         any
}

func insertSettledSessions(t *testing.T, db *sql.DB, sessions []settledSession) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i, s := range sessions {
		source := "src-" + s.id
		for _, q := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO sessions(id,agent,device_id,native_id,last_event_at_ms) VALUES(?, 'codex', ?, ?, ?)`,
				[]any{s.id, deviceHex, s.nativeID, s.last}},
			{`INSERT INTO sources(id,device_id,agent,path) VALUES(?, ?, 'codex', ?)`,
				[]any{source, deviceHex, "/" + s.id + ".jsonl"}},
			{`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json) VALUES(?, ?, ?, 0, 'message', '{}')`,
				[]any{i + 1, s.id, source}},
		} {
			if _, err := tx.Exec(q.query, q.args...); err != nil {
				t.Fatalf("seed the session %s: %v", s.id, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func seedSettledSessions(t *testing.T, db *sql.DB) {
	t.Helper()
	now := time.Now().UnixMilli()
	insertSettledSessions(t, db, []settledSession{
		{"idle", "rel-idle", now - 610_000},
		{"active", "rel-active", now},
		{"undated", "rel-undated", nil},
		{"companion", settledCompanion, now - 610_000},
	})
}

func TestSettledViewsUseOneComparisonForTheCutoff(t *testing.T) {
	db := setupHub(t).Writer()
	for _, view := range settledViews {
		assertSettledViewDefinition(t, db, view.name, view.column)
	}
	definition := viewDefinition(t, db, "sessions_settled")
	if !strings.HasSuffix(definition, "AND native_id NOT GLOB "+SyntheticNativeIDGLOB) {
		t.Errorf("the definition of sessions_settled no longer hides the companion sessions with %s:\n%s", SyntheticNativeIDGLOB, definition)
	}
}

func TestOpenUpgradesSchema16ToTheSettledViewsWithoutOr(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	old, err := sql.Open(writerDriverName, writerDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, old, releasedMigrations(t, 16)); err != nil {
		t.Fatalf("build a database at schema 16: %v", err)
	}
	seedSettledSessions(t, old)
	for _, view := range settledViews {
		definition := viewDefinition(t, old, view.name)
		if !strings.Contains(definition, view.column+" IS NULL OR "+view.column+" <= "+settledCutoffSQL) {
			t.Fatalf("at schema 16 the definition of %s does not join the two cases:\n%s", view.name, definition)
		}
	}
	wantSessions := mustQueryStrings(t, old, `SELECT id FROM sessions_settled ORDER BY id`)
	wantEvents := mustQueryStrings(t, old, `SELECT id FROM events_settled ORDER BY id`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wantSessions, []string{"idle", "undated"}) || !slices.Equal(wantEvents, []string{"1", "3", "4"}) {
		t.Fatalf("at schema 16 the settled sessions are %v and the settled events %v; want [idle undated] and [1 3 4]",
			wantSessions, wantEvents)
	}

	hub, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade a database at schema 16 through store.Open: %v", err)
	}
	defer hub.Close()
	db := hub.Writer()
	latest, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	var newest int
	if err := db.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&newest); err != nil || newest != latest {
		t.Fatalf("after the upgrade the newest applied migration is %d, %v; want %d", newest, err, latest)
	}
	migrations, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(migrations, func(m migration) bool { return m.version == 17 })
	if i < 0 {
		t.Fatal("the binary does not embed migration 017")
	}
	var name, checksum string
	err = db.QueryRow(`SELECT name, checksum FROM schema_migrations WHERE version = 17`).Scan(&name, &checksum)
	if err != nil || name != migrations[i].name || checksum != migrations[i].checksum {
		t.Fatalf("migration 017 is recorded as %s %s, %v; want the embedded %s %s",
			name, checksum, err, migrations[i].name, migrations[i].checksum)
	}
	for _, view := range settledViews {
		assertSettledViewDefinition(t, db, view.name, view.column)
	}
	if got := mustQueryStrings(t, db, `SELECT id FROM sessions_settled ORDER BY id`); !slices.Equal(got, wantSessions) {
		t.Fatalf("sessions_settled holds %v after the upgrade; want %v", got, wantSessions)
	}
	if got := mustQueryStrings(t, db, `SELECT id FROM events_settled ORDER BY id`); !slices.Equal(got, wantEvents) {
		t.Fatalf("events_settled holds %v after the upgrade; want %v", got, wantEvents)
	}
}

const settledMembershipQuery = `
WITH c(cutoff) AS (SELECT ` + settledCutoffSQL + `)
SELECT 'session', s.native_id,
       s.id IN (SELECT id FROM sessions_settled),
       s.native_id NOT LIKE 'ohya-synthetic:%'
         AND (s.last_event_at_ms IS NULL OR s.last_event_at_ms <= (SELECT cutoff FROM c)),
       (SELECT cutoff FROM c)
FROM sessions s
UNION ALL
SELECT 'event', s.native_id,
       e.id IN (SELECT id FROM events_settled),
       s.last_event_at_ms IS NULL OR s.last_event_at_ms <= (SELECT cutoff FROM c),
       (SELECT cutoff FROM c)
FROM events e JOIN sessions s ON s.id = e.session_id
ORDER BY 1, 2`

type settledMembership struct {
	kind, label   string
	inView, inOld int
	cutoff        int64
}

func settledMemberships(t *testing.T, db *sql.DB) []settledMembership {
	t.Helper()
	rows, err := db.Query(settledMembershipQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var memberships []settledMembership
	for rows.Next() {
		var m settledMembership
		if err := rows.Scan(&m.kind, &m.label, &m.inView, &m.inOld, &m.cutoff); err != nil {
			t.Fatal(err)
		}
		memberships = append(memberships, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return memberships
}

type settledSample struct {
	label string
	last  any
}

func settledSamples(cutoff, now int64) []settledSample {
	return append([]settledSample{
		{"undated", nil},
		{"older", cutoff - 1},
		{"at-cutoff", cutoff},
		{"newer", cutoff + 1},
		{"now", now},
		{"future", cutoff + 3_600_000},
	}, settledSample{settledCompanion, cutoff - 1})
}

func TestSettledViewsMatchTheNullOrBeforeCutoffPredicate(t *testing.T) {
	db := ingestHub(t).Writer()
	var sessions []settledSession
	for _, sample := range settledSamples(0, 0) {
		sessions = append(sessions, settledSession{sample.label, sample.label, nil})
	}
	insertSettledSessions(t, db, sessions)

	var memberships []settledMembership
	for attempt := 0; ; attempt++ {
		now := time.Now()
		cutoff := now.Unix()*1000 - 600_000
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, sample := range settledSamples(cutoff, now.UnixMilli()) {
			if _, err := tx.Exec(`UPDATE sessions SET last_event_at_ms = ? WHERE id = ?`, sample.last, sample.label); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		memberships = settledMemberships(t, db)
		if memberships[0].cutoff == cutoff {
			break
		}
		if attempt == 50 {
			t.Fatalf("for 51 attempts the view read the cutoff %d and the samples were set for %d", memberships[0].cutoff, cutoff)
		}
	}

	settled := map[string]bool{"undated": true, "older": true, "at-cutoff": true}
	if len(memberships) != 2*len(sessions) {
		t.Fatalf("the comparison returned %d rows; want one for each of the %d sessions and its event", len(memberships), len(sessions))
	}
	for _, m := range memberships {
		if m.cutoff != memberships[0].cutoff {
			t.Errorf("the %s %s read the cutoff %d; the first row read %d", m.kind, m.label, m.cutoff, memberships[0].cutoff)
		}
		if m.inView != m.inOld {
			t.Errorf("the %s %s: the view answers %d and the predicate with OR answers %d", m.kind, m.label, m.inView, m.inOld)
		}
		want := settled[m.label] || (m.kind == "event" && m.label == settledCompanion)
		if want != (m.inView == 1) {
			t.Errorf("the %s %s: the view answers %d; want %t", m.kind, m.label, m.inView, want)
		}
	}
}

func createReleasedSettledViews(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, view := range []struct{ file, name string }{
		{"migrations/006_events_settled_view.sql", "events_settled"},
		{"migrations/016_sessions_settled_view.sql", "sessions_settled"},
	} {
		script, err := fs.ReadFile(migrationsFS, view.file)
		if err != nil {
			t.Fatal(err)
		}
		head := "CREATE VIEW " + view.name + " AS"
		text := string(script)
		i := strings.Index(text, head)
		if i < 0 {
			t.Fatalf("%s does not create the view %s", view.file, view.name)
		}
		if _, err := db.Exec("CREATE VIEW " + view.name + "_old AS" + text[i+len(head):]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettledViewsPlanNoMultiIndexOr(t *testing.T) {
	db := ingestHub(t).Writer()
	seedSettledSessions(t, db)
	createReleasedSettledViews(t, db)
	for _, tc := range []struct {
		name, view, query string
		wants             []string
	}{
		{"the events of one session", "events_settled",
			`SELECT e.id FROM %s e WHERE e.session_id = 1`,
			[]string{"INDEX events_session_time (session_id=?)"}},
		{"the events of a time window", "events_settled",
			`SELECT e.id, e.text FROM %s e WHERE e.time_ms BETWEEN 1 AND 2 ORDER BY e.time_ms LIMIT 20`,
			nil},
		{"the events of a search", "events_settled",
			`SELECT e.id, e.text FROM events_fts f JOIN %s e ON e.id = f.rowid WHERE events_fts MATCH 'hello' ORDER BY rank LIMIT 20`,
			nil},
		{"all events", "events_settled",
			`SELECT count(*) FROM %s e`,
			nil},
		{"the sessions of one device", "sessions_settled",
			`SELECT count(*) FROM %s WHERE device_id = 'x'`,
			[]string{"INDEX sessions_device (device_id=?)"}},
		{"all sessions", "sessions_settled",
			`SELECT count(*) FROM %s`,
			nil},
	} {
		current := explainQuery(t, db, fmt.Sprintf(tc.query, tc.view))
		previous := explainQuery(t, db, fmt.Sprintf(tc.query, tc.view+"_old"))
		t.Logf("%s\ncurrent definition:\n%s\ndefinition before migration 017:\n%s", tc.name, current, previous)
		if strings.Contains(current, "MULTI-INDEX OR") {
			t.Errorf("%s: the settled view plans a multi-index OR:\n%s", tc.name, current)
		}
		for _, want := range tc.wants {
			if !strings.Contains(current, want) {
				t.Errorf("%s: the settled view does not use %q:\n%s", tc.name, want, current)
			}
		}
	}
}
