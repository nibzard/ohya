package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFTSTermHintsForPunctuation(t *testing.T) {
	e := newTestEngine(t, Options{})
	cases := []struct {
		name      string
		match     string
		wantSQL   string
		wantTerm  string
		wantQuote string
	}{
		{"slash", "auth/refresh", `fts5: syntax error near "/"`, "auth/refresh", `MATCH '"auth/refresh"'`},
		{"dot", "a.b", `fts5: syntax error near "."`, "a.b", `MATCH '"a.b"'`},
		{"hyphen", "auth-refresh", "no such column: refresh", "auth-refresh", `MATCH '"auth-refresh"'`},
		{"hyphen-deep-sprinter", "deep-sprinter", "no such column: sprinter", "deep-sprinter", `MATCH '"deep-sprinter"'`},
		{"hyphen-twice-counted", "twice-counted", "no such column: counted", "twice-counted", `MATCH '"twice-counted"'`},
		{"hyphen-run-tlc", "run-tlc", "no such column: tlc", "run-tlc", `MATCH '"run-tlc"'`},
		{"colon", "foo:bar", "no such column: foo", "foo:bar", `MATCH '"foo:bar"'`},
		{"compound-and-hyphen", "hello AND deep-sprinter", "no such column: sprinter", "deep-sprinter", `MATCH '"deep-sprinter"'`},
		{"parenthesized-slash", "(auth/refresh)", `fts5: syntax error near "/"`, "auth/refresh", `MATCH '"auth/refresh"'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := "SELECT rowid FROM events_fts WHERE events_fts MATCH '" + tc.match + "'"
			_, err := e.Query(context.Background(), q)
			if err == nil {
				t.Fatalf("query %q succeeded, want FTS error", q)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSQL) {
				t.Fatalf("error %q missing original SQLite text %q", msg, tc.wantSQL)
			}
			parts := strings.Split(msg, "\n")
			if len(parts) != 2 {
				t.Fatalf("error %q: want original error plus one hint line, got %d lines", msg, len(parts))
			}
			hint := parts[1]
			if !strings.Contains(hint, tc.wantTerm) || !strings.Contains(hint, tc.wantQuote) {
				t.Fatalf("hint %q missing term %q or quoted form %q", hint, tc.wantTerm, tc.wantQuote)
			}
			quotedQuery := "SELECT rowid FROM events_fts WHERE events_fts " + tc.wantQuote
			if _, err := e.Query(context.Background(), quotedQuery); err != nil {
				t.Fatalf("suggested query %q failed: %v", quotedQuery, err)
			}
		})
	}
}

func TestFTSTermHintSkipsRealBadColumnNextToMatch(t *testing.T) {
	e := newTestEngine(t, Options{})
	for _, q := range []string{
		`SELECT e.device_id FROM events e JOIN events_fts ON e.id = events_fts.rowid WHERE events_fts MATCH 'authentication'`,
		`SELECT badcol FROM events_fts WHERE events_fts MATCH 'badcol'`,
	} {
		_, err := e.Query(context.Background(), q)
		if err == nil {
			t.Fatalf("query %q succeeded, want error", q)
		}
		if strings.Contains(err.Error(), "FTS term") {
			t.Fatalf("query %q got unexpected FTS term hint: %v", q, err)
		}
	}
	_, err := e.Query(context.Background(),
		`SELECT e.device_id FROM events e JOIN events_fts ON e.id = events_fts.rowid WHERE events_fts MATCH 'authentication'`)
	if err == nil || !strings.Contains(err.Error(), "device_id is a column of sessions") {
		t.Fatalf("real bad column next to MATCH = %v, want E1 hint naming sessions", err)
	}
}

func TestColumnErrorHintsForEvidenceCases(t *testing.T) {
	e := newTestEngine(t, Options{})
	cases := []struct {
		name      string
		query     string
		wantSQL   string
		wantHints []string
	}{
		{
			"first_event_at_ms",
			`SELECT first_event_at_ms FROM sessions`,
			"no such column: first_event_at_ms",
			[]string{"sessions", "started_at_ms"},
		},
		{
			"qualified_first_event_at_ms",
			`SELECT s.first_event_at_ms FROM sessions s`,
			"no such column: s.first_event_at_ms",
			[]string{"sessions", "started_at_ms"},
		},
		{
			"e_device_id",
			`SELECT e.device_id FROM events e`,
			"no such column: e.device_id",
			[]string{"device_id", "sessions", "join sessions s ON s.id = e.session_id"},
		},
		{
			"e_first_prompt",
			`SELECT e.first_prompt FROM events e`,
			"no such column: e.first_prompt",
			[]string{"first_prompt", "sessions", "join sessions s ON s.id = e.session_id"},
		},
		{
			"e_text_on_sessions",
			`SELECT e.text FROM sessions e`,
			"no such column: e.text",
			[]string{"text", "events", "join events_settled e ON e.session_id = s.id"},
		},
		{
			"session_id_on_sessions",
			`SELECT session_id FROM sessions`,
			"no such column: session_id",
			[]string{"session_id", "events", "join events_settled e ON e.session_id = s.id"},
		},
		{
			"events_fts_not_in_from",
			`SELECT id FROM events WHERE events_fts MATCH 'authentication'`,
			"no such column: events_fts",
			[]string{"events_fts", "table", "FROM"},
		},
		{
			"typo_first_promt",
			`SELECT first_promt FROM sessions`,
			"no such column: first_promt",
			[]string{"sessions.first_prompt"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.Query(context.Background(), tc.query)
			if err == nil {
				t.Fatalf("query %q succeeded, want error", tc.query)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSQL) {
				t.Fatalf("error %q missing original SQLite text %q", msg, tc.wantSQL)
			}
			parts := strings.Split(msg, "\n")
			if len(parts) != 2 {
				t.Fatalf("error %q: want original error plus one hint line, got %d lines", msg, len(parts))
			}
			hint := parts[1]
			for _, want := range tc.wantHints {
				if !strings.Contains(hint, want) {
					t.Fatalf("hint %q missing %q", hint, want)
				}
			}
		})
	}
}

func TestColumnErrorHintsTreatTheSettledViewsAsTheirBaseTables(t *testing.T) {
	e := newTestEngine(t, Options{})
	cases := []struct {
		name, query, wantHint string
	}{
		{"an event column on the settled sessions view",
			`SELECT text FROM sessions_settled s`,
			"text is a column of events, events_settled, events_fts; join events_settled e ON e.session_id = s.id"},
		{"a session column beside the settled sessions view",
			`SELECT e.repo FROM events_settled e JOIN sessions_settled v ON v.id = e.session_id`,
			"repo is a column of sessions, sessions_settled, workspaces"},
		{"a session column without any sessions table",
			`SELECT e.repo FROM events_settled e`,
			"repo is a column of sessions, sessions_settled, workspaces; join sessions s ON s.id = e.session_id"},
		{"a typo on the settled sessions view",
			`SELECT first_promt FROM sessions_settled`,
			"first_promt: did you mean sessions.first_prompt?"},
		{"the first event time on the settled sessions view",
			`SELECT first_event_at_ms FROM sessions_settled`,
			"first_event_at_ms: did you mean sessions.started_at_ms?"},
		{"the id column beside a table that has none",
			`SELECT id FROM session_token_usage`,
			"id is a column of sessions, sessions_settled, events, events_settled, sources"},
		{"the device column beside a table that has none",
			`SELECT device_id FROM session_token_usage`,
			"device_id is a column of sessions, sessions_settled, sources, workspaces, local_ingest_devices"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.Query(context.Background(), tc.query)
			if err == nil {
				t.Fatalf("query %q succeeded, want error", tc.query)
			}
			parts := strings.Split(err.Error(), "\n")
			if len(parts) != 2 || parts[1] != tc.wantHint {
				t.Fatalf("error = %q, want one hint line %q", err.Error(), tc.wantHint)
			}
		})
	}
}

func TestColumnErrorHintSkipsAliasMistakesAndUnknownCTEColumns(t *testing.T) {
	e := newTestEngine(t, Options{})
	for _, q := range []string{
		`SELECT s.id FROM events e`,
		`SELECT s.id FROM sessions`,
		`SELECT x.cwd FROM sessions`,
		`WITH RECURSIVE p(x) AS (VALUES(1) UNION ALL SELECT pos+1 FROM p WHERE pos < 5) SELECT x FROM p`,
		`SELECT totally_unrelated_xyz FROM sessions`,
	} {
		_, err := e.Query(context.Background(), q)
		if err == nil {
			t.Fatalf("query %q succeeded, want error", q)
		}
		if strings.Contains(err.Error(), "\n") {
			t.Fatalf("query %q got unexpected hint: %q", q, err.Error())
		}
	}
}

func TestSnippetAndHighlightColumnIndexHint(t *testing.T) {
	e := newTestEngine(t, Options{})
	_, err := e.Query(context.Background(),
		`SELECT snippet(events_fts, 5, '[', ']', '...', 24) FROM events_fts WHERE events_fts MATCH 'authentication'`)
	if err == nil {
		t.Fatal("out-of-range snippet succeeded, want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "column index out of range") || !strings.Contains(msg, hintSnippetColumnIndex) {
		t.Fatalf("snippet error = %q, want original error and %q", msg, hintSnippetColumnIndex)
	}
	trace := newQueryTrace()
	trace.functions["highlight"] = true
	if got := snippetColumnHint("column index out of range", trace); got != hintSnippetColumnIndex {
		t.Fatalf("highlight hint = %q, want %q", got, hintSnippetColumnIndex)
	}
	if got := snippetColumnHint("column index out of range", newQueryTrace()); got != "" {
		t.Fatalf("unrelated column index error got hint %q", got)
	}
}

func TestColumnErrorHintRespectsDeniedTablesAndDoesNotPolluteUsage(t *testing.T) {
	e, sink := newUsageTestEngine(t, Options{DenyTables: []string{"workspaces"}}, nil)
	_, err := e.Query(context.Background(), `SELECT purged_at_ms FROM sessions`)
	if err == nil {
		t.Fatal("expected error for purged_at_ms")
	}
	if strings.Contains(err.Error(), "purged_sources") {
		t.Fatalf("denied table purged_sources leaked into hint: %v", err)
	}
	_, err = e.Query(context.Background(), `SELECT observed_at_ms FROM sessions`)
	if err == nil {
		t.Fatal("expected error for observed_at_ms")
	}
	if strings.Contains(err.Error(), "workspaces") {
		t.Fatalf("denied table workspaces leaked into hint: %v", err)
	}
	rec := mustRecord(t, sink, 2)
	for _, fn := range rec.Functions {
		if fn == "pragma_table_info" {
			t.Fatalf("schema lookup polluted usage functions: %v", rec.Functions)
		}
	}
}

func FuzzColumnErrorHint(f *testing.F) {
	schema := queryableSchema{
		tables: map[string]map[string]bool{
			"sessions": {"id": true, "agent": true, "device_id": true, "first_prompt": true, "started_at_ms": true, "last_event_at_ms": true},
			"events":   {"id": true, "session_id": true, "time_ms": true, "text": true, "raw_json": true},
		},
		tableList: []string{"sessions", "events"},
		colTables: map[string][]string{
			"id":               {"sessions", "events"},
			"agent":            {"sessions"},
			"device_id":        {"sessions"},
			"first_prompt":     {"sessions"},
			"started_at_ms":    {"sessions"},
			"last_event_at_ms": {"sessions"},
			"session_id":       {"events"},
			"time_ms":          {"events"},
			"text":             {"events"},
			"raw_json":         {"events"},
		},
	}
	seeds := []string{
		"first_event_at_ms",
		"s.first_event_at_ms",
		"e.device_id",
		"s.id",
		"pos",
		"events_fts",
		"",
		"...",
		`a."b".c`,
		"very_long_identifier_that_matches_nothing_at_all",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, ident string) {
		if strings.ContainsAny(ident, "\x00\n\r") {
			return
		}
		errMsg := "no such column: " + ident
		q := "SELECT " + ident + " FROM events e"
		hint := columnErrorHint(q, ident, schema)
		if strings.Contains(hint, "\n") {
			t.Fatalf("hint must stay one line: %q", hint)
		}
		wrapped := queryErrorWithSchema(errors.New(errMsg), q, time.Second, newQueryTrace(), func() (queryableSchema, bool) {
			return schema, true
		})
		if !strings.Contains(wrapped.Error(), errMsg) {
			t.Fatalf("wrapped error %q lost original text %q", wrapped.Error(), errMsg)
		}
	})
}

func FuzzFTSTermHint(f *testing.F) {
	seeds := []struct {
		match  string
		errMsg string
	}{
		{"auth/refresh", `fts5: syntax error near "/"`},
		{"a.b", `fts5: syntax error near "."`},
		{"deep-sprinter", "no such column: sprinter"},
		{"foo:bar", "no such column: foo"},
		{`"already-quoted" AND x-y`, "no such column: y"},
		{"don''t/fail", `fts5: syntax error near "/"`},
		{`unterminated "quote`, `fts5: syntax error near ""`},
		{"---:::///...", `fts5: syntax error near ":"`},
		{"", "no such column: x"},
	}
	for _, s := range seeds {
		f.Add(s.match, s.errMsg)
	}
	f.Fuzz(func(t *testing.T, match, errMsg string) {
		if strings.ContainsRune(errMsg, 0) {
			return
		}
		q := "SELECT rowid FROM events_fts WHERE events_fts MATCH '" + strings.ReplaceAll(match, "'", "''") + "'"
		hint := ftsTermHint(q, errMsg)
		if strings.Contains(hint, "\n") {
			t.Fatalf("hint must stay one line: %q", hint)
		}
		wrapped := queryErrorWithSchema(errors.New(errMsg), q, time.Second, newQueryTrace(), nil)
		if !strings.Contains(wrapped.Error(), errMsg) {
			t.Fatalf("wrapped error %q lost original text %q", wrapped.Error(), errMsg)
		}
	})
}

func TestLikeOnAValueWithoutAColumnNameTargetsEvents(t *testing.T) {
	for _, q := range []string{
		`SELECT "" LIKE 'a'`,
		`SELECT """" LIKE 'a'`,
		`SELECT 1 WHERE NOT "" LIKE 'a'`,
		`SELECT "" AS "" FROM "" WHERE "" LIKE 'a'`,
		`SELECT '' LIKE 'a'`,
		`SELECT repo, x'00' LIKE 'a'`,
	} {
		if !likeTargetsEvents(q) {
			t.Errorf("likeTargetsEvents(%q) = false, want true", q)
		}
	}
	for _, q := range []string{
		`SELECT 1 FROM sessions WHERE repo LIKE 'a'`,
		`SELECT 1 FROM sessions WHERE NOT (lower(repo)) NOT LIKE 'a'`,
		`SELECT 1 FROM sessions WHERE [cwd] LIKE 'a' -- text LIKE 'b'`,
	} {
		if likeTargetsEvents(q) {
			t.Errorf("likeTargetsEvents(%q) = true, want false", q)
		}
	}
}

func TestFTSTermHintAcceptsLettersOutsideASCII(t *testing.T) {
	if got := findFTSSyntaxTerm("café auth-refresh", ""); got != "auth-refresh" {
		t.Fatalf("term = %q, want the term with the operator", got)
	}
}

func TestColumnOwnersHintNamesAtMostFiveOwners(t *testing.T) {
	cases := []struct {
		name   string
		owners []string
		want   string
	}{
		{"three owners", []string{"a", "b", "c"}, "x is a column of a, b, c"},
		{"five owners", []string{"a", "b", "c", "d", "e"}, "x is a column of a, b, c, d, e"},
		{"seven owners", []string{"a", "b", "c", "d", "e", "f", "g"}, "x is a column of a, b, c, d, e"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := formatColumnOwnersHint("x", c.owners, map[string]bool{}); got != c.want {
				t.Fatalf("hint = %q, want %q", got, c.want)
			}
		})
	}
}
