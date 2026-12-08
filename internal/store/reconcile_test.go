package store

import (
	"context"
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
