package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

func childOutputFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func TestIngestOnceChildReportsASignalCut(t *testing.T) {
	if testing.Short() {
		t.Skip("process test")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	stateDir := filepath.Join(dir, "state")
	projects := filepath.Join(dir, "projects")
	copyFixture(t, filepath.Join(projects, "fixture-project", "main-session.jsonl"), "main-session.jsonl")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()
	release := holdHubDatabase(t, dbPath)
	outPath, errPath := filepath.Join(dir, "child-stdout"), filepath.Join(dir, "child-stderr")

	args := []string{"ingest", "--once", "--json", "--db", dbPath, "--state", stateDir,
		"--claude-root", projects, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", ""}
	child := exec.Command(os.Args[0], append([]string{"child-run"}, args...)...)
	child.Env = append(os.Environ(), "HOME="+dir)
	child.Stdout, child.Stderr = childOutputFile(t, outPath), childOutputFile(t, errPath)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	if !waitForFile(t, stateDir, 60*time.Second) {
		t.Fatalf("the ingest child never reached the database open; stderr: %s", readTestFile(t, errPath))
	}
	if err := child.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("the interrupted pass exited with %v, want exit code 1; stderr: %s", err, readTestFile(t, errPath))
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the interrupted pass did not stop within 30 s; stderr: %s", readTestFile(t, errPath))
	}
	if out := readTestFile(t, outPath); !strings.Contains(out, `"code":"interrupted"`) || !strings.Contains(out, `"data":null`) || strings.Contains(out, `"events"`) {
		t.Fatalf("stdout of the interrupted pass = %s, want the class interrupted and no report", out)
	}
	if out := readTestFile(t, errPath); !strings.Contains(out, "interrupted; run ohya ingest --once again") || strings.Contains(out, "panic") {
		t.Fatalf("stderr of the interrupted pass = %q", out)
	}
	release()

	var stdout, stderr bytes.Buffer
	if err := run(args, &stdout, &stderr); err != nil {
		t.Fatalf("ingest --once after the interrupt: %v (%s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"events":16`) {
		t.Fatalf("ingest --once after the interrupt = %s, want the 16 fixture events", stdout.String())
	}
}
