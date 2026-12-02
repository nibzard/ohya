package watch

import (
	"path/filepath"
	"testing"
	"time"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func newCoalescing(t *testing.T, dir string, interval time.Duration) (*Watcher, *fakeClock) {
	t.Helper()
	w, err := New(dir, agent, Options{CheckpointInterval: interval})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	w.now = clock.Now
	return w, clock
}

func savedCursor(t *testing.T, dir, path string) int64 {
	t.Helper()
	snaps, err := InspectSources(dir, agent)
	if err != nil {
		t.Fatalf("InspectSources: %v", err)
	}
	for _, s := range snaps {
		if s.Path == normalizePath(path) {
			return s.CursorBytes
		}
	}
	t.Fatalf("no saved checkpoint for %s", path)
	return 0
}

func acknowledge(t *testing.T, w *Watcher, o Outcome, end int64) {
	t.Helper()
	if err := w.Acknowledge(o.Path, o.SourceID, end); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
}

func flushDue(t *testing.T, w *Watcher) {
	t.Helper()
	if err := w.FlushDue(); err != nil {
		t.Fatalf("FlushDue: %v", err)
	}
}

func TestFlushDueDefersAcknowledgmentsUntilTheIntervalPasses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, "one\n")
	w, clock := newCoalescing(t, dir, 30*time.Second)
	first := sole(t, poll(t, w, path))
	if got := savedCursor(t, dir, path); got != 0 {
		t.Fatalf("registration saved cursor %d, want 0", got)
	}

	acknowledge(t, w, first, first.End)
	clock.now = clock.now.Add(29 * time.Second)
	flushDue(t, w)
	if got := savedCursor(t, dir, path); got != 0 {
		t.Fatalf("acknowledgment inside the interval saved cursor %d, want 0", got)
	}
	if got := sole(t, poll(t, w, path)); got.Cursor != first.End {
		t.Fatalf("in-memory cursor = %d, want %d", got.Cursor, first.End)
	}
	if got := savedCursor(t, dir, path); got != 0 {
		t.Fatalf("poll inside the interval saved cursor %d, want 0", got)
	}

	clock.now = clock.now.Add(time.Second)
	flushDue(t, w)
	if got := savedCursor(t, dir, path); got != first.End {
		t.Fatalf("acknowledgment after the interval saved cursor %d, want %d", got, first.End)
	}

	appendFile(t, path, "two\n")
	second := sole(t, poll(t, w, path))
	acknowledge(t, w, second, second.End)
	flushDue(t, w)
	if got := savedCursor(t, dir, path); got != first.End {
		t.Fatalf("the interval did not restart at the last save: saved cursor %d, want %d", got, first.End)
	}
}

func TestFlushSavesDeferredAcknowledgmentsAtOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, "one\n")
	w, _ := newCoalescing(t, dir, time.Hour)
	first := sole(t, poll(t, w, path))
	acknowledge(t, w, first, first.End)
	flushDue(t, w)

	appendFile(t, path, "two\n")
	second := sole(t, poll(t, w, path))
	acknowledge(t, w, second, second.End)
	flushDue(t, w)
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := savedCursor(t, dir, path); got != second.End {
		t.Fatalf("Flush saved cursor %d, want %d", got, second.End)
	}
}

func TestFlushDueSavesRegistrationsAndRewindsAtOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, "one\ntwo\n")
	w, _ := newCoalescing(t, dir, time.Hour)
	first := sole(t, poll(t, w, path))
	acknowledge(t, w, first, first.End)
	flushDue(t, w)

	other := filepath.Join(dir, "other.jsonl")
	writeFile(t, other, "x\n")
	poll(t, w, path, other)
	if got := savedCursor(t, dir, other); got != 0 {
		t.Fatalf("registered source saved cursor %d, want 0", got)
	}

	if err := w.Rewind(path, first.SourceID, 4); err != nil {
		t.Fatalf("Rewind: %v", err)
	}
	flushDue(t, w)
	if got := savedCursor(t, dir, path); got != 4 {
		t.Fatalf("rewind inside the interval saved cursor %d, want 4", got)
	}
}

func TestRestartResumesFromTheLastSavedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, "one\n")
	w, _ := newCoalescing(t, dir, time.Hour)
	first := sole(t, poll(t, w, path))
	acknowledge(t, w, first, first.End)
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	appendFile(t, path, "two\n")
	second := sole(t, poll(t, w, path))
	acknowledge(t, w, second, second.End)
	flushDue(t, w)

	restarted := mustNew(t, dir)
	resumed := sole(t, poll(t, restarted, path))
	if resumed.SourceID != first.SourceID || resumed.Cursor != first.End {
		t.Fatalf("restart resumed at %s:%d, want %s:%d", resumed.SourceID, resumed.Cursor, first.SourceID, first.End)
	}
	if got := mustReadPending(t, restarted, resumed); got != "two\n" {
		t.Fatalf("pending after restart = %q, want %q", got, "two\n")
	}
	acknowledge(t, restarted, resumed, second.End)
	if err := restarted.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := savedCursor(t, dir, path); got != second.End {
		t.Fatalf("saved cursor after restart = %d, want %d", got, second.End)
	}
}
