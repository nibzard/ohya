package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFTSTermHintsForPunctuation(t *testing.T) {
	e := newTestEngine(t, EngineOptions{})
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
	e := newTestEngine(t, EngineOptions{})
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
		wrapped := queryError(errors.New(errMsg), q, time.Second, newQueryTrace())
		if !strings.Contains(wrapped.Error(), errMsg) {
			t.Fatalf("wrapped error %q lost original text %q", wrapped.Error(), errMsg)
		}
	})
}
