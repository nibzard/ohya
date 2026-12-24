package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupWithOptionsAndReconcilePurgedSource(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", true)
	defer db.Close()

	if err := db.RegisterSource(ctx, "src-live", "dev-1", "claude-code", "/tmp/live.jsonl"); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"user","sessionId":"s-live","message":{"role":"user","content":"reconcile purge target"}}`
	if _, err := db.Ingest(ctx, Batch{
		SourceID: "src-live",
		DeviceID: "dev-1",
		Events: []Event{{
			Offset:        0,
			End:           int64(len(raw)) + 1,
			NativeID:      "s-live",
			Kind:          "message",
			Role:          "user",
			Text:          "reconcile purge target",
			RawJSON:       raw,
			ParserVersion: 1,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "paced.db")
	var lastDone, lastTotal int64
	if err := BackupWithOptions(ctx, source, dest, BackupOptions{
		StepPages:      64,
		Yield:          time.Millisecond,
		MaxBytesPerSec: 64 << 20,
		Progress: func(done, total int64) {
			lastDone = done
			lastTotal = total
		},
	}); err != nil {
		t.Fatalf("BackupWithOptions: %v", err)
	}
	if lastDone == 0 || lastDone != lastTotal {
		t.Fatalf("unexpected progress: done=%d total=%d", lastDone, lastTotal)
	}

	restored, err := Open(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	if err := restored.ReconcilePurgedSource(ctx, PurgedSourceInfo{
		SourceID:   "src-live",
		DeviceID:   "dev-1",
		Agent:      "claude-code",
		Path:       "/tmp/live.jsonl",
		Cursor:     int64(len(raw)) + 1,
		Scope:      "post-backup",
		PurgedAtMS: 2000,
	}); err != nil {
		t.Fatalf("ReconcilePurgedSource(live): %v", err)
	}

	if err := restored.ReconcilePurgedSource(ctx, PurgedSourceInfo{
		SourceID:   "src-new-after-backup",
		DeviceID:   "dev-1",
		Agent:      "claude-code",
		Path:       "/tmp/new.jsonl",
		Cursor:     512,
		Scope:      "post-backup",
		PurgedAtMS: 3000,
	}); err != nil {
		t.Fatalf("ReconcilePurgedSource(absent): %v", err)
	}

	list, err := restored.ListPurgedSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("ListPurgedSources len = %d, want 2", len(list))
	}

	var count int
	if err := restored.writer.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE source_id = 'src-live'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("events remain after reconcile purge: count=%d err=%v", count, err)
	}
}

func TestReconcilePurgedSourceRemovesTheSessionAsAUnit(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegisterAs(t, hub, "src-page-1", deviceHex, "codex", "/home/a/rollout.jsonl")
	mustIngest(t, hub, batchOf("src-page-1", deviceHex, "thread-x", "page one", "page two"))
	mustRegisterAs(t, hub, "src-page-2", deviceHex, "codex", "/home/a/rollout-resumed.jsonl")
	pageThree := batchOf("src-page-2", deviceHex, "thread-x", "page three")
	mustIngest(t, hub, pageThree)
	mustRegisterAs(t, hub, "src-other", deviceHex, "codex", "/home/a/other-thread.jsonl")
	mustIngest(t, hub, batchOf("src-other", deviceHex, "thread-y", "other thread"))
	threadX := SessionID(deviceHex, "codex", "thread-x")
	threadY := SessionID(deviceHex, "codex", "thread-y")
	if _, err := hub.Writer().Exec(
		`INSERT INTO session_token_usage(session_id,message_id,input_tokens,cache_creation_input_tokens,cache_read_input_tokens,output_tokens)
		 VALUES(?, 'msg-1', 11, 7, 5, 23)`, threadX); err != nil {
		t.Fatal(err)
	}

	info := PurgedSourceInfo{SourceID: "src-page-1", DeviceID: deviceHex, Agent: "codex",
		Path: "/home/a/rollout.jsonl", Cursor: 512, Scope: "session=thread-x", PurgedAtMS: 2000}
	if err := hub.ReconcilePurgedSource(ctx, info); err != nil {
		t.Fatalf("reconcile the purge of src-page-1: %v", err)
	}

	if n := hubCount(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, threadX); n != 0 {
		t.Fatalf("thread-x keeps %d events after the reconcile of src-page-1; a purge removes a session as a unit", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, threadY); n != 1 {
		t.Fatalf("thread-y keeps %d events, want its one event: the reconcile of another session must not touch it", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM sessions WHERE id = ?`, threadX); n != 0 {
		t.Fatal("the row of thread-x survives its purge")
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM session_token_usage WHERE session_id = ?`, threadX); n != 0 {
		t.Fatal("the token totals of thread-x survive its purge")
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM sources WHERE id IN ('src-page-1', 'src-page-2')`); n != 0 {
		t.Fatalf("%d of the two sources of thread-x stay registered, want none", n)
	}
	tombstones, err := hub.ListPurgedSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]PurgedSourceInfo{}
	for _, p := range tombstones {
		byID[p.SourceID] = p
	}
	wantCursor := map[string]int64{"src-page-1": info.Cursor, "src-page-2": pageThree.Events[len(pageThree.Events)-1].End}
	for sourceID, cursor := range wantCursor {
		p, ok := byID[sourceID]
		if !ok {
			t.Fatalf("source %s has no tombstone after the reconcile; tombstones = %+v", sourceID, tombstones)
		}
		if p.Cursor != cursor || p.Scope != info.Scope || p.PurgedAtMS != info.PurgedAtMS {
			t.Fatalf("tombstone of %s = %+v; want cursor %d, scope %q, and the time of the record",
				sourceID, p, cursor, info.Scope)
		}
	}
}

func TestReconcilePurgedSourceRefusesToLoseAnUnselectedSession(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegisterAs(t, hub, "src-shared", deviceHex, "claude-code", "/c/shared.jsonl")
	first := mkEvent(0, rawUser("first session"))
	first.NativeID = "real-1"
	second := mkEvent(first.End, rawUser("second session"))
	second.NativeID = "real-2"
	mustIngest(t, hub, Batch{SourceID: "src-shared", DeviceID: deviceHex, Events: []Event{first, second}})
	mustRegisterAs(t, hub, "src-page", deviceHex, "claude-code", "/c/page.jsonl")
	page := mkEvent(0, rawUser("first session, second file"))
	page.NativeID = "real-1"
	mustIngest(t, hub, Batch{SourceID: "src-page", DeviceID: deviceHex, Events: []Event{page}})

	err := hub.ReconcilePurgedSource(ctx, PurgedSourceInfo{SourceID: "src-page", DeviceID: deviceHex,
		Agent: "claude-code", Path: "/c/page.jsonl", Cursor: page.End, Scope: "session=real-1", PurgedAtMS: 2000})
	if !errors.Is(err, ErrBatchRejected) {
		t.Fatalf("reconcile the purge of src-page = %v; want ErrBatchRejected, because src-shared also holds the unselected session real-2", err)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM events`); n != 3 {
		t.Fatalf("events left after the refusal = %d, want the 3 stored events", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM purged_sources`); n != 0 {
		t.Fatalf("the refused reconcile wrote %d tombstones", n)
	}
}

func TestReconcilePurgedSourceRemovesEverySessionOfTheSource(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegisterAs(t, hub, "src-two", deviceHex, "claude-code", "/c/two.jsonl")
	first := mkEvent(0, rawUser("first session"))
	first.NativeID = "real-1"
	second := mkEvent(first.End, rawUser("second session"))
	second.NativeID = "real-2"
	mustIngest(t, hub, Batch{SourceID: "src-two", DeviceID: deviceHex, Events: []Event{first, second}})

	if err := hub.ReconcilePurgedSource(ctx, PurgedSourceInfo{SourceID: "src-two", DeviceID: deviceHex,
		Agent: "claude-code", Path: "/c/two.jsonl", Cursor: second.End, PurgedAtMS: 2000}); err != nil {
		t.Fatalf("reconcile the purge of a source that holds two sessions: %v", err)
	}
	for _, table := range []string{"events", "sessions", "sources"} {
		if n := hubCount(t, hub, `SELECT count(*) FROM `+table); n != 0 {
			t.Fatalf("%s keeps %d rows after the reconcile, want none", table, n)
		}
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM purged_sources WHERE source_id = 'src-two'`); n != 1 {
		t.Fatalf("src-two has %d tombstones, want one", n)
	}
}

func TestReconcilePurgeRemovesASessionThatDiffersFromTheSyntheticPrefixInCaseOnlyAsAUnit(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	const cased = "OHYA-Synthetic:thread-x"
	mustRegisterAs(t, hub, "src-page-1", deviceHex, "codex", "/home/a/rollout.jsonl")
	mustIngest(t, hub, batchOf("src-page-1", deviceHex, cased, "page one", "page two"))
	mustRegisterAs(t, hub, "src-page-2", deviceHex, "codex", "/home/a/rollout-resumed.jsonl")
	pageThree := batchOf("src-page-2", deviceHex, cased, "page three")
	mustIngest(t, hub, pageThree)

	info := PurgedSourceInfo{SourceID: "src-page-1", DeviceID: deviceHex, Agent: "codex",
		Path: "/home/a/rollout.jsonl", Cursor: 512, Scope: "session=" + cased, PurgedAtMS: 2000}
	if err := hub.ReconcilePurgedSource(ctx, info); err != nil {
		t.Fatalf("reconcile the purge of src-page-1: %v", err)
	}

	if n := hubCount(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, SessionID(deviceHex, "codex", cased)); n != 0 {
		t.Fatalf("the cased session keeps %d events after the reconcile of src-page-1; a purge removes a session as a unit", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM sources WHERE id IN ('src-page-1', 'src-page-2')`); n != 0 {
		t.Fatalf("%d of the two sources of the cased session stay registered, want none: a native ID that differs from the companion prefix in case belongs to a real session", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM purged_sources WHERE source_id = 'src-page-2'`); n != 1 {
		t.Fatalf("src-page-2 has %d tombstones, want one for the source that shared the cased session", n)
	}
}

func TestReconcilePurgedSourceRejectsACursorBelowZero(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "src-1", "/src-1.jsonl")
	mustIngest(t, hub, batchOf("src-1", deviceHex, "sess-1", "one record"))
	for _, sourceID := range []string{"src-1", "src-absent"} {
		err := hub.ReconcilePurgedSource(ctx, PurgedSourceInfo{
			SourceID: sourceID, DeviceID: deviceHex, Agent: "claude-code", Cursor: -1, Scope: "test", PurgedAtMS: 2000})
		if !errors.Is(err, ErrBatchRejected) {
			t.Fatalf("reconcile %s with cursor -1 = %v; want ErrBatchRejected", sourceID, err)
		}
		wantError(t, err, "cursor_bytes")
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM purged_sources`); n != 0 {
		t.Fatalf("a reconcile with cursor -1 wrote %d tombstones", n)
	}
	if n := hubCount(t, hub, `SELECT count(*) FROM events`); n != 1 {
		t.Fatalf("a refused reconcile left %d events, want the stored record", n)
	}
}

func TestReconcilePurgeKeepsAnotherDevicesSession(t *testing.T) {
	hub := ingestHub(t)
	const other = "1123456789abcdef0123456789abcdef"
	for _, dev := range []string{deviceHex, other} {
		id := "src-" + dev
		mustRegisterAs(t, hub, id, dev, "codex", "/tmp/test.jsonl")
		mustIngestAs(t, hub, dev, batchOf(id, dev, "thread-x", "test"))
	}
	if err := hub.ReconcilePurgedSource(context.Background(), PurgedSourceInfo{SourceID: "src-" + deviceHex, DeviceID: deviceHex, Agent: "codex", PurgedAtMS: 2000}); err != nil {
		t.Fatal(err)
	}
	if n := hubCount(t, hub, "SELECT count(*) FROM events WHERE session_id = ?", SessionID(other, "codex", "thread-x")); n != 1 {
		t.Fatalf("other Device retains %d Events, want 1", n)
	}
	if n := hubCount(t, hub, "SELECT count(*) FROM purged_sources WHERE device_id = ?", other); n != 0 {
		t.Fatalf("other Device has %d tombstones", n)
	}
}
