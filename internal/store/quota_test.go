package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestDatabaseBytesIncludesWAL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	db, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.RegisterSource(context.Background(), "src-1", "dev-1", "claude-code", "/tmp/a.jsonl"); err != nil {
		t.Fatal(err)
	}
	size, err := DatabaseBytes(dbPath)
	if err != nil {
		t.Fatalf("DatabaseBytes: %v", err)
	}
	if size <= 0 {
		t.Fatalf("DatabaseBytes = %d, want > 0", size)
	}
	if _, err := DatabaseBytes(""); err == nil {
		t.Fatal("expected error for empty dbPath")
	}
}
