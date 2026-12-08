package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/store"
)

func TestReconcileCLICommands(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	db, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	var out bytes.Buffer
	if err := runDevicesCommand([]string{
		"reconcile-revocation", "--state", dir, "--revoked-at-ms", "5000", "--json",
		"0123456789abcdef0123456789abcdef",
	}, &out, &out); err != nil {
		t.Fatalf("devices reconcile-revocation: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "0123456789abcdef0123456789abcdef") {
		t.Fatalf("unexpected output: %s", out.String())
	}

	out.Reset()
	if err := runSourcesCommand([]string{
		"reconcile-purge", "--db", dbPath, "--device-id", "0123456789abcdef0123456789abcdef",
		"--agent", "claude-code", "--cursor", "128", "--json", "src-1",
	}, &out, &out); err != nil {
		t.Fatalf("sources reconcile-purge: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "src-1") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
