package durablefile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteCreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	if err := Write(path, []byte("first")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "first" {
		t.Fatalf("content = %q, want %q", got, "first")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("permissions = %o, want 600", perm)
	}
}

func TestWriteReplacesAtomicallyWithoutLeftovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	for _, content := range []string{"one", "two", "three"} {
		if err := Write(path, []byte(content)); err != nil {
			t.Fatalf("Write(%q): %v", content, err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "three" {
		t.Fatalf("content = %q, want %q", got, "three")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("directory holds %v, want only state.json", entries)
	}
}

func TestWriteGivesEachVersionItsOwnInode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := Write(path, []byte("first")); err != nil {
		t.Fatalf("Write(first): %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat of the first version: %v", err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open of the first version: %v", err)
	}
	defer reader.Close()
	if err := Write(path, []byte("second")); err != nil {
		t.Fatalf("Write(second): %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat of the second version: %v", err)
	}
	if os.SameFile(before, after) {
		t.Fatal("Write changed the file in place; a reader of the old version now sees the new bytes")
	}
	kept, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll of the open first version: %v", err)
	}
	if string(kept) != "first" {
		t.Fatalf("a reader that opened the first version reads %q, want %q", kept, "first")
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile of the second version: %v", err)
	}
	if string(current) != "second" {
		t.Fatalf("content = %q, want %q", current, "second")
	}
}

func TestWriteFailsOnMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "state.json")
	if err := Write(path, []byte("x")); err == nil {
		t.Fatal("Write succeeded, want an error for a missing directory")
	}
}

func TestWriteModeSetsThePermissionBits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	withMode := func(mode os.FileMode) func(string, []byte) error {
		return func(p string, data []byte) error { return WriteMode(p, data, mode) }
	}
	steps := []struct {
		write func(string, []byte) error
		want  os.FileMode
	}{
		{withMode(0o664), 0o664},
		{Write, 0o600},
		{withMode(0o4664), 0o664},
	}
	for i, step := range steps {
		if err := step.write(path, []byte("content")); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != step.want {
			t.Fatalf("step %d: permissions = %o, want %o", i, perm, step.want)
		}
		if got := info.Mode() & (os.ModeSetuid | os.ModeSetgid | os.ModeSticky); got != 0 {
			t.Fatalf("step %d: special bits = %v", i, got)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		t.Fatalf("directory holds %v, want only config.json", entries)
	}
}

func TestReplaceMovesTheFileOverTheTarget(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "state.next"), filepath.Join(dir, "state")
	for path, content := range map[string]string{from: "next", to: "previous"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Replace(from, to); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(to); err != nil || string(got) != "next" {
		t.Fatalf("the target holds %q, %v; want the moved content", got, err)
	}
	assertOnlyFile(t, dir, "state")
	if err := Replace(from, to); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Replace of an absent file = %v; want fs.ErrNotExist", err)
	}
}

func TestCopyExclusiveKeepsTheFileThatExists(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	if err := os.WriteFile(source, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyExclusive(source, target, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "binary" {
		t.Fatalf("the copy holds %q, %v; want the source content", got, err)
	}
	if err := CopyExclusive(source, target, 0o700); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("a copy over an existing file = %v; want fs.ErrExist", err)
	}
}

func TestLockIsExclusiveUntilItsRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	busy := errors.New("busy")
	unlock, err := Lock(path, busy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(path, busy); !errors.Is(err, busy) {
		t.Fatalf("a second lock = %v; want the busy error", err)
	}
	unlock()
	unlock, err = Lock(path, busy)
	if err != nil {
		t.Fatalf("a lock after the release = %v", err)
	}
	unlock()
}
