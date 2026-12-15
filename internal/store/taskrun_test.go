package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"
)

type taskRunEvent struct {
	timeMS int64
	tool   string
	text   string
	role   string
}

func taskRun(tool string) taskRunEvent { return taskRunEvent{tool: tool} }

func taskRunUserText(text string) taskRunEvent {
	return taskRunEvent{text: text, role: "user"}
}

var taskRunNextID int64 = 1000

func seedTaskRun(t *testing.T, hub *DB, nativeID string, events ...taskRunEvent) []int64 {
	t.Helper()
	id := SessionID(deviceHex, "claude-code", nativeID)
	source := "task-run-source-" + nativeID
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id) VALUES(?, 'claude-code', ?, ?)`,
		id, deviceHex, nativeID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO sources(id,device_id,agent,path) VALUES(?, ?, 'claude-code', ?)`,
		source, deviceHex, source+".jsonl"); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, len(events))
	for i, event := range events {
		timeMS := event.timeMS
		role := event.role
		if timeMS == 0 {
			timeMS = int64(i) + 1
		}
		if role == "" {
			role = "assistant"
		}
		taskRunNextID++
		ids[i] = taskRunNextID
		if _, err := hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,text,raw_json)
			VALUES(?,?,?, ?,?, 'assistant', ?, ?, ?, '{}')`,
			ids[i], id, source, i, timeMS, role, nullString(event.tool), nullString(event.text)); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func taskRunCloseOutIDs(t *testing.T, hub *DB) map[string]sql.NullInt64 {
	t.Helper()
	rows, err := hub.Writer().Query(`SELECT s.native_id, e.id FROM sessions s ` + TaskRunCloseOutJoin + ` ORDER BY s.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]sql.NullInt64{}
	for rows.Next() {
		var native string
		var id sql.NullInt64
		if err := rows.Scan(&native, &id); err != nil {
			t.Fatal(err)
		}
		got[native] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTaskRunCloseOutJoinFindsTheNewestCloseOutInTheTail(t *testing.T) {
	hub := ingestHub(t)
	bash, edit := taskRun("Bash"), taskRun("Edit")
	closeOut := taskRun(TaskRunCloseOutTool)
	text := taskRunEvent{text: `{"task_id":"T7","status":"done"}`}
	var nearEnd, pastLimit []taskRunEvent
	for range 5 {
		nearEnd = append(nearEnd, bash)
	}
	for range 12 {
		pastLimit = append(pastLimit, bash)
	}

	done := seedTaskRun(t, hub, "run-done", bash, closeOut, edit, bash)
	seedTaskRun(t, hub, "run-none", bash, edit)
	twice := seedTaskRun(t, hub, "run-twice", closeOut, bash, closeOut)
	sameTime := seedTaskRun(t, hub, "run-same-time",
		taskRunEvent{timeMS: 5, tool: "Bash"},
		taskRunEvent{timeMS: 5, tool: TaskRunCloseOutTool},
		taskRunEvent{timeMS: 5, tool: TaskRunCloseOutTool})
	near := seedTaskRun(t, hub, "run-near-end", append([]taskRunEvent{closeOut}, nearEnd...)...)
	seedTaskRun(t, hub, "run-past-limit", append([]taskRunEvent{closeOut}, pastLimit...)...)
	byText := seedTaskRun(t, hub, "run-text", bash, text, bash)
	seedTaskRun(t, hub, "run-text-past-limit", append([]taskRunEvent{text}, pastLimit...)...)
	seedTaskRun(t, hub, "run-empty-text", bash, taskRunEvent{}, edit)
	seedTaskRun(t, hub, "run-tool-text", bash, taskRunEvent{tool: "Bash", text: `{"status":"done"}`})
	seedTaskRun(t, hub, "run-user-text", bash, taskRunUserText(`{"task_id":"T7","status":"done"}`))
	both := seedTaskRun(t, hub, "run-call-and-text", closeOut, bash, text)

	got := taskRunCloseOutIDs(t, hub)
	want := map[string]sql.NullInt64{
		"run-done":            {Int64: done[1], Valid: true},
		"run-none":            {},
		"run-twice":           {Int64: twice[2], Valid: true},
		"run-same-time":       {Int64: sameTime[2], Valid: true},
		"run-near-end":        {Int64: near[0], Valid: true},
		"run-past-limit":      {},
		"run-text":            {Int64: byText[1], Valid: true},
		"run-text-past-limit": {},
		"run-empty-text":      {},
		"run-tool-text":       {},
		"run-user-text":       {},
		"run-call-and-text":   {Int64: both[0], Valid: true},
	}
	for native, id := range want {
		if got[native] != id {
			t.Fatalf("close-out of %s = %v, want %v", native, got[native], id)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("join returned %d sessions, want %d", len(got), len(want))
	}
}

func TestTaskRunEarlierSQLKeepsARunThatDiffersFromTheSyntheticPrefixInCaseOnly(t *testing.T) {
	hub := ingestHub(t)
	last := time.Now().Add(-time.Hour).UnixMilli()
	const prompt = "Complete task T123: Ship the export.\nShip it now."
	for _, native := range []string{"OHYA-Synthetic:real", "ohya-synthetic:src-companion"} {
		if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,first_prompt,started_at_ms,last_event_at_ms)
			VALUES(?, 'claude-code', ?, ?, '/workspace/runtime/worktrees/task-123', ?, ?, ?)`,
			SessionID(deviceHex, "claude-code", native), deviceHex, native, prompt, last, last); err != nil {
			t.Fatalf("seed %s: %v", native, err)
		}
	}
	rows, err := hub.Writer().Query(strings.ReplaceAll(TaskRunEarlierSQL, "'<current-device-id>'", "'"+deviceHex+"'"))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, agent, firstPrompt string
		var status, blockers, unblockWhen, lastUTC sql.NullString
		if err := rows.Scan(&id, &agent, &firstPrompt, &status, &blockers, &unblockWhen, &lastUTC); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{SessionID(deviceHex, "claude-code", "OHYA-Synthetic:real")}; !slices.Equal(ids, want) {
		t.Fatalf("earlier task runs = %v, want %v: a native ID that differs from the companion prefix in case belongs to a real session", ids, want)
	}
}
