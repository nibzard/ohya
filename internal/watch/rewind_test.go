package watch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRewindTellsChangedBytesFromAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	writeFile(t, path, "first\nsecond\n")
	w := mustNew(t, dir)
	o := sole(t, poll(t, w, path))
	ingestAll(t, w, []Outcome{o})

	overwriteAt(t, path, 0, "FIRST")
	if err := w.Rewind(path, o.SourceID, 0); !errors.Is(err, ErrReplayLost) {
		t.Fatalf("Rewind over rewritten bytes = %v; want ErrReplayLost", err)
	}

	overwriteAt(t, path, 0, "first")
	skipForRoot(t, "Rewind of an unreadable file")
	makeUnreadable(t, path)
	err := w.Rewind(path, o.SourceID, 0)
	if err == nil || errors.Is(err, ErrReplayLost) {
		t.Fatalf("Rewind over an unreadable file = %v; want a read error that is not ErrReplayLost", err)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Rewind over an unreadable file = %v; want fs.ErrPermission", err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Rewind(path, o.SourceID, 0); err != nil {
		t.Fatalf("Rewind after the file is readable again = %v", err)
	}
	if o := sole(t, poll(t, w, path)); o.Cursor != 0 {
		t.Fatalf("cursor after the rewind = %d; want 0", o.Cursor)
	}
}
