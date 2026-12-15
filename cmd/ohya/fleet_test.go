package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/store"
)

const fleetUntil = "2026-12-09T12:00:00Z"

const (
	fleetNativeLoginDone    = "21111111-1111-4111-8111-0000000000a1"
	fleetNativeLoginBlocked = "21111111-1111-4111-8111-0000000000b1"
	fleetNativeLoginStalled = "21111111-1111-4111-8111-0000000000c1"
	fleetNativeExport       = "21111111-1111-4111-8111-0000000000d1"
	fleetNativeServer       = "21111111-1111-4111-8111-0000000000e1"
	fleetNativeOtherT7      = "21111111-1111-4111-8111-0000000000f1"
	fleetNativeOld          = "21111111-1111-4111-8111-0000000000a2"
	fleetNativeNoColon      = "21111111-1111-4111-8111-0000000000a3"
	fleetNativeTextDone     = "21111111-1111-4111-8111-0000000000a4"

	fleetCodexDone    = "21111111-7111-4111-8111-0000000000b1"
	fleetCodexBlocked = "21111111-7111-4111-8111-0000000000b2"
	fleetCodexProse   = "21111111-7111-4111-8111-0000000000b3"
)

func fleetRunFixture(id, cwd, prompt, start, closeOut, finalText string) string {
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
	if finalText == "" {
		finalText = "run ended"
	}
	records := []string{
		fmt.Sprintf(`{"type":"user",`+head("u1", "")+`,"gitBranch":"main","message":{"role":"user","content":%s},"timestamp":"%s"}`,
			jsonString(prompt), at(0)),
	}
	type call struct {
		minute      int
		name, input string
	}
	calls := []call{{minute: 1, name: "Bash", input: `{"command":"make test"}`}}
	if closeOut != "" {
		calls = append(calls, call{minute: 2, name: store.TaskRunCloseOutTool, input: closeOut})
	}
	parent := "u1"
	for i, call := range calls {
		callID := fmt.Sprintf("call_%s_%d", id[len(id)-6:], i)
		callUUID, resultUUID := fmt.Sprintf("c%d", i), fmt.Sprintf("r%d", i)
		records = append(records,
			fmt.Sprintf(`{"type":"assistant",`+head(callUUID, parent)+`,"apiBlockIndex":0,"message":{"id":"msg_%d","type":"message","role":"assistant","model":"fixture-model-v1","content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}],"usage":{"input_tokens":10,"output_tokens":2}},"timestamp":"%s"}`,
				i, callID, call.name, call.input, at(call.minute)),
			fmt.Sprintf(`{"type":"user",`+head(resultUUID, callUUID)+`,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]},"timestamp":"%s"}`,
				callID, at(call.minute)),
		)
		parent = resultUUID
	}
	records = append(records,
		fmt.Sprintf(`{"type":"assistant",`+head("a99", parent)+`,"apiBlockIndex":0,"message":{"id":"msg_last","type":"message","role":"assistant","model":"fixture-model-v1","content":[{"type":"text","text":%s}],"usage":{"input_tokens":10,"output_tokens":2}},"timestamp":"%s"}`,
			jsonString(finalText), at(3)),
	)
	return strings.Join(records, "\n") + "\n"
}

func fleetCodexRollout(thread, prompt, start, finalText string) string {
	first, err := time.Parse(time.RFC3339, start)
	if err != nil {
		panic(err)
	}
	at := func(seconds int) string {
		return first.Add(time.Duration(seconds) * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	records := []string{
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":"/home/dev/report","git":{"repository_url":"https://github.com/owner/report"}}}`,
			at(0), thread),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":1,"type":"event_msg","payload":{"type":"task_started"}}`, at(0)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":2,"type":"event_msg","payload":{"type":"user_message","message":%s}}`, at(1), jsonString(prompt)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":3,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_1","name":"exec","input":"make test"}}`, at(30)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":4,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_1","output":"ok"}}`, at(60)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":5,"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":%s}]}}`,
			at(120), jsonString(finalText)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":6,"type":"event_msg","payload":{"type":"item_completed"}}`, at(120)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":7,"type":"token_usage_record","payload":{"turn_id":"turn_1"}}`, at(120)),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":8,"type":"event_msg","payload":{"type":"task_complete"}}`, at(120)),
	}
	return strings.Join(records, "\n") + "\n"
}

func fleetCloseOutInput(t *testing.T, taskID, status string, blockers []string, unblockWhen string) string {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"task_id": taskID, "status": status, "summary": "The worker stopped.",
		"files": []string{}, "followups": []string{}, "blockers": blockers, "unblock_when": unblockWhen,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(input)
}

func runFleet(t *testing.T, extra ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cliMain(append([]string{"fleet", "--until", fleetUntil}, extra...), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func decodeFleetJSON(t *testing.T, out string) (fleetReport, map[string]any) {
	t.Helper()
	var env struct {
		SchemaVersion int             `json:"schema_version"`
		Command       string          `json:"command"`
		Data          json.RawMessage `json:"data"`
		Error         *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if env.SchemaVersion != 1 || env.Command != "ohya fleet" || env.Error != nil || len(env.Data) == 0 {
		t.Fatalf("envelope = %s", out)
	}
	var report fleetReport
	if err := json.Unmarshal(env.Data, &report); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(env.Data, &generic); err != nil {
		t.Fatal(err)
	}
	return report, generic
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

type fleetFixture struct {
	dbPath   string
	deviceID string
	projectA string
	projectB string
}

func buildFleetHub(t *testing.T) fleetFixture {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	stateDir := filepath.Join(dir, "state")
	projectA, projectB := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, path := range []string{filepath.Dir(dbPath), stateDir} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const secret = "ghp_16C7e42F292c6912E7710c838347Ae178B4a"
	prompt := func(task, title string) string {
		return fmt.Sprintf("Complete task %s: %s.\nYou work autonomously in a private Git worktree.", task, title)
	}
	const exportPrompt = "Complete task T9: Export the report.\nYou work autonomously in a private Git worktree."
	ingestUsageRoot(t, dbPath, stateDir, "claude-code", map[string]string{
		"login-done.jsonl": fleetRunFixture(fleetNativeLoginDone, projectA, prompt("T7", "Fix the login form"), "2026-12-01T10:00:00Z",
			fleetCloseOutInput(t, "T7", "done", nil, ""), ""),
		"login-blocked.jsonl": fleetRunFixture(fleetNativeLoginBlocked, projectA, prompt("T7", "Fix the login form"), "2026-12-05T10:00:00Z",
			fleetCloseOutInput(t, "T7", "blocked", []string{"An earlier blocker."}, "Earlier condition."), ""),
		"login-stalled.jsonl": fleetRunFixture(fleetNativeLoginStalled, projectA, prompt("T7", "Fix the login form"), "2026-12-08T11:30:00Z", "", ""),
		"export-blocked.jsonl": fleetRunFixture(fleetNativeExport, projectB, prompt("T8", "Ship the export"), "2026-12-07T10:05:00Z",
			fleetCloseOutInput(t, "T8", "blocked", []string{"The Android device is not attached.", "Token " + secret + " is not approved."}, "Attach the device."), ""),
		"server-running.jsonl": fleetRunFixture(fleetNativeServer, projectB, prompt("T9", "Start the server"), "2026-12-09T11:57:00Z", "", ""),
		"other-t7.jsonl": fleetRunFixture(fleetNativeOtherT7, projectB, prompt("T7", "Another task with the same id"), "2026-12-06T09:00:00Z",
			fleetCloseOutInput(t, "T7", "done", nil, ""), ""),
		"old-run.jsonl": fleetRunFixture(fleetNativeOld, projectA, prompt("T10", "Old run"), "2026-11-01T10:00:00Z",
			fleetCloseOutInput(t, "T10", "done", nil, ""), ""),
		"no-colon.jsonl": fleetRunFixture(fleetNativeNoColon, projectA, "Complete task T11 has no colon", "2026-12-08T10:00:00Z", "", ""),
		"text-done.jsonl": fleetRunFixture(fleetNativeTextDone, projectA, prompt("T14", "Paint the button"), "2026-12-03T10:00:00Z", "",
			fleetCloseOutInput(t, "T14", "done", nil, "")),
	})
	ingestUsageRoot(t, dbPath, stateDir, codex.AgentName, map[string]string{
		"rollout-2026-12-02T10-00-00-" + fleetCodexDone + ".jsonl": fleetCodexRollout(fleetCodexDone, exportPrompt, "2026-12-02T10:00:00Z",
			fleetCloseOutInput(t, "T9", "done", nil, "")),
		"rollout-2026-12-06T10-00-00-" + fleetCodexBlocked + ".jsonl": fleetCodexRollout(fleetCodexBlocked, exportPrompt, "2026-12-06T10:00:00Z",
			"The export waits for the device.\n```json\n"+fleetCloseOutInput(t, "T9", "blocked", []string{"The report device is offline."}, "Connect the device.")+"\n```\n"),
		"rollout-2026-12-08T09-00-00-" + fleetCodexProse + ".jsonl": fleetCodexRollout(fleetCodexProse, prompt("T12", "Write the guide"), "2026-12-08T09:00:00Z",
			"The guide is written. I did not return JSON."),
	})

	deviceID, err := device.LoadOrCreate(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	const ms = "strftime('%s', ?) * 1000"
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt,started_at_ms,last_event_at_ms)
		VALUES('companion','claude-code',?, 'ohya-synthetic:login-done', 'Complete task T7: Fix the login form.', `+ms+`, `+ms+`)`,
		deviceID, "2026-12-08T10:00:00Z", "2026-12-08T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	return fleetFixture{dbPath: dbPath, deviceID: deviceID, projectA: projectA, projectB: projectB}
}

func (f fleetFixture) sessionID(nativeSuffix string) string {
	return "claude-code:" + f.deviceID + ":" + nativeSuffix
}

func (f fleetFixture) codexSessionID(thread string) string {
	return "codex:" + f.deviceID + ":" + thread
}

func TestFleetReportGroupsRunsByTaskAndOutcome(t *testing.T) {
	fixture := buildFleetHub(t)
	out, _, code := runFleet(t, "--db", fixture.dbPath, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	report, generic := decodeFleetJSON(t, out)

	if want := []string{"blocked", "done", "in_progress", "no_close_out", "partial", "redactions",
		"runs", "since", "tasks", "unread_runs", "until"}; !slices.Equal(sortedKeys(generic), want) {
		t.Fatalf("data keys = %v, want %v", sortedKeys(generic), want)
	}
	first := generic["tasks"].([]any)[0].(map[string]any)
	if want := []string{"blocked", "blockers", "done", "in_progress", "last_run_at", "last_run_session", "no_close_out",
		"project", "runs", "state", "task", "title", "unblock_when"}; !slices.Equal(sortedKeys(first), want) {
		t.Fatalf("task keys = %v, want %v", sortedKeys(first), want)
	}

	if report.Since != "2026-11-09T12:00:00Z" || report.Until != fleetUntil {
		t.Fatalf("window = %s .. %s", report.Since, report.Until)
	}
	if report.Runs != 11 || report.UnreadRuns != 1 || report.Done != 4 || report.Blocked != 3 ||
		report.NoCloseOut != 2 || report.InProgress != 1 || report.Partial {
		t.Fatalf("totals = runs %d, unread %d, %+v, partial %v", report.Runs, report.UnreadRuns, report.fleetCounts, report.Partial)
	}
	want := []fleetTask{
		{
			Task: "T8", Title: "Ship the export", Project: fixture.projectB, Runs: 1,
			fleetCounts: fleetCounts{Blocked: 1},
			State:       fleetOutcomeBlocked,
			LastRunAt:   "2026-12-07T10:08:00Z", LastRunSession: fixture.sessionID(fleetNativeExport),
			Blockers:    []string{"The Android device is not attached.", "Token [redacted:github-token] is not approved."},
			UnblockWhen: "Attach the device.",
		},
		{
			Task: "T9", Title: "Export the report", Project: "github.com/owner/report", Runs: 2,
			fleetCounts: fleetCounts{Done: 1, Blocked: 1},
			State:       fleetOutcomeBlocked,
			LastRunAt:   "2026-12-06T10:02:00Z", LastRunSession: fixture.codexSessionID(fleetCodexBlocked),
			Blockers:    []string{"The report device is offline."},
			UnblockWhen: "Connect the device.",
		},
		{
			Task: "T7", Title: "Fix the login form", Project: fixture.projectA, Runs: 3,
			fleetCounts: fleetCounts{Done: 1, Blocked: 1, NoCloseOut: 1},
			State:       fleetOutcomeNoCloseOut,
			LastRunAt:   "2026-12-08T11:33:00Z", LastRunSession: fixture.sessionID(fleetNativeLoginStalled),
		},
		{
			Task: "T12", Title: "Write the guide", Project: "github.com/owner/report", Runs: 1,
			fleetCounts: fleetCounts{NoCloseOut: 1},
			State:       fleetOutcomeNoCloseOut,
			LastRunAt:   "2026-12-08T09:02:00Z", LastRunSession: fixture.codexSessionID(fleetCodexProse),
		},
		{
			Task: "T9", Title: "Start the server", Project: fixture.projectB, Runs: 1,
			fleetCounts: fleetCounts{InProgress: 1},
			State:       fleetOutcomeInProgress,
			LastRunAt:   "2026-12-09T12:00:00Z", LastRunSession: fixture.sessionID(fleetNativeServer),
		},
		{
			Task: "T7", Title: "Another task with the same id", Project: fixture.projectB, Runs: 1,
			fleetCounts: fleetCounts{Done: 1},
			State:       fleetOutcomeDone,
			LastRunAt:   "2026-12-06T09:03:00Z", LastRunSession: fixture.sessionID(fleetNativeOtherT7),
		},
		{
			Task: "T14", Title: "Paint the button", Project: fixture.projectA, Runs: 1,
			fleetCounts: fleetCounts{Done: 1},
			State:       fleetOutcomeDone,
			LastRunAt:   "2026-12-03T10:03:00Z", LastRunSession: fixture.sessionID(fleetNativeTextDone),
		},
	}
	got, err := json.Marshal(report.Tasks)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, wantJSON) {
		t.Fatalf("tasks =\n%s\nwant\n%s", got, wantJSON)
	}
	if report.Redactions != 1 {
		t.Fatalf("redactions = %d, want 1", report.Redactions)
	}
	if strings.Contains(out, "ghp_16C7e42F292c6912E7710c838347Ae178B4a") {
		t.Fatalf("JSON prints the secret:\n%s", out)
	}
}

func TestFleetTextPrintsTheReasonOfEachBlockedTask(t *testing.T) {
	fixture := buildFleetHub(t)
	out, _, code := runFleet(t, "--db", fixture.dbPath)
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	for _, want := range []string{
		"ohya fleet  2026-11-09T12:00:00Z .. " + fleetUntil,
		"11 runs of 7 tasks: done 4, blocked 3, no close-out 2, in progress 1",
		"1 runs have a first prompt without a task id and a title",
		"\n  TASK  RUNS  BLOCKED  NO CLOSE-OUT  STATE         LAST RUN UTC      TITLE\n",
		"  T8       1        1             0  blocked       2026-12-07 10:08  Ship the export\n",
		"  T9       2        1             0  blocked       2026-12-06 10:02  Export the report\n",
		"  T7       3        1             1  no close-out  2026-12-08 11:33  Fix the login form\n",
		"  T12      1        0             1  no close-out  2026-12-08 09:02  Write the guide\n",
		"  T9       1        0             0  in progress   2026-12-09 12:00  Start the server\n",
		"  T7       1        0             0  done          2026-12-06 09:03  Another task with the same id\n",
		"  T14      1        0             0  done          2026-12-03 10:03  Paint the button\n",
		"\n    T8 Ship the export\n",
		"    Project       " + fixture.projectB + "\n",
		"    Blockers      The Android device is not attached.\n",
		"                  Token [redacted:github-token] is not approved.\n",
		"    Unblock when  Attach the device.\n",
		"    Read          ohya show --last 8 " + fixture.sessionID(fleetNativeExport) + "\n",
		"\n    T9 Export the report\n",
		"    Project       github.com/owner/report\n",
		"    Blockers      The report device is offline.\n",
		"    Unblock when  Connect the device.\n",
		"    Read          ohya show --last 8 " + fixture.codexSessionID(fleetCodexBlocked) + "\n",
		"  runs that did not finish:\n",
		"    T7       no close-out  2026-12-08 11:33 UTC\n",
		"      ohya show --last 8 " + fixture.sessionID(fleetNativeLoginStalled) + "\n",
		"    T12      no close-out  2026-12-08 09:02 UTC\n",
		"      ohya show --last 8 " + fixture.codexSessionID(fleetCodexProse) + "\n",
		"    T9       in progress   2026-12-09 12:00 UTC\n",
		"; 1 secret-shaped value(s) redacted",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("text report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ghp_16C7e42F292c6912E7710c838347Ae178B4a") || strings.Contains(out, "Old run") ||
		strings.Contains(out, "Earlier blocker") || strings.Contains(out, "An earlier blocker.") {
		t.Fatalf("text report prints a secret, a run outside the window, or the blockers of a run that is not the newest:\n%s", out)
	}
	if strings.Contains(out, "not read") || strings.Contains(out, "Claude Code runs only") {
		t.Fatalf("text report claims that it skips the runs of an agent:\n%s", out)
	}
}

func TestFleetTaskFlagKeepsOneTaskID(t *testing.T) {
	fixture := buildFleetHub(t)
	out, _, code := runFleet(t, "--db", fixture.dbPath, "--task", "T7", "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	report, _ := decodeFleetJSON(t, out)
	if report.Runs != 4 || len(report.Tasks) != 2 || report.Done != 2 || report.Blocked != 1 || report.NoCloseOut != 1 || report.UnreadRuns != 0 {
		t.Fatalf("--task T7 report = runs %d, unread %d, %+v, tasks %d", report.Runs, report.UnreadRuns, report.fleetCounts, len(report.Tasks))
	}
	out, _, code = runFleet(t, "--db", fixture.dbPath, "--task", "T9", "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	if report, _ := decodeFleetJSON(t, out); report.Runs != 3 || len(report.Tasks) != 2 || report.Done != 1 || report.Blocked != 1 || report.InProgress != 1 {
		t.Fatalf("--task T9 report = runs %d, %+v, tasks %d", report.Runs, report.fleetCounts, len(report.Tasks))
	}
	out, _, code = runFleet(t, "--db", fixture.dbPath, "--task", "T1", "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	if report, _ := decodeFleetJSON(t, out); report.Runs != 0 || len(report.Tasks) != 0 {
		t.Fatalf("--task T1 matched a task by the start of its id: %+v", report)
	}
}

func TestFleetCountsARunThatDiffersFromTheSyntheticPrefixInCaseOnly(t *testing.T) {
	fixture := buildFleetHub(t)
	hub, err := store.Open(t.Context(), fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	const ms = "strftime('%s', ?) * 1000"
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms)
		VALUES('cased','claude-code',?, 'OHYA-Synthetic:login-done', ?, 'Complete task T7: Fix the login form.', `+ms+`, `+ms+`)`,
		fixture.deviceID, fixture.projectA, "2026-12-08T10:00:00Z", "2026-12-08T10:00:00Z"); err != nil {
		t.Fatal(err)
	}

	out, _, code := runFleet(t, "--db", fixture.dbPath, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	report, _ := decodeFleetJSON(t, out)
	if report.Runs != 12 || report.NoCloseOut != 3 {
		t.Fatalf("totals = runs %d, %+v; want 12 runs with 3 without a close-out: a native ID that differs from the companion prefix in case belongs to a real session", report.Runs, report.fleetCounts)
	}
	var login *fleetTask
	for i := range report.Tasks {
		if report.Tasks[i].Task == "T7" && report.Tasks[i].Project == fixture.projectA {
			login = &report.Tasks[i]
		}
	}
	if login == nil || login.Runs != 4 || login.NoCloseOut != 2 {
		t.Fatalf("the login task = %+v; want 4 runs with 2 without a close-out", login)
	}
}

func TestFleetOnAnEmptyHub(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()

	out, _, code := runFleet(t, "--db", dbPath, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	report, generic := decodeFleetJSON(t, out)
	if report.Runs != 0 || report.Tasks == nil {
		t.Fatalf("empty report = %+v", report)
	}
	if _, ok := generic["tasks"].([]any); !ok {
		t.Fatalf("tasks is not a list in %s", out)
	}
	text, _, code := runFleet(t, "--db", dbPath)
	if code != 0 || !strings.Contains(text, "no task runs found in the window") {
		t.Fatalf("exit %d, text:\n%s", code, text)
	}
}

func TestFleetMarksAWindowTruncatedAtTheRunLimit(t *testing.T) {
	fixture := buildFleetHub(t)
	hub, err := store.Open(t.Context(), fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	tx, err := hub.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	statement, err := tx.Prepare(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms)
		VALUES(?,'claude-code',?,?,'/bulk','Complete task T999: Bulk run.',?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	for i := range fleetMaxRuns {
		if _, err := statement.Exec(fmt.Sprintf("bulk-%05d", i), fixture.deviceID, fmt.Sprintf("bulk-native-%05d", i), last, last); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	out, _, code := runFleet(t, "--db", fixture.dbPath, "--json")
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	report, generic := decodeFleetJSON(t, out)
	if !report.Partial || !slices.Equal(report.Notes, []string{"runs truncated at 5000; narrow the window with --since"}) {
		t.Fatalf("partial = %v, notes = %v, json notes = %v", report.Partial, report.Notes, generic["notes"])
	}
	const bulkRuns = fleetMaxRuns - 11
	if report.Runs != fleetMaxRuns || report.NoCloseOut != bulkRuns+2 {
		t.Fatalf("runs = %d, no close-out = %d; want %d and %d", report.Runs, report.NoCloseOut, fleetMaxRuns, bulkRuns+2)
	}
	var bulk *fleetTask
	for i := range report.Tasks {
		if report.Tasks[i].Task == "T999" {
			bulk = &report.Tasks[i]
		}
	}
	if bulk == nil || bulk.Runs != bulkRuns || bulk.NoCloseOut != bulkRuns || bulk.State != fleetOutcomeNoCloseOut {
		t.Fatalf("bulk task = %+v; want %d runs with no close-out", bulk, bulkRuns)
	}
	text, _, code := runFleet(t, "--db", fixture.dbPath)
	if code != 0 || !strings.Contains(text, "Partial report: runs truncated at 5000; narrow the window with --since") {
		t.Fatalf("exit %d, text:\n%s", code, text)
	}
}

func TestFleetFailures(t *testing.T) {
	fixture := buildFleetHub(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"bad window", []string{"--db", fixture.dbPath, "--since", "soon"}, "--since"},
		{"day count above the bound", []string{"--db", fixture.dbPath, "--since", "106752d"}, "--since"},
		{"zero deadline", []string{"--db", fixture.dbPath, "--deadline", "0s"}, "--deadline must be positive"},
		{"extra argument", []string{"--db", fixture.dbPath, "T7"}, "unexpected argument"},
	} {
		out, stderr, code := runFleet(t, tc.args...)
		if code != 2 || out != "" || !strings.Contains(stderr, tc.want) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want 2 and %q", tc.name, code, out, stderr, tc.want)
		}
	}

	_, stderr, code := runFleet(t, "--db", fixture.dbPath, "--deadline", "1ns")
	if code != 1 || !strings.Contains(stderr, "read task runs: context deadline exceeded") {
		t.Fatalf("deadline: exit %d, stderr %q", code, stderr)
	}
	out, _, code := runFleet(t, "--db", fixture.dbPath, "--deadline", "1ns", "--json")
	var env struct {
		Data  any `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if code != 1 || json.Unmarshal([]byte(out), &env) != nil || env.Data != nil || env.Error.Code != "internal_error" {
		t.Fatalf("deadline with --json: exit %d, stdout %s", code, out)
	}

	missing := filepath.Join(t.TempDir(), "hub.db")
	var missingEnv struct {
		Data  any `json:"data"`
		Error struct {
			Code string `json:"code"`
			Hint string `json:"hint"`
		} `json:"error"`
	}
	out, _, code = runFleet(t, "--db", missing, "--json")
	if code != 1 || json.Unmarshal([]byte(out), &missingEnv) != nil || missingEnv.Data != nil ||
		missingEnv.Error.Code != "database_open_failed" ||
		missingEnv.Error.Hint != "run ohya setup to start capturing sessions on this machine" {
		t.Fatalf("missing database with --json: exit %d, stdout %s", code, out)
	}
	_, stderr, code = runFleet(t, "--db", missing)
	if code != 1 || !strings.Contains(stderr, "ohya setup") {
		t.Fatalf("missing database: exit %d, stderr %q", code, stderr)
	}
}

func TestTaskRunOutcome(t *testing.T) {
	const until = 1_000_000_000_000
	day := int64(24 * time.Hour / time.Millisecond)
	for _, tc := range []struct {
		name     string
		closeOut fleetCloseOut
		found    bool
		lastMS   int64
		want     string
	}{
		{"close-out with status done", fleetCloseOut{Status: "done"}, true, until - day, fleetOutcomeDone},
		{"close-out with status blocked", fleetCloseOut{Status: "blocked"}, true, until - day, fleetOutcomeBlocked},
		{"no close-out 10 minutes before the end", fleetCloseOut{}, false, until - fleetActiveMS, fleetOutcomeNoCloseOut},
		{"no close-out 9 minutes before the end", fleetCloseOut{}, false, until - fleetActiveMS + 1, fleetOutcomeInProgress},
		{"a close-out 9 minutes before the end", fleetCloseOut{Status: "done"}, true, until - fleetActiveMS + 1, fleetOutcomeDone},
	} {
		if got := taskRunOutcome(tc.closeOut, tc.found, tc.lastMS, until); got != tc.want {
			t.Fatalf("%s: outcome = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTaskRunTitle(t *testing.T) {
	for _, tc := range []struct {
		prompt      string
		task, title string
		wantOK      bool
	}{
		{"Complete task T7: Ship the export.\nYou work autonomously.", "T7", "Ship the export", true},
		{"Complete task M3-R1-01: Add Exa v1.2. Finish the policy.\nMore.", "M3-R1-01", "Add Exa v1.2. Finish the policy", true},
		{"Complete task T001: first.\n", "T001", "first", true},
		{"Complete task T7: Fix\tthe  login.\n", "T7", "Fix the  login", true},
		{"Complete task T7 without a colon", "", "", false},
		{"Plan execution for Looper. T7: x", "", "", false},
	} {
		task, title, ok := taskRunTitle(tc.prompt)
		if task != tc.task || title != tc.title || ok != tc.wantOK {
			t.Fatalf("taskRunTitle(%q) = %q, %q, %v; want %q, %q, %v", tc.prompt, task, title, ok, tc.task, tc.title, tc.wantOK)
		}
	}
}

func openFleetResultHub(t *testing.T) *store.DB {
	t.Helper()
	hub, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	return hub
}

func fleetResultFromEvent(t *testing.T, hub *store.DB, tool, metadata, text string) string {
	t.Helper()
	var result sql.NullString
	if err := hub.Writer().QueryRow(`SELECT `+store.TaskRunResultSQL+` FROM (SELECT ? AS tool_name, ? AS metadata, ? AS text) e`, tool, metadata, text).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result.String
}

func TestTaskRunResultObject(t *testing.T) {
	hub := openFleetResultHub(t)
	const object = `{"task_id":"T7","status":"done"}`
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"one object", object, object},
		{"one object with space around", "\n \u00a0" + object + " \n", object},
		{"one json fence in prose", "The result:\n\u00a0```JSON\n" + object + "\n```\nDone.", object},
		{"one plain fence in prose", "Result follows.\n```\n  " + object + "\n```\nThanks.", object},
		{"prose", "The task is complete.", ""},
		{"empty text", "  \n", ""},
		{"two fences", "```json\n" + object + "\n```\nand\n```json\n" + object + "\n```", ""},
		{"a fence left open", "```json\n" + object, ""},
		{"a fence in another language", "```python\n" + object + "\n```", ""},
		{"a fence with text", "```json\nprint(1)\n```", ""},
		{"a broken fence", "```json\n" + object + "\n```python\n```", ""},
		{"an array", "[1,2]", ""},
		{"null", "null", ""},
		{"a number", "42", ""},
		{"a broken object", `{"status":"done"`, ""},
	} {
		result := fleetResultFromEvent(t, hub, "", "{}", tc.text)
		var got map[string]json.RawMessage
		if json.Unmarshal([]byte(result), &got) != nil || got == nil {
			if tc.want != "" {
				t.Fatalf("%s: object = %q, want %q", tc.name, result, tc.want)
			}
			continue
		}
		if strings.TrimSpace(result) != tc.want {
			t.Fatalf("%s: object = %q, want %q", tc.name, result, tc.want)
		}
	}
}

func TestFleetCloseOutReadsTheCallOrTheFinalText(t *testing.T) {
	hub := openFleetResultHub(t)
	const blocked = `{"task_id":"T7","status":"blocked","summary":"A device is missing.","files":[],"blockers":["Attach the device."],"unblock_when":"The device is on.","followups":[]}`
	meta := func(blocks string) string {
		return `{"blocks":[` + blocks + `]}`
	}
	want := fleetCloseOut{Status: "blocked", Blockers: []string{"Attach the device."}, UnblockWhen: "The device is on."}
	for _, tc := range []struct {
		name     string
		tool     string
		metadata string
		text     string
		want     fleetCloseOut
		wantOK   bool
	}{
		{"no record", "", "", "", fleetCloseOut{}, false},
		{"call after a text block", store.TaskRunCloseOutTool,
			meta(`{"type":"text","text":"done"},{"type":"tool_use","name":"StructuredOutput","input":` + blocked + `}`), "StructuredOutput " + blocked, want, true},
		{"two calls", store.TaskRunCloseOutTool,
			meta(`{"type":"tool_use","name":"StructuredOutput","input":{"status":"done"}},{"type":"tool_use","name":"StructuredOutput","input":` + blocked + `}`), "", want, true},
		{"call without input", store.TaskRunCloseOutTool, meta(`{"type":"tool_use","name":"StructuredOutput"}`), "", fleetCloseOut{}, false},
		{"call mixed with other values", store.TaskRunCloseOutTool,
			meta(`{"name":"StructuredOutput","input":` + blocked + `},"ignored",{"name":"StructuredOutput","input":null}`), "", want, true},
		{"empty metadata", store.TaskRunCloseOutTool, "{}", blocked, fleetCloseOut{}, false},
		{"final text", "", "{}", blocked, want, true},
		{"final text in prose", "", "{}", "Blocked for now.\n```json\n" + blocked + "\n```\n", want, true},
		{"final text is prose", "", "{}", "The task is complete.", fleetCloseOut{}, false},
		{"final text with an unknown status", "", "{}", `{"task_id":"T7","status":"failed","blockers":[]}`, fleetCloseOut{}, false},
		{"final text without a status", "", "{}", `{"result":"done"}`, fleetCloseOut{}, false},
		{"final text with blockers of another type", "", "{}", `{"status":"blocked","blockers":"a device"}`, fleetCloseOut{}, false},
		{"final text with a number as status", "", "{}", `{"status":1}`, fleetCloseOut{}, false},
		{"a call with an unknown status", store.TaskRunCloseOutTool,
			meta(`{"type":"tool_use","name":"StructuredOutput","input":{"status":"paused"}}`), "", fleetCloseOut{}, false},
	} {
		got, ok := fleetCloseOutOf(fleetResultFromEvent(t, hub, tc.tool, tc.metadata, tc.text))
		if ok != tc.wantOK || got.Status != tc.want.Status || !slices.Equal(got.Blockers, tc.want.Blockers) || got.UnblockWhen != tc.want.UnblockWhen {
			t.Fatalf("%s: close-out = %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestFleetKeepsWorkspacesApart(t *testing.T) {
	fixture := buildFleetHub(t)
	hub, err := store.Open(t.Context(), fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	for native, cwd := range map[string]string{
		fleetNativeLoginDone:    "/a/runtime/worktrees/task-1",
		fleetNativeLoginBlocked: "/a/runtime/worktrees/task-2",
		fleetNativeLoginStalled: "/a/runtime/worktrees/resume-3",
		fleetNativeOtherT7:      "/b/runtime/worktrees/task-1",
	} {
		if _, err := hub.Writer().Exec(`UPDATE sessions SET repo = 'github.com/owner/same', cwd = ?, first_prompt = 'Complete task T7: Fix the login form.' WHERE id = ?`, cwd, fixture.sessionID(native)); err != nil {
			t.Fatal(err)
		}
	}
	out, errText, code := runFleet(t, "--db", fixture.dbPath, "--task", "T7", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errText)
	}
	report, _ := decodeFleetJSON(t, out)
	if len(report.Tasks) != 2 || report.Tasks[0].Project != "/a" || report.Tasks[0].Runs != 3 || report.Tasks[1].Project != "/b" || report.Tasks[1].Runs != 1 {
		t.Fatalf("separate workspaces = %+v", report.Tasks)
	}
}

func TestFleetTextNeutralizesControlBytesOfStoredFields(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	stateDir := filepath.Join(dir, "state")
	for _, path := range []string{filepath.Dir(dbPath), stateDir} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const blockedPrompt = "Complete task T8: Ship the export.\nYou work autonomously in a private Git worktree."
	ingestUsageRoot(t, dbPath, stateDir, "claude-code", map[string]string{
		"export-blocked.jsonl": fleetRunFixture(fleetNativeExport, "/home/dev/\x1b[2Jexport", blockedPrompt, "2026-12-07T10:05:00Z",
			fleetCloseOutInput(t, "T8", "blocked", []string{"The Android device is not attached."}, "Attach the device."), ""),
	})
	hub, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, "2026-12-08T11:30:00Z")
	if err != nil {
		t.Fatal(err)
	}
	_, err = hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt,started_at_ms,last_event_at_ms,event_count)
		VALUES(?,?,?,?,?,?,?,0)`,
		"claude-code:dev1:run\x1b[2J1", "claude-code", "dev1", "run\x1b[2J1",
		"Complete task \x1b[2J\x1b[31mevil\x1b[0m: Paint the button.\nYou work autonomously.", at.UnixMilli(), at.UnixMilli()+60000)
	hub.Close()
	if err != nil {
		t.Fatal(err)
	}

	out, _, code := runFleet(t, "--db", dbPath)
	if code != 0 {
		t.Fatalf("exit %d, stdout:\n%s", code, out)
	}
	assertNoControlBytes(t, out)
	for _, want := range []string{
		"Project       /home/dev/ [2Jexport\n",
		"Paint the button\n",
		"[2J [31mevil [0m no close-out  2026-12-08 11:31 UTC\n",
		"ohya show --last 8 claude-code:dev1:run [2J1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("fleet text lacks %q; the stored bytes must stay readable:\n%s", want, out)
		}
	}
	jout, _, code := runFleet(t, "--db", dbPath, "--json")
	if code != 0 || !strings.Contains(jout, `\u001b[2J`) {
		t.Fatalf("exit %d; the JSON report keeps the stored bytes, escaped by the encoder:\n%s", code, jout)
	}
}
