package memory

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

const (
	budgetCaseEnv = "OHYA_BUDGET_CASE"
	budgetMargin  = 4096
)

var budgetRecipes = []struct{ name, query string }{
	{"sources that stopped syncing", `SELECT src.id, src.agent, src.device_id, src.path, datetime(src.updated_at_ms/1000, 'unixepoch') AS updated_utc
FROM sources src
WHERE src.updated_at_ms IS NULL
   OR src.updated_at_ms < (CAST(strftime('%s','now') AS INTEGER) - 30*86400) * 1000
ORDER BY src.updated_at_ms, src.id`},
	{"sessions without a repository", `SELECT s.id, s.agent, s.device_id, s.cwd, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions s JOIN workspaces w ON w.device_id = s.device_id AND w.path = s.cwd
WHERE w.repo IS NULL
ORDER BY s.last_event_at_ms DESC LIMIT 50`},
	{"largest sources", `SELECT src.id, src.agent, src.device_id, src.path, src.cursor_bytes
FROM sources src ORDER BY src.cursor_bytes DESC LIMIT 20`},
	{"oversized records", `SELECT e.id, e.session_id, e.kind, e.role, e.tool_name, octet_length(e.raw_json) AS bytes
FROM events e WHERE e.source_id = 'src-3' AND octet_length(e.raw_json) > 65536
ORDER BY bytes DESC`},
	{"empty sessions", `SELECT s.id, s.agent, s.device_id, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc, s.event_count
FROM sessions s
WHERE s.native_id NOT GLOB ` + store.SyntheticNativeIDGLOB + ` AND s.event_count <= 1
ORDER BY s.event_count, s.last_event_at_ms DESC, s.id LIMIT 50`},
	{"replay copies", `SELECT count(*) AS replay_copies FROM events e
WHERE e.session_id = 'claude-code:dev1:s2' AND e.duplicate_of IS NOT NULL`},
	{"model distribution", `SELECT s.model, count(*) AS sessions, datetime(min(s.last_event_at_ms)/1000, 'unixepoch') AS oldest_utc, datetime(max(s.last_event_at_ms)/1000, 'unixepoch') AS newest_utc
FROM sessions s WHERE s.model IS NOT NULL GROUP BY s.model
ORDER BY min(s.last_event_at_ms), s.model`},
	{"marked garbage", `SELECT DISTINCT s.id, s.agent, s.device_id, a.writer_id, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM event_annotations a
JOIN events e ON e.id = a.event_id
JOIN sessions s ON s.id = e.session_id
WHERE a.namespace = 'tags' AND a.key = 'garbage'
ORDER BY s.last_event_at_ms DESC`},
	{"one hit per session", `WITH hits AS (
  SELECT e.id, e.session_id, s.agent, s.cwd, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, events_fts.rank AS rk, snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
  FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid JOIN sessions s ON s.id = e.session_id
  WHERE events_fts MATCH 'authentication AND refresh' ORDER BY events_fts.rank LIMIT 100)
SELECT id, session_id, agent, cwd, utc_time, excerpt, min(rk) AS best_rank FROM hits GROUP BY session_id ORDER BY best_rank LIMIT 10`},
	{"sessions of one model", `SELECT s.id, s.agent, s.device_id, substr(s.first_prompt, 1, 160) AS first_prompt, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions_settled s WHERE s.model = 'claude-sonnet-4-5'
ORDER BY s.last_event_at_ms DESC LIMIT 10`},
	{"sessions of one device", `SELECT s.id, s.agent, s.repo, substr(s.first_prompt, 1, 160) AS first_prompt, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions_settled s WHERE s.device_id = 'laptop'
ORDER BY s.last_event_at_ms DESC LIMIT 10`},
	{"session digest", `WITH t AS (
  SELECT e.id, e.time_ms, e.kind, e.text FROM events_settled e
  WHERE e.session_id = 'claude-code:dev1:s-digest' AND e.duplicate_of IS NULL
    AND e.kind IN ('user', 'assistant') AND length(e.text) > 0
    AND e.tool_name IS NULL AND e.metadata NOT LIKE '%"type":"tool_result"%'),
g AS (
  SELECT id, time_ms, kind, text, SUM(kind = 'user') OVER (ORDER BY time_ms, id) AS turn FROM t),
r AS (
  SELECT id, turn, kind, text, ROW_NUMBER() OVER (PARTITION BY turn, kind ORDER BY time_ms DESC, id DESC) AS from_end FROM g WHERE turn > 0),
x AS (
  SELECT u.turn, u.id AS user_event_id, substr(u.text, 1, 300) AS user_text, a.id AS reply_event_id, substr(a.text, 1, 500) AS final_reply
  FROM r u LEFT JOIN r a ON a.turn = u.turn AND a.kind = 'assistant' AND a.from_end = 1
  WHERE u.kind = 'user' AND u.from_end = 1)
SELECT * FROM x WHERE turn <= 5 OR turn > (SELECT max(turn) FROM x) - 5 ORDER BY turn`},
	{"session handoff", `SELECT s.id, s.agent, s.device_id, s.branch, s.cwd, datetime(s.started_at_ms/1000, 'unixepoch') AS started_utc, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc, substr(s.first_prompt, 1, 300) AS first_prompt,
  (SELECT substr(e.text, 1, 500) FROM events_settled e
   WHERE e.session_id = s.id AND e.kind = 'user' AND e.duplicate_of IS NULL AND length(e.text) > 0
     AND e.metadata NOT LIKE '%"type":"tool_result"%'
   ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS last_user_prompt,
  (SELECT substr(e.text, 1, 800) FROM events_settled e
   WHERE e.session_id = s.id AND e.kind = 'assistant' AND e.tool_name IS NULL AND e.duplicate_of IS NULL AND length(e.text) > 0
   ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS final_reply,
  (SELECT min(e.id) FROM events e WHERE e.session_id = s.id) AS first_event_id,
  (SELECT max(e.id) FROM events e WHERE e.session_id = s.id) AS last_event_id
FROM sessions s WHERE s.id = 'claude-code:dev1:s-digest'`},
	{"CJK search", `SELECT e.id, e.session_id, substr(e.text, 1, 300) AS excerpt
FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid
WHERE events_cjk_fts MATCH '"' || cjk_bigrams('認証処理') || '"'
ORDER BY f.rank LIMIT 10`},
	{"session token totals", `SELECT s.id, sum(u.input_tokens) AS input_tokens, sum(u.output_tokens) AS output_tokens
FROM sessions s LEFT JOIN session_token_usage u ON u.session_id = s.id
GROUP BY s.id ORDER BY input_tokens DESC LIMIT 10`},
	{"page sessions by id", `SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events_settled ev
  WHERE ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2') AND ev.id > 0
  ORDER BY ev.id LIMIT 50)
  AND e.duplicate_of IS NULL
ORDER BY e.id`},
	{"last close-out note", `SELECT s.id, s.agent, s.device_id, s.cwd, s.branch, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc,
  a.writer_id, substr(a.value, 1, 4000) AS note
FROM event_annotations a
JOIN events e ON e.id = a.event_id
JOIN sessions s ON s.id = e.session_id
WHERE a.namespace = 'session' AND a.key = 'close-out' AND s.repo = 'github.com/owner/name'
ORDER BY a.updated_at_ms DESC LIMIT 1`},
	{"handoff check", `SELECT id, agent, device_id, branch, substr(first_prompt, 1, 160) AS first_prompt,
  CAST((CAST(strftime('%s','now') AS INTEGER) * 1000 - last_event_at_ms) / 86400000 AS INTEGER) AS days_idle
FROM sessions_settled
WHERE repo = 'github.com/owner/name' AND length(first_prompt) BETWEEN 1 AND 200
  AND first_prompt NOT LIKE 'Complete task %'
  AND first_prompt NOT LIKE 'You are running in a deterministic RALF loop%'
  AND first_prompt NOT LIKE 'Plan execution for Looper%'
ORDER BY last_event_at_ms DESC, id DESC LIMIT 1`},
	{"current session", `SELECT s.id, (SELECT e.id FROM events e WHERE e.session_id = s.id ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS event_id
FROM sessions s WHERE s.id = 'claude-code:dev1:s-path' AND s.native_id NOT GLOB ` + store.SyntheticNativeIDGLOB},
	{"task run ledger", "WITH runs AS (SELECT s.id, s.agent, s.first_prompt, s.last_event_at_ms, " + store.TaskRunResultSQL + " AS result FROM sessions s " +
		store.TaskRunCloseOutJoin + " WHERE s.first_prompt LIKE 'Complete task %' AND s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 14*86400) * 1000)" +
		" SELECT id, agent, CASE WHEN instr(substr(first_prompt, 15), ':') > 0 THEN substr(first_prompt, 15, instr(substr(first_prompt, 15), ':') - 1) END AS task," +
		" CASE WHEN json_extract(result, '$.status') = 'done' THEN 'done' WHEN json_extract(result, '$.status') = 'blocked' THEN 'blocked'" +
		" WHEN last_event_at_ms > (CAST(strftime('%s','now') AS INTEGER) - 600) * 1000 THEN 'in_progress' ELSE 'no_close_out' END AS outcome," +
		" substr(json_extract(result, '$.blockers'), 1, 300) AS blockers, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc" +
		" FROM runs ORDER BY last_event_at_ms DESC LIMIT 500"},
	{"earlier task runs", strings.TrimRight(strings.ReplaceAll(store.TaskRunEarlierSQL, "'<current-device-id>'", "'dev1'"), " \n;")},
	{"size of a session set", `WITH picked AS (
  SELECT id, event_count FROM sessions_settled
  WHERE first_prompt LIKE 'Complete task %'
  ORDER BY last_event_at_ms DESC LIMIT 5)
SELECT count(*) AS sessions, sum(event_count) AS events FROM picked`},
	{"tool calls by name", `WITH picked AS (
  SELECT id FROM sessions_settled
  WHERE first_prompt LIKE 'Complete task %'
  ORDER BY last_event_at_ms DESC LIMIT 5)
SELECT e.tool_name, count(*) AS calls
FROM events_settled e
WHERE e.session_id IN (SELECT id FROM picked)
  AND e.kind = 'assistant' AND e.tool_name IS NOT NULL
GROUP BY e.tool_name ORDER BY calls DESC LIMIT 20`},
	{"events without a security review", `SELECT e.id FROM events e
WHERE e.id > 100 AND NOT EXISTS (
  SELECT 1 FROM event_annotations a WHERE a.event_id = e.id
  AND a.writer_id = 'dev1' AND a.namespace = 'security' AND a.key = 'review'
  AND json_extract(a.value, '$.status') = 'reviewed')
ORDER BY e.id LIMIT 100`},
	{"one record in text pieces", `SELECT id, kind, role, tool_name, substr(text, 1, 40000) AS text FROM events WHERE id = 42`},
}

func budgetWide(half int) string {
	return fmt.Sprintf("replace(hex(zeroblob(%d)), '0', 'a')", half)
}

func budgetColumns(count, half int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = fmt.Sprintf("%s AS c%d", budgetWide(half), i+1)
	}
	return strings.Join(parts, ", ")
}

func budgetJSONColumns(count int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = fmt.Sprintf("json_extract(x, '$') AS j%d", i+1)
	}
	return strings.Join(parts, ", ")
}

func budgetRows(half, rows int) string {
	return fmt.Sprintf("WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < %d)"+
		" SELECT replace(hex(zeroblob(%d)), '0', char(97 + n %% 26)) AS x FROM c", rows, half)
}

func budgetWideSort() string {
	return "SELECT length(x) FROM (" + budgetRows(524000, 400) + ") ORDER BY x"
}

func budgetMaterializedCTE() string {
	return "WITH c AS MATERIALIZED (" + budgetRows(1310720, 150) + ") SELECT count(*) FROM c"
}

func budgetNarrowUnion() string {
	rows := "WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 98304) SELECT count(*) FROM ("
	return rows + "SELECT '" + strings.Repeat("a", 4096) + "' AS x FROM c UNION SELECT '" + strings.Repeat("b", 4096) + "' FROM c)"
}

func budgetSorters(count int) string {
	one := "(SELECT count(*) FROM (SELECT text AS x FROM events ORDER BY x))"
	return "SELECT " + strings.TrimSuffix(strings.Repeat(one+", ", count), ", ")
}

func budgetJSONDocuments(cursors, quarter int) string {
	aliases := make([]string, cursors)
	for i := range aliases {
		aliases[i] = fmt.Sprintf("json_each(j.v) a%d", i+1)
	}
	return fmt.Sprintf("WITH j(v) AS MATERIALIZED (SELECT '[0,' || replace(hex(zeroblob(%d)), '0', '0,') || '0]')"+
		" SELECT a1.value FROM j, %s LIMIT 1", quarter, strings.Join(aliases, ", "))
}

func budgetOrTerms() string {
	return "SELECT count(*) FROM events_fts WHERE events_fts MATCH 'word' OR rowid = 1"
}

func budgetHeapPattern() string {
	return strings.TrimSuffix(strings.Repeat("a OR ", 204), " OR ")
}

func budgetProcKB(field string) int64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == field+":" {
			value, _ := strconv.ParseInt(fields[1], 10, 64)
			return value
		}
	}
	return -1
}

func budgetWatchdogAvailable() bool {
	_, err := os.ReadDir("/proc/self/fd")
	return err == nil
}

func budgetListing(t *testing.T, e *Engine, query string) []planInstruction {
	t.Helper()
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var instructions []planInstruction
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		sc.RegisterAuthorizer(e.authorize)
		defer sc.RegisterAuthorizer(nil)
		rows, err := sc.QueryContext(context.Background(), "EXPLAIN "+query, nil)
		if err != nil {
			return err
		}
		defer rows.Close()
		columns := make([]driver.Value, 6)
		for {
			err := rows.Next(columns)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			instruction, err := planInstructionFrom(columns)
			if err != nil {
				return err
			}
			instructions = append(instructions, instruction)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("EXPLAIN %q: %v", query, err)
	}
	return instructions
}

func budgetPlan(t *testing.T, e *Engine, query string) (statementPlan, statementLimit) {
	t.Helper()
	plan, err := measureStatement(budgetListing(t, e, query))
	if err != nil {
		t.Fatalf("plan of %q: %v", query, err)
	}
	limit, err := plan.limit(e.sqliteLengthCeiling())
	if err != nil {
		t.Fatalf("limit of %q: %v", query, err)
	}
	return plan, limit
}

func budgetPatternBounds(t *testing.T, e *Engine, query string) []int {
	t.Helper()
	listing := budgetListing(t, e, query)
	integers := integerConstants(listing)
	registers := planRegisterCount(listing, integers, argumentCounts(listing))
	var bounds []int
	for address, in := range listing {
		if in.opcode == "VFilter" {
			bounds = append(bounds, tracePatterns(listing, matchPatterns(address, in, registers, integers[in.p3+1]))...)
		}
	}
	return bounds
}

func budgetPlanError(t *testing.T, e *Engine, query string, authorize bool) error {
	t.Helper()
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var plan statementPlan
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		if authorize {
			sc.RegisterAuthorizer(e.authorize)
		}
		defer sc.RegisterAuthorizer(nil)
		var err error
		plan, err = readStatementPlan(context.Background(), sc, query)
		return err
	})
	if err != nil {
		return err
	}
	_, err = plan.limit(e.sqliteLengthCeiling())
	return err
}

func budgetEvent(t *testing.T, e *Engine, id int64, text string) {
	t.Helper()
	if _, err := e.hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json)
		VALUES(?,'claude:dev1:sess-1','src-1',?,?,'message','user',?,'{}')`, id, id, id, text); err != nil {
		t.Fatal(err)
	}
}

func budgetClass(err error) string {
	if err == nil {
		return "ok"
	}
	for _, c := range []struct {
		name string
		sent error
	}{
		{"TooManyValues", ErrTooManyValues}, {"TooManyTemporaries", ErrTooManyTemporaries}, {"RowSet", ErrRowSet},
		{"TriggerProgram", ErrTriggerProgram}, {"UnknownOpcode", ErrUnknownOpcode}, {"MatchPatternTooLong", ErrMatchPatternTooLong},
		{"TooMuchTemporaryData", ErrTooMuchTemporaryData}, {"SQLiteHeapLimit", ErrSQLiteHeapLimit}, {"HighlightTooLarge", ErrHighlightTooLarge},
		{"Denied", ErrDenied}, {"Deadline", ErrDeadline},
	} {
		if errors.Is(err, c.sent) {
			return c.name
		}
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		return "sqlite:" + strconv.Itoa(int(sqliteErr.Code)&0xff)
	}
	return "other"
}

func budgetTooBig(err error, bytes int, reason string) bool {
	var sqliteErr sqlite3.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrTooBig &&
		strings.Contains(err.Error(), fmt.Sprintf("to %d bytes for this statement%s", bytes, reason))
}

func budgetCheckValues(t *testing.T, e *Engine, fits, oversized string) {
	t.Helper()
	plan, limit := budgetPlan(t, e, oversized)
	if _, other := budgetPlan(t, e, fits); other != limit {
		t.Fatalf("statement limit of the fitting values = %+v, want %+v", other, limit)
	}
	if limit.bytes*plan.costPerByte() > statementMemoryBudget {
		t.Fatalf("limit %d bytes at cost %d per byte stays above the statement memory budget %d", limit.bytes, plan.costPerByte(), statementMemoryBudget)
	}
	mustQuery(t, e, fits)
	_, err := e.Query(context.Background(), oversized)
	if !budgetTooBig(err, limit.bytes, limit.reason) {
		t.Fatalf("a value above the plan limit of %d bytes: %v", limit.bytes, err)
	}
}

func budgetSquareRoot(budget int64) int {
	return int(int64(math.Sqrt(float64(budget))))
}

func budgetRawPragma(ctx context.Context, sc *sqlite3.SQLiteConn, query string) (int64, error) {
	sc.RegisterAuthorizer(nil)
	rows, err := sc.QueryContext(ctx, query, nil)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	value := []driver.Value{nil}
	if err := rows.Next(value); err != nil {
		return 0, err
	}
	reported, _ := value[0].(int64)
	return reported, nil
}

func budgetCacheSize(t *testing.T, e *Engine) int {
	t.Helper()
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	size := 0
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		reported, err := budgetRawPragma(context.Background(), sc, "PRAGMA cache_size")
		size = int(reported)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return size
}

type budgetShape struct {
	statement, outcome string
	watched            bool
}

func budgetShapeFor(t *testing.T, e *Engine, name string) budgetShape {
	t.Helper()
	switch name {
	case "wide-sort-complete":
		return budgetShape{statement: "SELECT count(*) FROM (SELECT x FROM (" + budgetRows(131072, 200) + ") ORDER BY x)", outcome: "ok"}
	case "wide-sort":
		return budgetShape{statement: budgetWideSort(), outcome: "TooMuchTemporaryData", watched: true}
	case "materialized-cte":
		return budgetShape{statement: budgetMaterializedCTE(), outcome: "TooMuchTemporaryData", watched: true}
	case "many-columns":
		_, limit := budgetPlan(t, e, "SELECT "+budgetColumns(64, 16))
		return budgetShape{statement: "SELECT " + budgetColumns(64, limit.bytes/2-budgetMargin), outcome: "ok"}
	case "json-documents":
		_, limit := budgetPlan(t, e, budgetJSONDocuments(16, 16))
		return budgetShape{statement: budgetJSONDocuments(16, (limit.bytes-budgetMargin)/4), outcome: "ok"}
	case "heap-limit":
		return budgetShape{statement: "SELECT count(*) FROM events_fts WHERE events_fts MATCH '" + budgetHeapPattern() + "'", outcome: "SQLiteHeapLimit"}
	case "sixteen-in-terms":
		if _, err := e.hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json)
			SELECT 500000+n, 'claude:dev1:sess-1', 'src-1', 500000+n, n, 'message', 'user',
			replace(hex(zeroblob(500)), '0', char(97 + n % 26)) || n, '{}'
			FROM (WITH RECURSIVE c(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM c WHERE n < 4000) SELECT n FROM c)`); err != nil {
			t.Fatal(err)
		}
		return budgetShape{statement: budgetInTerms(16), outcome: "ok", watched: true}
	}
	t.Fatalf("no shape named %q", name)
	return budgetShape{}
}

type budgetChildResult struct {
	peakKB                      int64
	ms                          int64
	outcome, usage, after, name string
}

func budgetRunChild(t *testing.T, name string) budgetChildResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBudgetChild$", "-test.v", "-test.timeout=60s")
	command.Env = append(os.Environ(), budgetCaseEnv+"="+name, "GOTRACEBACK=none")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("child process for %q: %v\n%s", name, err, budgetTail(output))
	}
	var result budgetChildResult
	for _, line := range strings.Split(string(output), "\n") {
		if strings.HasPrefix(line, "BUDGET ") {
			fmt.Sscanf(line, "BUDGET %s peak_kib=%d ms=%d outcome=%s usage=%s after=%s",
				&result.name, &result.peakKB, &result.ms, &result.outcome, &result.usage, &result.after)
		}
	}
	if result.name != name {
		t.Fatalf("child process for %q returned no result:\n%s", name, budgetTail(output))
	}
	return result
}

func budgetTail(output []byte) string {
	lines := strings.Split(strings.TrimRight(string(output), "\n"), "\n")
	if len(lines) > 40 {
		lines = append([]string{"..."}, lines[len(lines)-40:]...)
	}
	return strings.Join(lines, "\n")
}

func TestBudgetChild(t *testing.T) {
	name := os.Getenv(budgetCaseEnv)
	if name == "" {
		t.Skip("the driver tests start this case in a child process")
	}
	recorder := &memorytest.UsageRecorder{}
	e := newTestEngine(t, Options{Deadline: time.Minute, Usage: recorder})
	shape := budgetShapeFor(t, e, name)
	if name == "heap-limit" {
		budgetEvent(t, e, 1001, strings.Repeat("a ", 10000000))
	}
	before, start := budgetProcKB("VmHWM"), time.Now()
	_, err := e.Query(context.Background(), shape.statement)
	peak := int64(-1)
	if after := budgetProcKB("VmHWM"); before >= 0 && after >= 0 {
		peak = after - before
	}
	elapsed := time.Since(start).Milliseconds()
	usage := "none"
	if records := recorder.Records(); len(records) == 1 {
		usage = records[0].Outcome
	}
	after := "none"
	if name == "heap-limit" {
		_, follow := e.Query(context.Background(), "SELECT count(*) FROM events_fts WHERE events_fts MATCH 'a'")
		after = budgetClass(follow)
	}
	fmt.Printf("BUDGET %s peak_kib=%d ms=%d outcome=%s usage=%s after=%s\n",
		name, peak, elapsed, budgetClass(err), usage, after)
}

func TestBudgetStatementLimitFollowsPlan(t *testing.T) {
	e := newTestEngine(t, Options{})
	const columns = 40
	plan, limit := budgetPlan(t, e, "SELECT "+budgetColumns(columns, 16))
	if limit.bytes <= minStatementLimit || limit.bytes >= maxSQLiteLimitLength {
		t.Fatalf("plan limit = %d, want a limit above %d and below the ceiling of %d bytes", limit.bytes, minStatementLimit, maxSQLiteLimitLength)
	}
	if !strings.Contains(limit.reason, "wide values") {
		t.Fatalf("plan limit reason = %q, want the wide-values reason", limit.reason)
	}
	if plan.values < columns {
		t.Fatalf("plan counts %d wide values, want the %d columns or more", plan.values, columns)
	}
	fits := "SELECT " + budgetColumns(columns, limit.bytes/2-budgetMargin)
	oversized := "SELECT " + budgetColumns(columns, limit.bytes/2+budgetMargin)
	if size := 2 * (limit.bytes/2 + budgetMargin); size >= maxSQLiteLimitLength {
		t.Fatalf("the test needs values of %d bytes, below the ceiling of %d", size, maxSQLiteLimitLength)
	}
	budgetCheckValues(t, e, fits, oversized)
}

func TestBudgetFullTextPatternBounds(t *testing.T) {
	e := newTestEngine(t, Options{})
	literal := strings.Repeat("a", maxMatchPatternBytes)
	matches := func(pattern string) string {
		return "SELECT count(*) FROM events_fts WHERE events_fts MATCH '" + pattern + "'"
	}
	mustQuery(t, e, matches(literal))
	_, err := e.Query(context.Background(), matches(literal+"a"))
	if !errors.Is(err, ErrMatchPatternTooLong) || !strings.Contains(err.Error(), fmt.Sprintf("%d bytes", maxMatchPatternBytes)) {
		t.Fatalf("pattern above the maximum: %v", err)
	}
	word := "認証処理"
	bigrams := func(pattern string) string {
		return "SELECT count(*) FROM events_cjk_fts WHERE events_cjk_fts MATCH cjk_bigrams('" + pattern + "')"
	}
	expanded := patternExpansions["cjk_bigrams"] * len(word)
	if bounds := budgetPatternBounds(t, e, bigrams(word)); !slices.Equal(bounds, []int{expanded}) {
		t.Fatalf("bound of a %d-byte word in cjk_bigrams() = %v, want [%d]", len(word), bounds, expanded)
	}
	chain := bigrams(word) + " || cjk_bigrams('" + word + "')"
	if bounds := budgetPatternBounds(t, e, chain); !slices.Equal(bounds, []int{2 * expanded}) {
		t.Fatalf("bound of two chained cjk_bigrams() calls = %v, want [%d]", bounds, 2*expanded)
	}
	mustQuery(t, e, bigrams(word))
	mustQuery(t, e, chain)
	mustQuery(t, e, bigrams(strings.Repeat("認", 113)))
	_, err = e.Query(context.Background(), bigrams(strings.Repeat("認", 114)))
	if !errors.Is(err, ErrMatchPatternTooLong) {
		t.Fatalf("cjk_bigrams() of a word that expands above the maximum: %v", err)
	}
	mustQuery(t, e, bigrams(strings.Repeat("認", 56))+" || cjk_bigrams('"+strings.Repeat("認", 57)+"')")
	_, err = e.Query(context.Background(), bigrams(strings.Repeat("認", 57))+" || cjk_bigrams('"+strings.Repeat("認", 57)+"')")
	if !errors.Is(err, ErrMatchPatternTooLong) {
		t.Fatalf("two chained cjk_bigrams() calls that expand above the maximum: %v", err)
	}
}

func TestBudgetComputedPatternCapsStatement(t *testing.T) {
	e := newTestEngine(t, Options{})
	budgetEvent(t, e, 1001, strings.Repeat("a", maxMatchPatternBytes-1))
	budgetEvent(t, e, 1002, strings.Repeat("a", maxMatchPatternBytes+1))
	for _, expression := range []string{"text", "lower(text)", "trim(text)", "CAST(text AS TEXT)", "text || ''"} {
		pattern := func(id int) string {
			return fmt.Sprintf("SELECT count(*) FROM events_fts WHERE events_fts MATCH (SELECT %s FROM events WHERE id = %d)", expression, id)
		}
		mustQuery(t, e, pattern(1001))
		_, err := e.Query(context.Background(), pattern(1002))
		if !budgetTooBig(err, maxMatchPatternBytes, computedMatchReason) {
			t.Errorf("pattern %s of an event beyond the maximum: %v", expression, err)
		}
	}
}

func TestBudgetPatternBoundSurvivesControlFlow(t *testing.T) {
	e := newTestEngine(t, Options{})
	opaque := valueCap{bytes: maxMatchPatternBytes, reason: computedMatchReason}
	for _, c := range []struct{ name, query string }{
		{"IN subquery with GROUP BY", "SELECT rowid, text FROM events_fts WHERE events_fts MATCH 'word' AND rowid IN (SELECT session_id FROM events GROUP BY session_id)"},
		{"CASE in the pattern", "SELECT (SELECT count(*) FROM events_fts WHERE events_fts MATCH CASE WHEN e.id > 1 THEN 'word' ELSE 'other' END) FROM events e"},
		{"UNION ALL with ORDER BY", "SELECT rowid FROM events_fts WHERE events_fts MATCH 'word' UNION ALL SELECT rowid FROM events_fts WHERE events_fts MATCH 'word' ORDER BY rowid"},
		{"GROUP BY over the hits", "SELECT sum(n) FROM (SELECT rowid AS n FROM events_fts WHERE events_fts MATCH 'word') GROUP BY n HAVING count(*) > 0"},
		{"LEFT JOIN", "SELECT e.id FROM events e LEFT JOIN events_fts ON events_fts.rowid = e.id AND events_fts MATCH 'word'"},
	} {
		plan, _ := budgetPlan(t, e, c.query)
		if slices.Contains(plan.caps, opaque) {
			t.Errorf("%s: the plan treats a literal pattern as computed: caps = %+v", c.name, plan.caps)
		}
		mustQuery(t, e, c.query)
	}
}

func TestBudgetHighlightFailsFastOnLongEvents(t *testing.T) {
	e := newTestEngine(t, Options{})
	text := "hello " + strings.Repeat("word ", 14000)
	if len(text) <= highlightLimit {
		t.Fatalf("the test event has %d bytes, want more than %d", len(text), highlightLimit)
	}
	budgetEvent(t, e, 1001, "zebra apple")
	budgetEvent(t, e, 1002, text)
	result := mustQuery(t, e, "SELECT highlight(events_fts, 0, '[', ']') FROM events_fts WHERE events_fts MATCH 'zebra'")
	if len(result.Rows) != 1 || result.Rows[0][0] != "[zebra] apple" {
		t.Fatalf("highlight() on the short event = %v", result.Rows)
	}
	highlight := "SELECT length(highlight(events_fts, 0, '[', ']')) FROM events_fts WHERE events_fts MATCH 'word'"
	_, err := e.Query(context.Background(), highlight)
	if !budgetTooBig(err, highlightLimit, highlightReason) {
		t.Fatalf("highlight() on the long event: %v", err)
	}
	start := time.Now()
	_, err = e.Query(context.Background(), highlight)
	fast := time.Since(start)
	if !budgetTooBig(err, highlightLimit, highlightReason) {
		t.Fatalf("highlight() on the long event: %v", err)
	}
	if fast > time.Second {
		t.Fatalf("highlight() needs %v to fail, want well under the deadline of %v", fast, e.options.Deadline)
	}
	start = time.Now()
	result, err = e.Query(context.Background(), "SELECT length(snippet(events_fts, 0, '[', ']', '...', 10)) FROM events_fts WHERE events_fts MATCH 'word'")
	slow := time.Since(start)
	if err != nil || result.RowCount != 1 {
		t.Fatalf("snippet() on the long event: %d rows, %v", result.RowCount, err)
	}
	t.Logf("highlight() fails in %v; snippet() returns in %v", fast, slow)
}

func TestBudgetNeedleAndUnhexLimits(t *testing.T) {
	e := newTestEngine(t, Options{})
	needle := strings.Repeat("b", 16384)
	wide, computed := budgetWide(16), budgetWide(16)+" || 'b'"
	hay := "SELECT instr(" + wide + ", '" + needle + "')"
	for _, c := range []struct {
		name, query, reason string
		bytes               int
	}{
		{"instr with a literal needle", hay, needleReason("instr"), int(compareBudget / int64(len(needle)))},
		{"instr with a computed needle", "SELECT instr(" + wide + ", " + computed + ")", needleReason("instr"), budgetSquareRoot(compareBudget)},
		{"replace with a computed needle", "SELECT replace(" + wide + ", " + computed + ", 'x')", needleReason("replace"), budgetSquareRoot(compareBudget)},
		{"trim with a computed needle", "SELECT length(trim(" + wide + ", " + computed + "))", needleReason("trim"), budgetSquareRoot(scanBudget)},
		{"ltrim with a computed needle", "SELECT length(ltrim(" + wide + ", " + computed + "))", needleReason("ltrim"), budgetSquareRoot(scanBudget)},
		{"rtrim with a computed needle", "SELECT length(rtrim(" + wide + ", " + computed + "))", needleReason("rtrim"), budgetSquareRoot(scanBudget)},
		{"unhex with a literal needle", "SELECT length(unhex(" + wide + ", '" + needle + "'))", needleReason("unhex"), int(unhexBudget / int64(len(needle)))},
		{"unhex with a computed needle", "SELECT length(unhex(" + wide + ", " + computed + "))", needleReason("unhex"), budgetSquareRoot(unhexBudget)},
	} {
		plan, limit := budgetPlan(t, e, c.query)
		if limit.bytes != c.bytes || limit.reason != c.reason {
			t.Errorf("%s: statement limit = %d %q, want %d %q", c.name, limit.bytes, limit.reason, c.bytes, c.reason)
		}
		if !slices.Contains(plan.caps, valueCap{bytes: c.bytes, reason: c.reason}) {
			t.Errorf("%s: plan caps = %+v, want the cap %d %q", c.name, plan.caps, c.bytes, c.reason)
		}
	}
	plan, _ := budgetPlan(t, e, "SELECT length(trim("+wide+", 'ab'))")
	if !slices.Contains(plan.caps, valueCap{bytes: int(scanBudget / 2), reason: needleReason("trim")}) {
		t.Errorf("trim() with a two-byte needle: plan caps = %+v", plan.caps)
	}
	_, limit := budgetPlan(t, e, hay)
	budgetCheckValues(t, e,
		"SELECT instr("+budgetWide(limit.bytes/2-budgetMargin)+", '"+needle+"')",
		"SELECT instr("+budgetWide(limit.bytes/2+budgetMargin)+", '"+needle+"')")
	_, limit = budgetPlan(t, e, "SELECT length(instr("+wide+", "+computed+"))")
	if limit.bytes > budgetSquareRoot(compareBudget) {
		t.Fatalf("limit with a computed needle = %d, want at most %d", limit.bytes, budgetSquareRoot(compareBudget))
	}
	budgetCheckValues(t, e,
		"SELECT length(instr("+budgetWide(limit.bytes/2-budgetMargin)+", "+computed+"))",
		"SELECT length(instr("+budgetWide(limit.bytes/2+budgetMargin)+", "+computed+"))")
}

func budgetJSONDocument(half int) string {
	return `'{"a":"' || ` + budgetWide(half) + ` || '"}'`
}

func budgetJSONPaths(count int) string {
	paths := make([]string, count)
	for i := range paths {
		paths[i] = fmt.Sprintf("'$.p%d'", i)
	}
	return strings.Join(paths, ", ")
}

func budgetCharCodes(count int) string {
	codes := make([]string, count)
	for i := range codes {
		codes[i] = strconv.Itoa(i + 1)
	}
	return strings.Join(codes, ", ")
}

func budgetCharNeedle(count int) string {
	codes := make([]string, count)
	for i := range codes {
		codes[i] = strconv.Itoa(65 + i%26)
	}
	return "char(" + strings.Join(codes, ", ") + ")"
}

func TestBudgetLimitsFollowTheArgumentCount(t *testing.T) {
	e := newTestEngine(t, Options{})
	const paths = 400
	walk := valueCap{bytes: int(walkBudget / paths), reason: walkReason("json_extract")}
	json := func(half int) string {
		return "SELECT json_extract(" + budgetJSONDocument(half) + ", " + budgetJSONPaths(paths) + ")"
	}
	plan, limit := budgetPlan(t, e, json(16))
	if !slices.Contains(plan.caps, walk) || limit.bytes != walk.bytes || limit.reason != walk.reason {
		t.Fatalf("json_extract() with %d paths: plan caps = %+v, limit = %+v; want the cap %+v", paths, plan.caps, limit, walk)
	}
	budgetCheckValues(t, e, json(limit.bytes/2-budgetMargin), json(limit.bytes/2+budgetMargin))
	plan, _ = budgetPlan(t, e, "SELECT json_extract(text, '$.status'), "+budgetColumns(20, 16)+" FROM events")
	for _, c := range plan.caps {
		if strings.Contains(c.reason, "for each path argument") {
			t.Fatalf("a call with one path next to wide columns: plan caps = %+v, want no walk cap", plan.caps)
		}
	}

	const arguments, few = 1000, 30
	instr := valueCap{bytes: int(compareBudget / (charBytes * arguments)), reason: needleReason("instr")}
	plan, _ = budgetPlan(t, e, "SELECT instr("+budgetWide(16)+", "+budgetCharNeedle(arguments)+")")
	if !slices.Contains(plan.caps, instr) {
		t.Fatalf("instr() with a needle from char() with %d arguments: plan caps = %+v, want the cap %+v", arguments, plan.caps, instr)
	}

	trim := func(half, arguments int) string {
		return "SELECT length(trim(" + budgetWide(half) + ", " + budgetCharNeedle(arguments) + "))"
	}
	many := valueCap{bytes: int(scanBudget / (charBytes * arguments)), reason: needleReason("trim")}
	plan, limit = budgetPlan(t, e, trim(16, arguments))
	if !slices.Contains(plan.caps, many) || limit.bytes != many.bytes || limit.reason != many.reason {
		t.Fatalf("trim() with a set from char() with %d arguments: plan caps = %+v, limit = %+v; want the cap %+v", arguments, plan.caps, limit, many)
	}
	budgetCheckValues(t, e, trim(limit.bytes/2-budgetMargin, arguments), trim(limit.bytes/2+budgetMargin, arguments))

	some := valueCap{bytes: int(scanBudget / (charBytes * few)), reason: needleReason("trim")}
	plan, limit = budgetPlan(t, e, trim(16, few))
	if !slices.Contains(plan.caps, some) || slices.Contains(plan.caps, many) || limit.bytes != e.sqliteLengthCeiling() || limit.reason != "" {
		t.Fatalf("trim() with a set from char() with %d arguments: plan caps = %+v, limit = %+v; want the cap %+v and the ceiling", few, plan.caps, limit, some)
	}
}

func TestBudgetArgumentCountsOfRealStatements(t *testing.T) {
	e := newTestEngine(t, Options{})
	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"literal paths", "SELECT json_extract(metadata, '$.a', '$.b') FROM events", []string{"json_extract 3"}},
		{"a constant document", `SELECT json_extract('{"a":1}', '$.a', '$.b', '$.c')`, []string{"json_extract 4"}},
		{"a computed path", "SELECT json_extract(metadata, '$.' || kind, '$.a', '$.b') FROM events", []string{"json_extract 4"}},
		{"a CASE argument", "SELECT json_extract(metadata, CASE WHEN id > 0 THEN '$.a' ELSE '$.b' END, '$.c') FROM events", []string{"json_extract 3"}},
		{"a subquery argument", "SELECT json_extract(metadata, '$.a', (SELECT '$.b')) FROM events", []string{"json_extract 3"}},
		{"in WHERE", "SELECT id FROM events WHERE json_extract(metadata, '$.a', '$.b') > 0", []string{"json_extract 3"}},
		{"in ORDER BY", "SELECT id FROM events ORDER BY json_extract(metadata, '$.a', '$.b', '$.c')", []string{"json_extract 4"}},
		{"in GROUP BY and its output", "SELECT kind, json_extract(metadata, '$.a', '$.b') FROM events GROUP BY json_extract(metadata, '$.x', '$.y')",
			[]string{"json_extract 3", "json_extract 3"}},
		{"in a subquery with LIMIT", "SELECT s.x FROM (SELECT json_extract(metadata, '$.a', '$.b') AS x FROM events LIMIT 5) s", []string{"json_extract 3"}},
		{"in a RIGHT JOIN", "SELECT json_extract(a.metadata, '$.a', '$.b') FROM events a RIGHT JOIN sessions s ON a.session_id = s.id", []string{"json_extract 3"}},
		{"in a LEFT JOIN condition", "SELECT count(*) FROM events e LEFT JOIN event_annotations a ON json_extract(a.value, '$.a', '$.b') IS NOT NULL",
			[]string{"json_extract 3"}},
		{"after a scalar subquery", "SELECT (SELECT count(*) FROM sessions), json_extract(metadata, '$.a', '$.b') FROM events", []string{"json_extract 3"}},
		{"with an IN subquery", "SELECT id FROM events WHERE id IN (SELECT event_id FROM event_annotations) AND json_extract(metadata, '$.a', '$.b') IS NOT NULL",
			[]string{"json_extract 3"}},
		{"in EXISTS", "SELECT id FROM events WHERE EXISTS (SELECT 1 FROM event_annotations a WHERE json_extract(a.value, '$.a', '$.b') IS NOT NULL)",
			[]string{"json_extract 3"}},
		{"with a full-text filter", "SELECT json_extract(metadata, '$.a', '$.b') FROM events WHERE text MATCH 'x'", []string{"json_extract 3"}},
		{"in a UNION", "SELECT json_extract(metadata, '$.a', '$.b') FROM events UNION SELECT json_extract(metadata, '$.a', '$.b', '$.c') FROM events",
			[]string{"json_extract 3", "json_extract 4"}},
		{"with a window function", "SELECT json_extract(metadata, '$.a', '$.b'), row_number() OVER (ORDER BY id) FROM events", []string{"json_extract 3"}},
		{"char with forty arguments", "SELECT instr(text, " + budgetCharNeedle(40) + ") FROM events", []string{"char 40"}},
		{"printf", "SELECT printf('%s-%s-%s', text, kind, role) FROM events", []string{"printf 4"}},
		{"max", "SELECT max(time_ms, 1, 2, 3, 4) FROM events", []string{"max 5"}},
		{"datetime", "SELECT datetime(time_ms / 1000, 'unixepoch', 'localtime') FROM events", []string{"datetime 3"}},
		{"concat", "SELECT concat(text, kind, role, 'x') FROM events", []string{"concat 4"}},
		{"strftime", "SELECT strftime('%Y', time_ms / 1000, 'unixepoch', 'localtime') FROM events", []string{"strftime 4"}},
		{"nested calls", "SELECT printf('%s', char(65, 66), kind) FROM events", []string{"char 2", "printf 3"}},
		{"two calls", "SELECT length(char(65, 66, 67)), char(1, 2, 3, 4) FROM events", []string{"char 3", "char 4"}},
		{"after an IN list", "SELECT printf('%d %d %d %d %d', id, id, id, id, id) FROM events WHERE id IN (1, 2, 3, 4, 5)", []string{"printf 6"}},
		{"thirty-four arguments with constants first", "SELECT max(" + budgetCharCodes(31) + ", time_ms, role, kind) FROM events", []string{"max 34"}},
		{"thirty-two literal paths", "SELECT json_extract(metadata, " + budgetJSONPaths(32) + ") FROM events", []string{"json_extract 33"}},
		{"constants above the mask between columns", "SELECT json_extract(metadata, '$.a', " + budgetJSONPaths(31) + ", '$.z') FROM events WHERE time_ms > 0 ORDER BY id LIMIT 3",
			[]string{"json_extract 34"}},
		{"char with thirty-three constants and a column", "SELECT char(" + budgetCharCodes(33) + ", kind) FROM events", []string{"char 34"}},
		{"char with thirty-three constants and two functions", "SELECT char(" + budgetCharCodes(33) + ", length(text), length(kind)) FROM events", []string{"char 35"}},
		{"a constant call with thirty-three arguments", "SELECT char(" + budgetCharCodes(33) + ") FROM events", []string{"char 33"}},
		{"instr with a wide char needle", "SELECT instr(text, char(" + budgetCharCodes(33) + ", kind)) FROM events", []string{"char 34"}},
		{"printf with thirty-five arguments", "SELECT printf('%s', " + budgetCharCodes(33) + ", kind) FROM events", []string{"printf 35"}},
		{"thirty-eight literal paths", "SELECT json_extract(metadata, " + budgetJSONPaths(38) + ") FROM events", []string{"json_extract 39"}},
		{"a constant of a later column", "SELECT json_extract(metadata, '$.a', '$.b'), role = 'x' FROM events", []string{"json_extract 3"}},
		{"calls without arguments", "SELECT id, char(), printf() FROM events", []string{"char 0", "printf 0"}},
		{"calls with one argument", "SELECT length(char(65)), printf(text) FROM events", []string{"char 1", "printf 1"}},
		{"constants of other arguments above a wide call", "SELECT max(" + budgetCharCodes(31) + ", time_ms, time_ms + 1, time_ms + 2) FROM events", []string{"max 37"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			listing := budgetListing(t, e, c.query)
			counts := argumentCounts(listing)
			var got []string
			for at, in := range listing {
				name, declared, ok := functionCall(in.p4)
				if !ok || declared >= 0 {
					continue
				}
				got = append(got, fmt.Sprintf("%s %d", name, counts[at]))
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("calls with any number of arguments = %q, want %q", got, c.want)
			}
		})
	}
}

func TestBudgetPlanOfALargeProgram(t *testing.T) {
	e := newTestEngine(t, Options{})
	const calls, transfers = 7000, 8000
	for _, c := range []struct {
		name, query  string
		instructions int
		allowed      time.Duration
	}{
		{"one call with many arguments", "SELECT id FROM events WHERE text IN (" + strings.TrimSuffix(strings.Repeat("char(1), ", calls), ", ") + ")", 40000, 2 * time.Second},
		{"a full-text filter after many subqueries", "SELECT count(*) FROM events_fts WHERE rowid IN (" + strings.TrimSuffix(strings.Repeat("(SELECT 1), ", transfers/2), ", ") + ") AND events_fts MATCH 'a'", 20000, time.Second},
		{"a full-text filter after many rows of VALUES", "WITH v(x) AS (VALUES " + strings.TrimSuffix(strings.Repeat("(1),", transfers), ",") + ") SELECT count(*) FROM v WHERE x IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'a') GROUP BY x", 16000, time.Second},
	} {
		listing := budgetListing(t, e, c.query)
		if len(listing) < c.instructions {
			t.Fatalf("%s: the statement gives %d instructions, want more than %d", c.name, len(listing), c.instructions)
		}
		start := time.Now()
		if _, err := measureStatement(listing); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if elapsed := time.Since(start); elapsed > c.allowed {
			t.Fatalf("%s: the plan of %d instructions needs %v", c.name, len(listing), elapsed)
		}
	}
}

func TestBudgetTemporaryDataWatchdog(t *testing.T) {
	if !budgetWatchdogAvailable() {
		t.Skip("the watchdog measures SQLite temporary files through /proc/self/fd")
	}
	recorder := &memorytest.UsageRecorder{}
	e := newTestEngine(t, Options{Deadline: 30 * time.Second, Usage: recorder})
	for _, c := range []struct {
		name, query, advice string
		budget              int
	}{
		{"wide sort", budgetWideSort(), sorterDataAdvice, sorterDataBudget},
		{"materialized CTE", budgetMaterializedCTE(), temporaryDataAdvice, temporaryDataBudget},
		{"UNION", budgetNarrowUnion(), temporaryDataAdvice, temporaryDataBudget},
	} {
		plan, _ := budgetPlan(t, e, c.query)
		if plan.temporaries == 0 || plan.dataBudget() != c.budget {
			t.Fatalf("%s: plan = %+v, want temporary structures and a data budget of %d", c.name, plan, c.budget)
		}
		before := len(recorder.Records())
		start := time.Now()
		_, err := e.Query(context.Background(), c.query)
		if !errors.Is(err, ErrTooMuchTemporaryData) || !strings.Contains(err.Error(), c.advice) {
			t.Errorf("%s: %v, want ErrTooMuchTemporaryData with the advice %q", c.name, err, c.advice)
		}
		records := recorder.Records()
		if len(records) != before+1 || records[before].Outcome != observe.UsageOutcomeRejected {
			t.Errorf("%s: usage records = %+v, want one rejected record", c.name, records[before:])
		}
		t.Logf("%s stopped after %v", c.name, time.Since(start))
	}
	plain := "SELECT count(*), max(length(" + budgetWide(1048000) + ")) FROM " + strings.TrimSuffix(strings.Repeat("events e, ", 11), ", ")
	plan, _ := budgetPlan(t, e, plain)
	if plan.temporaries != 0 {
		t.Fatalf("the statement without temporary structures has plan %+v", plan)
	}
	var watched atomic.Int64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				e.spills.mu.Lock()
				watched.Store(max(watched.Load(), int64(len(e.spills.runs))))
				e.spills.mu.Unlock()
			}
		}
	}()
	result, err := e.Query(context.Background(), plain)
	close(stop)
	<-done
	if err != nil || result.RowCount != 1 {
		t.Fatalf("statement without temporary structures: %d rows, %v", result.RowCount, err)
	}
	if watched.Load() != 0 {
		t.Fatalf("the watchdog tracked %d runs of a statement without temporary structures", watched.Load())
	}
}

func TestBudgetReaderCacheAroundWideSort(t *testing.T) {
	e := newTestEngine(t, Options{Deadline: 30 * time.Second})
	e.readers.SetMaxOpenConns(1)
	complete := "SELECT count(*) FROM (SELECT x FROM (" + budgetRows(131072, 200) + ") ORDER BY x)"
	plan, _ := budgetPlan(t, e, complete)
	if !plan.sortsWideRecords() {
		t.Fatalf("the statement does not sort wide records: %+v", plan)
	}
	if got := budgetCacheSize(t, e); got != -defaultCacheKiB {
		t.Fatalf("reader cache before the sort = %d KiB, want %d", got, defaultCacheKiB)
	}
	mustQuery(t, e, complete)
	if got := budgetCacheSize(t, e); got != -defaultCacheKiB {
		t.Fatalf("reader cache after the sort = %d KiB, want %d", got, defaultCacheKiB)
	}
	if budgetWatchdogAvailable() {
		if _, err := e.Query(context.Background(), budgetWideSort()); !errors.Is(err, ErrTooMuchTemporaryData) {
			t.Fatalf("wide sort that the watchdog stops: %v", err)
		}
		if got := budgetCacheSize(t, e); got != -defaultCacheKiB {
			t.Fatalf("reader cache after the stopped sort = %d KiB, want %d", got, defaultCacheKiB)
		}
	}
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		authorize := newQueryTrace().authorizer(e.authorize)
		if err := setReaderPragma(context.Background(), sc, authorize, fmt.Sprintf("PRAGMA cache_size = -%d", sorterCacheKiB)); err != nil {
			return err
		}
		size, err := budgetRawPragma(context.Background(), sc, "PRAGMA cache_size")
		if err != nil || size != -sorterCacheKiB {
			return fmt.Errorf("reader cache set for the sort = %d KiB, %v", size, err)
		}
		if err := restoreReaderCache(context.Background(), sc, authorize); err != nil {
			return err
		}
		size, err = budgetRawPragma(context.Background(), sc, "PRAGMA cache_size")
		if err != nil || size != -defaultCacheKiB {
			return fmt.Errorf("reader cache after the restore = %d KiB, %v", size, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBudgetHostileShapesStayWithinBudget(t *testing.T) {
	e := newTestEngine(t, Options{})
	for _, name := range []string{"wide-sort-complete", "wide-sort", "materialized-cte", "many-columns", "json-documents", "sixteen-in-terms"} {
		t.Run(name, func(t *testing.T) {
			shape := budgetShapeFor(t, e, name)
			if shape.watched && !budgetWatchdogAvailable() {
				t.Skip("the watchdog measures SQLite temporary files through /proc/self/fd")
			}
			plan, _ := budgetPlan(t, e, shape.statement)
			got := budgetRunChild(t, name)
			allowed := int64(statementMemoryBudget + plan.reserveBytes())
			if got.outcome != shape.outcome {
				t.Fatalf("outcome = %s, want %s", got.outcome, shape.outcome)
			}
			if got.peakKB >= 0 && got.peakKB*1024 > allowed {
				t.Fatalf("memory peak = %d KiB, above the statement memory budget with its reserve of %d KiB", got.peakKB, allowed>>10)
			}
			t.Logf("%s: peak %d KiB of %d KiB allowed, %d ms", name, got.peakKB, allowed>>10, got.ms)
		})
	}
}

func TestBudgetSQLiteHeapLimitStopsAStatement(t *testing.T) {
	got := budgetRunChild(t, "heap-limit")
	if got.outcome != "SQLiteHeapLimit" || got.usage != observe.UsageOutcomeRejected {
		t.Fatalf("outcome = %s with usage outcome %s, want SQLiteHeapLimit with %s", got.outcome, got.usage, observe.UsageOutcomeRejected)
	}
	if got.after != "ok" {
		t.Fatalf("a simple query after the refusal has outcome %s, want ok", got.after)
	}
	t.Logf("peak %d KiB of the %d KiB heap limit in %d ms", got.peakKB, sqliteHeapLimit>>10, got.ms)
}

func TestBudgetHeapLimitConfirmation(t *testing.T) {
	e := newTestEngine(t, Options{})
	previous := sqliteHeapLimit
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		authorize := newQueryTrace().authorizer(e.authorize)
		sc.RegisterAuthorizer(authorize)
		defer sc.RegisterAuthorizer(nil)
		ctx := context.Background()
		if err := confirmSQLiteHeapLimit(ctx, sc, authorize); err != nil {
			return fmt.Errorf("confirm the %d byte limit: %w", previous, err)
		}
		reported, err := budgetRawPragma(ctx, sc, "PRAGMA hard_heap_limit")
		if err != nil || reported != int64(previous) {
			return fmt.Errorf("SQLite reports a heap limit of %d bytes, %v, want %d", reported, err, previous)
		}
		sqliteHeapLimit = 2 * previous
		defer func() { sqliteHeapLimit = previous }()
		if err := confirmSQLiteHeapLimit(ctx, sc, authorize); !errors.Is(err, ErrHeapLimitUnavailable) {
			return fmt.Errorf("confirm a limit above the one in effect: %v, want %v", err, ErrHeapLimitUnavailable)
		}
		if reported, err := budgetRawPragma(ctx, sc, "PRAGMA hard_heap_limit"); err != nil || reported != int64(previous) {
			return fmt.Errorf("after the refused limit SQLite reports %d bytes, %v, want %d", reported, err, previous)
		}
		sqliteHeapLimit = previous
		return confirmSQLiteHeapLimit(ctx, sc, authorize)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBudgetOutOfMemoryErrors(t *testing.T) {
	e := newTestEngine(t, Options{})
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, c := range []struct {
		name    string
		planned statementLimit
		refusal error
	}{
		{"without highlight()", statementLimit{}, ErrSQLiteHeapLimit},
		{"with highlight()", statementLimit{highlight: true}, ErrHighlightTooLarge},
	} {
		out := sqlite3.Error{Code: sqlite3.ErrNomem}
		got := e.queryError(context.Background(), conn, maxSQLiteLimitLength, c.planned, out, "SELECT 1", newQueryTrace())
		if !errors.Is(got, c.refusal) || !errors.Is(got, out) {
			t.Errorf("%s: SQLite out of memory becomes %v, want %v around the SQLite error", c.name, got, c.refusal)
		}
		if outcome := usageOutcome(got, Result{}); outcome != observe.UsageOutcomeRejected {
			t.Errorf("%s: usage outcome = %q, want %q", c.name, outcome, observe.UsageOutcomeRejected)
		}
	}
}

func TestBudgetStatementNeedsPlan(t *testing.T) {
	for _, c := range []struct{ query, want string }{
		{"", ""},
		{" \t\n", ""},
		{"select 1", "SELECT"},
		{"\n\t explain select 1", "EXPLAIN"},
		{"-- plan\nPRAGMA table_info(events)", "PRAGMA"},
		{"/* plan */ select 1", "SELECT"},
		{"/* a /* nested */ select 1", "SELECT"},
		{"/* unterminated select 1", ""},
		{"-- unterminated select 1", ""},
		{"/* */ -- x\n/* y */ PRAGMA table_info(events)", "PRAGMA"},
		{"PRAGMA", "PRAGMA"},
		{"explainx", "EXPLAINX"},
		{";select 1", ""},
	} {
		if got := firstKeyword(c.query); got != c.want {
			t.Errorf("firstKeyword(%q) = %q, want %q", c.query, got, c.want)
		}
	}
	for _, c := range []struct {
		query string
		want  bool
	}{
		{"EXPLAIN QUERY PLAN SELECT 1", false},
		{"  /* plan */ EXPLAIN SELECT 1", false},
		{"-- plan\nPRAGMA table_info(events)", false},
		{"PRAGMA", false},
		{"explainx", true},
		{"", true},
		{"/* plan */ SELECT 1", true},
		{"\n\nWITH x AS (SELECT 1) SELECT * FROM x", true},
	} {
		if got := statementNeedsPlan(c.query); got != c.want {
			t.Errorf("statementNeedsPlan(%q) = %v, want %v", c.query, got, c.want)
		}
	}
	e := newTestEngine(t, Options{})
	refused := budgetSorters(4)
	for _, query := range []string{
		"EXPLAIN " + refused,
		"  EXPLAIN " + refused,
		"\n\tEXPLAIN QUERY PLAN " + refused,
		"/* plan */ EXPLAIN " + refused,
		"-- plan\nEXPLAIN " + refused,
		"/* plan /* until here */ EXPLAIN " + refused,
		"EXPLAIN SELECT " + budgetColumns(40, 524288),
		`EXPLAIN QUERY PLAN
SELECT e.tool_name, count(*) FROM events e
WHERE e.session_id IN (SELECT s.id FROM sessions s WHERE s.repo = 'github.com/owner/name') AND e.kind = 'assistant'`,
		"PRAGMA table_info(events)",
		"  PRAGMA table_info(events)",
		"/* plan */ PRAGMA table_info(events)",
	} {
		mustQuery(t, e, query)
	}
	for _, query := range []string{refused, "  \n\t" + refused, "/* plan */ " + refused, "-- plan\n" + refused, "/* plan /* until here */ " + refused} {
		_, err := e.Query(context.Background(), query)
		if !errors.Is(err, ErrTooManyTemporaries) {
			t.Errorf("%q: %v, want %v", query, err, ErrTooManyTemporaries)
		}
	}
}

func TestBudgetRefusalErrorsStayUnchanged(t *testing.T) {
	e := newTestEngine(t, Options{})
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, refusal := range []error{
		ErrTooManyValues, ErrTooManyTemporaries, ErrRowSet, ErrTriggerProgram, fmt.Errorf("%w: Noop", ErrUnknownOpcode),
		ErrTooMuchTemporaryData, ErrSQLiteHeapLimit, ErrHighlightTooLarge, ErrMatchPatternTooLong,
	} {
		got := e.queryError(context.Background(), conn, maxSQLiteLimitLength, statementLimit{}, refusal, "SELECT 1", newQueryTrace())
		if got != refusal {
			t.Errorf("%v: the engine returns %v", refusal, got)
		}
		if strings.Contains(got.Error(), "query failed:") {
			t.Errorf("%v: the engine adds a prefix: %v", refusal, got)
		}
		if outcome := usageOutcome(got, Result{}); outcome != observe.UsageOutcomeRejected {
			t.Errorf("%v: usage outcome = %q, want %q", refusal, outcome, observe.UsageOutcomeRejected)
		}
	}
}

func TestBudgetRefusalsThroughTheEngine(t *testing.T) {
	recorder := &memorytest.UsageRecorder{}
	e := newTestEngine(t, Options{Usage: recorder})
	for _, c := range []struct {
		name, query, hint string
		refusal           error
	}{
		{"too many wide values", "SELECT " + budgetJSONColumns(127) + " FROM (SELECT " + budgetWide(16) + " AS x)", "", ErrTooManyValues},
		{"more than three sorters", budgetSorters(4), "", ErrTooManyTemporaries},
		{"pattern above the maximum", "SELECT count(*) FROM events_fts WHERE events_fts MATCH '" + strings.Repeat("a", maxMatchPatternBytes+1) + "'", "", ErrMatchPatternTooLong},
		{"OR terms that each use an index", budgetOrTerms(), "", ErrRowSet},
		{"json_group_array()", "SELECT json_group_array(id) FROM events", hintGrowingAggregates, ErrDenied},
		{"json_group_object()", "SELECT json_group_object('id', id) FROM events", hintGrowingAggregates, ErrDenied},
		{"jsonb_group_array()", "SELECT jsonb_group_array(id) FROM events", hintGrowingAggregates, ErrDenied},
		{"jsonb_group_object()", "SELECT jsonb_group_object('id', id) FROM events", hintGrowingAggregates, ErrDenied},
		{"load_extension()", "SELECT load_extension('x')", "", ErrDenied},
		{"fts3_tokenizer()", "SELECT fts3_tokenizer('simple')", "", ErrDenied},
	} {
		before := len(recorder.Records())
		_, err := e.Query(context.Background(), c.query)
		if !errors.Is(err, c.refusal) || strings.Contains(err.Error(), "query failed:") {
			t.Errorf("%s: %v, want %v without a prefix", c.name, err, c.refusal)
			continue
		}
		records := recorder.Records()
		if len(records) != before+1 || records[before].Outcome != observe.UsageOutcomeRejected {
			t.Errorf("%s: usage records = %+v, want one rejected record", c.name, records[before:])
		}
		if !strings.Contains(err.Error(), c.hint) || (c.hint == "" && strings.Contains(err.Error(), hintGrowingAggregates)) {
			t.Errorf("%s: %v carries not only the hint %q", c.name, err, c.hint)
		}
	}
}

func TestBudgetPlanOfRealStatements(t *testing.T) {
	e := newTestEngine(t, Options{})
	for _, c := range []struct {
		name, query string
		refusal     error
	}{
		{"1000 columns", "SELECT " + budgetColumns(1000, 16), ErrTooManyValues},
		{"four sorters", budgetSorters(4), ErrTooManyTemporaries},
	} {
		if err := budgetPlanError(t, e, c.query, true); !errors.Is(err, c.refusal) {
			t.Errorf("%s: plan error %v, want %v", c.name, err, c.refusal)
		}
	}
	if err := budgetPlanError(t, e, budgetSorters(maxSpillers), true); err != nil {
		t.Errorf("%d sorters: plan error %v", maxSpillers, err)
	}
	if err := budgetPlanError(t, e, budgetOrTerms(), true); !errors.Is(err, ErrRowSet) {
		t.Errorf("OR terms on events_fts: plan error %v, want %v", err, ErrRowSet)
	}
	if err := budgetPlanError(t, e, "INSERT INTO events(id) VALUES(9)", false); !errors.Is(err, ErrTriggerProgram) {
		t.Errorf("INSERT on events: plan error %v, want %v", err, ErrTriggerProgram)
	}
	for _, recipe := range budgetRecipes {
		_, limit := budgetPlan(t, e, recipe.query)
		if limit.bytes < minStatementLimit {
			t.Errorf("%s: limit of %d bytes for one value, want %d bytes at least",
				recipe.name, limit.bytes, minStatementLimit)
		}
		listing := budgetListing(t, e, recipe.query)
		counts := argumentCounts(listing)
		for at, in := range listing {
			if in.opcode != "Function" && in.opcode != "PureFunc" {
				continue
			}
			if name, _, ok := functionCall(in.p4); ok && walkBudgets[name] > 0 && counts[at] > 2 {
				t.Errorf("%s: %s has %d path arguments", recipe.name, name, counts[at])
			}
			if counts[at] > 40 {
				t.Errorf("%s: %s has %d arguments", recipe.name, in.p4, counts[at])
			}
		}
	}
}

func budgetInTerms(count int) string {
	one := "e.kind IN (SELECT DISTINCT text FROM events)"
	return "SELECT count(*) FROM events e WHERE " + strings.Join(slices.Repeat([]string{one}, count), " AND ")
}

func TestBudgetEveryTemporaryStructureReservesMemory(t *testing.T) {
	e := newTestEngine(t, Options{})
	plan, limit := budgetPlan(t, e, budgetInTerms(16))
	if plan.temporaries != 32 || plan.reserveBytes() != 32*temporaryReserve {
		t.Fatalf("plan of sixteen IN terms = sorters %d, temporaries %d, reserve %d; want 32 structures and %d bytes",
			plan.spillers, plan.temporaries, plan.reserveBytes(), 32*temporaryReserve)
	}
	if limit.bytes != (statementMemoryBudget-32*temporaryReserve)/plan.costPerByte() || !strings.Contains(limit.reason, "wide values") {
		t.Fatalf("limit of sixteen IN terms = %+v with cost %d, want the rest of the budget after the reserve", limit, plan.costPerByte())
	}
	t.Logf("sixteen IN terms: plan %+v cost %d limit %d", plan, plan.costPerByte(), limit.bytes)
	if err := budgetPlanError(t, e, budgetInTerms(17), true); !errors.Is(err, ErrTooManyTemporaries) {
		t.Errorf("seventeen IN terms: plan error %v, want %v", err, ErrTooManyTemporaries)
	}
	recorder := &memorytest.UsageRecorder{}
	traced := newTestEngine(t, Options{Usage: recorder})
	_, err := traced.Query(context.Background(), budgetInTerms(17))
	if !errors.Is(err, ErrTooManyTemporaries) || !IsStatementRefusal(err) {
		t.Fatalf("seventeen IN terms through the engine: %v, want the refusal %v", err, ErrTooManyTemporaries)
	}
	if records := recorder.Records(); len(records) != 1 || records[0].Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("usage records = %+v, want one rejected record", records)
	}
	var tables []string
	for cursor := 1; cursor <= 33; cursor++ {
		tables = append(tables, fmt.Sprintf("OpenEphemeral %d 1 0 k(1,)", cursor))
	}
	column := []string{"OpenRead 0 8 0 9", "Column 0 8 1", "ResultRow 1 1 0"}
	measure := func(lines ...string) (statementPlan, error) {
		t.Helper()
		plan, err := measureStatement(planProgram(t, lines...))
		if err != nil {
			return plan, err
		}
		_, err = plan.limit(planTestCeiling)
		return plan, err
	}
	if plan, err := measure(append(slices.Clone(column), tables[:32]...)...); err != nil ||
		plan.reserveBytes() != 32*temporaryReserve {
		t.Fatalf("thirty-two temporary tables: reserve %d, %v; want %d", plan.reserveBytes(), err, 32*temporaryReserve)
	}
	if _, err := measure(append(slices.Clone(column), tables...)...); !errors.Is(err, ErrTooManyTemporaries) {
		t.Errorf("thirty-three temporary tables: %v, want %v", err, ErrTooManyTemporaries)
	}
	wide := []string{"OpenRead 0 8 0 9", "Column 0 8 3", "MakeRecord 3 1 4", "SorterOpen 1 0 2 k(1,B,B)", "SorterInsert 1 4 0"}
	if plan, err := measure(wide...); err != nil || plan.reserveBytes() != sorterRunBytes+(sorterCacheKiB-defaultCacheKiB)<<10 {
		t.Fatalf("one wide sorter: reserve %d, %v; want 14 MiB", plan.reserveBytes(), err)
	}
	if plan, err := measure(append(slices.Clone(wide), "OpenEphemeral 2 1 0")...); err != nil || plan.reserveBytes() != sorterRunBytes+temporaryReserve+(sorterCacheKiB-defaultCacheKiB)<<10 {
		t.Fatalf("one wide sorter and one temporary table: reserve %d, %v; want 16 MiB", plan.reserveBytes(), err)
	}
}

func TestBudgetJSONPatchStaysBounded(t *testing.T) {
	e := newTestEngine(t, Options{})
	target := int(math.Sqrt(float64(jsonPatchBudget)))
	for _, c := range []struct {
		name, function, query string
		limit, documents      int
	}{
		{"a literal patch", "json_patch", "SELECT length(json_patch(raw_json, '{\"a\":1}')) FROM events", e.sqliteLengthCeiling(), 1},
		{"a patch from a column", "json_patch", "SELECT length(json_patch('{\"a\":1}', raw_json)) FROM events", target, 0},
		{"two columns", "jsonb_patch", "SELECT length(jsonb_patch(raw_json, raw_json)) FROM events", target, 1},
	} {
		plan, limit := budgetPlan(t, e, c.query)
		if limit.bytes != c.limit || plan.documents != c.documents {
			t.Errorf("%s: limit = %+v with %d documents, want %d bytes and %d documents", c.name, limit, plan.documents, c.limit, c.documents)
		}
		if len(limit.reason) != 0 && !strings.Contains(limit.reason, c.function+"() in this statement searches the target object") {
			t.Errorf("%s: limit reason = %q", c.name, limit.reason)
		}
	}
	document := `{"` + strings.Repeat("k", 60000) + `":1}`
	budgetEvent(t, e, 7101, "x")
	if _, err := e.hub.Writer().Exec(`UPDATE events SET raw_json = ? WHERE id = 7101`, document); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Query(context.Background(), "SELECT length(json_patch('{\"a\":1}', raw_json)) FROM events WHERE id = 7101"); err == nil ||
		!strings.Contains(err.Error(), "string or blob too big") || !strings.Contains(err.Error(), "json_patch() in this statement searches the target object") {
		t.Errorf("a patch from a long column: %v, want a size error that names json_patch()", err)
	}
	result := mustQuery(t, e, "SELECT length(json_patch(raw_json, '{\"a\":1}')) FROM events WHERE id = 7101")
	if len(result.Rows) != 1 || fmt.Sprint(result.Rows[0][0]) != fmt.Sprint(len(document)+len(`,"a":1`)) {
		t.Fatalf("a literal patch on a long document: rows = %v", result.Rows)
	}
}

func TestBudgetValuesFollowCopiesAndTemporaryTables(t *testing.T) {
	e := newTestEngine(t, Options{})
	for _, c := range []struct {
		name, query string
		values      int
		limit       int
	}{
		{"a narrow result", "SELECT length(text) FROM events", 1, e.sqliteLengthCeiling()},
		{"a result that is an argument", "SELECT coalesce(kind, 'x') FROM events", 1, e.sqliteLengthCeiling()},
		{"a trim set through a CTE", "WITH d(space) AS (SELECT char(9,10,32)) SELECT trim(text, space) FROM events, d", 2, e.sqliteLengthCeiling()},
		{"a trim set through a sorter", "SELECT trim(x, s) FROM (SELECT text AS x FROM events ORDER BY id), (SELECT char(32) AS s)", 2, e.sqliteLengthCeiling()},
		{"a trim set through a UNION", "SELECT trim(text, s) FROM events, (SELECT ' ' AS s UNION SELECT char(9))", 2, e.sqliteLengthCeiling()},
		{"a trim set that is computed", "WITH d(space) AS (SELECT replace(hex(zeroblob(8)),'0','a')) SELECT trim(text, space) FROM events, d", 7, int(math.Sqrt(float64(scanBudget)))},
		{"a column through a temporary table", "WITH c AS MATERIALIZED (SELECT id, kind FROM events) SELECT c.kind FROM c", 3, e.sqliteLengthCeiling()},
	} {
		plan, limit := budgetPlan(t, e, c.query)
		if plan.values != c.values || limit.bytes != c.limit {
			t.Errorf("%s: values = %d, limit = %d; want %d and %d", c.name, plan.values, limit.bytes, c.values, c.limit)
		}
	}
	budgetEvent(t, e, 7201, strings.Repeat("line of transcript text\n", 4000))
	query := "WITH d(space) AS (SELECT char(9,10,32)) SELECT length(trim(text, space)) FROM events, d WHERE id = 7201"
	result := mustQuery(t, e, query)
	if len(result.Rows) != 1 || fmt.Sprint(result.Rows[0][0]) != fmt.Sprint(4000*len("line of transcript text\n")-1) {
		t.Fatalf("trim with a set through a CTE on a long event: rows = %v", result.Rows)
	}
}

func budgetSession(t *testing.T, e *Engine, id, cwd, prompt string, lastEventMS int64) {
	t.Helper()
	if _, err := e.hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,last_event_at_ms)
		VALUES(?,?,?,?,?,?,?)`, id, "claude-code", "dev1", "native-"+id, cwd, prompt, lastEventMS); err != nil {
		t.Fatal(err)
	}
}

func budgetCloseOut(t *testing.T, e *Engine, id int64, session, tool, text string) {
	t.Helper()
	var name any
	if tool != "" {
		name = tool
	}
	if _, err := e.hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,text,raw_json,metadata)
		VALUES(?,?,'src-1',?,?,'message','assistant',?,?,?,?)`, id, session, id, id, name, text, "{}", "{}"); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetTaskRunRecipesReadLongCloseOutEvents(t *testing.T) {
	e := newTestEngine(t, Options{})
	prose := strings.Repeat("The export pipeline finished its run and wrote the archive. ", 800)
	const structured = `{"blocks":[{"type":"object","name":"StructuredOutput","input":{"status":"done","blockers":null}}]}`
	lastEvent := time.Now().Add(-time.Hour).UnixMilli()
	budgetSession(t, e, "claude-code:dev1:task-a", "/workspace/runtime/worktrees/task-a", "Complete task T123: Ship the export.\nShip it now.", lastEvent)
	budgetCloseOut(t, e, 8101, "claude-code:dev1:task-a", "", prose)
	budgetCloseOut(t, e, 8102, "claude-code:dev1:task-a", store.TaskRunCloseOutTool, prose)
	if _, err := e.hub.Writer().Exec(`UPDATE events SET metadata = ? WHERE id = 8102`, structured); err != nil {
		t.Fatal(err)
	}
	budgetSession(t, e, "claude-code:dev1:task-b", "/workspace/runtime/worktrees/task-b", "Complete task T123: Ship the export.\nShip it later.", lastEvent)
	budgetCloseOut(t, e, 8201, "claude-code:dev1:task-b", "", prose+"\n```json\n{\"status\":\"blocked\",\"blockers\":\"needs review\"}\n```\n")
	for _, name := range []string{"task run ledger", "earlier task runs"} {
		var query string
		for _, recipe := range budgetRecipes {
			if recipe.name == name {
				query = recipe.query
			}
		}
		result := mustQuery(t, e, query)
		outcomes := map[string]string{}
		for _, row := range result.Rows {
			outcomes[fmt.Sprint(row[0])] = fmt.Sprint(row[3])
		}
		if outcomes["claude-code:dev1:task-a"] != "done" || outcomes["claude-code:dev1:task-b"] != "blocked" {
			t.Errorf("%s on close-out events of %d bytes: rows = %v", name, len(prose), result.Rows)
		}
	}
}

func TestBudgetRefusalsKeepTheReadsOfThePlan(t *testing.T) {
	recorder := &memorytest.UsageRecorder{}
	e := newTestEngine(t, Options{Usage: recorder})
	for _, query := range []string{budgetSorters(4), "SELECT " + budgetJSONColumns(127) + " FROM (SELECT " + budgetWide(16) + " AS x)", budgetOrTerms()} {
		before := len(recorder.Records())
		_, err := e.Query(context.Background(), query)
		if err == nil || !IsStatementRefusal(err) {
			t.Fatalf("%s: %v, want a refusal", query[:40], err)
		}
		records := recorder.Records()
		if len(records) != before+1 || len(records[before].Reads)+len(records[before].Functions) == 0 {
			t.Errorf("the refused statement %s has the usage record %+v; want the reads and functions of its plan", query[:40], records[before:])
		}
	}
}

func TestBudgetHeapLimitStaysUnconfirmedAfterACanceledCheck(t *testing.T) {
	e := newTestEngine(t, Options{})
	if e.heapLimit.Load() {
		t.Fatal("a new engine reports a confirmed heap limit")
	}
	conn, err := e.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Raw(func(c any) error {
		sc := c.(*sqlite3.SQLiteConn)
		authorize := newQueryTrace().authorizer(e.authorize)
		sc.RegisterAuthorizer(authorize)
		defer sc.RegisterAuthorizer(nil)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.confirmHeapLimit(canceled, sc, authorize); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("a canceled confirmation returns %v, want %v", err, context.Canceled)
		}
		if e.heapLimit.Load() {
			return errors.New("a canceled confirmation confirmed the heap limit")
		}
		expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancelExpired()
		if err := confirmSQLiteHeapLimit(expired, sc, authorize); !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("an expired confirmation returns %v, want %v", err, context.DeadlineExceeded)
		}
		return e.confirmHeapLimit(context.Background(), sc, authorize)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !e.heapLimit.Load() {
		t.Fatal("the engine does not report the heap limit after a successful confirmation")
	}
}

func TestTemporaryDataBytesCountsUnlinkedFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux shows an unlinked open file through /proc/self/fd")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "etilqs_1"), make([]byte, 300), 0600); err != nil {
		t.Fatal(err)
	}
	open, err := os.CreateTemp(dir, "etilqs_2")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if _, err := open.Write(make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(open.Name()); err != nil {
		t.Fatal(err)
	}
	if total, err := temporaryDataBytes(dir); err != nil || total != 1300 {
		t.Fatalf("temporary data = %d bytes, %v; want 1300 bytes with one unlinked open file", total, err)
	}
	closed, err := os.CreateTemp(dir, "etilqs_3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closed.Write(make([]byte, 2000)); err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(closed.Name()); err != nil {
		t.Fatal(err)
	}
	if total, err := temporaryDataBytes(dir); err != nil || total != 1300 {
		t.Fatalf("temporary data = %d bytes, %v; want 1300 bytes, because a closed file is gone", total, err)
	}
	if _, err := temporaryDataBytes(filepath.Join(dir, "removed")); err == nil || !strings.Contains(err.Error(), "read the SQLite temporary directory") {
		t.Fatalf("measure without the directory: %v, want an error that names the directory", err)
	}
}

func TestSpillWatcherRecoversItsDirectoryAndStopsPolling(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("no temporary directory")
	available := false
	calls := 0
	w := newSpillWatcher(func() (string, error) {
		calls++
		if !available {
			return "", failure
		}
		return dir, nil
	})
	w.dir = filepath.Join(dir, "removed")
	if _, err := w.measure(); !errors.Is(err, failure) || calls != 1 {
		t.Fatalf("measure without a directory: %v after %d calls, want %v after one call", err, calls, failure)
	}
	_, run, err := w.watch(context.Background(), 4096)
	if !errors.Is(err, failure) || !errors.Is(err, ErrTemporaryDataUnknown) || run != nil || w.polling {
		t.Fatalf("watch without a directory: run %v, %v, polling %t; want %v around %v and no run", run, err, w.polling, ErrTemporaryDataUnknown, failure)
	}
	available = true
	if baseline, err := w.measure(); err != nil || baseline != 0 || calls != 3 || w.dir != dir {
		t.Fatalf("measure after the directory returns: %d bytes, %v, directory %s after %d calls; want 0 bytes, %s, and three calls",
			baseline, err, w.dir, calls, dir)
	}
	watched, run, err := w.watch(context.Background(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "etilqs_1"), make([]byte, 4097), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-watched.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher does not stop a statement past its budget")
	}
	if err := w.stopped(run, context.Canceled); !errors.Is(err, ErrTooMuchTemporaryData) {
		t.Fatalf("a statement past its budget: %v, want %v", err, ErrTooMuchTemporaryData)
	}
	w.unwatch(run)
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.mu.Lock()
		polling, runs := w.polling, len(w.runs)
		w.mu.Unlock()
		if !polling && runs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watcher still polls: polling %t with %d runs", polling, runs)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBudgetTemporaryDirectoryComesBackAfterRemoval(t *testing.T) {
	if !budgetWatchdogAvailable() {
		t.Skip("the watchdog needs /proc")
	}
	e := newTestEngine(t, Options{})
	statement := budgetShapeFor(t, e, "wide-sort-complete").statement
	if plan, _ := budgetPlan(t, e, statement); plan.temporaries == 0 {
		t.Fatalf("the statement opens no temporary structure")
	}
	dir, err := store.SQLiteTempDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Skipf("remove %s: %v", dir, err)
	}
	mustQuery(t, e, statement)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("after the statement the temporary directory %s is %v, %v; want a directory with mode 0700", dir, info, err)
	}
	if got := os.Getenv("SQLITE_TMPDIR"); got != dir {
		t.Fatalf("SQLITE_TMPDIR = %q; want the SQLite temporary directory %s", got, dir)
	}
}
