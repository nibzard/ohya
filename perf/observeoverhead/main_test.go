package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

func TestPercentile(t *testing.T) {
	sorted := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	if got := percentile(sorted, 95); got != 19 {
		t.Fatalf("percentile(95) of 1..20 = %v, want 19", got)
	}
	if got := percentile(sorted, 50); got != 10 {
		t.Fatalf("percentile(50) of 1..20 = %v, want 10", got)
	}
	if got := percentile(nil, 95); got != 0 {
		t.Fatalf("percentile of empty = %v, want 0", got)
	}
}

func TestWriteStopFixtures(t *testing.T) {
	dir := t.TempDir()
	records, err := writeStopFixtures(dir)
	if err != nil {
		t.Fatal(err)
	}
	if records != 3 {
		t.Fatalf("stop fixtures report %d ingestible records, want 3", records)
	}
	malformed, err := os.ReadFile(filepath.Join(dir, "malformed.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(malformed), "\n"); got != 4 {
		t.Fatalf("malformed fixture holds %d lines, want 4", got)
	}
	third := strings.SplitN(string(malformed), "\n", 4)[2]
	if !strings.Contains(third, "NOT JSON") {
		t.Fatalf("third line of malformed fixture is not the malformed record: %s", third)
	}
	oversize, err := os.ReadFile(filepath.Join(dir, "oversize.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(oversize), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("oversize fixture holds %d lines, want 3", len(lines))
	}
	if len(lines[1]) <= maxRecordBytesLimit {
		t.Fatalf("oversize line is %d bytes, want more than the %d byte limit", len(lines[1]), maxRecordBytesLimit)
	}
}

func TestProcReadingsOnSelf(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the readers read /proc/<pid>")
	}
	rss, err := procRSSKiB(os.Getpid())
	if err != nil || rss <= 0 {
		t.Fatalf("procRSSKiB(self) = %d, %v; want a positive value", rss, err)
	}
	cpu, err := procCPUSec(os.Getpid())
	if err != nil || cpu < 0 {
		t.Fatalf("procCPUSec(self) = %v, %v; want no error", cpu, err)
	}
	written, err := procIOField(os.Getpid(), "write_bytes")
	if err != nil || written < 0 {
		t.Fatalf("procIOField(self, write_bytes) = %d, %v; want no error", written, err)
	}
	sample, err := procSnapshot(os.Getpid())
	if err != nil || sample.writeBytes < written || sample.cpuSec < cpu {
		t.Fatalf("procSnapshot(self) = %+v, %v; want the readings of this process or more", sample, err)
	}
}

func TestProcReadingsFailForAMissingProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the readers read /proc/<pid>")
	}
	const missing = 1<<31 - 1
	if _, err := procRSSKiB(missing); err == nil {
		t.Error("procRSSKiB of a missing process must fail")
	}
	if _, err := procCPUSec(missing); err == nil {
		t.Error("procCPUSec of a missing process must fail")
	}
	if _, err := procIOField(missing, "write_bytes"); err == nil {
		t.Error("procIOField of a missing process must fail")
	}
	if _, err := procSnapshot(missing); err == nil {
		t.Error("procSnapshot of a missing process must fail")
	}
}

func writeStandInDaemon(t *testing.T, dir, pidFile string, probeExit int, stays bool) string {
	t.Helper()
	script := "#!/bin/sh\ncase \"$1\" in status|version) exit " + strconv.Itoa(probeExit) + " ;; esac\n" +
		"echo $$ > " + shellQuote(pidFile) + "\n"
	if stays {
		script += "while :; do sleep 1; done\n"
	} else {
		script += "exit 0\n"
	}
	path := filepath.Join(dir, "ohya")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func standInRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	hubDir := filepath.Join(root, "rep01-on", "hub")
	if err := os.MkdirAll(hubDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hub, err := store.Open(ctx, filepath.Join(hubDir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	const device = "0123456789abcdef0123456789abcdef"
	if err := hub.RegisterSource(ctx, "stand-in", device, "claude-code", "/stand-in.jsonl"); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"user","sessionId":"stand-in-session"}`
	event := store.Event{Offset: 0, End: int64(len(raw) + 1), NativeID: "stand-in-session", Kind: "user", Role: "user", Text: "stand in", RawJSON: raw, ParserVersion: 1}
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "stand-in", DeviceID: device, Events: []store.Event{event}}); err != nil {
		t.Fatal(err)
	}
	return root
}

func standInOptions() options {
	return options{interval: time.Second, idle: time.Millisecond, statusRuns: 1}
}

func TestRunOnceStopsTheDaemonWhenAProbeFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runOnce reads /proc/<pid> of the daemon")
	}
	root := t.TempDir()
	pidFile := filepath.Join(root, "daemon.pid")
	bin := writeStandInDaemon(t, root, pidFile, 1, true)

	_, err := runOnce(standInOptions(), bin, standInRoot(t), 1, "on", "", 1)
	if err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("want the error of the status probe, got %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("the ingest daemon %d still runs after runOnce returned its error", pid)
	}
}

func TestRunOnceNamesAMissingProcReading(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runOnce reads /proc/<pid> of the daemon")
	}
	root := t.TempDir()
	bin := writeStandInDaemon(t, root, filepath.Join(root, "daemon.pid"), 0, false)

	_, err := runOnce(standInOptions(), bin, standInRoot(t), 1, "on", "", 1)
	if err == nil || !strings.Contains(err.Error(), "/proc/") {
		t.Fatalf("want the error that names the missing reading of /proc, got %v", err)
	}
}

func TestTreeBytesAndFiles(t *testing.T) {
	dir := t.TempDir()
	if got := treeBytes(dir); got != 0 {
		t.Fatalf("treeBytes(empty) = %d, want 0", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "inst")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "events.jsonl"), []byte("ab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := treeBytes(dir); got != 8 {
		t.Fatalf("treeBytes = %d, want 8", got)
	}
	if got := treeFiles(dir); got != 2 {
		t.Fatalf("treeFiles = %d, want 2", got)
	}
}

func TestCountStopEvents(t *testing.T) {
	dir := t.TempDir()
	observe := filepath.Join(dir, "observe", "inst")
	if err := os.MkdirAll(observe, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"event_code":"startup"}` + "\n" +
		`{"event_code":"source_stopped","outcome":"invalid"}` + "\n" +
		`{"event_code":"source_stopped","outcome":"oversize"}` + "\n"
	if err := os.WriteFile(filepath.Join(observe, "events.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := countStopEvents(filepath.Join(dir, "observe")); got != 2 {
		t.Fatalf("countStopEvents = %d, want 2", got)
	}
}

func TestRegisterCleanupWritesIdempotentLine(t *testing.T) {
	tmp := t.TempDir()
	list := filepath.Join(tmp, "cleanup.sh")
	t.Setenv("LOOPER_RESOURCE_CLEANUP_FILE", list)
	root := filepath.Join(tmp, "owned-root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	registerCleanup(root)
	registerCleanup(root)
	data, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("cleanup file holds %d lines after two registrations, want 2", len(lines))
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "test -e ") || !strings.Contains(line, "rm -rf -- ") {
			t.Fatalf("cleanup line %q is not a guarded rm -rf", line)
		}
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`/tmp/a b`); got != `'/tmp/a b'` {
		t.Fatalf("shellQuote = %s", got)
	}
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("shellQuote with quote = %s", got)
	}
}

func TestRenderReportVerdicts(t *testing.T) {
	opts := options{corpusMiB: 24, reps: 2, idle: time.Second, interval: time.Second}
	results := []runResult{
		{rep: 1, side: "off", importMS: 5000, steadyKiB: 20 * 1024, events: 10},
		{rep: 1, side: "on", importMS: 5100, steadyKiB: 24 * 1024, obsBytes: 40960, obsFiles: 3, statusP95: 40, versionP95: 20, events: 10, stopLogs: 2},
		{rep: 2, side: "on", importMS: 5150, steadyKiB: 25 * 1024, obsBytes: 40960, obsFiles: 3, statusP95: 45, versionP95: 21, events: 10, stopLogs: 2},
		{rep: 2, side: "off", importMS: 5050, steadyKiB: 21 * 1024, events: 10},
	}
	report, err := renderReport(opts, "/bin/ohya", 10, results)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"median end-to-end import wall overhead",
		"budget <= 3%: PASS",
		"budget <= 16 MiB: PASS",
		"budget <= 100 ms",
		"ceiling 24 MiB logs + 16 MiB history + 256 KiB snapshot: PASS",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
	failing := []runResult{
		{rep: 1, side: "off", importMS: 1000, steadyKiB: 10 * 1024, events: 10},
		{rep: 1, side: "on", importMS: 5000, steadyKiB: 90 * 1024, statusP95: 400, events: 10},
	}
	report, err = renderReport(opts, "/bin/ohya", 10, failing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "FAIL") || !strings.Contains(report, "A budget was exceeded") {
		t.Fatalf("report does not surface failing budgets:\n%s", report)
	}
}
