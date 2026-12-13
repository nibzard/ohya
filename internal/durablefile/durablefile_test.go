package durablefile

import (
	"io"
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
