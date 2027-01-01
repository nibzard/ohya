package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/replica"
	"github.com/nibzard/ohya/internal/setup"
	"github.com/nibzard/ohya/internal/store"
)

func seedRecallDatabase(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	started := int64(1763000000000)
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,branch,model,first_prompt,started_at_ms,last_event_at_ms,event_count)
		 VALUES('claude-code:dev1:sess-1','claude-code','dev1','sess-1','github.com/example/app','/home/dev/app','main','claude-opus-4-6','Find primes',` + itoa(started) + `,` + itoa(started+9000) + `,5)`,
		`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count)
		 VALUES('codex:dev2:thread-9','codex','dev2','thread-9',NULL,'/home/dev/other','Fix the parser',` + itoa(started+5000) + `,` + itoa(started+8000) + `,1)`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude-code','/a.jsonl')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-2','dev2','codex','/b.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(1,'claude-code:dev1:sess-1','src-1',0,` + itoa(started+1000) + `,'message','user','{}','Please fix the authentication refresh flow')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(2,'claude-code:dev1:sess-1','src-1',1,` + itoa(started+2000) + `,'message','assistant','{}','The refresh token expires after 30 days')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,raw_json,text)
		 VALUES(3,'claude-code:dev1:sess-1','src-1',2,` + itoa(started+3000) + `,'message',NULL,'Edit','{}','path/to/auth.go')`,
		"INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text) " +
			"VALUES(4,'claude-code:dev1:sess-1','src-1',3," + itoa(started+4000) + ",'message','assistant','{}','done \x1b[31mred\x1b[0m refresh')",
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,raw_json,duplicate_of)
		 VALUES(5,'claude-code:dev1:sess-1','src-1',4,` + itoa(started+2000) + `,'message','{}',2)`,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(6,'codex:dev2:thread-9','src-2',0,` + itoa(started+6000) + `,'response_item','assistant','{}','the parser rejects the malformed rollout')`,
	} {
		if _, err := hub.Writer().Exec(q); err != nil {
			hub.Close()
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	hub.Close()
	return dbPath
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

func runRecallCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cliMain(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestSearchFindsAndFiltersSessions(t *testing.T) {
	db := seedRecallDatabase(t)
	hitTime := time.UnixMilli(1763000002000).UTC().Format(time.RFC3339)

	code, out, errOut := runRecallCLI(t, "search", "--db", db, "refresh")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"claude-code:dev1:sess-1",
		"claude-code",
		"github.com/example/app",
		hitTime,
		"The refresh token expires after 30 days",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("search output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "codex") {
		t.Fatalf("search output holds the non-matching agent:\n%s", out)
	}

	code, out, _ = runRecallCLI(t, "search", "--db", db, "parser")
	if code != 0 || !strings.Contains(out, "codex:dev2:thread-9") {
		t.Fatalf("agent-scoped search = %d, %q", code, out)
	}

	for _, args := range [][]string{
		{"--agent", "codex", "refresh"},
		{"--repo", "github.com/example/app", "parser"},
		{"--agent", "claude-code", "--repo", "github.com/other/x", "refresh"},
		{"absentkeyword"},
	} {
		code, out, _ := runRecallCLI(t, append([]string{"search", "--db", db}, args...)...)
		if code != 0 || !strings.Contains(out, "no matches") {
			t.Fatalf("filtered search %v = %d, %q; want no matches", args, code, out)
		}
	}
}

func TestSearchSanitizesExcerpt(t *testing.T) {
	db := seedRecallDatabase(t)
	code, out, errOut := runRecallCLI(t, "search", "--db", db, "done")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Fatalf("search output holds a raw escape byte:\n%q", out)
	}
	if !strings.Contains(out, "done") || !strings.Contains(out, "red") {
		t.Fatalf("search output lost the excerpt words:\n%s", out)
	}
}

func TestSearchSnippetCentersDeepMatch(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	longPrefix := strings.Repeat("filler ", 40)
	_, err = hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(8,'claude-code:dev1:sess-1','src-1',6,`+itoa(1763000007000)+`,'message','assistant','{}',?)`,
		longPrefix+"decided on deepmatchneedle for recovery")
	hub.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("text", func(t *testing.T) {
		code, out, errOut := runRecallCLI(t, "search", "--db", db, "deepmatchneedle")
		if code != 0 || errOut != "" {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		if !strings.Contains(out, "deepmatchneedle") {
			t.Fatalf("the excerpt of a match %d characters into the text lacks the term:\n%s", len(longPrefix), out)
		}
	})
	t.Run("json", func(t *testing.T) {
		code, out, errOut := runRecallCLI(t, "search", "--db", db, "--json", "deepmatchneedle")
		if code != 0 || errOut != "" {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		env := decodeEnvelope(t, out)
		if env.Error != nil {
			t.Fatalf("error = %+v", env.Error)
		}
		var got searchJSONData
		if err := json.Unmarshal(env.Data, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Matches) != 1 {
			t.Fatalf("matches = %+v; want the one event that holds the term", got.Matches)
		}
		if excerpt := got.Matches[0].Excerpt; !strings.Contains(excerpt, "deepmatchneedle") {
			t.Fatalf("the excerpt of a match %d characters into the text lacks the term: %q", len(longPrefix), excerpt)
		}
	})
}

func TestSearchFtsSyntaxErrorIsAFailure(t *testing.T) {
	db := seedRecallDatabase(t)
	code, _, errOut := runRecallCLI(t, "search", "--db", db, "don't")
	if code != 1 {
		t.Fatalf("exit = %d; want 1 (stderr %q)", code, errOut)
	}
	if !strings.Contains(errOut, "syntax error") {
		t.Fatalf("stderr = %q; want the FTS5 syntax error", errOut)
	}
}

func TestSearchHyphenatedTermNeedsQuotes(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(7,'claude-code:dev1:sess-1','src-1',5,` + itoa(1763000005000) + `,'message','user','{}','rework the auth-rework branch under feature/auth-rework')`)
	hub.Close()
	if err != nil {
		t.Fatalf("seed the hyphenated event: %v", err)
	}

	code, _, errOut := runRecallCLI(t, "search", "--db", db, "auth-rework")
	if code != 1 {
		t.Fatalf("bare hyphenated term exit = %d; want 1 (stderr %q)", code, errOut)
	}
	for _, want := range []string{
		"no such column: rework",
		"double quotes",
		`ohya search '"auth-refresh"'`,
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr = %q; want it to contain %q", errOut, want)
		}
	}

	code, out, errOut := runRecallCLI(t, "search", "--db", db, `"auth-rework"`)
	if code != 0 || errOut != "" {
		t.Fatalf("quoted hyphenated term exit = %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "claude-code:dev1:sess-1") || !strings.Contains(out, "feature/auth-rework") {
		t.Fatalf("quoted hyphenated search missed the seeded event:\n%s", out)
	}

	code, _, errOut = runRecallCLI(t, "search", "--db", db, "feature/auth-rework")
	if code != 1 {
		t.Fatalf("bare slashed term exit = %d; want 1 (stderr %q)", code, errOut)
	}
	if !strings.Contains(errOut, "syntax error") || !strings.Contains(errOut, "double quotes") {
		t.Fatalf("stderr = %q; want the syntax error and the quoting hint", errOut)
	}
}

func TestSearchMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "hub.db")
	code, _, errOut := runRecallCLI(t, "search", "--db", missing, "x")
	if code != 1 {
		t.Fatalf("exit = %d; want 1", code)
	}
	for _, want := range []string{"does not exist", "ohya setup"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr = %q; want it to name %q", errOut, want)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("search created %s; it must stay read-only", missing)
	}
}

func TestShowPrintsNewestEvents(t *testing.T) {
	db := seedRecallDatabase(t)
	session := "claude-code:dev1:sess-1"
	code, out, errOut := runRecallCLI(t, "show", "--db", db, "--last", "3", session)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"claude-code:dev1:sess-1",
		"claude-code",
		"dev1",
		"sess-1",
		"github.com/example/app",
		"/home/dev/app",
		"main",
		"claude-opus-4-6",
		"Find primes",
		time.UnixMilli(1763000000000).UTC().Format(time.RFC3339),
		time.UnixMilli(1763000009000).UTC().Format(time.RFC3339),
		"5 events",
		"Newest 3 events, oldest first",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output lacks %q:\n%s", want, out)
		}
	}
	lines := eventLines(t, out)
	if len(lines) != 3 {
		t.Fatalf("show printed %d event lines; want 3:\n%s", len(lines), out)
	}
	ordered := strings.Index(out, "The refresh token expires") < strings.Index(out, "path/to/auth.go") &&
		strings.Index(out, "path/to/auth.go") < strings.Index(out, "done")
	if !ordered {
		t.Fatalf("show events are not oldest first:\n%s", out)
	}
	for _, line := range lines {
		if strings.Contains(line, "expires after 30 days") && strings.Count(line, "  ") < 2 {
			t.Fatalf("event line lacks its columns: %q", line)
		}
	}

	code, out, _ = runRecallCLI(t, "show", "--db", db, session)
	if code != 0 {
		t.Fatalf("default --last exit = %d", code)
	}
	if got := len(eventLines(t, out)); got != 4 {
		t.Fatalf("default show printed %d event lines; want the 4 non-duplicate events:\n%s", got, out)
	}

	_, out, _ = runRecallCLI(t, "show", "--db", db, "--last", "1", session)
	if got := len(eventLines(t, out)); got != 1 {
		t.Fatalf("--last 1 printed %d event lines:\n%s", got, out)
	}
	if !strings.Contains(out, "done") {
		t.Fatalf("--last 1 missed the newest event:\n%s", out)
	}
}

func eventLines(t *testing.T, out string) []string {
	t.Helper()
	var lines []string
	inEvents := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Newest ") {
			inEvents = true
			continue
		}
		trimmed := strings.TrimSpace(line)
		if inEvents && trimmed != "" && !strings.HasPrefix(trimmed, ";") && !strings.HasPrefix(trimmed, "ID  ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestShowUnknownSession(t *testing.T) {
	db := seedRecallDatabase(t)
	code, _, errOut := runRecallCLI(t, "show", "--db", db, "nope:sess")
	if code != 1 {
		t.Fatalf("exit = %d; want 1", code)
	}
	if !strings.Contains(errOut, "no session with id \"nope:sess\"") || !strings.Contains(errOut, "ohya search") {
		t.Fatalf("stderr = %q; want the missing-session error with the search hint", errOut)
	}
}

func TestRecallRemoteWithoutPairing(t *testing.T) {
	for _, cmd := range []string{"search", "show"} {
		args := []string{cmd, "--remote", "--state", t.TempDir()}
		if cmd == "search" {
			args = append(args, "x")
		} else {
			args = append(args, "s")
		}
		code, _, errOut := runRecallCLI(t, args...)
		if code != 1 {
			t.Fatalf("%s exit = %d; want 1", cmd, code)
		}
		if !strings.Contains(errOut, "no pairing credential") || !strings.Contains(errOut, "ohya join") {
			t.Fatalf("%s stderr = %q; want the unpaired state hint", cmd, errOut)
		}
	}
}

func TestRecallRemoteThroughSetupConnection(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "setup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := setup.SaveConnection(state, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runRecallCLI(t, "search", "--state", state, "x")
	if code != 1 {
		t.Fatalf("exit = %d; want 1", code)
	}
	if !strings.Contains(errOut, "no pairing credential") {
		t.Fatalf("stderr = %q; want the join state under <state>/join to answer", errOut)
	}
	if _, err := os.Stat(filepath.Join(state, "join")); !os.IsNotExist(err) {
		t.Fatalf("recall created %s; it must stay read-only", filepath.Join(state, "join"))
	}
}

func TestRecallParsesFlagsOnEitherSideOfPositional(t *testing.T) {
	db := seedRecallDatabase(t)
	cases := []struct {
		name    string
		args    []string
		wantOut string
	}{
		{"search flags before", []string{"search", "--db", db, "refresh"}, "refresh token"},
		{"search flags after", []string{"search", "refresh", "--db", db}, "refresh token"},
		{"show flags before", []string{"show", "--db", db, "--last", "2", "claude-code:dev1:sess-1"}, "Newest 2 events"},
		{"show flags after", []string{"show", "claude-code:dev1:sess-1", "--db", db, "--last", "2"}, "Newest 2 events"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runRecallCLI(t, tc.args...)
			if code != 0 || errOut != "" {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Fatalf("output lacks %q:\n%s", tc.wantOut, out)
			}
		})
	}
}

func TestPrintSearchResultTruncationNote(t *testing.T) {
	var out bytes.Buffer
	printSearchResult(&out, memory.Result{
		Columns: []string{"id"}, Rows: [][]any{{int64(1)}}, RowCount: 1,
		Truncated: true, TruncationReason: memory.TruncationReasonRows,
	})
	if !strings.Contains(out.String(), "; result truncated ("+memory.TruncationReasonRows+")") {
		t.Fatalf("output = %q; want the truncation note", out.String())
	}
}

func TestSearchJSONSuccessEmptyAndErrors(t *testing.T) {
	db := seedRecallDatabase(t)

	code, out, errOut := runRecallCLI(t, "search", "--db", db, "--json", "refresh")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya search" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	var got searchJSONData
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Query != "refresh" || len(got.Matches) != 3 || got.Truncated {
		t.Fatalf("search json = %+v", got)
	}
	if got.Matches[0].SessionID != "claude-code:dev1:sess-1" || got.Matches[0].Agent != "claude-code" || got.Matches[0].CWD != "/home/dev/app" || got.Matches[0].TimeMS == nil {
		t.Fatalf("first match = %+v", got.Matches[0])
	}

	code, out, errOut = runRecallCLI(t, "search", "--db", db, "--json", "absentkeyword")
	if code != 0 || errOut != "" {
		t.Fatalf("empty search exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, `"matches":[]`) {
		t.Fatalf("empty matches must be [], got %s", out)
	}

	code, out, _ = runRecallCLI(t, "search", "--db", db, "--json", "auth-rework")
	if code != 1 {
		t.Fatalf("fts error exit = %d; want 1", code)
	}
	env = decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "fts_syntax_error" || !strings.Contains(env.Error.Hint, "double quotes") {
		t.Fatalf("fts error envelope = %+v", env)
	}
}

func TestShowJSONSuccessAndNotFound(t *testing.T) {
	db := seedRecallDatabase(t)

	code, out, errOut := runRecallCLI(t, "show", "--db", db, "--last", "3", "--json", "claude-code:dev1:sess-1")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya show" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	var got showJSONData
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Session.ID != "claude-code:dev1:sess-1" || got.Session.EventCount != 5 || got.Session.Settled == nil || !*got.Session.Settled {
		t.Fatalf("session = %+v", got.Session)
	}
	if len(got.Events) != 3 {
		t.Fatalf("events len = %d; want 3", len(got.Events))
	}
	if !(got.Events[0].ID < got.Events[1].ID && got.Events[1].ID < got.Events[2].ID) {
		t.Fatalf("events not oldest-first: %+v", got.Events)
	}

	code, out, _ = runRecallCLI(t, "show", "--db", db, "--json", "nope:sess")
	if code != 1 {
		t.Fatalf("missing session exit = %d; want 1", code)
	}
	env = decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "session_not_found" {
		t.Fatalf("missing session envelope = %+v", env)
	}
}

func TestSessionsListsRecentExcludesSyntheticRedactsAndTracksSettled(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	liveMS := time.Now().UnixMilli()
	token := "ghp_" + strings.Repeat("A", 36)
	seedLiveAndSyntheticSessions(t, hub, liveMS, "Check token "+token)
	hub.Close()

	code, out, errOut := runRecallCLI(t, "sessions", "--db", db, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya sessions" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	var got sessionsJSONData
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 3 {
		t.Fatalf("sessions len = %d; want 3 (synthetic excluded): %+v", len(got.Sessions), got.Sessions)
	}
	if got.Sessions[0].ID != "pi:dev1:live-1" {
		t.Fatalf("newest session = %s; want pi:dev1:live-1", got.Sessions[0].ID)
	}
	if got.Sessions[0].Settled == nil || *got.Sessions[0].Settled {
		t.Fatalf("live session settled = %v; want false", got.Sessions[0].Settled)
	}
	if strings.Contains(got.Sessions[0].FirstPrompt, token) || !strings.Contains(got.Sessions[0].FirstPrompt, "[redacted:github-token]") {
		t.Fatalf("first_prompt was not redacted: %q", got.Sessions[0].FirstPrompt)
	}
	if got.Redactions < 1 {
		t.Fatalf("redactions = %d; want >= 1", got.Redactions)
	}
	if got.Sessions[1].Settled == nil || !*got.Sessions[1].Settled {
		t.Fatalf("older session settled = %v; want true", got.Sessions[1].Settled)
	}

	code, textOut, errOut := runRecallCLI(t, "sessions", "--db", db, "--limit", "2", "--repo", "github.com/example/app")
	if code != 0 || errOut != "" {
		t.Fatalf("text sessions exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(textOut, "pi:dev1:live-1") || !strings.Contains(textOut, "active") || !strings.Contains(textOut, "settled") {
		t.Fatalf("text sessions output:\n%s", textOut)
	}
	if strings.Contains(textOut, "codex:dev2:thread-9") || strings.Contains(textOut, "ohya-synthetic") {
		t.Fatalf("filtered text output leaked unrelated/synthetic sessions:\n%s", textOut)
	}

	code, _, errOut = runRecallCLI(t, "sessions", "--db", db, "--limit", "0")
	if code != 2 || !strings.Contains(errOut, "--limit") {
		t.Fatalf("limit 0 exit=%d stderr=%q", code, errOut)
	}
}

func TestSessionsFindsRecentAntigravitySessionWithoutRepo(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ agent, native, cwd string }{
		{"antigravity", "walnut", "/home/agent/wal"},
		{"antigravity", "other", "/home/agent/walnut"},
		{"codex", "other", "/home/agent/wal"},
	} {
		if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count)
			VALUES(?, ?, 'dev1', ?, ?, ?, 0)`, row.agent+":dev1:"+row.native, row.agent, row.native, row.cwd, time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	hub.Close()
	code, out, stderr := runRecallCLI(t, "sessions", "--db", db, "--cwd", "/home/agent/wal", "--agent", "antigravity", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	var got sessionsJSONData
	if err := json.Unmarshal(decodeEnvelope(t, out).Data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 1 || got.Sessions[0].ID != "antigravity:dev1:walnut" || got.Sessions[0].Settled == nil || *got.Sessions[0].Settled {
		t.Fatalf("sessions = %+v, want the active Walnut session only", got.Sessions)
	}
}

func TestSessionsQueriesKeepASessionThatDiffersFromTheSyntheticPrefixInCaseOnly(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	const casedID = "codex:dev1:OHYA-Synthetic:real"
	const companionID = "codex:dev1:ohya-synthetic:real"
	for _, row := range []struct{ id, native string }{{casedID, "OHYA-Synthetic:real"}, {companionID, "ohya-synthetic:real"}} {
		if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count)
			VALUES(?, 'codex', 'dev1', ?, '/home/dev/app', 'a prompt', 1763000050000, 1763000050000, 0)`, row.id, row.native); err != nil {
			t.Fatalf("seed %s: %v", row.id, err)
		}
	}
	queries := map[string]func(repo, cwd, agent string, limit int) string{
		"settled view":       sessionsQuery,
		"hub without a view": sessionsQueryOnHubWithoutSettledView,
	}
	for name, query := range queries {
		rows, err := hub.Writer().Query(query("", "", "", 20))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var ids []string
		for rows.Next() {
			var id string
			var agent, device, native, repo, cwd, branch, model, prompt, started, last, count, settled any
			if err := rows.Scan(&id, &agent, &device, &native, &repo, &cwd, &branch, &model, &prompt, &started, &last, &count, &settled); err != nil {
				rows.Close()
				t.Fatalf("%s: scan: %v", name, err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		if !slices.Contains(ids, casedID) || slices.Contains(ids, companionID) {
			t.Errorf("%s: sessions = %v; want %s among them and %s left out: a native ID that differs from the companion prefix in case belongs to a real session", name, ids, casedID, companionID)
		}
	}
}

func TestSessionsReadsTheSettledViewAndFallsBackOnASchema15Hub(t *testing.T) {
	type listed struct {
		id         string
		settled    bool
		eventCount int64
	}
	live, settled := false, true
	want := []listed{{"pi:dev1:live-1", live, 2}, {"claude-code:dev1:sess-1", settled, 5}, {"codex:dev2:thread-9", settled, 1}}
	for _, tc := range []struct {
		name     string
		remote   bool
		schema15 bool
	}{
		{name: "local hub on the current schema"},
		{name: "local hub on schema 15", schema15: true},
		{name: "remote hub on the current schema", remote: true},
		{name: "remote hub on schema 15", remote: true, schema15: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := seedRecallDatabase(t)
			hub, err := store.Open(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			seedLiveAndSyntheticSessions(t, hub, time.Now().UnixMilli(), "live")
			if tc.schema15 {
				for _, q := range []string{`DROP VIEW sessions_settled`, `DELETE FROM schema_migrations WHERE version = 16`} {
					if _, err := hub.Writer().Exec(q); err != nil {
						t.Fatalf("take the hub back to schema 15: %v", err)
					}
				}
			}
			args := []string{"--db", db, "--json"}
			opener := openRecallBackend
			var sink *memorytest.UsageRecorder
			if tc.remote {
				sink = &memorytest.UsageRecorder{}
				args = []string{"--remote", "--state", serveRecallHub(t, hub, sink, memory.Options{}, hubsync.Options{}), "--json"}
				opener = tcpRecallBackendOpener
			}

			var stdout, stderr bytes.Buffer
			if err := runSessionsWithOpener(args, &stdout, &stderr, opener); err != nil {
				t.Fatalf("sessions exit: %v (stderr %q)", err, stderr.String())
			}
			env := decodeEnvelope(t, stdout.String())
			if env.Command != "ohya sessions" || env.Error != nil {
				t.Fatalf("envelope = %+v", env)
			}
			var got sessionsJSONData
			if err := json.Unmarshal(env.Data, &got); err != nil {
				t.Fatal(err)
			}
			var sessions []listed
			for _, s := range got.Sessions {
				if s.Settled == nil {
					t.Fatalf("session %s carries no settled state", s.ID)
				}
				sessions = append(sessions, listed{s.ID, *s.Settled, s.EventCount})
			}
			if !slices.Equal(sessions, want) {
				t.Fatalf("sessions = %+v, want %+v: the live session, then the settled ones, and never the synthetic companion", sessions, want)
			}
			if sink != nil {
				var outcomes []string
				for _, record := range sink.Records() {
					outcomes = append(outcomes, record.Outcome)
				}
				wantOutcomes := []string{observe.UsageOutcomeOK}
				if tc.schema15 {
					wantOutcomes = []string{observe.UsageOutcomeSQLError, observe.UsageOutcomeOK}
				}
				if !slices.Equal(outcomes, wantOutcomes) {
					t.Fatalf("hub query outcomes = %v, want %v", outcomes, wantOutcomes)
				}
			}
			if tc.schema15 {
				var views int
				if err := hub.Writer().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'sessions_settled'`).Scan(&views); err != nil || views != 0 {
					t.Fatalf("the schema 15 hub holds %d sessions_settled objects after the listing, want 0 (%v)", views, err)
				}
			}
		})
	}
}

func serveRecallHub(t *testing.T, hub *store.DB, sink *memorytest.UsageRecorder, options memory.Options, limits hubsync.Options) string {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	const deviceID = "0123456789abcdef0123456789abcdef"
	inv, err := reg.Issue(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := reg.Consume(t.Context(), inv.Secret, deviceID)
	if err != nil {
		t.Fatal(err)
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	options.WriterID, options.Usage = "hub-device", sink
	engine := memory.New(readers, hub, options)
	limits.Remote = engine
	endpoint, err := hubsync.NewEndpoint(hub, &registry.Authenticator{DB: reg}, limits)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServe := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- endpoint.Serve(serveCtx, ln) }()
	t.Cleanup(func() {
		stopServe()
		<-serveDone
	})
	return pairedState(t, deviceID, cred.Secret, ln.Addr().String())
}

func pairedState(t *testing.T, deviceID, secret, addr string) string {
	t.Helper()
	state := t.TempDir()
	if err := device.SaveCredential(state, device.Credential{DeviceID: deviceID, Secret: secret}); err != nil {
		t.Fatal(err)
	}
	if err := device.SaveHubAddress(state, addr); err != nil {
		t.Fatal(err)
	}
	return state
}

func hubThatDropsConnections(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String()
}

func hubThatAnswersWith(t *testing.T, reply []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write(reply)
			go func() {
				<-done
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})
	return ln.Addr().String()
}

func remoteSQLFailure(t *testing.T, state, query string) *jsonError {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := []string{"--remote", "--state", state, "--json", query}
	if err := runSQLWithOpener(args, strings.NewReader(""), &stdout, &stderr, tcpRecallBackendOpener); err == nil {
		t.Fatalf("the query over --remote succeeded (stdout %q)", stdout.String())
	}
	env := decodeEnvelope(t, stdout.String())
	if env.Command != "ohya sql" || env.Error == nil {
		t.Fatalf("envelope = %+v; want a failure", env)
	}
	return env.Error
}

func TestRemoteSQLNamesATransportFailureAndAHubDeadline(t *testing.T) {
	const unbounded = `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c) SELECT count(*) FROM c`

	t.Run("a hub that drops every connection", func(t *testing.T) {
		failure := remoteSQLFailure(t, pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", hubThatDropsConnections(t)), unbounded)
		if failure.Code != "hub_unreachable" || failure.Hint != "check the connection to the hub, then retry" {
			t.Fatalf("error = %+v; want hub_unreachable with the connection hint", failure)
		}
		if !strings.Contains(failure.Message, "the first attempt failed after") {
			t.Fatalf("message = %q; want the stalled first attempt named after the retry", failure.Message)
		}
	})

	t.Run("a hub that stops the query at its deadline", func(t *testing.T) {
		db := seedRecallDatabase(t)
		hub, err := store.Open(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		sink := &memorytest.UsageRecorder{}
		failure := remoteSQLFailure(t, serveRecallHub(t, hub, sink, memory.Options{Deadline: 80 * time.Millisecond}, hubsync.Options{}), unbounded)
		if failure.Code != "query_deadline" || failure.Hint != "" {
			t.Fatalf("error = %+v; want query_deadline without a hint: the engine error names the cause", failure)
		}
		if !strings.Contains(failure.Message, "(80ms per call)") || strings.Contains(failure.Message, "the first attempt failed") {
			t.Fatalf("message = %q; want the hub's deadline and no retry", failure.Message)
		}
		records := sink.Records()
		if len(records) != 1 || records[0].Outcome != observe.UsageOutcomeTimeout {
			t.Fatalf("hub outcomes = %+v; want one timeout", records)
		}
	})

	t.Run("a reply above its bound", func(t *testing.T) {
		overBound := []byte{'S', hubsync.ProtocolVersion, 0x40, 0, 0, 1}
		hub := hubThatAnswersWith(t, overBound)
		failure := remoteSQLFailure(t, pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", hub), unbounded)
		if failure.Code != "query_failed" || failure.Hint != "" {
			t.Fatalf("error = %+v; want query_failed: a reply that breaks the protocol is not a failed transport", failure)
		}
		if !strings.Contains(failure.Message, "frame exceeds its bounds") || strings.Contains(failure.Message, "the first attempt failed") {
			t.Fatalf("message = %q; want the bound of the reply and no retry", failure.Message)
		}
	})

	t.Run("an empty query", func(t *testing.T) {
		failure := remoteSQLFailure(t, pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", hubThatDropsConnections(t)), "")
		if failure.Code != "empty_query" || failure.Hint != "pass a SELECT or allow-listed read-only PRAGMA statement" {
			t.Fatalf("error = %+v; want empty_query with the hint of the local path", failure)
		}
		if strings.Contains(failure.Message, "the first attempt failed") {
			t.Fatalf("message = %q; want no retry of a request that the device refused to send", failure.Message)
		}
	})
}

func TestRemoteSQLNamesABusyHub(t *testing.T) {
	const unbounded = `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c) SELECT count(*) FROM c`
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	obs := observertest.New()
	sink := &memorytest.UsageRecorder{}
	t.Cleanup(func() {
		var outcomes []string
		for _, record := range sink.Records() {
			outcomes = append(outcomes, record.Outcome)
		}
		if !slices.Equal(outcomes, []string{observe.UsageOutcomeBusy, observe.UsageOutcomeCancelled}) {
			t.Errorf("hub outcomes = %v; want the busy answer, then the holding query that the stop of the hub cancels", outcomes)
		}
	})
	state := serveRecallHub(t, hub, sink, memory.Options{
		MaxConcurrency: 1, Deadline: time.Hour, Observer: obs,
	}, hubsync.Options{})

	holding, closeHolding, err := openRemoteRecallBackend(state, tcpDialOverride)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeHolding)
	holdingCtx, release := context.WithCancel(t.Context())
	t.Cleanup(release)
	held := make(chan error, 1)
	go func() {
		_, err := holding.Query(holdingCtx, unbounded)
		held <- err
	}()
	waitForHubQueries(t, obs, held)

	failure := remoteSQLFailure(t, state, `SELECT count(*) FROM events`)
	if failure.Code != "server_busy" || failure.Hint != "retry once an active query finishes or a connection to the hub closes" {
		t.Fatalf("error = %+v; want server_busy with the hint for a busy or a bound hub", failure)
	}
	if strings.Contains(failure.Message, "the first attempt failed") {
		t.Fatalf("message = %q; want no retry of a busy hub", failure.Message)
	}

	release()
	if err := <-held; !errors.Is(err, context.Canceled) {
		t.Fatalf("the holding query = %v; want the cancel of the test", err)
	}
}

func waitForHubQueries(t *testing.T, obs *observertest.Recorder, held <-chan error) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for obs.Gauge("sql_active") != 1 {
		select {
		case err := <-held:
			t.Fatalf("the holding query ended before the hub ran it: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the holding query did not reach the engine of the hub")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRemoteSQLNamesAHubAtItsConnectionBound(t *testing.T) {
	const query = `SELECT count(*) FROM events`
	rows := []struct {
		name, bound string
		limits      hubsync.Options
	}{
		{"the hub", "hub is serving its limit of 1 connections", hubsync.Options{MaxConns: 1}},
		{"the device", "device 0123456789abcdef0123456789abcdef is serving its limit of 1 connections", hubsync.Options{MaxConnsPerDevice: 1}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			hub, err := store.Open(t.Context(), seedRecallDatabase(t))
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			obs := observertest.New()
			row.limits.Observer = obs
			state := serveRecallHub(t, hub, &memorytest.UsageRecorder{}, memory.Options{}, row.limits)
			idle, closeIdle, err := openRemoteRecallBackend(state, tcpDialOverride)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeIdle)
			if _, err := idle.Query(t.Context(), query); err != nil {
				t.Fatalf("the connection that takes the last slot of the hub: %v", err)
			}

			failure := remoteSQLFailure(t, state, query)
			if failure.Code != "server_busy" || failure.Hint != "retry once an active query finishes or a connection to the hub closes" {
				t.Fatalf("error = %+v; want server_busy with the hint for a busy or a bound hub", failure)
			}
			if !strings.Contains(failure.Message, row.bound) || strings.Contains(failure.Message, "the first attempt failed") {
				t.Fatalf("message = %q; want the bound that the hub named, and no retry", failure.Message)
			}

			closeIdle()
			deadline := time.Now().Add(5 * time.Second)
			for obs.Gauge("hub_active_connections") != 0 {
				if time.Now().After(deadline) {
					t.Fatal("the hub did not release the connection that the device closed")
				}
				time.Sleep(time.Millisecond)
			}
			var stdout, stderr bytes.Buffer
			args := []string{"--remote", "--state", state, "--json", query}
			if err := runSQLWithOpener(args, strings.NewReader(""), &stdout, &stderr, tcpRecallBackendOpener); err != nil {
				t.Fatalf("the query after a connection closed: %v (stderr %q)", err, stderr.String())
			}
		})
	}
}

func TestRemoteSQLReportsADenialByTheHubAsQueryFailed(t *testing.T) {
	const query = `SELECT count(*) FROM sessions`
	hub, err := store.Open(t.Context(), seedRecallDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	stricter := memory.Options{DenyTables: []string{"sessions"}}
	sink := &memorytest.UsageRecorder{}
	state := serveRecallHub(t, hub, sink, stricter, hubsync.Options{})

	t.Run("the local engine", func(t *testing.T) {
		readers, err := hub.Reader()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { readers.Close() })
		engine := memory.New(readers, hub, stricter)
		_, err = recallQuery(t.Context(), engine, query)
		var classified *classifiedError
		if !errors.As(err, &classified) || classified.code != "query_denied" || classified.hint != "" {
			t.Fatalf("error = %v; want query_denied without a hint", err)
		}
	})

	t.Run("the hub over --remote", func(t *testing.T) {
		failure := remoteSQLFailure(t, state, query)
		if failure.Code != "query_failed" || failure.Hint != "" {
			t.Fatalf("error = %+v; want query_failed without a hint: the wire has one code for every rejection", failure)
		}
		if strings.Contains(failure.Message, "the first attempt failed") {
			t.Fatalf("message = %q; want no retry of a query that the hub denied", failure.Message)
		}
	})

	var outcomes []string
	for _, record := range sink.Records() {
		outcomes = append(outcomes, record.Outcome)
	}
	if !slices.Equal(outcomes, []string{observe.UsageOutcomeRejected}) {
		t.Fatalf("hub outcomes = %v; want the one denial", outcomes)
	}
}

func TestRecallCommandsNameAHubThatCannotBeOpened(t *testing.T) {
	dir := t.TempDir()
	broken := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(broken, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	commands := [][]string{
		{"sql", "SELECT 1"},
		{"search", "authentication"},
		{"show", "any"},
		{"sessions"},
	}
	hubs := []struct {
		name, path, hint string
	}{
		{"a file that is not a database", broken, "check the --db path and its permissions; another ohya process may hold the database"},
		{"a missing file", filepath.Join(dir, "missing.db"), "run ohya setup to start capturing sessions, or pass --remote to query a joined hub"},
	}
	for _, hub := range hubs {
		for _, command := range commands {
			t.Run(hub.name+"/"+command[0], func(t *testing.T) {
				args := append([]string{command[0], "--db", hub.path, "--json"}, command[1:]...)
				code, out, _ := runRecallCLI(t, args...)
				if code != 1 {
					t.Fatalf("exit = %d (stdout %q); want 1", code, out)
				}
				env := decodeEnvelope(t, out)
				if env.Error == nil || env.Error.Code != "database_open_failed" || env.Error.Hint != hub.hint {
					t.Fatalf("error = %+v; want database_open_failed with the hint of %s", env.Error, hub.name)
				}
			})
		}
	}
}

func TestSQLReportsTheSameCodeForAQueryRefusedOnTheDevice(t *testing.T) {
	rows := []struct {
		name, query, code, hint string
	}{
		{"a query of spaces", "   ", "empty_query", "pass a SELECT or allow-listed read-only PRAGMA statement"},
		{"a query with two statements", "SELECT 1; SELECT 2", "multiple_statements", "pass exactly one SQL statement per call"},
		{"a query with a NUL byte", "SELECT 1\x00", "query_denied", ""},
		{"a query above its bound", strings.Repeat("a", memory.DefaultMaxQueryBytes+1), "query_too_large", "shorten the query to at most 64 KiB"},
		{"spaces above its bound", strings.Repeat(" ", memory.DefaultMaxQueryBytes+1), "query_too_large", "shorten the query to at most 64 KiB"},
		{"two statements above its bound", "SELECT 1; SELECT 2" + strings.Repeat(" ", memory.DefaultMaxQueryBytes), "query_too_large", "shorten the query to at most 64 KiB"},
	}
	const deviceID = "0123456789abcdef0123456789abcdef"
	paths := []struct {
		name, state string
		opener      recallBackendOpener
	}{
		{"local", seedRecallDatabase(t), nil},
		{"remote", pairedState(t, deviceID, "device-secret", hubThatDropsConnections(t)), tcpRecallBackendOpener},
		{"remote to a hub that cannot be reached", pairedState(t, deviceID, "device-secret", "hub.example:443"), unreachableRecallBackendOpener},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					var stdout, stderr bytes.Buffer
					args := []string{"--json", row.query}
					var err error
					if path.opener == nil {
						err = runSQLCommand(append([]string{"--db", path.state}, args...), strings.NewReader(""), &stdout, &stderr)
					} else {
						err = runSQLWithOpener(append([]string{"--remote", "--state", path.state}, args...), strings.NewReader(""), &stdout, &stderr, path.opener)
					}
					if err == nil {
						t.Fatalf("the query %s succeeded (stdout %q)", path.name, stdout.String())
					}
					env := decodeEnvelope(t, stdout.String())
					if env.Error == nil || env.Error.Code != row.code || env.Error.Hint != row.hint {
						t.Fatalf("error = %+v; want %s with hint %q, the code and the hint of the local path", env.Error, row.code, row.hint)
					}
					if path.opener != nil && strings.Contains(env.Error.Message, "the first attempt failed") {
						t.Fatalf("message = %q; want no retry of a query that the device refused to send", env.Error.Message)
					}
				})
			}
		})
	}
}

func unreachableRecallBackendOpener(target recallTarget) (recallBackend, func(), error) {
	dial := func(string) func(context.Context) (net.Conn, error) {
		return func(context.Context) (net.Conn, error) {
			return nil, errors.New("no route to the hub")
		}
	}
	return openRemoteRecallBackend(target.stateDir, dial)
}

func tcpDialOverride(addr string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
}

func tcpRecallBackendOpener(target recallTarget) (recallBackend, func(), error) {
	return openRemoteRecallBackend(target.stateDir, tcpDialOverride)
}

func seedLiveAndSyntheticSessions(t *testing.T, hub *store.DB, liveMS int64, prompt string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,branch,model,first_prompt,started_at_ms,last_event_at_ms,event_count)
		 VALUES('pi:dev1:live-1','pi','dev1','live-1','github.com/example/app','/home/dev/app','feat','claude-sonnet-4-5','` + prompt + `',` + itoa(liveMS-1000) + `,` + itoa(liveMS) + `,2)`,
		`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count)
		 VALUES('claude-code:dev1:ohya-synthetic:src-1','claude-code','dev1','ohya-synthetic:src-1','/home/dev/app','synthetic',` + itoa(liveMS-3_600_000) + `,` + itoa(liveMS-3_600_000) + `,1)`,
	} {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatalf("seed a live and a synthetic session: %v", err)
		}
	}
}

func TestSessionsQueryWalksTheRecencyIndex(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	cases := map[string]struct {
		repo, agent string
		indexes     []string
	}{
		"all sessions":   {"", "", []string{"sessions_recent"}},
		"one agent":      {"", "codex", []string{"sessions_agent_recent"}},
		"one repository": {"github.com/example/app", "", []string{"sessions_repo_recent"}},
		"repo and agent": {"github.com/example/app", "pi", []string{"sessions_repo_recent", "sessions_agent_recent"}},
	}
	queries := map[string]func(repo, cwd, agent string, limit int) string{
		"settled view":       sessionsQuery,
		"hub without a view": sessionsQueryOnHubWithoutSettledView,
	}
	for queryName, query := range queries {
		for name, tc := range cases {
			t.Run(queryName+"/"+name, func(t *testing.T) {
				assertWalksTheRecencyIndex(t, hub, query(tc.repo, "", tc.agent, 20), tc.indexes)
			})
		}
	}
}

func assertWalksTheRecencyIndex(t *testing.T, hub *store.DB, query string, indexes []string) {
	t.Helper()
	rows, err := hub.Writer().Query("EXPLAIN QUERY PLAN " + query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	got := strings.Join(plan, "\n")
	words := strings.Fields(got)
	walks := slices.ContainsFunc(indexes, func(index string) bool {
		return slices.Contains(words, index)
	})
	if !walks || strings.Contains(got, "TEMP B-TREE FOR ORDER BY") {
		t.Fatalf("plan of %s does not walk %v in recency order:\n%s", query, indexes, got)
	}
}

func TestRecallFloat64WireNumbersDecodeCleanly(t *testing.T) {
	ts := float64(1763000002000)
	if got := recallTime(ts); got != time.UnixMilli(1763000002000).UTC().Format(time.RFC3339) {
		t.Fatalf("recallTime(float64) = %q", got)
	}
	res := buildSearchJSON("q", memory.Result{
		Rows:     [][]any{{float64(42), "s1", "codex", "github.com/o/r", "/home/o/r", ts, "hello"}},
		RowCount: 1,
	})
	if len(res.Matches) != 1 || res.Matches[0].EventID != 42 || res.Matches[0].TimeMS == nil || *res.Matches[0].TimeMS != 1763000002000 {
		t.Fatalf("float64 search match = %+v", res.Matches)
	}
}

type recallBackendFunc func(context.Context, string) (memory.Result, error)

func (f recallBackendFunc) Query(ctx context.Context, query string) (memory.Result, error) {
	return f(ctx, query)
}

func TestRecallDeadlineCarriesTheEngineHint(t *testing.T) {
	const hint = "this query used LIKE and read events; LIKE on a large table reads every row: " +
		"filter session_id with = and search text with events_fts MATCH"
	backend := recallBackendFunc(func(context.Context, string) (memory.Result, error) {
		return memory.Result{}, fmt.Errorf("%w (5s per call): interrupted; %s", memory.ErrDeadline, hint)
	})

	_, err := recallQuery(context.Background(), backend, `SELECT id FROM events WHERE text LIKE '%x%'`)
	var classified *classifiedError
	if !errors.As(err, &classified) || classified.code != "query_deadline" {
		t.Fatalf("error = %v, want query_deadline", err)
	}
	if classified.hint != "" {
		t.Fatalf("remedy = %q, want none: the engine error names the cause", classified.hint)
	}
	if !strings.Contains(err.Error(), hint) {
		t.Fatalf("error = %v, want the hint of the engine", err)
	}
}

func TestRecallQueryNamesABusyEngineOnEachPath(t *testing.T) {
	for _, tc := range []struct {
		name, wantHint string
		err            error
	}{
		{"the local engine", "retry once an active query finishes", memory.ErrBusy},
		{"the hub over --remote", "retry once an active query finishes or a connection to the hub closes", &hubsync.Error{Code: hubsync.CodeBusy, Message: "busy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := recallBackendFunc(func(context.Context, string) (memory.Result, error) { return memory.Result{}, tc.err })
			_, err := recallQuery(context.Background(), backend, "SELECT 1")
			var classified *classifiedError
			if !errors.As(err, &classified) || classified.code != "server_busy" || classified.hint != tc.wantHint {
				t.Fatalf("error = %v; want server_busy with hint %q", err, tc.wantHint)
			}
		})
	}
}

func TestSQLQueryTextJSONRedactionAndSafeguards(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	token := "ghp_" + strings.Repeat("Z", 36)
	_, err = hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json,text)
		 VALUES(9,'claude-code:dev1:sess-1','src-1',7,`+itoa(1763000008000)+`,'message','user','{}',?)`,
		"export GITHUB_TOKEN="+token)
	hub.Close()
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runRecallCLI(t, "sql", "--db", db, "SELECT agent, repo, count(*) AS n FROM sessions GROUP BY agent, repo ORDER BY agent")
	if code != 0 || errOut != "" {
		t.Fatalf("text sql exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{"agent", "repo", "claude-code", "github.com/example/app", "codex", "NULL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("text sql output lacks %q:\n%s", want, out)
		}
	}

	code, out, errOut = runRecallCLI(t, "sql", "SELECT id, text FROM events WHERE id = 9", "--db", db, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("json sql exit %d, stderr %q", code, errOut)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya sql" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	var res memory.Result
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatal(err)
	}
	if res.RowCount != 1 || res.Redactions != 1 || res.Truncated {
		t.Fatalf("result = %+v", res)
	}
	gotText, _ := res.Rows[0][1].(string)
	if strings.Contains(gotText, token) || !strings.Contains(gotText, "[redacted:github-token]") {
		t.Fatalf("redacted cell = %q", gotText)
	}
	wantRowBytes, err := json.Marshal(res.Rows[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.OutputBytes != len(wantRowBytes) || res.ElapsedMS < 0 {
		t.Fatalf("json sql meter = elapsed_ms:%d output_bytes:%d, want output_bytes:%d", res.ElapsedMS, res.OutputBytes, len(wantRowBytes))
	}
	var rawData map[string]any
	if err := json.Unmarshal(env.Data, &rawData); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawData["elapsed_ms"]; !ok {
		t.Fatalf("ohya sql --json lacks elapsed_ms: %s", env.Data)
	}
	if _, ok := rawData["output_bytes"]; !ok {
		t.Fatalf("ohya sql --json lacks output_bytes: %s", env.Data)
	}

	code, out, errOut = runRecallCLI(t, "sql", "--db", db, "--json", "SELECT id FROM events WHERE id = 999")
	if code != 0 || errOut != "" {
		t.Fatalf("empty json sql = %d, %q, %q", code, out, errOut)
	}
	env = decodeEnvelope(t, out)
	var emptyData map[string]any
	if err := json.Unmarshal(env.Data, &emptyData); err != nil {
		t.Fatal(err)
	}
	if _, ok := emptyData["elapsed_ms"]; !ok {
		t.Fatalf("empty ohya sql --json omits elapsed_ms: %s", env.Data)
	}
	if got, ok := emptyData["output_bytes"].(float64); !ok || got != 0 {
		t.Fatalf("empty ohya sql --json output_bytes = %v (%s), want 0", emptyData["output_bytes"], env.Data)
	}

	code, out, errOut = runRecallCLI(t, "sql", "--db", db, "SELECT id FROM events WHERE id = 999")
	if code != 0 || errOut != "" || !strings.Contains(out, "no rows") {
		t.Fatalf("empty sql = %d, %q, %q", code, out, errOut)
	}

	for _, tc := range []struct {
		name     string
		query    string
		wantCode string
	}{
		{"write denied", "DELETE FROM events", "query_denied"},
		{"purged_sources denied", "SELECT * FROM purged_sources", "query_denied"},
		{"multiple statements", "SELECT 1; SELECT 2", "multiple_statements"},
		{"empty query", "   ", "empty_query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runRecallCLI(t, "sql", "--db", db, "--json", tc.query)
			if code != 1 {
				t.Fatalf("exit = %d; want 1 (stdout %q)", code, out)
			}
			env := decodeEnvelope(t, out)
			if env.Error == nil || env.Error.Code != tc.wantCode {
				t.Fatalf("error = %+v; want %q", env.Error, tc.wantCode)
			}
		})
	}
}

func TestSQLReadsStdinAndBoundsSize(t *testing.T) {
	db := seedRecallDatabase(t)

	var stdout, stderr bytes.Buffer
	err := runSQLCommand([]string{"--db", db, "--json", "-"}, strings.NewReader("SELECT count(*) AS n\nFROM sessions\n"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("stdin sql failed: %v", err)
	}
	env := decodeEnvelope(t, stdout.String())
	if env.Command != "ohya sql" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	var res memory.Result
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatal(err)
	}
	if res.RowCount != 1 || recallValue(res.Rows[0][0]) != "2" {
		t.Fatalf("stdin sql result = %+v, want 2 sessions", res)
	}

	stdout.Reset()
	oversized := "SELECT '" + strings.Repeat("a", memory.DefaultMaxQueryBytes+10) + "'"
	err = runSQLCommand([]string{"--db", db, "--json", "-"}, strings.NewReader(oversized), &stdout, &stderr)
	if err == nil {
		t.Fatal("oversized stdin query succeeded, want error")
	}
	env = decodeEnvelope(t, stdout.String())
	if env.Error == nil || env.Error.Code != "query_too_large" {
		t.Fatalf("oversized stdin error = %+v, want query_too_large", env.Error)
	}
}

func TestSQLRemoteWithoutPairingAndPrintNotes(t *testing.T) {
	code, _, errOut := runRecallCLI(t, "sql", "--remote", "--state", t.TempDir(), "SELECT 1")
	if code != 1 || !strings.Contains(errOut, "no pairing credential") {
		t.Fatalf("remote sql exit=%d stderr=%q", code, errOut)
	}

	var out bytes.Buffer
	printSQLResult(&out, memory.Result{
		Columns:          []string{"text"},
		Rows:             [][]any{{"[redacted:github-token]"}},
		RowCount:         1,
		Truncated:        true,
		TruncationReason: memory.TruncationReasonBytes,
		Redactions:       1,
	})
	got := out.String()
	if !strings.Contains(got, "; result truncated (byte_limit)") || !strings.Contains(got, "; 1 secret-shaped value(s) redacted") {
		t.Fatalf("printSQLResult output = %q", got)
	}
}

func TestCommandsBeforeSetupNameTheSetupStep(t *testing.T) {
	missing := filepath.Join(t.TempDir(), ".ohya", "hub.db")
	for _, args := range [][]string{
		{"search", "--db", missing, "anything"},
		{"sessions", "--db", missing},
		{"usage", "--db", missing, "--since", "24h"},
		{"fleet", "--db", missing},
	} {
		code, _, errOut := runRecallCLI(t, args...)
		if code == 0 {
			t.Fatalf("%v succeeded without a hub database", args)
		}
		if !strings.Contains(errOut, "run ohya setup") {
			t.Fatalf("%v stderr = %q; want it to name ohya setup", args, errOut)
		}
		for _, stale := range []string{"ingest --once", "unable to open database file"} {
			if strings.Contains(errOut, stale) {
				t.Fatalf("%v stderr = %q; must not say %q", args, errOut, stale)
			}
		}
	}
}

func TestSearchFindsJapaneseWordInsideText(t *testing.T) {
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text)
	  VALUES(7,'claude-code:dev1:sess-1','src-1',5,'message','{}',?)`,
		strings.Repeat("x", 300)+"利用者の認証処理を確認する")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	for _, term := range []string{"認証処理", `"認証処理"`} {
		code, out, errOut := runRecallCLI(t, "search", "--db", db, "--agent", "claude-code", term)
		if code != 0 || !strings.Contains(out, "利用者の認証処理を確認する") {
			t.Fatalf("search = %d, %q, %q", code, out, errOut)
		}
	}
	code, out, errOut := runRecallCLI(t, "search", "--db", db, "--agent", "codex", "認証処理")
	if code != 0 || !strings.Contains(out, "no matches") {
		t.Fatalf("filtered search = %d, %q, %q", code, out, errOut)
	}
	if _, err := hub.Writer().Exec(`DROP TABLE events_cjk_fts`); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runRecallCLI(t, "search", "--db", db, "認証処理")
	if code != 0 || !strings.Contains(out, "no matches") {
		t.Fatalf("search on old schema = %d, %q, %q", code, out, errOut)
	}
}

func seedFallbackReplica(t *testing.T, dbPath, repDir string, age time.Duration) {
	t.Helper()
	hub, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if err := os.MkdirAll(repDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(`VACUUM INTO '` + filepath.ToSlash(replica.DBPath(repDir)) + `'`); err != nil {
		t.Fatal(err)
	}
	seedReplicaState(t, repDir, age)
}

func seedReplicaState(t *testing.T, repDir string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age).UnixMilli()
	st := replica.State{HubID: "hub_test", EndpointURL: "https://example.invalid", Generation: 1,
		FormatVersion: 1, AppliedPosition: 1, AppliedAtMS: at, CommittedAtMS: at}
	if err := replica.SaveState(repDir, st); err != nil {
		t.Fatal(err)
	}
}

func bindJoinState(t *testing.T, joinDir, hubID string) {
	t.Helper()
	if err := os.MkdirAll(joinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := device.SaveHubID(joinDir, hubID); err != nil {
		t.Fatal(err)
	}
}

func seedUnopenableReplica(t *testing.T, repDir string) {
	t.Helper()
	if err := os.MkdirAll(repDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replica.DBPath(repDir), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	seedReplicaState(t, repDir, 0)
}

func TestShowBoundsTheFirstPromptOfAHugeSession(t *testing.T) {
	for _, tc := range []struct{ name, prompt string }{
		{"plain 270 KB", strings.Repeat("a", 270_000)},
		{"HTML-heavy 168 KB", strings.Repeat("<b>y</b>\n", 21_000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := seedRecallDatabase(t)
			hub, err := store.Open(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			_, err = hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt,started_at_ms,last_event_at_ms,event_count)
				VALUES('claude-code:dev1:big','claude-code','dev1','big',?,1763000000000,1763000009000,0)`, tc.prompt)
			hub.Close()
			if err != nil {
				t.Fatal(err)
			}

			code, out, errOut := runRecallCLI(t, "show", "--db", db, "--json", "claude-code:dev1:big")
			if code != 0 || errOut != "" {
				t.Fatalf("show --json exit %d, stderr %q; the session exists and ohya sessions lists it", code, errOut)
			}
			env := decodeEnvelope(t, out)
			var got showJSONData
			if err := json.Unmarshal(env.Data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Session.ID != "claude-code:dev1:big" {
				t.Fatalf("show --json holds session %+v", got.Session)
			}
			if want := excerptText(tc.prompt[:recallExcerptChars]); got.Session.FirstPrompt != want {
				t.Fatalf("show --json first_prompt holds %q; want the first %d characters as ohya sessions prints them", got.Session.FirstPrompt, recallExcerptChars)
			}
			code, out, errOut = runRecallCLI(t, "show", "--db", db, "claude-code:dev1:big")
			if code != 0 || errOut != "" || !strings.Contains(out, "claude-code:dev1:big") {
				t.Fatalf("show exit %d, stderr %q; want the header of the session", code, errOut)
			}
		})
	}
}

func TestRemoteFallbackNamesTheReplica(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", asJSON), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			db := seedRecallDatabase(t)
			state := pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", "hub.example:443")
			seedFallbackReplica(t, db, replicaDirOfJoinState(state), 72*time.Hour)
			bindJoinState(t, state, "hub_test")
			common := []string{"--remote", "--state", state}
			if asJSON {
				common = append(common, "--json")
			}
			type answer struct {
				name, wantText string
				run            func(stdout, stderr *bytes.Buffer) error
			}
			answers := []answer{
				{"sql", "2", func(stdout, stderr *bytes.Buffer) error {
					args := append(slices.Clone(common), "SELECT count(*) AS n FROM sessions")
					return runSQLWithOpener(args, strings.NewReader(""), stdout, stderr, unreachableRecallBackendOpener)
				}},
				{"search", "refresh token expires", func(stdout, stderr *bytes.Buffer) error {
					return runSearchWithOpener(append(slices.Clone(common), "refresh"), stdout, stderr, unreachableRecallBackendOpener)
				}},
				{"show", "Find primes", func(stdout, stderr *bytes.Buffer) error {
					return runShowWithOpener(append(slices.Clone(common), "claude-code:dev1:sess-1"), stdout, stderr, unreachableRecallBackendOpener)
				}},
				{"sessions", "claude-code:dev1:sess-1", func(stdout, stderr *bytes.Buffer) error {
					return runSessionsWithOpener(slices.Clone(common), stdout, stderr, unreachableRecallBackendOpener)
				}},
			}
			for _, a := range answers {
				t.Run(a.name, func(t *testing.T) {
					var stdout, stderr bytes.Buffer
					if err := a.run(&stdout, &stderr); err != nil {
						t.Fatalf("%s: %v (stdout %q)", a.name, err, stdout.String())
					}
					warning := "warning: hub unreachable; falling back to local read-only replica"
					if got := strings.Count(stderr.String(), warning); got != 1 {
						t.Fatalf("%s prints the fallback warning %d times on stderr; want one line for the whole command (stderr %q)", a.name, got, stderr.String())
					}
					if lines := strings.Count(strings.TrimRight(stderr.String(), "\n"), "\n") + 1; lines != 1 {
						t.Fatalf("%s prints %d lines on stderr; want the one warning line (stderr %q)", a.name, lines, stderr.String())
					}
					if !asJSON {
						if !strings.Contains(stdout.String(), a.wantText) {
							t.Fatalf("%s: the text answer from the replica lacks %q:\n%s", a.name, a.wantText, stdout.String())
						}
						return
					}
					env := decodeEnvelope(t, stdout.String())
					if env.Error != nil {
						t.Fatalf("%s: error = %+v", a.name, env.Error)
					}
					var data map[string]any
					if err := json.Unmarshal(env.Data, &data); err != nil {
						t.Fatal(err)
					}
					if data["source"] != "replica" {
						t.Fatalf("%s: --json data holds source %v from a 3 day old replica; want \"replica\": %s", a.name, data["source"], env.Data)
					}
					age, ok := data["replica_age_seconds"].(float64)
					if !ok || age < 71*3600 || age > 73*3600 {
						t.Fatalf("%s: --json data holds replica_age_seconds %v; want about %d: %s", a.name, data["replica_age_seconds"], 72*3600, env.Data)
					}
				})
			}
		})
	}
}

func TestRecallCommandsNameAReplicaThatCannotBeOpened(t *testing.T) {
	commands := [][]string{
		{"sql", "SELECT 1"},
		{"search", "authentication"},
		{"show", "any"},
		{"sessions"},
	}
	replicas := []struct {
		name, code, hint string
		seed             func(t *testing.T, repDir string)
	}{
		{"a directory without a database file", "replica_not_ready", "run ohya replica enroll and ohya replica sync", func(t *testing.T, repDir string) {
			seedReplicaState(t, repDir, 0)
		}},
		{"a file that is not a database", "replica_open_failed", "run ohya replica sync", seedUnopenableReplica},
	}
	for _, r := range replicas {
		for _, command := range commands {
			t.Run(r.name+"/"+command[0], func(t *testing.T) {
				repDir := t.TempDir()
				r.seed(t, repDir)
				code, out, _ := runRecallCLI(t, append([]string{command[0], "--replica", "--state", repDir, "--json"}, command[1:]...)...)
				if code != 1 {
					t.Fatalf("exit = %d (stdout %q); want 1", code, out)
				}
				env := decodeEnvelope(t, out)
				if env.Error == nil || env.Error.Code != r.code || env.Error.Hint != r.hint {
					t.Fatalf("error = %+v; want %s with its hint for %s", env.Error, r.code, r.name)
				}
			})
		}
	}

	t.Run("the fallback of --remote", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		joinDir := filepath.Join(home, ".ohya", "join")
		repDir := replicaDirOfJoinState(joinDir)
		bindJoinState(t, joinDir, "hub_test")
		target := recallTarget{remote: true, stateDir: joinDir, replicaDir: repDir}
		const query = "SELECT count(*) AS n FROM sessions"
		seedFallbackReplica(t, seedRecallDatabase(t), repDir, 72*time.Hour)
		res, err := recallQueryWithFallback(t.Context(), failingTransportBackend{}, target, query)
		if err != nil || res.Source != "replica" {
			t.Fatalf("the control did not answer from the replica: res=%+v err=%v", res, err)
		}
		if err := os.WriteFile(replica.DBPath(repDir), []byte("not a database"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = recallQueryWithFallback(t.Context(), failingTransportBackend{}, target, query)
		if err == nil {
			t.Fatal("the fallback answered from a replica that is not a database")
		}
		if code, hint := jsonClassOf(err); code != "hub_unreachable" || hint != "check the connection to the hub, then retry" {
			t.Fatalf("the fallback that cannot open the replica reports code %s with hint %q; want the failure of the hub", code, hint)
		}
	})
}

func TestRecallCommandsRefuseRemoteWithReplicaAsAUsageError(t *testing.T) {
	db := seedRecallDatabase(t)
	state := pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", "hub.example:443")
	for _, command := range [][]string{
		{"sql", "SELECT 1"},
		{"search", "needle"},
		{"show", "claude-code:dev1:sess-1"},
		{"sessions"},
	} {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s json=%v", command[0], asJSON), func(t *testing.T) {
				args := []string{command[0], "--remote", "--replica", "--state", state, "--db", db}
				if asJSON {
					args = append(args, "--json")
				}
				code, out, errOut := runRecallCLI(t, append(args, command[1:]...)...)
				if code != 2 {
					t.Fatalf("exit = %d; want 2 like the same conflict in ohya mcp (stdout %q stderr %q)", code, out, errOut)
				}
				if out != "" {
					t.Fatalf("stdout = %q; a usage error prints nothing on stdout, also with --json", out)
				}
				for _, want := range []string{"--remote and --replica cannot be combined", command[0] + " --help"} {
					if !strings.Contains(errOut, want) {
						t.Fatalf("stderr = %q; want it to name %q", errOut, want)
					}
				}
			})
		}
	}
	code, _, errOut := runRecallCLI(t, "mcp", "--remote", "--replica")
	if code != 2 || !strings.Contains(errOut, "--remote and --replica cannot be combined") {
		t.Fatalf("mcp exit %d stderr %q; want the same usage error", code, errOut)
	}
}

func seedSessionWithControlBytes(t *testing.T, db string) {
	t.Helper()
	const esc = "\x1b"
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,branch,model,first_prompt,started_at_ms,last_event_at_ms,event_count)
		VALUES(?,?,?,?,?,?,?,?,?,1763000000000,1763000009000,1)`,
		"claude-code:dev1:s"+esc+"[2Jnative", "claude-code", "dev1", "s"+esc+"[2Jnative",
		"github.com/o/"+esc+"]0;pwn\x07r", "/home/dev/"+esc+"[31mapp", "main"+esc+"[3J", "model"+esc+"]52;x;\x07",
		"Paint "+esc+"[31mthe button"+esc+"[0m red"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO sources(id,device_id,agent,path) VALUES('src-evil','dev1','claude-code','/evil.jsonl')`); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,raw_json,text)
		VALUES(11,?,'src-evil',0,1763000001000,'message','assistant',?,'{}',?)`,
		"claude-code:dev1:s"+esc+"[2Jnative", "Edit"+esc+"[2J", "repaint"+esc+"[2J the screen"); err != nil {
		t.Fatal(err)
	}
}

func assertNoControlBytes(t *testing.T, output string) {
	t.Helper()
	for _, r := range output {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			t.Fatalf("the text report prints a control byte %q from the stored record:\n%q", r, output)
		}
	}
}

func TestShowTextNeutralizesControlBytesOfEveryField(t *testing.T) {
	db := seedRecallDatabase(t)
	seedSessionWithControlBytes(t, db)
	session := "claude-code:dev1:s\x1b[2Jnative"
	code, out, errOut := runRecallCLI(t, "show", "--db", db, "--last", "5", session)
	if code != 0 || errOut != "" {
		t.Fatalf("show exit %d, stderr %q", code, errOut)
	}
	assertNoControlBytes(t, out)
	for _, want := range []string{"s [2Jnative", "/home/dev/ [31mapp", "main [3J", "model ]52;x; ", "Paint  [31mthe button [0m red", "Edit [2J", "repaint [2J the screen"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output lacks %q; the escaped bytes must stay readable:\n%s", want, out)
		}
	}
}

func TestSessionsTextNeutralizesControlBytesOfEveryField(t *testing.T) {
	db := seedRecallDatabase(t)
	seedSessionWithControlBytes(t, db)
	code, out, errOut := runRecallCLI(t, "sessions", "--db", db, "--agent", "claude-code", "--limit", "2")
	if code != 0 || errOut != "" {
		t.Fatalf("sessions exit %d, stderr %q", code, errOut)
	}
	assertNoControlBytes(t, out)
	for _, want := range []string{"Paint  [31mthe button [0m red", "ohya show claude-code:dev1:s [2Jnative"} {
		if !strings.Contains(out, want) {
			t.Fatalf("sessions output lacks %q:\n%s", want, out)
		}
	}
}

func TestSearchTextNeutralizesControlBytesOfEveryField(t *testing.T) {
	db := seedRecallDatabase(t)
	seedSessionWithControlBytes(t, db)
	code, out, errOut := runRecallCLI(t, "search", "--db", db, "repaint")
	if code != 0 || errOut != "" {
		t.Fatalf("search exit %d, stderr %q", code, errOut)
	}
	assertNoControlBytes(t, out)
	for _, want := range []string{"repaint [2J the screen", "ohya show claude-code:dev1:s [2Jnative"} {
		if !strings.Contains(out, want) {
			t.Fatalf("search output lacks %q:\n%s", want, out)
		}
	}
}
