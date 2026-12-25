package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory/memorytest"
)

func newTestEngine(t *testing.T, o Options) *Engine {
	t.Helper()
	hub, readers := memorytest.SeededHub(t)
	o.WriterID = "dev1"
	return New(readers, hub, o)
}

func mustQuery(t *testing.T, e *Engine, query string) Result {
	t.Helper()
	result, err := e.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return result
}

func TestQuerySelectsAndSchemaInspection(t *testing.T) {
	e := newTestEngine(t, Options{})

	r := mustQuery(t, e, `SELECT 1 AS one, NULL AS nul, x'4142' AS blob, 9e999 AS inf`)
	if got := fmt.Sprint(r.Rows); got != `[[1 <nil> QUI= Infinity]]` {
		t.Fatalf("values row = %s", got)
	}
	if r.Truncated || r.RowCount != 1 || len(r.Columns) != 4 {
		t.Fatalf("result = %+v", r)
	}

	r = mustQuery(t, e, `SELECT e.id, s.first_prompt FROM events e
		JOIN sessions s ON s.id = e.session_id ORDER BY e.id`)
	if len(r.Rows) != 2 || r.Rows[0][0] != int64(1) {
		t.Fatalf("join rows = %v", r.Rows)
	}

	r = mustQuery(t, e, `SELECT e.id FROM events_fts JOIN events e ON e.id = events_fts.rowid
		WHERE events_fts MATCH 'authentication'`)
	if len(r.Rows) != 1 {
		t.Fatalf("FTS rows = %v", r.Rows)
	}

	r = mustQuery(t, e, `SELECT e.id, snippet(events_fts, 0, '[', ']', '...', 16) AS excerpt
		FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
		WHERE events_fts MATCH 'authentication'`)
	if len(r.Rows) != 1 || !strings.Contains(r.Rows[0][1].(string), "[authentication]") {
		t.Fatalf("FTS snippet rows = %v", r.Rows)
	}

	r = mustQuery(t, e, `SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	var tables []string
	for _, row := range r.Rows {
		tables = append(tables, row[0].(string))
	}
	for _, want := range []string{"event_annotations", "events", "events_fts", "schema_migrations", "session_token_usage", "sessions", "sources"} {
		found := false
		for _, name := range tables {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("sqlite_master misses %s: %v", want, tables)
		}
	}

	for _, q := range []string{
		`PRAGMA table_info(events)`,
		`PRAGMA table_xinfo(events)`,
		`PRAGMA table_list`,
		`PRAGMA index_list(events)`,
		`PRAGMA index_info(events_session_time)`,
		`PRAGMA foreign_key_list(events)`,
		`PRAGMA database_list`,
		`PRAGMA function_list`,
		`PRAGMA pragma_list`,
		`EXPLAIN QUERY PLAN SELECT id FROM events WHERE id = 1`,
		`WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 5) SELECT sum(n) FROM c`,
		`SELECT json_extract(value, '$.status') FROM event_annotations`,
		`SELECT 1;`,
		"SELECT 1 -- trailing comment",
		`SELECT 1; -- done`,
		`/* leading */ SELECT 1 /* mid */ ; /* trailing */`,
		`SELECT ';' AS semi, 'a'';b' AS escaped`,
	} {
		mustQuery(t, e, q)
	}

	r = mustQuery(t, e, `SELECT id FROM events WHERE id > 100`)
	if len(r.Columns) != 1 || r.Rows == nil || len(r.Rows) != 0 || r.RowCount != 0 {
		t.Fatalf("empty result = %+v", r)
	}
}

func TestQueryDeniesAdversarialSQL(t *testing.T) {
	e := newTestEngine(t, Options{})

	denied := []string{
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json) VALUES(9,'claude:dev1:sess-1','src-1',99,'x','{}')`,
		`INSERT OR REPLACE INTO sessions(id,agent,device_id,native_id) VALUES('s2','a','d','n')`,
		`UPDATE events SET text = 'changed'`,
		`DELETE FROM events`,
		`DELETE FROM events WHERE id = 1`,
		`CREATE TABLE t(x)`,
		`CREATE TEMP TABLE t(x)`,
		`CREATE VIEW v AS SELECT 1`,
		`CREATE INDEX i ON events(kind)`,
		`CREATE TRIGGER tr AFTER INSERT ON events BEGIN SELECT 1; END`,
		`DROP TABLE events`,
		`DROP INDEX sessions_recent`,
		`DROP VIEW seeded_view`,
		`ALTER TABLE events ADD COLUMN extra TEXT`,
		`CREATE VIRTUAL TABLE v2 USING fts5(text)`,
		`ATTACH '/tmp/other.db' AS other`,
		`DETACH main`,
		`SELECT load_extension('evil')`,
		`SELECT fts3_tokenizer('simple')`,
		`BEGIN`,
		`BEGIN DEFERRED`,
		`COMMIT`,
		`SAVEPOINT s`,
		`RELEASE s`,
		`ROLLBACK`,
		`PRAGMA journal_mode = DELETE`,
		`PRAGMA query_only = 1`,
		`PRAGMA busy_timeout = 0`,
		`PRAGMA foreign_keys = OFF`,
		`PRAGMA writable_schema = 1`,
		`PRAGMA synchronous = OFF`,
		`PRAGMA trusted_schema = OFF`,
		`PRAGMA user_version = 7`,
		`VACUUM`,
		`REINDEX`,
		`ANALYZE`,
		`INSERT INTO events_fts(events_fts) VALUES('rebuild')`,
		`INSERT INTO events_fts(events_fts) VALUES('integrity-check')`,
		`SELECT load_extension('evil', 'entry')`,
	}
	for _, q := range denied {
		_, err := e.Query(context.Background(), q)
		if err == nil {
			t.Fatalf("adversarial query accepted: %q", q)
		}
		if strings.Contains(q, "CREATE TRIGGER") {
			if !errors.Is(err, ErrDenied) && !errors.Is(err, ErrMultipleStatements) {
				t.Fatalf("query %q: error = %v, want ErrDenied or ErrMultipleStatements", q, err)
			}
			continue
		}
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("query %q: error = %v, want ErrDenied", q, err)
		}
	}

	r := mustQuery(t, e, `SELECT (SELECT count(*) FROM events),
		(SELECT count(*) FROM sessions), (SELECT count(*) FROM event_annotations)`)
	if fmt.Sprint(r.Rows) != "[[2 1 1]]" {
		t.Fatalf("data changed under denial: %v", r.Rows)
	}
	mustQuery(t, e, `SELECT sql FROM sqlite_master WHERE name = 'events'`)

	mustQuery(t, e, `SELECT 1`)
}

func TestQueryOneStatementPerCall(t *testing.T) {
	e := newTestEngine(t, Options{})

	multiple := []string{
		`SELECT 1; SELECT 2`,
		`SELECT 1;
		 SELECT 2`,
		`SELECT 1;;`,
		`;SELECT 1`,
		`SELECT 1; DELETE FROM events`,
		`DELETE FROM events; SELECT 1`,
		`SELECT 1; ATTACH '/tmp/x' AS x`,
		`SELECT ';' AS a; SELECT 1`,
		"SELECT 1 -- comment\n; SELECT 2",
		`SELECT 1 /* ; */; SELECT 2`,
	}
	for _, q := range multiple {
		if _, err := e.Query(context.Background(), q); !errors.Is(err, ErrMultipleStatements) {
			t.Fatalf("query %q: error = %v, want ErrMultipleStatements", q, err)
		}
	}
	for _, q := range []string{"", "   ", "\n\t", ";", "-- only a comment", "/* only a comment */"} {
		if _, err := e.Query(context.Background(), q); !errors.Is(err, ErrEmptyQuery) {
			t.Fatalf("query %q: error = %v, want ErrEmptyQuery", q, err)
		}
	}
	oversized := "SELECT '" + strings.Repeat("a", 64<<10) + "'"
	if _, err := e.Query(context.Background(), oversized); err == nil ||
		!strings.Contains(err.Error(), "input limit") {
		t.Fatalf("oversized query error = %v", err)
	}
	r := mustQuery(t, e, `SELECT count(*) FROM events`)
	if fmt.Sprint(r.Rows) != "[[2]]" {
		t.Fatalf("events after rejected batch = %v", r.Rows)
	}
}

func TestQueryLimitsAndExplicitTruncation(t *testing.T) {
	countUpTo := func(n int) string {
		return fmt.Sprintf(`WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < %d) SELECT n FROM c`, n)
	}

	t.Run("row limit", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxRows: 5})
		r := mustQuery(t, e, countUpTo(100))
		if len(r.Rows) != 5 || !r.Truncated || r.TruncationReason != TruncationReasonRows {
			t.Fatalf("result = %d rows, truncated=%v reason=%q", len(r.Rows), r.Truncated, r.TruncationReason)
		}
		if fmt.Sprint(r.Rows[4]) != "[5]" {
			t.Fatalf("fifth row = %v", r.Rows[4])
		}
	})

	t.Run("row limit exact fit is not truncation", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxRows: 5})
		r := mustQuery(t, e, countUpTo(5))
		if len(r.Rows) != 5 || r.Truncated {
			t.Fatalf("result = %d rows, truncated=%v", len(r.Rows), r.Truncated)
		}
	})

	t.Run("byte limit drops the crossing row whole", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxOutputBytes: 30})
		r := mustQuery(t, e, `SELECT 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' AS wide`)
		if len(r.Rows) != 0 || !r.Truncated || r.TruncationReason != TruncationReasonBytes {
			t.Fatalf("result = %d rows, truncated=%v reason=%q", len(r.Rows), r.Truncated, r.TruncationReason)
		}
		e2 := newTestEngine(t, Options{MaxOutputBytes: 30})
		r = mustQuery(t, e2, `WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 10)
			SELECT 'aaaaaaaaaa' FROM c`)
		if len(r.Rows) != 2 || !r.Truncated || r.TruncationReason != TruncationReasonBytes {
			t.Fatalf("result = %d rows (%v), truncated=%v reason=%q", len(r.Rows), r.Rows, r.Truncated, r.TruncationReason)
		}
		if r.RowCount != 2 {
			t.Fatalf("row_count = %d, want the rows actually returned", r.RowCount)
		}
	})

	t.Run("byte limit exact fit is not truncation", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxOutputBytes: 4})
		r := mustQuery(t, e, `SELECT 1`)
		if len(r.Rows) != 1 || r.Truncated {
			t.Fatalf("result = %d rows, truncated=%v", len(r.Rows), r.Truncated)
		}
	})
}

func TestQueryDeadlineInterruptsExecution(t *testing.T) {
	e := newTestEngine(t, Options{Deadline: 300 * time.Millisecond})
	before := time.Now()
	_, err := e.Query(context.Background(),
		`WITH RECURSIVE c(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM c WHERE n < 1000000000) SELECT sum(n) FROM c`)
	if !errors.Is(err, ErrDeadline) {
		t.Fatalf("error = %v, want ErrDeadline", err)
	}
	if errors.Is(err, ErrDenied) {
		t.Fatalf("a slow query is not a policy violation: %v", err)
	}
	if elapsed := time.Since(before); elapsed > 5*time.Second {
		t.Fatalf("query ran %s past its deadline", elapsed)
	}
	mustQuery(t, e, `SELECT 1`)
}

func TestQueryDeadlineErrorNamesItsCause(t *testing.T) {
	const endless = `WITH RECURSIVE c(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM c WHERE n < 1000000000) `
	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{"like", endless + `SELECT count(*) FROM events, c WHERE events.text LIKE '%' || c.n || '%'`, hintLike},
		{"like_after_an_empty_string", endless + `SELECT count(*) FROM events, c WHERE "" LIKE '%' || c.n || '%'`, hintLike},
		{"like_after_not_and_an_empty_string", endless + `SELECT count(*) FROM events, c WHERE NOT "" LIKE '%' || c.n || '%'`, hintLike},
		{"raw_json_before_like", endless + `SELECT length(e.raw_json) FROM events e JOIN sessions s ON s.id = e.session_id, c WHERE s.cwd LIKE '%' AND c.n = -1`, hintRawJSON},
		{"fts_before_like", endless + `SELECT e.id FROM events e JOIN sessions s ON s.id = e.session_id, c WHERE s.cwd LIKE '%' AND e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'authentication') AND c.n = -1`, hintFTSSort},
		{"count", endless + `SELECT count(*) FROM events, c`, hintCount},
		{"count_settled", endless + `SELECT count(*) FROM events_settled, c`, hintCount},
		{"count_settled_union", endless + `SELECT count(*) FROM events_settled, c UNION ALL SELECT count(*) FROM events_settled, c`, hintCount},
		{"wide_settled", endless + `SELECT e.id, e.text FROM events_settled e, c WHERE e.text = 'needle' ORDER BY e.time_ms`, hintNarrow},
		{"raw_json", endless + `SELECT json_extract(e.raw_json, '$.type') AS t, count(*) FROM events e, c GROUP BY t`, hintRawJSON},
		{"raw_json_settled", endless + `SELECT e.raw_json FROM events_settled e, c WHERE c.n = -1`, hintRawJSON},
		{"star_settled", endless + `SELECT * FROM events_settled, c WHERE c.n = -1`, hintRawJSON},
		{"raw_json_events_with_settled", endless + `SELECT e.id FROM events_settled e JOIN events e2 ON e2.id = e.id, c WHERE length(e2.raw_json) > 0 AND c.n = -1`, hintRawJSON},
		{"fts_sort", endless + `SELECT e.id FROM events e, c WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'authentication') AND c.n = -1 ORDER BY e.time_ms DESC`, hintFTSSort},
		{"fts_sort_settled", endless + `SELECT e.id FROM events_settled e, c WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'authentication') AND c.n = -1 ORDER BY e.time_ms DESC`, hintFTSSort},
		{"wide", endless + `SELECT e.id FROM events e, c WHERE e.text = 'needle' ORDER BY e.time_ms`, hintNarrow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine(t, Options{Deadline: 200 * time.Millisecond})
			_, err := e.Query(context.Background(), tc.query)
			if !errors.Is(err, ErrDeadline) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want ErrDeadline", err)
			}
			message := err.Error()
			const start = "execution deadline exceeded (200ms per call): "
			if !strings.HasPrefix(message, start) || !strings.HasSuffix(message, "; "+tc.want) {
				t.Fatalf("error = %q", message)
			}
			if len(message) > 1024 {
				t.Fatalf("error message = %d bytes, want at most 1024", len(message))
			}
		})
	}
}

const slowQuery = `WITH RECURSIVE c(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM c WHERE n < 1000000000) SELECT sum(n) FROM c`

func startSlowQuery(t *testing.T, e *Engine, ctx context.Context) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := e.Query(ctx, slowQuery)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("slow query returned before the probe: %v", err)
		default:
		}
		e.mu.Lock()
		active := e.active
		e.mu.Unlock()
		if active == 1 {
			return done
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the slow query never took its admission slot")
	return nil
}

func TestQueryBusyFailsFastAndRecovers(t *testing.T) {
	e := newTestEngine(t, Options{MaxConcurrency: 1, Deadline: 20 * time.Second})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slowDone := startSlowQuery(t, e, ctx)
	if _, err := e.Query(context.Background(), `SELECT 1`); !errors.Is(err, ErrBusy) {
		t.Fatalf("second query error = %v, want ErrBusy", err)
	}
	cancel()
	if err := <-slowDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("slow query error = %v, want context.Canceled", err)
	}
	mustQuery(t, e, `SELECT 1`)
}

func TestQueryDeniedTables(t *testing.T) {
	e := newTestEngine(t, Options{DenyTables: []string{"events"}})
	if _, err := e.Query(context.Background(), `SELECT id FROM events`); !errors.Is(err, ErrDenied) {
		t.Fatalf("denied table error = %v", err)
	}
	if _, err := e.Query(context.Background(), `SELECT id FROM sessions`); err != nil {
		t.Fatalf("allowed table error = %v", err)
	}
}

func TestQueryIsolationAcrossConnections(t *testing.T) {
	e := newTestEngine(t, Options{MaxConcurrency: 16})

	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				_, errs[i] = e.Query(context.Background(), `DELETE FROM events`)
			} else {
				_, errs[i] = e.Query(context.Background(), `SELECT count(*) FROM events`)
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if i%2 == 0 && !errors.Is(err, ErrDenied) {
			t.Fatalf("write %d error = %v, want ErrDenied", i, err)
		}
		if i%2 == 1 && err != nil {
			t.Fatalf("read %d error = %v", i, err)
		}
	}
	r := mustQuery(t, e, `SELECT count(*) FROM events`)
	if fmt.Sprint(r.Rows) != "[[2]]" {
		t.Fatalf("events after concurrent denial = %v", r.Rows)
	}
}

func TestQueryReaderPoolIsReadOnly(t *testing.T) {
	e := newTestEngine(t, Options{})
	ctx := context.Background()
	conn, err := e.readers.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `DELETE FROM events`); err == nil {
		t.Fatal("write on a raw reader connection succeeded; mode=ro is not active")
	}
}

func TestOptionsDefaults(t *testing.T) {
	got := Options{WriterID: "w"}.WithDefaults()
	if got.WriterID != "w" || got.MaxRows != DefaultMaxRows ||
		got.MaxOutputBytes != DefaultMaxOutputBytes || got.MaxQueryBytes != DefaultMaxQueryBytes ||
		got.Deadline != DefaultDeadline || got.MaxConcurrency != DefaultMaxConcurrency ||
		got.MaxAnnotateRequestBytes != DefaultMaxAnnotateRequestBytes ||
		len(got.DenyTables) != 0 {
		t.Fatalf("defaults = %+v", got)
	}
}

func TestQuerySettledViewExcludesFreshSessions(t *testing.T) {
	hub, readers := memorytest.SeededHub(t)
	fresh := []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,last_event_at_ms)
		 VALUES('claude:dev1:sess-live','claude','dev1','sess-live',` + fmt.Sprint(time.Now().UnixMilli()) + `)`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-live','dev1','claude','/repo/live.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,role,text,raw_json)
		 VALUES(3,'claude:dev1:sess-live','src-live',0,'message','user','live session text','{}')`,
	}
	for _, q := range fresh {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	e := New(readers, hub, Options{WriterID: "dev1"})
	settled := mustQuery(t, e, `SELECT count(*) AS n FROM events_settled`)
	if settled.Rows[0][0] != int64(2) {
		t.Fatalf("events_settled = %v, want 2 (seeded session only; the live session is hidden)", settled.Rows)
	}
	all := mustQuery(t, e, `SELECT count(*) AS n FROM events`)
	if all.Rows[0][0] != int64(3) {
		t.Fatalf("events = %v, want 3", all.Rows)
	}
	hidden := mustQuery(t, e, `SELECT count(*) AS n FROM events_settled WHERE session_id = 'claude:dev1:sess-live'`)
	if hidden.Rows[0][0] != int64(0) {
		t.Fatalf("live session in events_settled = %v, want 0", hidden.Rows)
	}
}

func sumEncodedRowBytes(t *testing.T, rows [][]any) int {
	t.Helper()
	total := 0
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		total += len(raw)
	}
	return total
}

func TestQueryMeterReportsElapsedAndOutputBytes(t *testing.T) {
	t.Run("matches encoded rows and usage record", func(t *testing.T) {
		e, sink := newUsageTestEngine(t, Options{}, nil)
		before := time.Now()
		r := mustQuery(t, e, `SELECT id, text FROM events ORDER BY id`)
		wall := time.Since(before)

		if want := sumEncodedRowBytes(t, r.Rows); r.OutputBytes != want || r.OutputBytes != 55 {
			t.Fatalf("output_bytes = %d, want %d (55)", r.OutputBytes, want)
		}
		if r.ElapsedMS < 0 || r.ElapsedMS > wall.Milliseconds() {
			t.Fatalf("elapsed_ms = %d, want in [0, %d]", r.ElapsedMS, wall.Milliseconds())
		}
		record := mustRecord(t, sink, 1)
		if int64(r.OutputBytes) != record.ResultBytes {
			t.Fatalf("result output_bytes = %d, usage result_bytes = %d", r.OutputBytes, record.ResultBytes)
		}
		if r.ElapsedMS != int64(record.PhaseMS.TotalMS) {
			t.Fatalf("result elapsed_ms = %d, usage floor(total_ms) = %d", r.ElapsedMS, int64(record.PhaseMS.TotalMS))
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if _, ok := obj["elapsed_ms"]; !ok {
			t.Fatalf("json missing elapsed_ms: %s", raw)
		}
		if got, ok := obj["output_bytes"].(float64); !ok || int(got) != 55 {
			t.Fatalf("json output_bytes = %v (%s), want 55", obj["output_bytes"], raw)
		}
	})

	t.Run("empty result emits zero meter fields", func(t *testing.T) {
		e := newTestEngine(t, Options{})
		r := mustQuery(t, e, `SELECT id FROM events WHERE id > 100`)
		if r.RowCount != 0 || r.OutputBytes != 0 || r.ElapsedMS < 0 {
			t.Fatalf("empty result = %+v", r)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if _, ok := obj["elapsed_ms"]; !ok {
			t.Fatalf("empty result json omits elapsed_ms: %s", raw)
		}
		if got, ok := obj["output_bytes"].(float64); !ok || got != 0 {
			t.Fatalf("empty result json output_bytes = %v (%s), want 0", obj["output_bytes"], raw)
		}
	})

	t.Run("truncation reports returned row bytes only", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxOutputBytes: 30})
		r := mustQuery(t, e, `SELECT 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' AS wide`)
		if !r.Truncated || r.RowCount != 0 || r.OutputBytes != 0 {
			t.Fatalf("wide row result = %+v, want 0 output_bytes", r)
		}

		e2 := newTestEngine(t, Options{MaxOutputBytes: 30})
		r = mustQuery(t, e2, `WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 10)
			SELECT 'aaaaaaaaaa' FROM c`)
		if !r.Truncated || r.RowCount != 2 || r.OutputBytes != 28 {
			t.Fatalf("byte-truncated result = %+v, want 2 rows and 28 output_bytes", r)
		}

		e3 := newTestEngine(t, Options{MaxRows: 5})
		r = mustQuery(t, e3, `WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 20) SELECT n FROM c`)
		if want := sumEncodedRowBytes(t, r.Rows); !r.Truncated || r.RowCount != 5 || r.OutputBytes != want {
			t.Fatalf("row-truncated result = %+v, want output_bytes %d", r, want)
		}
	})

	t.Run("redacted rows report post-redaction output_bytes", func(t *testing.T) {
		e := seedSecretEvent(t)
		r := mustQuery(t, e, `SELECT id, text, raw_json FROM events WHERE id = 3`)
		if r.Redactions != 4 {
			t.Fatalf("redactions = %d, want 4", r.Redactions)
		}
		want := sumEncodedRowBytes(t, r.Rows)
		if r.OutputBytes != want {
			t.Fatalf("redacted output_bytes = %d, want post-redaction %d", r.OutputBytes, want)
		}
	})

	t.Run("measurable query reports positive elapsed_ms", func(t *testing.T) {
		e := newTestEngine(t, Options{})
		r := mustQuery(t, e, `WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 100000) SELECT sum(n) FROM c`)
		if r.RowCount != 1 || r.ElapsedMS <= 0 {
			t.Fatalf("slowish query result = %+v, want elapsed_ms > 0", r)
		}
	})
}

func TestProgressiveSQLHintsAndDeadlineClassification(t *testing.T) {
	t.Run("empty repo filter returns cwd fallback hint", func(t *testing.T) {
		e := newTestEngine(t, Options{})
		r := mustQuery(t, e, `SELECT id FROM sessions_settled WHERE repo = 'github.com/missing/repo'`)
		if r.RowCount != 0 || r.Hint != hintEmptyRepo {
			t.Fatalf("empty repo result = %+v, want Hint=%q", r, hintEmptyRepo)
		}
		rMatch := mustQuery(t, e, `SELECT id FROM sessions WHERE id = 'claude-code:dev1:s1'`)
		if rMatch.Hint != "" {
			t.Fatalf("non-empty query unexpected Hint=%q", rMatch.Hint)
		}
		rNoRepo := mustQuery(t, e, `SELECT id FROM sessions WHERE agent = 'nonexistent'`)
		if rNoRepo.Hint != "" {
			t.Fatalf("empty non-repo query unexpected Hint=%q", rNoRepo.Hint)
		}
	})

	t.Run("truncation sets row or byte hint", func(t *testing.T) {
		eRows := newTestEngine(t, Options{MaxRows: 1})
		r := mustQuery(t, eRows, `WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 5) SELECT n FROM c`)
		if !r.Truncated || r.Hint != hintTruncatedRows {
			t.Fatalf("row truncated result = %+v, want Hint=%q", r, hintTruncatedRows)
		}
		eBytes := newTestEngine(t, Options{MaxOutputBytes: 20})
		r2 := mustQuery(t, eBytes, `SELECT 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' AS wide`)
		if !r2.Truncated || r2.Hint != hintTruncatedBytes {
			t.Fatalf("byte truncated result = %+v, want Hint=%q", r2, hintTruncatedBytes)
		}
	})

	t.Run("sessions cwd LIKE with events join does not misfire hintLike", func(t *testing.T) {
		const endless = `WITH RECURSIVE c(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM c WHERE n < 1000000000) `
		e := newTestEngine(t, Options{Deadline: 200 * time.Millisecond})
		_, err := e.Query(context.Background(), endless+`SELECT count(*) FROM events e JOIN sessions s ON s.id = e.session_id, c WHERE s.cwd LIKE '%' AND c.n = -1`)
		if !errors.Is(err, ErrDeadline) {
			t.Fatalf("error = %v, want ErrDeadline", err)
		}
		if strings.Contains(err.Error(), hintLike) {
			t.Fatalf("session cwd LIKE misfired hintLike: %v", err)
		}
		if !strings.HasSuffix(err.Error(), "; "+hintCount) {
			t.Fatalf("error = %q, want hintCount", err.Error())
		}
	})

	t.Run("too-big error suggests substr and octet_length", func(t *testing.T) {
		e := newTestEngine(t, Options{MaxOutputBytes: 256 << 10})
		_, err := e.Query(context.Background(), `
			WITH RECURSIVE s(x) AS (VALUES('aaaaaaaaaa') UNION ALL SELECT x || x FROM s LIMIT 25)
			SELECT max(x) FROM s`)
		if err == nil || !strings.Contains(err.Error(), "substr(text, 1, 4000)") || !strings.Contains(err.Error(), "raw_json_bytes FROM event_sizes") {
			t.Fatalf("too-big error = %v, want substr and octet_length guidance", err)
		}
	})
}

func TestTruncateResultBytes(t *testing.T) {
	t.Run("unchanged when within limit", func(t *testing.T) {
		in := Result{
			Columns:     []string{"v"},
			Rows:        [][]any{{"aa"}, {"bb"}},
			RowCount:    2,
			OutputBytes: 12,
		}
		got := TruncateResultBytes(in, 20)
		if got.Truncated || got.RowCount != 2 || got.OutputBytes != 12 || got.Hint != "" {
			t.Fatalf("got = %+v, want unchanged result", got)
		}
	})

	t.Run("truncates to fitting prefix rows", func(t *testing.T) {
		in := Result{
			Columns:     []string{"v"},
			Rows:        [][]any{{"aaaa"}, {"bbbb"}, {"cccc"}},
			RowCount:    3,
			OutputBytes: 24,
		}
		got := TruncateResultBytes(in, 16)
		if !got.Truncated || got.TruncationReason != TruncationReasonBytes {
			t.Fatalf("got = %+v, want byte_limit truncation", got)
		}
		if got.RowCount != 2 || len(got.Rows) != 2 || got.OutputBytes != 16 {
			t.Fatalf("rows/bytes = %d/%d, want 2/16 (%+v)", got.RowCount, got.OutputBytes, got)
		}
		if got.Hint != hintTruncatedBytes {
			t.Fatalf("hint = %q, want %q", got.Hint, hintTruncatedBytes)
		}
	})

	t.Run("single oversized row yields non-nil empty rows", func(t *testing.T) {
		in := Result{
			Columns:     []string{"v"},
			Rows:        [][]any{{"aaaaaaaaaaaaaaaaaaaa"}},
			RowCount:    1,
			OutputBytes: 24,
		}
		got := TruncateResultBytes(in, 10)
		if !got.Truncated || got.TruncationReason != TruncationReasonBytes {
			t.Fatalf("got = %+v, want byte_limit truncation", got)
		}
		if got.Rows == nil || len(got.Rows) != 0 || got.RowCount != 0 || got.OutputBytes != 0 {
			t.Fatalf("rows = %#v count=%d bytes=%d, want non-nil empty slice", got.Rows, got.RowCount, got.OutputBytes)
		}
		if got.Hint != hintTruncatedBytes {
			t.Fatalf("hint = %q, want %q", got.Hint, hintTruncatedBytes)
		}
	})
}
