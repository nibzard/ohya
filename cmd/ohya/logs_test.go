package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

type logsEnvelope struct {
	SchemaVersion int        `json:"schema_version"`
	Command       string     `json:"command"`
	Data          logsData   `json:"data"`
	Error         *jsonError `json:"error"`
}

func seedLogInstance(t *testing.T, stateDir, id, role string, startMS int64, entries []observe.LogEntry) string {
	t.Helper()
	instanceDir := filepath.Join(stateDir, "observe", id)
	if err := os.MkdirAll(instanceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot := observe.Snapshot{
		FormatVersion: observe.SnapshotFormatVersion,
		Instance: observe.Instance{
			InstanceID:  id,
			PID:         os.Getpid(),
			Roles:       []string{role},
			StartWallMS: startMS,
		},
		UptimeMS:      1000,
		SampledWallMS: time.Now().UnixMilli(),
		Counters:      map[string]uint64{},
		Gauges:        map[string]float64{},
		Durations:     map[string]observe.HistogramData{},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	AppendLogEntries(t, instanceDir, "events.jsonl", entries)
	return instanceDir
}

func AppendLogEntries(t *testing.T, instanceDir, name string, entries []observe.LogEntry) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(instanceDir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func logEntryAt(id, component string, level observe.Level, code observe.EventCode, at time.Time) observe.LogEntry {
	return observe.LogEntry{
		FormatVersion: observe.LogFormatVersion,
		TimeMS:        at.UnixMilli(),
		InstanceID:    id,
		Component:     component,
		Level:         level,
		EventCode:     string(code),
	}
}

func runLogsForTest(t *testing.T, args ...string) (logsEnvelope, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runLogsCommand(args, &stdout, &stderr)
	var envelope logsEnvelope
	if jsonErr := json.Unmarshal(stdout.Bytes(), &envelope); jsonErr != nil && stdout.Len() > 0 {
		t.Fatalf("logs output must decode as one JSON envelope: %v: %s", jsonErr, stdout.String())
	}
	return envelope, stdout.String(), err
}

func TestLogsFiniteReportFiltersLevelsComponentsAndLimit(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("a", 32)
	now := time.Now()
	entries := []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-9*time.Minute)),
		logEntryAt(id, "ingest", observe.LevelWarn, observe.EventCheckpointFailed, now.Add(-5*time.Minute)),
		logEntryAt(id, "mcp", observe.LevelWarn, observe.EventQueryBusy, now.Add(-3*time.Minute)),
		logEntryAt(id, "observe", observe.LevelInfo, observe.EventHeartbeat, now.Add(-30*time.Minute)),
	}
	entries[0].Counts = map[string]int64{"roles": 1}
	seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), entries)

	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "10m", "--json")
	if err != nil {
		t.Fatalf("healthy logs report failed: %v (%s)", err, out)
	}
	if len(envelope.Data.Entries) != 3 {
		t.Fatalf("entries = %d, want 3 inside the window: %s", len(envelope.Data.Entries), out)
	}

	envelope, _, err = runLogsForTest(t, "--state", stateDir, "--since", "1h", "--level", "warn", "--json")
	if err != nil {
		t.Fatalf("warn-filtered report failed: %v", err)
	}
	if len(envelope.Data.Entries) != 2 {
		t.Fatalf("warn entries = %d, want 2", len(envelope.Data.Entries))
	}
	for _, entry := range envelope.Data.Entries {
		if entry.Level != observe.LevelWarn {
			t.Fatalf("non-warn entry leaked through --level warn: %+v", entry)
		}
	}

	envelope, _, err = runLogsForTest(t, "--state", stateDir, "--since", "1h", "--component", "mcp", "--json")
	if err != nil {
		t.Fatalf("component-filtered report failed: %v", err)
	}
	if len(envelope.Data.Entries) != 1 || envelope.Data.Entries[0].EventCode != string(observe.EventQueryBusy) {
		t.Fatalf("component entries = %+v", envelope.Data.Entries)
	}

	envelope, _, err = runLogsForTest(t, "--state", stateDir, "--since", "1h", "--limit", "1", "--json")
	if err != nil {
		t.Fatalf("limited report failed: %v", err)
	}
	if len(envelope.Data.Entries) != 1 || envelope.Data.Entries[0].EventCode != string(observe.EventQueryBusy) {
		t.Fatalf("limited entries = %+v", envelope.Data.Entries)
	}
	if !envelope.Data.Truncated || !strings.Contains(envelope.Data.TruncationReason, "limit") {
		t.Fatalf("truncation = %t %q", envelope.Data.Truncated, envelope.Data.TruncationReason)
	}
}

func TestLogsSkipsCorruptAndOversizeLinesWithoutLeakingThem(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("b", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
	})
	file, err := os.OpenFile(filepath.Join(instanceDir, "events.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := []byte(`{"format_version":1,"note":"secret-sk-12345 in a torn line` + "\n")
	oversize := []byte(`{"pad":"` + strings.Repeat("x", 9<<10) + `"}` + "\n")
	if _, err := file.Write(append(append(corrupt, oversize...), '\n')); err != nil {
		t.Fatal(err)
	}
	file.Close()

	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--json")
	if err != nil && err != errDegraded {
		t.Fatalf("report with corrupt lines failed: %v", err)
	}
	if len(envelope.Data.Entries) != 1 {
		t.Fatalf("entries = %d, want the single valid one: %s", len(envelope.Data.Entries), out)
	}
	if envelope.Data.Instances[0].SkippedLines != 2 {
		t.Fatalf("skipped = %d, want 2", envelope.Data.Instances[0].SkippedLines)
	}
	if strings.Contains(out, "secret-sk-12345") {
		t.Fatal("a corrupt log line leaked into the report")
	}
	var degraded bool
	for _, finding := range envelope.Data.Findings {
		if finding.Code == "log_lines_skipped" {
			degraded = true
		}
	}
	if !degraded {
		t.Fatalf("skipped lines produced no finding: %+v", envelope.Data.Findings)
	}
}

func TestLogsNoInstancesIsDegradedAndRoleFiltersSelectInstances(t *testing.T) {
	stateDir := t.TempDir()
	if _, _, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--json"); err != errDegraded {
		t.Fatalf("empty state must be degraded, got %v", err)
	}
	ingest := strings.Repeat("c", 32)
	mcp := strings.Repeat("d", 32)
	now := time.Now()
	seedLogInstance(t, stateDir, ingest, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(ingest, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
	})
	seedLogInstance(t, stateDir, mcp, "mcp", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(mcp, "mcp", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
	})
	envelope, _, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--role", "mcp", "--json")
	if err != nil {
		t.Fatalf("role-filtered report failed: %v", err)
	}
	if len(envelope.Data.Instances) != 1 || envelope.Data.Instances[0].InstanceID != mcp {
		t.Fatalf("instances = %+v", envelope.Data.Instances)
	}
	envelope, _, err = runLogsForTest(t, "--state", stateDir, "--since", "1h", "--instance", ingest, "--json")
	if err != nil {
		t.Fatalf("instance-filtered report failed: %v", err)
	}
	if len(envelope.Data.Instances) != 1 || envelope.Data.Instances[0].InstanceID != ingest {
		t.Fatalf("instances = %+v", envelope.Data.Instances)
	}
}

func TestLogsPayloadCapDropsOldestEntries(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("e", 32)
	now := time.Now()
	var entries []observe.LogEntry
	for i := 0; i < 400; i++ {
		entry := logEntryAt(id, "ingest", observe.LevelInfo, observe.EventSummary, now.Add(-time.Duration(400-i)*time.Second))
		entry.Counts = map[string]int64{}
		for k := 0; k < 80; k++ {
			entry.Counts[fmt.Sprintf("counter_name_number_%02d_with_padding", k)] = int64(i)
		}
		entries = append(entries, entry)
	}
	seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), entries)
	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--limit", "1000", "--json")
	if err != nil {
		t.Fatalf("capped report failed: %v", err)
	}
	if len(envelope.Data.Entries) >= len(entries) {
		t.Fatalf("payload cap never dropped entries: %d kept of %d", len(envelope.Data.Entries), len(entries))
	}
	if !envelope.Data.Truncated || !strings.Contains(envelope.Data.TruncationReason, "payload bound") {
		t.Fatalf("truncation = %t %q", envelope.Data.Truncated, envelope.Data.TruncationReason)
	}
	if len(out) > logsMaxPayloadBytes+(200<<10) {
		t.Fatalf("finite output grew to %d bytes", len(out))
	}
	newest := envelope.Data.Entries[len(envelope.Data.Entries)-1]
	if newest.TimeMS != entries[len(entries)-1].TimeMS {
		t.Fatal("the cap must keep the newest entries, not the oldest")
	}
}

func TestLogsTruncationReasonNamesBothCuts(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("6", 32)
	now := time.Now()
	var entries []observe.LogEntry
	for i := 0; i < 1200; i++ {
		entry := logEntryAt(id, "ingest", observe.LevelInfo, observe.EventSummary, now.Add(-time.Duration(1200-i)*time.Second))
		entry.Counts = map[string]int64{}
		for k := 0; k < 80; k++ {
			entry.Counts[fmt.Sprintf("counter_name_number_%02d_with_padding", k)] = int64(i)
		}
		entries = append(entries, entry)
	}
	seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), entries)
	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--limit", "1000", "--json")
	if err != nil {
		t.Fatalf("a truncated report must not fail: %v (%s)", err, out)
	}
	var kept, limitDropped, bound, payloadDropped int
	const both = "the limit of %d entries kept the newest matches and dropped the oldest %d; the finite payload bound of %d bytes dropped the oldest %d matching entries"
	if n, _ := fmt.Sscanf(envelope.Data.TruncationReason, both, &kept, &limitDropped, &bound, &payloadDropped); n != 4 {
		t.Fatalf("the limit and the payload bound both cut the report; the reason must name both, got %q", envelope.Data.TruncationReason)
	}
	if kept != 1000 || bound != logsMaxPayloadBytes {
		t.Errorf("kept = %d, bound = %d, want 1000 and %d", kept, bound, logsMaxPayloadBytes)
	}
	if want := len(entries) - len(envelope.Data.Entries); limitDropped+payloadDropped != want {
		t.Errorf("the reason accounts for %d dropped entries; the report holds %d of %d, so it dropped %d", limitDropped+payloadDropped, len(envelope.Data.Entries), len(entries), want)
	}
	var text bytes.Buffer
	if err := runLogs(context.Background(), logsOptions{
		stateDir: stateDir,
		since:    time.Hour,
		limit:    1000,
		nowMS:    func() int64 { return time.Now().UnixMilli() },
	}, &text, &text); err != nil {
		t.Fatalf("text report: %v", err)
	}
	if !strings.Contains(text.String(), envelope.Data.TruncationReason) {
		t.Errorf("the text report must print the reason of both cuts:\n%s", text.String())
	}
}

func TestLogsTruncationReasonNamesOneCut(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("7", 32)
	now := time.Now()
	var entries []observe.LogEntry
	for i := 0; i < 5; i++ {
		entries = append(entries, logEntryAt(id, "ingest", observe.LevelInfo, observe.EventSummary, now.Add(-time.Duration(5-i)*time.Second)))
	}
	seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), entries)
	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--limit", "2", "--json")
	if err != nil {
		t.Fatalf("a limited report must not fail: %v (%s)", err, out)
	}
	var kept, dropped int
	if n, _ := fmt.Sscanf(envelope.Data.TruncationReason, "the limit of %d entries kept the newest matches and dropped the oldest %d", &kept, &dropped); n != 2 || kept != 2 || dropped != 3 {
		t.Errorf("reason = %q, want the limit with its two counts", envelope.Data.TruncationReason)
	}
}

func TestLogsRoleFilterWithoutAMatchIsNotNoInstances(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("8", 32)
	now := time.Now()
	seedLogInstance(t, stateDir, id, "serve", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "serve", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
	})
	envelope, raw, err := runLogsForTest(t, "--state", stateDir, "--since", "1h", "--role", "ingest", "--json")
	if err != errDegraded {
		t.Fatalf("a filter that matches nothing gives a degraded report: %v (%s)", err, raw)
	}
	if hasFindingCode(envelope.Data.Findings, "no_instances", sevWarn) || !hasFindingCode(envelope.Data.Findings, "no_matching_instance", sevWarn) {
		t.Errorf("findings = %+v, want no_matching_instance for role ingest", envelope.Data.Findings)
	}
}

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLogsFollowReplaysWindowThenStreamsAndSurvivesRotation(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("f", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
	})
	var stdout syncBuf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- followLogs(ctx, observe.InstanceView{InstanceID: id, Dir: instanceDir}, logsOptions{
			since: time.Hour,
			limit: 100,
			nowMS: func() int64 { return time.Now().UnixMilli() },
		}, &stdout)
	}()
	waitFor := func(substr string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(stdout.String(), substr) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("follow output never showed %q: %s", substr, stdout.String())
	}
	waitFor(string(observe.EventStartup))

	AppendLogEntries(t, instanceDir, "events.jsonl", []observe.LogEntry{
		logEntryAt(id, "uploader", observe.LevelWarn, observe.EventTransportOffline, time.Now()),
	})
	waitFor(string(observe.EventTransportOffline))

	if err := os.Rename(filepath.Join(instanceDir, "events.jsonl"), filepath.Join(instanceDir, "events.jsonl.1")); err != nil {
		t.Fatal(err)
	}
	fresh := []observe.LogEntry{logEntryAt(id, "ingest", observe.LevelInfo, observe.EventShutdown, time.Now())}
	AppendLogEntries(t, instanceDir, "events.jsonl", fresh)
	waitFor(string(observe.EventShutdown))
	if got := strings.Count(stdout.String(), string(observe.EventStartup)); got != 1 {
		t.Fatalf("rotation re-emitted the old file; startup appeared %d times: %s", got, stdout.String())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancelled follow returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled follow did not return")
	}
}

func startIngestChildCapturingStdout(t *testing.T, stateDir string, stdout *bytes.Buffer) *exec.Cmd {
	t.Helper()
	args := []string{
		"child-run", "ingest",
		"--db", filepath.Join(stateDir, "hub.db"),
		"--state", stateDir,
		"--allow-empty",
		"--interval", "50ms",
		"--claude-root", filepath.Join(stateDir, "projects"),
		"--codex-root", "",
		"--pi-root", "",
		"--antigravity-root", "", "--opencode-db", "",
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "HOME="+stateDir)
	cmd.Stdout = stdout
	cmd.Stderr = stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ingest child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

func TestLogsChildWritesLifecycleEntriesAndKeepsStdoutClean(t *testing.T) {
	stateDir := t.TempDir()
	var childOutput bytes.Buffer
	child := startIngestChildCapturingStdout(t, stateDir, &childOutput)
	instanceDir := waitForInstance(t, stateDir, 5*time.Second)
	if instanceDir == "" {
		t.Fatal("the ingest child must publish an instance directory at startup")
	}
	if !waitForFile(t, filepath.Join(instanceDir, "events.jsonl"), 5*time.Second) {
		t.Fatal("the ingest child never wrote its startup log entry")
	}
	_ = child.Process.Signal(syscall.SIGTERM)
	_ = child.Wait()

	envelope, out, err := runLogsForTest(t, "--state", stateDir, "--since", "5m", "--json")
	if err != nil {
		t.Fatalf("logs after child shutdown failed: %v (%s)", err, out)
	}
	codes := map[string]bool{}
	for _, entry := range envelope.Data.Entries {
		codes[entry.EventCode] = true
	}
	if !codes[string(observe.EventStartup)] {
		t.Fatalf("startup entry missing: %s", out)
	}
	if !codes[string(observe.EventShutdown)] {
		t.Fatalf("shutdown entry missing: %s", out)
	}
	if strings.Contains(childOutput.String(), `"format_version":1,"time_ms"`) {
		t.Fatalf("application log entries polluted child stdout/stderr: %q", childOutput.String())
	}
	info, err := os.Stat(filepath.Join(instanceDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("events.jsonl mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestLogsRejectsAMalformedInstanceIDAsAUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, id := range []string{"nope", "abc12345"} {
		var stdout, stderr bytes.Buffer
		code := cliMain([]string{"logs", "--state", t.TempDir(), "--instance", id, "--json"}, &stdout, &stderr)
		if code != 2 || stdout.Len() > 0 {
			t.Errorf("--instance %q exits %d with %q on stdout; want a usage error on stderr", id, code, stdout.String())
		}
		if !strings.Contains(stderr.String(), "--instance must be the id of one instance") || !strings.Contains(stderr.String(), "'ohya logs --help'") {
			t.Errorf("stderr = %q", stderr.String())
		}
	}
}

func TestLogsReportsAnUnknownInstanceAsNotFound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stateDir := t.TempDir()
	seedLogInstance(t, stateDir, strings.Repeat("c", 32), "ingest", time.Now().UnixMilli(), nil)
	const unknown = "fedcba9876543210fedcba9876543210"
	envelope, raw, err := runLogsForTest(t, "--state", stateDir, "--instance", unknown, "--json")
	if err != errDegraded {
		t.Fatalf("an unknown instance id must exit three: %v (%s)", err, raw)
	}
	if len(envelope.Data.Instances) != 0 {
		t.Errorf("an unknown instance must not appear as an instance: %s", raw)
	}
	if hasFindingCode(envelope.Data.Findings, "logs_complete", sevOK) || !hasFindingCode(envelope.Data.Findings, "instance_not_found", sevWarn) {
		t.Errorf("findings must name the unknown instance: %+v", envelope.Data.Findings)
	}
	var stdout bytes.Buffer
	err = runLogs(context.Background(), logsOptions{
		stateDir:   stateDir,
		instanceID: unknown,
		follow:     true,
		since:      time.Hour,
		limit:      10,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
	}, &stdout, &stdout)
	if err == nil || !strings.Contains(err.Error(), "no instance "+unknown) {
		t.Errorf("follow on an unknown instance must name it, got %v", err)
	}
}

func TestLogsHelpExampleNamesAValidInstanceID(t *testing.T) {
	var stdout bytes.Buffer
	if code := cliMain([]string{"logs", "--help"}, &stdout, &bytes.Buffer{}); code != 0 {
		t.Fatalf("help exits %d", code)
	}
	if !observe.ValidInstanceID(strings.TrimPrefix(logsSpec.examples[1], "ohya logs --follow --instance ")) {
		t.Errorf("the follow example must name an id that --instance accepts: %q", logsSpec.examples[1])
	}
}

func appendRawLogLine(instanceDir string, line []byte) error {
	file, err := os.OpenFile(filepath.Join(instanceDir, "events.jsonl"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(line)
	return err
}

func appendRawLogLineT(t *testing.T, instanceDir string, line []byte) {
	t.Helper()
	if err := appendRawLogLine(instanceDir, line); err != nil {
		t.Fatal(err)
	}
}

func encodedLogLine(t *testing.T, entry observe.LogEntry) []byte {
	t.Helper()
	line, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

func openLogTailer(t *testing.T, instanceDir string) *logTailer {
	t.Helper()
	path := filepath.Join(instanceDir, "events.jsonl")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return &logTailer{path: path, file: file, info: info}
}

func entryCodes(entries []observe.LogEntry) []string {
	codes := make([]string, 0, len(entries))
	for _, entry := range entries {
		codes = append(codes, entry.EventCode)
	}
	return codes
}

func TestLogTailerReplayResumesWhereTheReplayEnded(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("3", 32)
	now := time.Now()
	startup := logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-3*time.Minute))
	heartbeat := logEntryAt(id, "ingest", observe.LevelInfo, observe.EventHeartbeat, now.Add(-2*time.Minute))
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{startup, heartbeat})
	torn := encodedLogLine(t, logEntryAt(id, "uploader", observe.LevelWarn, observe.EventTransportOffline, now.Add(-time.Minute)))
	appendRawLogLineT(t, instanceDir, torn[:len(torn)/2])

	tail := openLogTailer(t, instanceDir)
	backlog, offset, err := tail.replay()
	if err != nil {
		t.Fatal(err)
	}
	if got := entryCodes(backlog); !slices.Equal(got, []string{string(observe.EventStartup), string(observe.EventHeartbeat)}) {
		t.Fatalf("replay = %v, want the two complete entries", got)
	}
	info, err := tail.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if want := info.Size() - int64(len(torn)/2); offset != want {
		t.Fatalf("resume offset = %d, want %d: the start of the torn line", offset, want)
	}

	appendRawLogLineT(t, instanceDir, torn[len(torn)/2:])
	appendRawLogLineT(t, instanceDir, encodedLogLine(t, logEntryAt(id, "ingest", observe.LevelInfo, observe.EventSummary, now)))
	if err := tail.resume(offset); err != nil {
		t.Fatal(err)
	}
	streamed := tail.read()
	want := []string{string(observe.EventTransportOffline), string(observe.EventSummary)}
	if got := entryCodes(streamed); !slices.Equal(got, want) {
		t.Fatalf("stream after the replay = %v, want %v", got, want)
	}
}

func TestLogTailerJoinsALineThatArrivesInTwoParts(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("4", 32)
	now := time.Now()
	startup := logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute))
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{startup})
	tail := openLogTailer(t, instanceDir)
	if err := tail.resume(0); err != nil {
		t.Fatal(err)
	}
	read := func(want ...string) {
		t.Helper()
		entries := tail.read()
		if got := entryCodes(entries); !slices.Equal(got, want) {
			t.Fatalf("read = %v, want %v", got, want)
		}
	}
	read(string(observe.EventStartup))

	line := encodedLogLine(t, logEntryAt(id, "ingest", observe.LevelInfo, observe.EventHeartbeat, now))
	appendRawLogLineT(t, instanceDir, line[:40])
	read()
	appendRawLogLineT(t, instanceDir, line[40:])
	read(string(observe.EventHeartbeat))
	appendRawLogLineT(t, instanceDir, encodedLogLine(t, logEntryAt(id, "ingest", observe.LevelInfo, observe.EventSummary, now)))
	read(string(observe.EventSummary))
}

type hookWriter struct {
	syncBuf
	hook func()
}

func (w *hookWriter) Write(p []byte) (int, error) {
	if w.hook != nil {
		hook := w.hook
		w.hook = nil
		hook()
	}
	return w.syncBuf.Write(p)
}

func TestLogsFollowStreamsAnEntryAppendedDuringTheReplay(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("5", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-3*time.Minute)),
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventHeartbeat, now.Add(-2*time.Minute)),
	})
	late := encodedLogLine(t, logEntryAt(id, "uploader", observe.LevelWarn, observe.EventTransportOffline, now))
	var hookErr error
	stdout := &hookWriter{hook: func() { hookErr = appendRawLogLine(instanceDir, late) }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- followLogs(ctx, observe.InstanceView{InstanceID: id, Dir: instanceDir}, logsOptions{
			since: time.Hour,
			limit: 100,
			nowMS: func() int64 { return time.Now().UnixMilli() },
		}, stdout)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(stdout.String(), string(observe.EventTransportOffline)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancelled follow returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled follow did not return")
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	for _, code := range []observe.EventCode{observe.EventStartup, observe.EventHeartbeat, observe.EventTransportOffline} {
		if got := strings.Count(stdout.String(), string(code)); got != 1 {
			t.Errorf("%s appeared %d times, want once:\n%s", code, got, stdout.String())
		}
	}
}

func TestLogsFollowReplaysTheWindowAcrossARotation(t *testing.T) {
	id := strings.Repeat("6", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, t.TempDir(), id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventHeartbeat, now.Add(-time.Minute)),
	})
	AppendLogEntries(t, instanceDir, "events.jsonl.1", []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-2*time.Minute)),
	})
	AppendLogEntries(t, instanceDir, "events.jsonl.2", []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventShutdown, now.Add(-2*time.Hour)),
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout syncBuf
	if err := followLogs(ctx, observe.InstanceView{InstanceID: id, Dir: instanceDir}, logsOptions{
		since: time.Hour,
		limit: 100,
		nowMS: func() int64 { return now.UnixMilli() },
	}, &stdout); err != nil {
		t.Fatal(err)
	}
	startup := strings.Index(stdout.String(), string(observe.EventStartup))
	heartbeat := strings.Index(stdout.String(), string(observe.EventHeartbeat))
	if startup < 0 || heartbeat < startup {
		t.Errorf("the replay must hold the rotated entry of the window before the current one:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), string(observe.EventShutdown)) {
		t.Errorf("the replay holds an entry older than the window:\n%s", stdout.String())
	}
}
