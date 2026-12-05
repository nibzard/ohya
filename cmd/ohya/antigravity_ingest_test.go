package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/store"
)

func TestAntigravityIngestEndToEndAndSearch(t *testing.T) {
	root := t.TempDir()
	brain := filepath.Join(root, "brain")
	convID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	logsDir := filepath.Join(brain, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "antigravity", "main-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte("ignored compact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConversationIndex(t, filepath.Join(root, antigravity.ConversationIndexFile))

	dbPath := filepath.Join(root, "hub.db")
	stateDir := filepath.Join(root, "state")
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{
		"ingest", "--once",
		"--db", dbPath,
		"--state", stateDir,
		"--claude-root", "",
		"--codex-root", "",
		"--pi-root", "",
		"--antigravity-root", brain, "--opencode-db", "",
	}, &stdout, &stderr)
	if code != 0 || stderr.Len() > 0 {
		t.Fatalf("ingest exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "imported 6 events from 1 sources") {
		t.Fatalf("unexpected ingest summary: %q", stdout.String())
	}

	hub, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	reader, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var agent, nativeID, prompt string
	if err := reader.QueryRowContext(context.Background(),
		`SELECT agent, native_id, first_prompt FROM sessions`).Scan(&agent, &nativeID, &prompt); err != nil {
		t.Fatal(err)
	}
	if agent != antigravity.AgentName || nativeID != convID || prompt != "fix the auth bug" {
		t.Fatalf("session = (%q, %q, %q)", agent, nativeID, prompt)
	}
}

func TestDefaultAntigravityRootEnvOverride(t *testing.T) {
	t.Setenv("AGY_DATA_DIR", "")
	if got := defaultAntigravityRoot("/home/me"); got != filepath.Join("/home/me", ".gemini", "antigravity-cli", "brain") {
		t.Fatalf("default = %q", got)
	}
	t.Setenv("AGY_DATA_DIR", "/srv/agy")
	if got := defaultAntigravityRoot("/home/me"); got != filepath.Join("/srv/agy", "brain") {
		t.Fatalf("AGY_DATA_DIR override = %q", got)
	}
}
