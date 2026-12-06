package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/store"
)

func ingestFixtureOnce(t *testing.T, dbPath string) (*store.DB, string) {
	t.Helper()
	data, err := os.ReadFile(fixturePath("main-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	deviceID := "0123456789abcdef0123456789abcdef"
	if err := hub.RegisterSource(context.Background(), "src-1", deviceID, "claude-code", "/main-session.jsonl"); err != nil {
		t.Fatal(err)
	}
	parsed, err := events.Parse("claude-code", data, 0, events.Options{SourceScope: "src-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Ingest(context.Background(), store.Batch{
		SourceID: "src-1", DeviceID: deviceID, Events: parsed.Events,
	}); err != nil {
		t.Fatal(err)
	}
	return hub, deviceID
}

func TestRederiveCommandIsNoOpWhenCurrent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hub, _ := ingestFixtureOnce(t, dbPath)
	before := countRows(t, hub.Writer(), `SELECT count(*) FROM events`)

	var stdout, stderr bytes.Buffer
	if err := runRederiveCommand([]string{"--db", dbPath}, &stdout, &stderr); err != nil {
		t.Fatalf("rederive: %v (%s)", err, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "nothing re-derived") {
		t.Fatalf("output = %q, want the no-op report", out)
	}
	if stderr.Len() != 0 {
		t.Fatalf("up-to-date database reported progress: %s", &stderr)
	}
	if after := countRows(t, hub.Writer(), `SELECT count(*) FROM events`); after != before {
		t.Fatalf("events after rederive = %d, want %d", after, before)
	}
	var stale int
	if err := hub.Writer().QueryRow(
		`SELECT count(*) FROM events WHERE parser_version < ?`, eventsClaudeVersion()).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("stale rows after rederive = %d, %v; want 0", stale, err)
	}
}

func TestRederiveProgressLimitsUpdatesWithinAStage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stderr bytes.Buffer
		report := rederiveProgress(&stderr)
		report("scanning parser versions", 0, 0)
		report("re-deriving events", 0, 300)
		report("re-deriving events", 128, 300)
		time.Sleep(10 * time.Second)
		report("re-deriving events", 256, 300)
		report("expanding a chunk with 2 more sources that share its sessions", 256, 300)
		want := "rederive: scanning parser versions (0 of 0 events processed)\n" +
			"rederive: re-deriving events (0 of 300 events processed)\n" +
			"rederive: re-deriving events (256 of 300 events processed)\n" +
			"rederive: expanding a chunk with 2 more sources that share its sessions (256 of 300 events processed)\n"
		if stderr.String() != want {
			t.Fatalf("progress = %q, want %q", stderr.String(), want)
		}
	})
}

func eventsClaudeVersion() int {
	for _, p := range events.Derivers() {
		if p.Agent == "claude-code" {
			return p.OutputVersion
		}
	}
	return 0
}

func ingestStaleSources(t *testing.T, dbPath string, sources int) {
	t.Helper()
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const deviceID = "0123456789abcdef0123456789abcdef"
	for i := range sources {
		source := fmt.Sprintf("src-%03d", i)
		if err := hub.RegisterSource(ctx, source, deviceID, "claude-code", "/"+source+".jsonl"); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("{\"type\":\"user\",\"sessionId\":\"sess-%03d\",\"message\":{\"role\":\"user\",\"content\":\"note %d of a stale source\"}}\n", i, i)
		parsed, err := events.Parse("claude-code", []byte(line), 0, events.Options{SourceScope: source})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Ingest(ctx, store.Batch{SourceID: source, DeviceID: deviceID, Events: parsed.Events}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := hub.Writer().Exec(`UPDATE events SET parser_version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
}

const currentRowsQuery = `SELECT count(*) FROM events WHERE parser_version > 1`

func currentRows(t *testing.T, dbPath string) (current, broken int) {
	t.Helper()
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
	if err := reader.QueryRow(currentRowsQuery).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRow(`SELECT count(*) FROM sessions s
		WHERE s.event_count <> (SELECT count(*) FROM events e WHERE e.session_id = s.id AND e.duplicate_of IS NULL)
		   OR NOT EXISTS (SELECT 1 FROM events e WHERE e.session_id = s.id)`).Scan(&broken); err != nil {
		t.Fatal(err)
	}
	return current, broken
}

func derivedState(t *testing.T, dbPath string) string {
	t.Helper()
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
	var b strings.Builder
	for _, query := range []string{
		`SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, metadata, ordinal, duplicate_of, parser_version
		 FROM events ORDER BY id`,
		`SELECT id, agent, device_id, native_id, event_count, started_at_ms, last_event_at_ms, cwd, branch, repo, model, first_prompt, metadata
		 FROM sessions ORDER BY id`,
		`SELECT session_id, message_id, input_tokens, cache_creation_input_tokens, cache_read_input_tokens, output_tokens
		 FROM session_token_usage ORDER BY session_id, message_id`,
		`SELECT id, first_native_id, cursor_bytes FROM sources ORDER BY id`,
	} {
		rows, err := reader.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				if !v.Valid {
					b.WriteString("<nil> ")
					continue
				}
				fmt.Fprintf(&b, "%q ", v.String)
			}
			b.WriteString("\n")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

type lockLineSignal struct {
	seen chan struct{}
	mu   sync.Mutex
	text bytes.Buffer
}

func (w *lockLineSignal) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.text.Write(p)
	if bytes.Contains(w.text.Bytes(), []byte(lockWaitLine)) {
		select {
		case w.seen <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

func TestRederiveCommandReportsThatItWaitsForTheHubWriteLock(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the 5 second busy timeout")
	}
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	ingestStaleSources(t, dbPath, 3)
	release := holdHubDatabase(t, dbPath)
	stderr := &lockLineSignal{seen: make(chan struct{}, 1)}
	var stdout bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runRederiveCommand([]string{"--db", dbPath}, &stdout, stderr) }()

	select {
	case <-stderr.seen:
	case <-time.After(60 * time.Second):
		t.Fatal("rederive did not report that it waits for the write lock")
	}
	select {
	case err := <-done:
		t.Fatalf("rederive ended with %v while another process held the write lock; want it to wait", err)
	default:
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("rederive after the lock was released: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("rederive did not continue after the lock was released")
	}
	if out := stdout.String(); !strings.Contains(out, "re-derived 3 events across 3 sessions") {
		t.Fatalf("output = %q, want the 3 stale sources re-derived", out)
	}
}

func TestRederiveCommandResumesAfterAKill(t *testing.T) {
	dir := t.TempDir()
	killed, whole := filepath.Join(dir, "killed.db"), filepath.Join(dir, "whole.db")
	ingestStaleSources(t, killed, 130)
	content, err := os.ReadFile(killed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(whole, content, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := runRederiveCommand([]string{"--db", whole}, &stdout, &stderr); err != nil {
		t.Fatalf("rederive of the untouched copy: %v (%s)", err, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "re-derived 130 events across 130 sessions in 3 chunks") {
		t.Fatalf("output = %q, want 130 events in 3 chunks", out)
	}

	child := exec.Command(os.Args[0], "child-run", "rederive", "--db", killed)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		child.Process.Kill()
		child.Wait()
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		current, _ := currentRows(t, killed)
		if current > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child committed no chunk within 30 seconds")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatalf("kill the pass after its first chunk: %v", err)
	}
	child.Wait()

	current, broken := currentRows(t, killed)
	if current < 1 || current >= 130 {
		t.Fatalf("the killed pass left %d of 130 rows current; want a partial pass", current)
	}
	if broken != 0 {
		t.Fatalf("%d sessions disagree with their events after the kill", broken)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runRederiveCommand([]string{"--db", killed}, &stdout, &stderr); err != nil {
		t.Fatalf("rederive after the kill: %v (%s)", err, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, fmt.Sprintf("re-derived %d events across %d sessions", 130-current, 130-current)) {
		t.Fatalf("output after the kill = %q, want the remaining %d events", out, 130-current)
	}
	if got, want := derivedState(t, killed), derivedState(t, whole); got != want {
		t.Fatalf("the resumed pass differs from one uninterrupted pass:\ngot:\n%s\nwant:\n%s", got, want)
	}
	hub, err := store.Open(context.Background(), killed)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if err := hub.FTSIndexConsistent(context.Background()); err != nil {
		t.Fatalf("FTSIndexConsistent after the resumed pass: %v", err)
	}
	stdout.Reset()
	if err := runRederiveCommand([]string{"--db", killed}, &stdout, &stderr); err != nil {
		t.Fatalf("rederive after the resumed pass: %v", err)
	}
	if out := stdout.String(); !strings.Contains(out, "nothing re-derived") {
		t.Fatalf("output = %q, want the no-op report", out)
	}
}
