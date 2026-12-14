package storeanalysis

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/secrets"
	"github.com/nibzard/ohya/internal/store"
)

func openCompatDB(t *testing.T, ctx context.Context, l layout, records []sampleEvent, path string) (*sql.DB, *blockReader, func()) {
	t.Helper()
	r, err := newReader(l.joint, l.dict)
	if err != nil {
		t.Fatal(err)
	}
	r.factored = l.factored
	hook := func(c *sqlite3.SQLiteConn) error {
		if err := c.RegisterFunc("cjk_bigrams", store.CJKBigrams, true); err != nil {
			return err
		}
		return r.register(c)
	}
	db := sql.OpenDB(scratchConnector{driver: &sqlite3.SQLiteDriver{ConnectHook: hook}, dsn: scratchDSN(path)})
	db.SetMaxOpenConns(1)
	if path != "" {
		if err := configureDisk(ctx, db); err != nil {
			db.Close()
			r.decoder.Close()
			t.Fatal(err)
		}
	}
	if err := populate(ctx, db, l, records, &LayoutResult{}); err != nil {
		db.Close()
		r.decoder.Close()
		t.Fatal(err)
	}
	setup := `
CREATE TABLE event_cjk(event_id INTEGER PRIMARY KEY, bigrams TEXT NOT NULL);
CREATE VIRTUAL TABLE events_cjk_fts USING fts5(bigrams, content='event_cjk', content_rowid='event_id', tokenize='unicode61');
INSERT INTO event_cjk(event_id, bigrams)
SELECT id, b FROM (SELECT id, cjk_bigrams(text) AS b FROM events WHERE text IS NOT NULL AND length(text) > 0) WHERE b <> '';
INSERT INTO events_cjk_fts(rowid, bigrams) SELECT event_id, bigrams FROM event_cjk;
CREATE TABLE event_annotations(event_id INTEGER NOT NULL, namespace TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, writer_id TEXT NOT NULL);
INSERT INTO event_annotations VALUES(?, 'tags', 'compat', '{"ok":true}', 'dev1');
UPDATE sessions SET last_event_at_ms = 1000 WHERE last_event_at_ms IS NULL OR last_event_at_ms > 1700000000000;
CREATE VIEW sessions_settled AS
SELECT id, agent, native, last_event_at_ms FROM sessions
WHERE (last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1
  AND native NOT LIKE 'ohya-synthetic:%';
CREATE VIEW events_settled AS
SELECT e.id, e.session_id, e.source_id, e.source_offset, e.time_ms, e.kind,
       e.role, e.tool_name, e.text, e.raw_json, e.metadata, e.ordinal, e.duplicate_of
FROM events e
JOIN sessions s ON s.id = e.session_id
WHERE (s.last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1;
PRAGMA query_only = ON;`
	if _, err := db.ExecContext(ctx, setup, records[0].id); err != nil {
		db.Close()
		r.decoder.Close()
		t.Fatal(err)
	}
	return db, r, func() {
		db.Close()
		r.decoder.Close()
	}
}

func appendCompatEvent(t *testing.T, records []sampleEvent, session, line string) ([]sampleEvent, int64) {
	t.Helper()
	parsed, err := events.Parse("opencode", []byte(line+"\n"), 0, events.Options{SourceScope: session})
	if err != nil || len(parsed.Events) != 1 {
		t.Fatalf("parse compat event: %v", err)
	}
	e := parsed.Events[0]
	id := records[len(records)-1].id + 1
	records = append(records, sampleEvent{
		id:      id,
		session: session,
		source:  session,
		agent:   "opencode",
		native:  e.NativeID,
		offset:  e.Offset,
		version: int64(e.ParserVersion),
		kind:    e.Kind,
		ordinal: sql.NullInt64{Int64: e.Ordinal, Valid: e.HasOrdinal},
		role:    sql.NullString{String: e.Role, Valid: true},
		stamp:   sql.NullInt64{Int64: 2000, Valid: true},
		payload: payload{raw: e.RawJSON, text: sql.NullString{String: e.Text, Valid: e.Text != ""}, meta: e.Metadata},
	})
	return records, id
}

func TestMemoryEngineCompatibility(t *testing.T) {
	ctx := t.Context()
	records, err := readSample(ctx, benchmarkHub(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	records, cjkID := appendCompatEvent(t, records, "compat-cjk", `{"sessionID":"compat-cjk","type":"user","seq":0,"data":{"text":"認証処理テストを確認する"}}`)
	secretToken := "AKIAIOSFODNN7EXAMPLE"
	records, secretID := appendCompatEvent(t, records, "compat-secret", fmt.Sprintf(`{"sessionID":"compat-secret","type":"user","seq":1,"data":{"text":"token %s"}}`, secretToken))

	deny := []string{"blocks", "directory", "event_texts", "bench_field", "bench_text"}
	curDB, _, closeCur := openCompatDB(t, ctx, layout{name: "current"}, records, "")
	defer closeCur()
	curEngine := memory.New(curDB, nil, memory.Options{DenyIdentifiers: deny})

	candidates := []layout{
		{name: "joint-64KiB-direct", size: 64 << 10, joint: true, direct: true},
		{name: "split-64KiB-direct-inline", size: 64 << 10, split: true, direct: true, inline: true},
	}

	equivalentQueries := []string{
		`SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, ordinal, duplicate_of, text, raw_json, metadata FROM events ORDER BY id LIMIT 200`,
		`SELECT id, session_id, kind, substr(text, 1, 200), metadata FROM events_settled ORDER BY id LIMIT 200`,
		`SELECT id, agent, native, last_event_at_ms FROM sessions_settled ORDER BY last_event_at_ms DESC, id LIMIT 20`,
		`SELECT e.id, a.namespace, a.key, a.value FROM event_annotations a JOIN events e ON e.id = a.event_id ORDER BY e.id`,
		`SELECT e.id, events_fts.rank, snippet(events_fts, 0, '[', ']', '...', 16) FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'session' ORDER BY events_fts.rank, e.id LIMIT 10`,
		`SELECT e.id, e.text FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_cjk_fts MATCH '"' || cjk_bigrams('認証処理') || '"' ORDER BY f.rank, e.id LIMIT 10`,
	}

	expected := make([]memory.Result, len(equivalentQueries))
	for i, q := range equivalentQueries {
		res, err := curEngine.Query(ctx, q)
		if err != nil {
			t.Fatalf("control query %d failed: %v", i, err)
		}
		if i == 5 && res.RowCount != 1 {
			t.Fatalf("expected 1 CJK hit for %d, got %d", cjkID, res.RowCount)
		}
		expected[i] = res
	}

	dirQueries := []string{
		`SELECT id, agent, last_event_at_ms FROM sessions ORDER BY last_event_at_ms DESC, id LIMIT 10`,
		`SELECT session_id, max(time_ms) AS last_seen FROM events GROUP BY session_id ORDER BY last_seen DESC, session_id LIMIT 10`,
		fmt.Sprintf(`SELECT id, time_ms, kind, role, tool_name FROM events WHERE session_id = %q ORDER BY time_ms DESC, id DESC LIMIT 20`, records[0].session),
		fmt.Sprintf(`SELECT e.id, e.kind FROM markers m JOIN events e ON e.id = m.event_id WHERE e.session_id = %q ORDER BY e.id LIMIT 1`, records[0].session),
	}

	adversarial := []string{
		`SELECT * FROM blocks`,
		`SELECT * FROM "blocks"`,
		"SELECT * FROM `blocks`",
		`SELECT * FROM [blocks]`,
		`SELECT * FROM main.blocks`,
		`SELECT * FROM directory`,
		`SELECT bench_field(1,0,0,0,0,1,'','','','',x'')`,
		`SELECT "bench_text"(1,x'')`,
		`PRAGMA table_info(blocks)`,
		`PRAGMA table_info('blocks')`,
		`SELECT * FROM pragma_table_info('blocks')`,
		`PRAGMA table_info(directory)`,
	}

	safeLiterals := []string{
		`SELECT id FROM events WHERE text LIKE '%blocks%' OR metadata LIKE '%bench_field%'`,
		`SELECT json_extract(metadata, '$.blocks') FROM events LIMIT 1`,
	}

	for _, l := range candidates {
		db, r, closeDB := openCompatDB(t, ctx, l, records, "")
		eng := memory.New(db, nil, memory.Options{DenyIdentifiers: deny})

		for i, q := range equivalentQueries {
			r.resetCache()
			got, err := eng.Query(ctx, q)
			if err != nil {
				t.Fatalf("%s query %d failed: %v", l.name, i, err)
			}
			if !reflect.DeepEqual(got.Columns, expected[i].Columns) || !reflect.DeepEqual(got.Rows, expected[i].Rows) {
				t.Fatalf("%s query %d diverged from control", l.name, i)
			}
		}

		for _, q := range dirQueries {
			r.resetCache()
			r.reads = reads{}
			if _, err := eng.Query(ctx, q); err != nil {
				t.Fatalf("%s dir query %q failed: %v", l.name, q, err)
			}
			if r.reads.Blocks != 0 {
				t.Fatalf("%s dir query %q decoded %d blocks", l.name, q, r.reads.Blocks)
			}
		}

		for _, q := range adversarial {
			if _, err := eng.Query(ctx, q); !errors.Is(err, memory.ErrDenied) {
				t.Fatalf("%s adversarial %q = %v, want ErrDenied", l.name, q, err)
			}
		}

		for _, q := range safeLiterals {
			if _, err := eng.Query(ctx, q); err != nil {
				t.Fatalf("%s safe literal %q failed: %v", l.name, q, err)
			}
		}

		secRes, err := eng.Query(ctx, fmt.Sprintf(`SELECT text, raw_json FROM events WHERE id = %d`, secretID))
		if err != nil {
			t.Fatalf("%s secret query failed: %v", l.name, err)
		}
		if secRes.Redactions == 0 || len(secRes.Rows) != 1 {
			t.Fatalf("%s expected secret redaction, got %+v", l.name, secRes)
		}
		for _, cell := range secRes.Rows[0] {
			s, _ := cell.(string)
			if strings.Contains(s, secretToken) || !strings.Contains(s, secrets.Marker("aws-access-key-id")) {
				t.Fatalf("%s leaked secret: %q", l.name, s)
			}
		}

		r.resetCache()
		r.reads = reads{}
		r.decodeBudget = 1
		if _, err := eng.Query(ctx, `SELECT raw_json FROM events LIMIT 1`); err == nil || !strings.Contains(err.Error(), ErrDecodeBudget.Error()) {
			t.Fatalf("%s expected ErrDecodeBudget, got %v", l.name, err)
		}
		r.reads = reads{}
		if _, err := eng.Query(ctx, `SELECT id, kind FROM events LIMIT 1`); err != nil || r.reads.Blocks != 0 {
			t.Fatalf("%s directory query under decode budget failed: err=%v blocks=%d", l.name, err, r.reads.Blocks)
		}
		r.decodeBudget = 0
		closeDB()
	}

	walPath := filepath.Join(t.TempDir(), "compat.db")
	inlineLayout := candidates[1]
	readerDB, readerState, closeReader := openCompatDB(t, ctx, inlineLayout, records, walPath)
	defer closeReader()
	if err := checkpoint(ctx, readerDB); err != nil {
		t.Fatal(err)
	}
	tx, err := readerDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var initialCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&initialCount); err != nil || initialCount != len(records) {
		t.Fatalf("initial count = %d, err = %v", initialCount, err)
	}

	writerDB, err := sql.Open("sqlite3", scratchDSN(walPath))
	if err != nil {
		t.Fatal(err)
	}
	writerDB.SetMaxOpenConns(1)
	defer writerDB.Close()
	if err := configureDisk(ctx, writerDB); err != nil {
		t.Fatal(err)
	}
	enc, err := inlineLayout.encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	extraRecords, extraID := appendCompatEvent(t, records, "compat-new", `{"sessionID":"compat-new","type":"user","seq":0,"data":{"text":"concurrent snapshot event"}}`)
	wtx, err := writerDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := newBatchCatalog()
	if err := catalog.insertBatch(ctx, wtx, inlineLayout, extraRecords[len(records):], enc, len(records)); err != nil {
		wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}

	var countInSnapshot int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&countInSnapshot); err != nil || countInSnapshot != initialCount {
		t.Fatalf("snapshot count changed: %d vs %d (%v)", countInSnapshot, initialCount, err)
	}
	var raw string
	readerState.resetCache()
	if err := tx.QueryRowContext(ctx, `SELECT raw_json FROM events WHERE id = ?`, records[0].id).Scan(&raw); err != nil || raw != records[0].raw {
		t.Fatalf("snapshot read failed: %v", err)
	}
	var missing int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE id = ?`, extraID).Scan(&missing); err != nil || missing != 0 {
		t.Fatalf("pinned snapshot saw concurrent commit: %d (%v)", missing, err)
	}
}
