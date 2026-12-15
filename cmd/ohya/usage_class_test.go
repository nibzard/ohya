package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/store"
)

func usageSessionFixture(id, cwd, prompt, start string, calls int) string {
	first, err := time.Parse(time.RFC3339, start)
	if err != nil {
		panic(err)
	}
	at := func(minutes int) string {
		return first.Add(time.Duration(minutes) * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	head := func(recordID, parent string) string {
		return claudeFixtureHead(recordID, parent, cwd, id)
	}
	records := []string{
		fmt.Sprintf(`{"type":"user",`+head("u1", "")+`,"gitBranch":"main","message":{"role":"user","content":%s},"timestamp":"%s"}`,
			jsonString(prompt), at(0)),
		fmt.Sprintf(`{"type":"attachment",`+head("a0", "u1")+`,"attachment":{"type":"prompt_snapshot","snapshot":{"tools":[{"name":"mcp__ohya__sql"},{"name":"mcp__ohya__annotate"}]}},"timestamp":"%s"}`,
			at(0)),
	}
	parent := "a0"
	for i := range calls {
		callID := fmt.Sprintf("call_%s_%d", id[len(id)-6:], i)
		callUUID, resultUUID := fmt.Sprintf("c%d", i), fmt.Sprintf("r%d", i)
		minute := 1 + 2*i
		records = append(records,
			fmt.Sprintf(`{"type":"assistant",`+head(callUUID, parent)+`,"apiBlockIndex":0,"message":{"id":"msg_%d","type":"message","role":"assistant","model":"fixture-model-v1","content":[{"type":"tool_use","id":%q,"name":"mcp__ohya__sql","input":{"query":"SELECT count(*) FROM sessions"}}],"usage":{"input_tokens":10,"output_tokens":2}},"timestamp":"%s"}`,
				i, callID, at(minute)),
			fmt.Sprintf(`{"type":"user",`+head(resultUUID, callUUID)+`,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%s}]},"timestamp":"%s"}`,
				callID, jsonString(usageOKResult), at(minute+1)),
		)
		parent = resultUUID
	}
	records = append(records,
		fmt.Sprintf(`{"type":"assistant",`+head("a99", parent)+`,"apiBlockIndex":0,"message":{"id":"msg_last","type":"message","role":"assistant","model":"fixture-model-v1","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":10,"output_tokens":2}},"timestamp":"%s"}`,
			at(3)),
	)
	return strings.Join(records, "\n") + "\n"
}

func claudeFixtureHead(recordID, parent, cwd, id string) string {
	if parent == "" {
		parent = "null"
	} else {
		parent = jsonString(parent)
	}
	return fmt.Sprintf(`"uuid":%s,"parentUuid":%s,"isSidechain":false,"userType":"external","cwd":%s,"sessionId":%q,"version":"2.1.280"`,
		jsonString(recordID), parent, jsonString(cwd), id)
}

func TestUsageSessionClass(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		want   string
	}{
		{"", usageClassOther},
		{"fix the login bug", usageClassShortPrompt},
		{strings.Repeat("é", usageShortPromptChars), usageClassShortPrompt},
		{strings.Repeat("é", usageShortPromptChars+1), usageClassOther},
		{"Complete task T7: ship it.", usageClassLooperTask},
		{"Plan execution for Looper. " + strings.Repeat("x", 300), usageClassOther},
	} {
		if got := usageSessionClass(tc.prompt); got != tc.want {
			t.Fatalf("usageSessionClass(%q) = %q, want %q", tc.prompt, got, tc.want)
		}
	}
}

func TestUsageTriggerClass(t *testing.T) {
	const day = int64(24 * time.Hour / time.Millisecond)
	earlier := usageSession{ID: "p", Agent: "claude-code", StartedAtMS: 9 * day, LastEventMS: 10 * day}
	sameStart := earlier.LastEventMS + time.Hour.Milliseconds()
	for _, tc := range []struct {
		name     string
		session  usageSession
		previous usageSession
		want     string
	}{
		{"no earlier session", usageSession{}, usageSession{}, usageTriggerFirst},
		{"same device and agent one hour later", usageSession{Agent: "claude-code", StartedAtMS: sameStart}, earlier, usageTriggerNone},
		{"a gap of 7 days", usageSession{Agent: "claude-code", StartedAtMS: earlier.LastEventMS + 7*day}, earlier, usageTriggerHit},
		{"one hour short of 7 days", usageSession{Agent: "claude-code", StartedAtMS: earlier.LastEventMS + 7*day - time.Hour.Milliseconds()}, earlier, usageTriggerNone},
		{"another agent", usageSession{Agent: "codex", StartedAtMS: sameStart}, earlier, usageTriggerHit},
		{"unknown start times", usageSession{Agent: "claude-code"}, usageSession{ID: "p", Agent: "claude-code"}, usageTriggerNone},
	} {
		if got := usageTriggerClass(tc.session, tc.previous); got != tc.want {
			t.Fatalf("%s: usageTriggerClass = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUsageReportSessionClasses(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	deviceOne := filepath.Join(dir, "state-one")
	deviceTwo := filepath.Join(dir, "state-two")
	for _, path := range []string{filepath.Dir(dbPath), deviceOne, deviceTwo} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const projectA, projectB = "/proj/a", "/proj/b"
	longPrompt := strings.Repeat("x", usageShortPromptChars+1)
	ingestUsageRoot(t, dbPath, deviceOne, "claude-code", map[string]string{
		"a-first.jsonl":        usageSessionFixture("21111111-1111-4111-8111-00000000000a", projectA, "fix the login bug", "2026-11-01T10:00:00Z", 1),
		"b-second.jsonl":       usageSessionFixture("21111111-1111-4111-8111-00000000000b", projectA, "continue the login fix", "2026-11-01T11:00:00Z", 0),
		"e-after-codex.jsonl":  usageSessionFixture("21111111-1111-4111-8111-00000000000e", projectA, "also the tokens", "2026-11-02T12:00:00Z", 0),
		"d-looper-task.jsonl":  usageSessionFixture("21111111-1111-4111-8111-00000000000d", projectB, "Complete task T7: ship the login fix.", "2026-11-04T10:00:00Z", 1),
		"f-long-prompt.jsonl":  usageSessionFixture("21111111-1111-4111-8111-00000000000f", projectB, longPrompt, "2026-11-05T10:00:00Z", 0),
		"h-new-project.jsonl":  usageSessionFixture("21111111-1111-4111-8111-00000000000h", projectB, "long pause", "2026-11-12T10:00:00Z", 0),
		"i-after-a-week.jsonl": usageSessionFixture("21111111-1111-4111-8111-00000000000i", projectA, "after a week off", "2026-11-12T12:00:00Z", 0),
	})
	ingestUsageRoot(t, dbPath, deviceTwo, "claude-code", map[string]string{
		"c-other-device.jsonl": usageSessionFixture("21111111-1111-4111-8111-00000000000c", projectA, "and now the logout", "2026-11-03T10:00:00Z", 0),
		"c2-same-device.jsonl": usageSessionFixture("21111111-1111-4111-8111-00000000002c", projectA, "still the logout", "2026-11-03T11:00:00Z", 1),
	})

	deviceID, err := device.LoadOrCreate(deviceOne)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	codexStart := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count)
		VALUES('codex-session','codex',?,'codex-native',?,'check memory',?,?,4)`,
		deviceID, projectA, codexStart, codexStart+60000); err != nil {
		hub.Close()
		t.Fatal(err)
	}
	hub.Close()

	stdout, _, code := runUsage(t, dbPath, deviceOne, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, stdout)
	}
	report := decodeUsageJSON(t, stdout)
	if report.Partial {
		t.Fatalf("unexpected partial report: %+v", report.Notes)
	}
	if got := report.Transcript.ToolsAvailable.AvailableSessions; got != 9 {
		t.Fatalf("available sessions = %d, want the 9 seeded Claude Code sessions", got)
	}
	wantClasses := []usageClassCount{
		{Class: usageClassShortPrompt, Sessions: 7, Called: 2},
		{Class: usageClassLooperTask, Sessions: 1, Called: 1},
		{Class: usageClassOther, Sessions: 1, Called: 0},
	}
	if got := report.Transcript.BySessionClass; !slices.Equal(got, wantClasses) {
		t.Fatalf("by_session_class = %+v, want %+v", got, wantClasses)
	}
	wantTriggers := []usageClassCount{
		{Class: usageTriggerFirst, Sessions: 2, Called: 1},
		{Class: usageTriggerHit, Sessions: 2, Called: 0},
		{Class: usageTriggerNone, Sessions: 3, Called: 1},
	}
	if got := report.Transcript.ByTriggerClass; !slices.Equal(got, wantTriggers) {
		t.Fatalf("by_trigger_class = %+v, want %+v: a is first on /proj/a, b follows it on the same device, e follows a codex session, c stays on the same agent on another device, c2 follows c, i returns after 9 days, and h is first on /proj/b because a looper run and a long prompt are not a short-prompt session", got, wantTriggers)
	}

	text, _, code := runUsage(t, dbPath, deviceOne)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"sessions with the tools, by class of first prompt:",
		"short_prompt", "looper_task_run", "28.6%",
		"short-prompt sessions by what came before them on the project:",
		"first_on_project", "no_trigger", "50.0%",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "fix the login bug") || strings.Contains(text, longPrompt) {
		t.Fatalf("text report prints a first prompt:\n%s", text)
	}
}

func TestUsageTextOmitsClassTablesWithoutSessionEvidence(t *testing.T) {
	report := &usageReport{Transcript: usageTranscript{
		ToolsAvailable: usageAvailability{Agent: usageClaudeAgent, AvailableSessions: 3},
	}}
	var out strings.Builder
	renderUsageText(&out, report, t.TempDir())
	if !strings.Contains(out.String(), "3 sessions, 0 with no call") {
		t.Fatalf("text report lacks the availability line:\n%s", out.String())
	}
	if strings.Contains(out.String(), "by class of first prompt") {
		t.Fatalf("text report prints a class table without session evidence:\n%s", out.String())
	}
}

func TestUsageReportSessionClassesOnAnEmptyHub(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()

	stdout, _, code := runUsage(t, dbPath, dir, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, stdout)
	}
	report := decodeUsageJSON(t, stdout)
	if len(report.Transcript.BySessionClass) != len(usageSessionClasses) ||
		len(report.Transcript.ByTriggerClass) != len(usageTriggerClasses) {
		t.Fatalf("class tables = %+v and %+v, want one row per class", report.Transcript.BySessionClass, report.Transcript.ByTriggerClass)
	}
	for _, row := range append(report.Transcript.BySessionClass, report.Transcript.ByTriggerClass...) {
		if row.Sessions != 0 || row.Called != 0 {
			t.Fatalf("class row = %+v, want zeros on an empty hub", row)
		}
	}
	text, _, code := runUsage(t, dbPath, dir)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(text, "by class of first prompt") {
		t.Fatalf("text report prints a class table for a hub without available sessions:\n%s", text)
	}
}

func TestUsageOmitClassesWhenCallEvidenceIsCapped(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")
	ingestUsageRoot(t, db, dir, "claude-code", map[string]string{
		"a.jsonl": usageSessionFixture("21111111-1111-4111-8111-00000000000a", "/proj/a", "first", "2026-11-03T10:00:00Z", 1),
		"b.jsonl": usageSessionFixture("21111111-1111-4111-8111-00000000000b", "/proj/b", "second", "2026-11-03T11:00:00Z", 1),
	})
	end := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC).UnixMilli()
	window := usageWindow{SinceMS: end - 5*86400000, UntilMS: end}
	report, _, err := collectUsageReport(t.Context(), db, dir, window, usageLimits{MaxCalls: 1, MaxSessions: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Partial || report.Transcript.ToolsAvailable.AvailableSessions != 2 ||
		len(report.Transcript.BySessionClass) != 0 || len(report.Transcript.ByTriggerClass) != 0 {
		t.Fatalf("capped usage report = %+v", report)
	}
}

func TestUsageSessionStartsKeepASessionThatDiffersFromTheSyntheticPrefixInCaseOnly(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	hub, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	start := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC).UnixMilli()
	const casedID = "claude-code:dev1:OHYA-Synthetic:real"
	const companionID = "claude-code:dev1:ohya-synthetic:real"
	for _, row := range []struct{ id, native string }{{casedID, "OHYA-Synthetic:real"}, {companionID, "ohya-synthetic:real"}} {
		if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count)
			VALUES(?, 'claude-code', 'dev1', ?, '/proj/a', 'fix the login bug', ?, ?, 0)`, row.id, row.native, start, start); err != nil {
			t.Fatalf("seed %s: %v", row.id, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	starts, err := collectSessionStarts(context.Background(), readers)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, session := range starts {
		ids = append(ids, session.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{casedID}) {
		t.Fatalf("session starts = %v, want only %s: a native ID that differs from the companion prefix in case belongs to a real session", ids, casedID)
	}
}
