package store

import (
	"context"
	"database/sql"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nibzard/ohya/internal/claudecode"
)

type releasedSchema struct {
	release string
	schema  int
}

var releasedSchemas = []releasedSchema{
	{"v0.1.0", 6},
	{"v0.1.1", 6},
	{"v0.1.2", 7},
	{"v0.2.0", 7},
	{"v0.3.0", 8},
	{"v0.4.0", 8},
	{"v0.5.0", 8},
	{"v0.5.1", 8},
	{"v0.6.0", 8},
	{"v0.6.1", 8},
	{"v0.7.0", 8},
	{"v0.7.1", 8},
	{"v0.8.0", 9},
	{"v0.8.1", 10},
	{"v0.8.2", 10},
	{"v0.8.3", 10},
	{"v0.8.4", 11},
	{"v0.8.5", 14},
	{"v0.8.6", 15},
	{"v0.9.0", 16},
	{"v0.10.0", 16},
	{"v0.11.0", 19},
	{"v0.12.0", 19},
}

const releasedSeedMs = 1731800000000

var (
	releasedClaudeSession = SessionID(deviceHex, "claude-code", "rel-sess")
	releasedCodexSession  = SessionID(deviceHex, "codex", "rel-thread")
	releasedClaudeRaw     = `{"type":"user","sessionId":"rel-sess","message":{"role":"user","content":"ohyarelupgrade marker"}}`
	releasedCodexRaw      = `{"type":"response_item","payload":{"type":"message","role":"assistant"}}`
	releasedClaudePath    = "/released/main-session.jsonl"
)

func releasedClaudeCursor() int64 { return int64(len(releasedClaudeRaw)) + 1 }

func releasedCodexCursor() int64 { return 2 * (int64(len(releasedCodexRaw)) + 1) }

func releasedMigrations(t *testing.T, schema int) fs.FS {
	t.Helper()
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	m := fstest.MapFS{}
	included := 0
	for _, file := range files {
		parts := migrationNameRE.FindStringSubmatch(path.Base(file))
		if parts == nil {
			t.Fatalf("embedded migration %q does not match NNN_name.sql", file)
		}
		version, err := strconv.Atoi(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		if version > schema {
			continue
		}
		data, err := fs.ReadFile(migrationsFS, file)
		if err != nil {
			t.Fatal(err)
		}
		m[file] = &fstest.MapFile{Data: data}
		included = max(included, version)
	}
	if included != schema {
		t.Fatalf("released schema %d does not match the newest embedded migration at or below it (%d)", schema, included)
	}
	return m
}

func seedReleasedDatabase(t *testing.T, db *sql.DB, schema int) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	must := func(q string, args ...any) {
		if _, err := tx.Exec(q, args...); err != nil {
			t.Fatalf("seed released database: %v", err)
		}
	}
	must(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,branch,first_prompt,event_count)
		VALUES(?, 'claude-code', ?, 'rel-sess', '/home/agent/released', 'main', 'released first prompt', 1)`,
		releasedClaudeSession, deviceHex)
	must(`INSERT INTO sessions(id,agent,device_id,native_id,event_count)
		VALUES(?, 'codex', ?, 'rel-thread', 1)`, releasedCodexSession, deviceHex)
	if schema >= 9 {
		must(`INSERT INTO sources(id,device_id,agent,path,cursor_bytes,updated_at_ms)
			VALUES('relsrc-a', ?, 'claude-code', ?, ?, ?)`,
			deviceHex, releasedClaudePath, releasedClaudeCursor(), releasedSeedMs)
	} else {
		must(`INSERT INTO sources(id,device_id,agent,path,file_identity,cursor_bytes,updated_at_ms)
			VALUES('relsrc-a', ?, 'claude-code', ?, 'released-file-identity', ?, ?)`,
			deviceHex, releasedClaudePath, releasedClaudeCursor(), releasedSeedMs)
	}
	must(`INSERT INTO sources(id,device_id,agent,path,cursor_bytes,updated_at_ms)
		VALUES('relsrc-b', ?, 'codex', '/released/rollout.jsonl', ?, ?)`, deviceHex, releasedCodexCursor(), releasedSeedMs)
	res, err := tx.Exec(`INSERT INTO events(session_id,source_id,source_offset,kind,role,text,raw_json,parser_version)
		VALUES(?, 'relsrc-a', 0, 'user', 'user', 'released schema fixture ohyarelupgrade 認証処理', ?, 1)`,
		releasedClaudeSession, releasedClaudeRaw)
	if err != nil {
		t.Fatal(err)
	}
	claudeEventID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	res, err = tx.Exec(`INSERT INTO events(session_id,source_id,source_offset,kind,role,text,raw_json,ordinal,parser_version)
		VALUES(?, 'relsrc-b', 0, 'response_item', 'assistant', 'codex released original', ?, 1, 1)`,
		releasedCodexSession, releasedCodexRaw)
	if err != nil {
		t.Fatal(err)
	}
	originalID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	must(`INSERT INTO events(session_id,source_id,source_offset,kind,role,raw_json,ordinal,duplicate_of,parser_version)
		VALUES(?, 'relsrc-b', ?, 'response_item', 'assistant', ?, 1, ?, 1)`,
		releasedCodexSession, int64(len(releasedCodexRaw))+1, releasedCodexRaw, originalID)
	must(`INSERT INTO session_token_usage(session_id,message_id,input_tokens,cache_creation_input_tokens,cache_read_input_tokens,output_tokens)
		VALUES(?, 'msg_rel_1', 11, 7, 5, 23)`, releasedClaudeSession)
	must(`INSERT INTO event_annotations(event_id,namespace,key,value,writer_id,created_at_ms,updated_at_ms)
		VALUES(?, 'tags', 'released', 'true', ?, ?, ?)`, claudeEventID, deviceHex, releasedSeedMs, releasedSeedMs)
	if schema >= 7 {
		must(`INSERT INTO workspaces(device_id,path,repo,observed_at_ms)
			VALUES(?, '/home/agent/released', 'github.com/owner/released', ?)`, deviceHex, releasedSeedMs)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func buildReleasedDatabase(t *testing.T, schema int) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "released.db")
	db, err := sql.Open(writerDriverName, writerDSN(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), db, releasedMigrations(t, schema)); err != nil {
		db.Close()
		t.Fatalf("build a database at released schema %d: %v", schema, err)
	}
	seedReleasedDatabase(t, db, schema)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func assertReleasedRowsSurviveUpgrade(t *testing.T, db *sql.DB, fromSchema, toSchema int) {
	t.Helper()
	var claudeEventID int
	var raw string
	if err := db.QueryRow(`SELECT id, raw_json FROM events WHERE source_id='relsrc-a' AND source_offset=0`).
		Scan(&claudeEventID, &raw); err != nil {
		t.Fatal(err)
	}
	if raw != releasedClaudeRaw {
		t.Fatalf("raw_json of the released event changed: %q", raw)
	}
	var firstPrompt string
	if err := db.QueryRow(`SELECT first_prompt FROM sessions WHERE id=?`, releasedClaudeSession).
		Scan(&firstPrompt); err != nil || firstPrompt != "released first prompt" {
		t.Fatalf("first_prompt after upgrade = %q, %v", firstPrompt, err)
	}
	var originalID int
	if err := db.QueryRow(`SELECT id FROM events WHERE source_id='relsrc-b' AND source_offset=0`).
		Scan(&originalID); err != nil {
		t.Fatal(err)
	}
	var duplicateOf int
	var duplicateText sql.NullString
	if err := db.QueryRow(`SELECT duplicate_of, text FROM events WHERE source_id='relsrc-b' AND source_offset=?`,
		int64(len(releasedCodexRaw))+1).Scan(&duplicateOf, &duplicateText); err != nil {
		t.Fatal(err)
	}
	if duplicateOf != originalID || duplicateText.Valid {
		t.Fatalf("replay duplicate after upgrade: duplicate_of=%d (original %d), text=%v",
			duplicateOf, originalID, duplicateText)
	}
	var input, output int
	if err := db.QueryRow(`SELECT input_tokens, output_tokens FROM session_token_usage
		WHERE session_id=? AND message_id='msg_rel_1'`, releasedClaudeSession).Scan(&input, &output); err != nil || input != 11 || output != 23 {
		t.Fatalf("token usage after upgrade = %d/%d, %v", input, output, err)
	}
	var value string
	if err := db.QueryRow(`SELECT value FROM event_annotations WHERE event_id=?`, claudeEventID).
		Scan(&value); err != nil || value != "true" {
		t.Fatalf("annotation after upgrade = %q, %v", value, err)
	}
	var ftsID int
	if err := db.QueryRow(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'ohyarelupgrade'`).
		Scan(&ftsID); err != nil || ftsID != claudeEventID {
		t.Fatalf("FTS lookup after upgrade matched event %d, want the released event %d: %v", ftsID, claudeEventID, err)
	}
	var cjkID int
	if err := db.QueryRow(`SELECT rowid FROM events_cjk_fts WHERE events_cjk_fts MATCH '"' || cjk_bigrams('証処') || '"'`).
		Scan(&cjkID); err != nil || cjkID != claudeEventID {
		t.Fatalf("CJK lookup after upgrade matched event %d, want the released event %d: %v", cjkID, claudeEventID, err)
	}
	var stemmedID int
	if err := db.QueryRow(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'ohyarelupgrading'`).
		Scan(&stemmedID); err != nil || stemmedID != claudeEventID {
		t.Fatalf("stemmed FTS lookup after upgrade matched event %d, want the released event %d: %v", stemmedID, claudeEventID, err)
	}
	var settled int
	if err := db.QueryRow(`SELECT count(*) FROM events_settled WHERE session_id=?`, releasedClaudeSession).
		Scan(&settled); err != nil || settled != 1 {
		t.Fatalf("events_settled rows for the released session = %d, %v", settled, err)
	}
	if toSchema >= 7 {
		if !tableExists(t, db, "workspaces") {
			t.Fatal("workspaces table missing after upgrade")
		}
		if fromSchema >= 7 {
			var repo string
			if err := db.QueryRow(`SELECT repo FROM workspaces WHERE device_id=? AND path='/home/agent/released'`,
				deviceHex).Scan(&repo); err != nil || repo != "github.com/owner/released" {
				t.Fatalf("released workspaces row after upgrade = %q, %v", repo, err)
			}
		}
	}
	if !tableExists(t, db, "purged_sources") {
		t.Fatal("purged_sources table missing after upgrade")
	}
	if toSchema >= 9 {
		columns := make([]string, 0, 8)
		rows, err := db.Query(`SELECT name FROM pragma_table_info('sources') ORDER BY cid`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			columns = append(columns, name)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(columns, "file_identity") || !slices.Contains(columns, "workspace_path") {
			t.Fatalf("sources columns after upgrade = %v; want workspace_path and no file_identity", columns)
		}
		if _, err := db.Exec(`SELECT file_identity FROM sources WHERE id='relsrc-a'`); err == nil {
			t.Fatal("sources.file_identity is still readable after the upgrade")
		}
		plan, indexed := explainParserVersions(t, db)
		if !indexed {
			t.Fatalf("the parser version query reads no index after the upgrade:\n%s", strings.Join(plan, "\n"))
		}
	}
	if toSchema >= 14 {
		assertQueryIndexesServeTheirLookups(t, db, "tags", "released", 1)
	}
	if toSchema >= 16 {
		var settled int
		if err := db.QueryRow(`SELECT count(*) FROM sessions_settled WHERE id IN (?, ?)`, releasedClaudeSession, releasedCodexSession).
			Scan(&settled); err != nil || settled != 2 {
			t.Fatalf("sessions_settled rows for the released sessions = %d, %v; want 2", settled, err)
		}
	}
	if toSchema >= 18 {
		if !tableExists(t, db, "event_ids") {
			t.Fatal("event_ids table missing after upgrade")
		}
		var next, highest int
		if err := db.QueryRow(`SELECT next_id FROM event_ids`).Scan(&next); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT max(id) FROM events`).Scan(&highest); err != nil {
			t.Fatal(err)
		}
		if next <= highest {
			t.Fatalf("event_ids.next_id = %d after the upgrade; the released rows reach id %d", next, highest)
		}
	}
	if toSchema >= 19 {
		definition := viewDefinition(t, db, "sessions_settled")
		if !strings.HasSuffix(definition, "AND native_id NOT GLOB "+SyntheticNativeIDGLOB) {
			t.Fatalf("the definition of sessions_settled after the upgrade does not hide the exact prefix of a companion session with %s:\n%s", SyntheticNativeIDGLOB, definition)
		}
	}
}

func ingestAfterReleasedUpgrade(t *testing.T, hub *DB) {
	t.Helper()
	ctx := context.Background()
	if err := hub.RegisterSource(ctx, "relsrc-a", deviceHex, "claude-code", releasedClaudePath); err != nil {
		t.Fatalf("re-register the released source after upgrade: %v", err)
	}
	var cursor int64
	if err := hub.Writer().QueryRow(`SELECT cursor_bytes FROM sources WHERE id='relsrc-a'`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if cursor != releasedClaudeCursor() {
		t.Fatalf("released cursor after upgrade = %d, want %d", cursor, releasedClaudeCursor())
	}
	raw := `{"type":"user","sessionId":"rel-sess","message":{"role":"user","content":"after the released upgrade ohyarelpost"}}`
	res := mustIngest(t, hub, Batch{
		SourceID: "relsrc-a",
		Events: []Event{{
			Offset:        cursor,
			End:           cursor + int64(len(raw)) + 1,
			NativeID:      "rel-sess",
			Kind:          "user",
			Role:          "user",
			Text:          "after the released upgrade ohyarelpost",
			RawJSON:       raw,
			ParserVersion: claudecode.OutputVersion,
		}},
	})
	wantCursor := cursor + int64(len(raw)) + 1
	if res.Inserted != 1 || res.Cursor != wantCursor {
		t.Fatalf("ingest after upgrade: inserted %d, cursor %d; want 1 and %d", res.Inserted, res.Cursor, wantCursor)
	}
	var eventCount int
	if err := hub.Writer().QueryRow(`SELECT event_count FROM sessions WHERE id=?`, releasedClaudeSession).
		Scan(&eventCount); err != nil || eventCount != 2 {
		t.Fatalf("event_count after post-upgrade ingest = %d, %v", eventCount, err)
	}
	var indexed int
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'ohyarelpost'`).
		Scan(&indexed); err != nil || indexed != 1 {
		t.Fatalf("post-upgrade ingest is missing from the FTS index: %d, %v", indexed, err)
	}
}

func TestMigrateUpgradesReleasedSchemas(t *testing.T) {
	current, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range releasedSchemas {
		t.Run(rel.release, func(t *testing.T) {
			dbPath := buildReleasedDatabase(t, rel.schema)
			hub, err := Open(context.Background(), dbPath)
			if err != nil {
				t.Fatalf("upgrade a %s database (schema %d) through store.Open: %v", rel.release, rel.schema, err)
			}
			t.Cleanup(func() { hub.Close() })
			db := hub.Writer()
			var applied int
			if err := db.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&applied); err != nil {
				t.Fatal(err)
			}
			if applied != current {
				t.Fatalf("schema after upgrading from %s = %d, want %d", rel.release, applied, current)
			}
			assertReleasedRowsSurviveUpgrade(t, db, rel.schema, current)
			ingestAfterReleasedUpgrade(t, hub)
		})
	}
}

func TestMigrateUpgradeKeepsFTSConsistentWhenAPurgeFreesTheHighestIds(t *testing.T) {
	ctx := context.Background()
	hub, err := Open(ctx, buildReleasedDatabase(t, 11))
	if err != nil {
		t.Fatalf("upgrade a v0.8.4 database (schema 11) through store.Open: %v", err)
	}
	t.Cleanup(func() { hub.Close() })
	db := hub.Writer()

	var indexed, withText int
	if err := db.QueryRow(`SELECT count(*) FROM events_fts_docsize`).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE text IS NOT NULL AND length(text) > 0`).Scan(&withText); err != nil {
		t.Fatal(err)
	}
	if indexed != withText {
		t.Fatalf("the upgrade put %d rows in the FTS index; %d events hold text", indexed, withText)
	}

	var textlessID, highestID int64
	if err := db.QueryRow(`SELECT max(id) FROM events WHERE text IS NULL OR length(text) = 0`).Scan(&textlessID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT max(id) FROM events`).Scan(&highestID); err != nil {
		t.Fatal(err)
	}
	if textlessID == 0 || textlessID != highestID {
		t.Fatalf("precondition: the highest event id is %d and the highest text-less event id is %d; the seed must end with a text-less event",
			highestID, textlessID)
	}

	if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "rel-thread"}); err != nil {
		t.Fatalf("purge the source of the text-less event: %v", err)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE id = ?`, textlessID); n != 0 {
		t.Fatalf("the purge left event %d behind", textlessID)
	}

	ingestAfterReleasedUpgrade(t, hub)
	var postID int64
	if err := db.QueryRow(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'ohyarelpost'`).Scan(&postID); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	if err := db.QueryRow(`SELECT cursor_bytes FROM sources WHERE id='relsrc-a'`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"user","sessionId":"rel-sess","message":{"role":"user","content":"a new record after the purge ohyarelreuse"}}`
	res := mustIngest(t, hub, Batch{
		SourceID: "relsrc-a",
		Events: []Event{{
			Offset:        cursor,
			End:           cursor + int64(len(raw)) + 1,
			NativeID:      "rel-sess",
			Kind:          "user",
			Role:          "user",
			Text:          "a new record after the purge ohyarelreuse",
			RawJSON:       raw,
			ParserVersion: claudecode.OutputVersion,
		}},
	})
	if res.Inserted != 1 {
		t.Fatalf("ingest after the purge inserted %d rows, want 1", res.Inserted)
	}
	var newID int64
	if err := db.QueryRow(`SELECT id FROM events WHERE source_id='relsrc-a' AND source_offset=?`, cursor).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	if postID <= highestID || newID <= postID {
		t.Fatalf("the records ingested after the purge took ids %d and %d; ids up to %d were stored before the upgrade, and the id of a deleted event must name no new event",
			postID, newID, highestID)
	}

	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after a purge of the highest ids and two ingests: %v", err)
	}
	var found int64
	if err := db.QueryRow(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'ohyarelreuse'`).Scan(&found); err != nil ||
		found != newID {
		t.Fatalf("MATCH ohyarelreuse found event %d, %v; want the new record %d", found, err, newID)
	}
}

type explainedQuery struct {
	query string
	plan  string
}

type explainingQuerier struct {
	purgeQuerier
	t    *testing.T
	seen []explainedQuery
}

func (q *explainingQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.seen = append(q.seen, explainedQuery{query: query, plan: explainQuery(q.t, q.purgeQuerier, query, args...)})
	return q.purgeQuerier.QueryContext(ctx, query, args...)
}

func explainQuery(t *testing.T, q purgeQuerier, query string, args ...any) string {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain %s: %v", query, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var node, parent, unused int
		var detail string
		if err := rows.Scan(&node, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func assertQueryIndexesServeTheirLookups(t *testing.T, q purgeQuerier, namespace, key string, wantSessions int) {
	t.Helper()
	recorded := &explainingQuerier{t: t, purgeQuerier: q}
	plan, err := planPurge(context.Background(), recorded, PurgeSelector{MarkedNamespace: namespace, MarkedKey: key})
	if err != nil {
		t.Fatalf("plan the purge marked %s.%s: %v", namespace, key, err)
	}
	if len(plan.Sessions) != wantSessions {
		t.Fatalf("the purge marked %s.%s selects %d sessions, want %d", namespace, key, len(plan.Sessions), wantSessions)
	}
	reads := 0
	for _, seen := range recorded.seen {
		if !strings.Contains(seen.query, "event_annotations") {
			continue
		}
		reads++
		if !strings.Contains(seen.plan, "INDEX event_annotations_namespace_key (namespace=? AND key=?)") {
			t.Errorf("a query of the marked purge plan does not read event_annotations through event_annotations_namespace_key:\n%s\nplan:\n%s",
				seen.query, seen.plan)
		}
	}
	if reads == 0 {
		t.Fatal("no query of the marked purge plan reads event_annotations")
	}
	for _, lookup := range []struct {
		name, query string
		args        []any
		wants       []string
	}{
		{
			name:  "device lookup",
			query: deviceKnownQuery,
			args:  []any{deviceHex, deviceHex, deviceHex, deviceHex, deviceHex},
			wants: []string{
				"INDEX purged_sources_device_agent (device_id=?)",
				"INDEX sources_device_agent (device_id=?)",
				"INDEX sessions_device (device_id=?)",
				"INDEX event_annotations_writer (writer_id=?)",
			},
		},
		{
			name:  "list of sources without a workspace",
			query: sourcesWithoutWorkspaceQuery,
			args:  []any{deviceHex, "claude-code"},
			wants: []string{"INDEX sources_device_agent (device_id=? AND agent=?)"},
		},
	} {
		plan := explainQuery(t, q, lookup.query, lookup.args...)
		for _, want := range lookup.wants {
			if !strings.Contains(plan, want) {
				t.Errorf("the %s does not read %q:\n%s", lookup.name, want, plan)
			}
		}
	}
}

func TestStoreLookupsReadTheIndexesOfMigration014(t *testing.T) {
	hub := purgeFixtureHub(t)
	if _, err := hub.Annotate(context.Background(), deviceHex, annotateArgs(t, hub, "src-b1")); err != nil {
		t.Fatal(err)
	}
	tx, err := hub.readerPool().BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	assertQueryIndexesServeTheirLookups(t, tx, "tags", "purge-me", 1)
}

func TestReleasedSchemasMatchPublishedTags(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable; published tags cannot be verified")
	}
	root := filepath.Join("..", "..")
	out, err := exec.Command(git, "-C", root, "tag", "-l", "v[0-9]*").Output()
	if err != nil {
		t.Skipf("cannot list published tags: %v", err)
	}
	tags := strings.Fields(string(out))
	if len(tags) == 0 {
		t.Skip("no published tags are visible in this checkout")
	}
	byRelease := map[string]int{}
	for _, rel := range releasedSchemas {
		byRelease[rel.release] = rel.schema
	}
	for _, tag := range tags {
		schema, ok := byRelease[tag]
		if !ok {
			t.Errorf("published release %s is missing from releasedSchemas; the change that publishes a release adds it there and in DB.md's upgrade policy", tag)
			continue
		}
		assertTagMatchesSchema(t, git, root, tag, schema)
	}
}

func assertTagMatchesSchema(t *testing.T, git, root, tag string, schema int) {
	t.Helper()
	out, err := exec.Command(git, "-C", root, "ls-tree", "--name-only", tag, "internal/store/migrations/").Output()
	if err != nil {
		t.Skipf("cannot list the migrations of %s: %v", tag, err)
	}
	shipped := 0
	for _, line := range strings.Fields(string(out)) {
		base := path.Base(line)
		if migrationNameRE.FindStringSubmatch(base) == nil {
			continue
		}
		shipped++
		embedded, err := fs.ReadFile(migrationsFS, "migrations/"+base)
		if err != nil {
			t.Errorf("release %s ships %s, which this tree does not embed: %v", tag, base, err)
			continue
		}
		blob, err := exec.Command(git, "-C", root, "show", tag+":"+line).Output()
		if err != nil {
			t.Skipf("cannot read %s of %s: %v", line, tag, err)
		}
		if string(blob) != string(embedded) {
			t.Errorf("migration %s differs between %s and this tree; applied migrations are immutable", base, tag)
		}
	}
	if shipped != schema {
		t.Errorf("release %s ships %d migrations; releasedSchemas says %d", tag, shipped, schema)
	}
}
