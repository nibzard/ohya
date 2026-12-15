package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "0.02")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return pid
}

func seedIngestSnapshot(t *testing.T, stateDir string, pid int, age time.Duration) {
	t.Helper()
	writeStatusFixture(t, stateDir, strings.Repeat("a", 32), pid, age, nil)
}

type recallCommandCase struct {
	name string
	args []string
	text string
}

func recallCommandCases(db string) []recallCommandCase {
	return []recallCommandCase{
		{"sql", []string{"--db", db, "SELECT count(*) AS n FROM sessions"}, "2"},
		{"search", []string{"--db", db, "refresh"}, "claude-code:dev1:sess-1"},
		{"show", []string{"--db", db, "claude-code:dev1:sess-1"}, "Find primes"},
		{"sessions", []string{"--db", db}, "claude-code:dev1:sess-1"},
	}
}

func assertOneStderrLine(t *testing.T, name, stderr, want string) {
	t.Helper()
	if !strings.Contains(stderr, want) {
		t.Fatalf("%s prints no warning %q on stderr: %q", name, want, stderr)
	}
	if lines := strings.Count(strings.TrimRight(stderr, "\n"), "\n") + 1; lines != 1 {
		t.Fatalf("%s prints %d lines on stderr; want the one warning line (stderr %q)", name, lines, stderr)
	}
}

func recallJSONData(t *testing.T, name string, args []string, opener recallBackendOpener, stdin string) map[string]any {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := runRecallCommand(name, append(slices.Clone(args), "--json"), stdin, &stdout, &stderr, opener); err != nil {
		t.Fatalf("%s: %v (stdout %q)", name, err, stdout.String())
	}
	env := decodeEnvelope(t, stdout.String())
	if env.Error != nil {
		t.Fatalf("%s: error = %+v", name, env.Error)
	}
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func runRecallCommand(name string, args []string, stdin string, stdout, stderr *bytes.Buffer, opener recallBackendOpener) error {
	switch name {
	case "sql":
		return runSQLWithOpener(args, strings.NewReader(stdin), stdout, stderr, opener)
	case "search":
		return runSearchWithOpener(args, stdout, stderr, opener)
	case "show":
		return runShowWithOpener(args, stdout, stderr, opener)
	case "sessions":
		return runSessionsWithOpener(args, stdout, stderr, opener)
	}
	panic("unknown recall command " + name)
}

func ingestField(t *testing.T, name string, data map[string]any) map[string]any {
	t.Helper()
	field, ok := data["ingest"].(map[string]any)
	if !ok {
		t.Fatalf("%s: data holds no ingest object: %v", name, data["ingest"])
	}
	return field
}

func TestRecallCommandsWarnOnceWhenTheIngestIsStopped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), exitedPID(t), 2*time.Hour)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runRecallCLI(t, append([]string{c.name}, c.args...)...)
			if code != 0 {
				t.Fatalf("%s exits %d; want 0 (stderr %q)", c.name, code, errOut)
			}
			if !strings.Contains(out, c.text) {
				t.Fatalf("%s: the answer lacks %q:\n%s", c.name, c.text, out)
			}
			assertOneStderrLine(t, c.name, errOut, "warning: ingest stopped; its last snapshot is 2h0m old")
		})
	}
}

func TestRecallCommandsWarnOnceWhenTheIngestIsStale(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), os.Getpid(), 2*time.Minute)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runRecallCLI(t, append([]string{c.name}, c.args...)...)
			if code != 0 {
				t.Fatalf("%s exits %d; want 0 (stderr %q)", c.name, code, errOut)
			}
			if !strings.Contains(out, c.text) {
				t.Fatalf("%s: the answer lacks %q:\n%s", c.name, c.text, out)
			}
			assertOneStderrLine(t, c.name, errOut, "warning: ingest stale; its last snapshot is 2m0s old")
		})
	}
}

func TestRecallCommandsPrintNoWarningForAFreshIngest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), os.Getpid(), time.Second)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runRecallCLI(t, append([]string{c.name}, c.args...)...)
			if code != 0 || errOut != "" {
				t.Fatalf("%s exits %d with stderr %q; want 0 and no warning", c.name, code, errOut)
			}
			if !strings.Contains(out, c.text) {
				t.Fatalf("%s: the answer lacks %q:\n%s", c.name, c.text, out)
			}
		})
	}
}

func TestRecallCommandsPrintNoWarningWithoutAnIngestSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runRecallCLI(t, append([]string{c.name}, c.args...)...)
			if code != 0 || errOut != "" {
				t.Fatalf("%s exits %d with stderr %q; want 0 and no warning", c.name, code, errOut)
			}
			if !strings.Contains(out, c.text) {
				t.Fatalf("%s: the answer lacks %q:\n%s", c.name, c.text, out)
			}
		})
	}
}

func TestRecallCommandsWarnInJSONModeWhenTheIngestIsStopped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), exitedPID(t), 2*time.Hour)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{c.name}, c.args...)
			code, out, errOut := runRecallCLI(t, append(args, "--json")...)
			if code != 0 {
				t.Fatalf("%s exits %d; want 0 (stderr %q)", c.name, code, errOut)
			}
			if env := decodeEnvelope(t, out); env.Error != nil {
				t.Fatalf("%s: error = %+v", c.name, env.Error)
			}
			assertOneStderrLine(t, c.name+" json", errOut, "warning: ingest stopped; its last snapshot is 2h0m old")
		})
	}
}

func TestShowOfAMissingSessionNamesTheIngestState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), exitedPID(t), 2*time.Hour)
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"show", "--db", db, "claude-code:dev1:missing"}
			if mode == "json" {
				args = append(args, "--json")
			}
			code, out, errOut := runRecallCLI(t, args...)
			if code != 1 {
				t.Fatalf("show of a missing session exits %d; want 1 (stdout %q, stderr %q)", code, out, errOut)
			}
			if !strings.Contains(errOut, "warning: ingest stopped; its last snapshot is 2h0m old") {
				t.Fatalf("show %s prints no ingest warning on stderr: %q", mode, errOut)
			}
			if mode == "json" {
				env := decodeEnvelope(t, out)
				if env.Error == nil || env.Error.Code != "session_not_found" {
					t.Fatalf("the envelope holds error %+v; want session_not_found", env.Error)
				}
			} else if out != "" || !strings.Contains(errOut, "no session with id") {
				t.Fatalf("show text prints stdout %q and stderr %q; want the error on stderr", out, errOut)
			}
		})
	}
}

func TestRecallJSONDataHoldsTheIngestState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	seedIngestSnapshot(t, filepath.Dir(db), exitedPID(t), time.Hour)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name+" stopped", func(t *testing.T) {
			data := recallJSONData(t, c.name, c.args, openRecallBackend, "")
			ingest := ingestField(t, c.name, data)
			if ingest["state"] != "stopped" {
				t.Fatalf("%s: ingest = %v; want state stopped", c.name, ingest)
			}
			age, ok := ingest["age_seconds"].(float64)
			if !ok || age < 3599 || age > 3605 {
				t.Fatalf("%s: ingest age_seconds = %v; want about 3600", c.name, ingest["age_seconds"])
			}
		})
	}
}

func TestRecallJSONDataHoldsUnknownWithoutAnIngestSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	for _, c := range recallCommandCases(db) {
		t.Run(c.name, func(t *testing.T) {
			data := recallJSONData(t, c.name, c.args, openRecallBackend, "")
			ingest := ingestField(t, c.name, data)
			if ingest["state"] != "unknown" {
				t.Fatalf("%s: ingest = %v; want state unknown", c.name, ingest)
			}
			if _, hasAge := ingest["age_seconds"]; hasAge {
				t.Fatalf("%s: an unknown ingest carries an age: %v", c.name, ingest)
			}
		})
	}
}

func TestRemoteRecallGetsTheIngestStateOfTheHub(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := seedRecallDatabase(t)
	hub, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	stateDir := filepath.Dir(db)
	seedIngestSnapshot(t, stateDir, exitedPID(t), 3*time.Hour)
	joined := serveRecallHub(t, hub, &memorytest.UsageRecorder{}, memory.Options{ObserveDir: filepath.Join(stateDir, "observe")}, hubsync.Options{})

	for _, c := range recallCommandCases(db) {
		t.Run(c.name+" json", func(t *testing.T) {
			data := recallJSONData(t, c.name, remoteArgs(joined, c.args), tcpRecallBackendOpener, "")
			ingest := ingestField(t, c.name, data)
			if ingest["state"] != "stopped" {
				t.Fatalf("%s: the hub's answer holds ingest %v; want state stopped", c.name, ingest)
			}
			age, ok := ingest["age_seconds"].(float64)
			if !ok || age < 10799 || age > 10805 {
				t.Fatalf("%s: the hub's answer holds age_seconds %v; want about 10800", c.name, ingest["age_seconds"])
			}
		})
		t.Run(c.name+" text", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if err := runRecallCommand(c.name, remoteArgs(joined, c.args), "", &stdout, &stderr, tcpRecallBackendOpener); err != nil {
				t.Fatalf("%s: %v (stdout %q)", c.name, err, stdout.String())
			}
			if !strings.Contains(stdout.String(), c.text) {
				t.Fatalf("%s: the answer lacks %q:\n%s", c.name, c.text, stdout.String())
			}
			assertOneStderrLine(t, c.name, stderr.String(), "warning: ingest stopped; its last snapshot is 3h0m old")
		})
	}
}

func remoteArgs(joined string, local []string) []string {
	args := slices.Clone(local)
	for i, a := range args {
		if a == "--db" {
			return append([]string{"--remote", "--state", joined}, args[i+2:]...)
		}
	}
	return append([]string{"--remote", "--state", joined}, args...)
}

func TestReplicaRecallHoldsNoIngestState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	db := seedRecallDatabase(t)
	replicaDir := filepath.Join(home, ".ohya", "replica")
	seedFallbackReplica(t, db, replicaDir, time.Hour)
	seedIngestSnapshot(t, filepath.Dir(db), exitedPID(t), 2*time.Hour)
	args := []string{"--replica", "--json", "SELECT count(*) AS n FROM sessions"}
	data := recallJSONData(t, "sql", args, openRecallBackend, "")
	if _, has := data["ingest"]; has {
		t.Fatalf("a replica reader holds an ingest field: %v", data["ingest"])
	}
	var stdout, stderr bytes.Buffer
	if err := runSQLWithOpener([]string{"--replica", "SELECT count(*) AS n FROM sessions"}, strings.NewReader(""), &stdout, &stderr, openRecallBackend); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr.String(), "ingest") {
		t.Fatalf("a replica reader warns about the ingest (stderr %q)", stderr.String())
	}
}

func TestEmptyRecallReportsIngestRecovery(t *testing.T) {
	db := seedRecallDatabase(t)
	state := filepath.Dir(db)
	completed := time.Now().Add(-time.Second).UnixMilli()
	for _, tc := range []struct {
		name     string
		progress observe.IngestProgress
		warning  string
	}{
		{"restart", observe.IngestProgress{}, "yet to complete its first pass"},
		{"idle pass", observe.IngestProgress{LastCompletedAtMS: completed}, ""},
		{"degraded pass", observe.IngestProgress{LastCompletedAtMS: completed, StoppedSources: 1}, "0 failed and 1 stopped sources"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeStatusFixture(t, state, strings.Repeat("a", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
				s.IngestProgress = &tc.progress
			})
			code, out, stderr := runRecallCLI(t, "sessions", "--db", db, "--cwd", "/home/agent/wal", "--json")
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			var got sessionsJSONData
			if err := json.Unmarshal(decodeEnvelope(t, out).Data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Ingest == nil || got.Ingest.Progress == nil || *got.Ingest.Progress != tc.progress {
				t.Fatalf("ingest = %+v, want progress %+v", got.Ingest, tc.progress)
			}
			if tc.warning == "" {
				if stderr != "" {
					t.Fatalf("unexpected warning: %q", stderr)
				}
			} else {
				assertOneStderrLine(t, tc.name, stderr, tc.warning)
			}
		})
	}
}
