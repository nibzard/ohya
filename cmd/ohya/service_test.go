package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/setup"
)

func installServiceHookStub(t *testing.T, initialLoaded, initialRunning bool) {
	t.Helper()
	loaded := initialLoaded
	running := initialRunning
	prev := serviceControlHooks
	serviceControlHooks.loaded = func(_ context.Context, _ []string) error {
		if loaded {
			return nil
		}
		return errors.New("not loaded")
	}
	serviceControlHooks.run = func(_ context.Context, args []string) error {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "disable --now"), strings.Contains(joined, "bootout"):
			loaded = false
			running = false
		case strings.Contains(joined, "restart"), strings.Contains(joined, "kickstart"):
			loaded = true
			running = true
		case strings.Contains(joined, "bootstrap"), strings.Contains(joined, "enable"):
			loaded = true
		case strings.Contains(joined, "ActiveState,SubState,MainPID"), strings.Contains(joined, "launchctl print"):
			if !running {
				return errors.New("not running")
			}
		}
		return nil
	}
	serviceControlHooks.wait = func(_ context.Context, _ setup.Service, _ func(context.Context, []string) error) error {
		if !running {
			return errors.New("service did not become ready")
		}
		return nil
	}
	t.Cleanup(func() { serviceControlHooks = prev })
}

func seedCLIOwnedService(t *testing.T, hub bool) (state, unit string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state = filepath.Join(root, "state")
	planFn := setup.MemoryService.Plan
	receiptName := "service.json"
	if hub {
		planFn = setup.HubService.Plan
		receiptName = "hub-service.json"
	}
	service, err := planFn("linux", home, state, "/usr/local/bin/ohya", []string{"ingest"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setup.ApplyFile(service.Path, filepath.Join(state, "setup", receiptName), service.Content); err != nil {
		t.Fatal(err)
	}
	return state, service.Path
}

func TestServiceCLIJSONAndTextFlow(t *testing.T) {
	state, _ := seedCLIOwnedService(t, false)
	installServiceHookStub(t, true, true)

	code, out, stderr := runCLI("service", "status", "--state", state, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("status exit=%d stderr=%q", code, stderr)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya service status" || env.Error != nil {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	var st setup.ServiceStatus
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Service != "service" || !st.Installed || !st.Loaded || !st.Running || st.Changed {
		t.Fatalf("status data = %+v", st)
	}

	code, out, stderr = runCLI("service", "stop", "--state", state, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("stop exit=%d stderr=%q", code, stderr)
	}
	env = decodeEnvelope(t, out)
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if !st.Changed || st.Loaded || st.Running {
		t.Fatalf("stop data = %+v", st)
	}

	code, out, stderr = runCLI("service", "start", "--state", state)
	if code != 0 || stderr != "" {
		t.Fatalf("start exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(out, "memory service") || !strings.Contains(out, "running") || !strings.Contains(out, "started") {
		t.Fatalf("start text = %q", out)
	}

	code, out, stderr = runCLI("service", "restart", "--state", state, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("restart exit=%d stderr=%q", code, stderr)
	}
	env = decodeEnvelope(t, out)
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if env.Command != "ohya service restart" || !st.Changed || !st.Running {
		t.Fatalf("restart data = %+v", st)
	}
}

func TestServiceCLIReportsAStoppedServiceAsStopped(t *testing.T) {
	state, _ := seedCLIOwnedService(t, false)
	installServiceHookStub(t, false, false)

	code, out, stderr := runCLI("service", "status", "--state", state)
	if code != 0 || stderr != "" {
		t.Fatalf("status exit=%d stderr=%q", code, stderr)
	}
	if out != "memory service  stopped\n" {
		t.Fatalf("status text = %q; want a stopped service without a loaded note", out)
	}

	code, out, stderr = runCLI("service", "stop", "--state", state)
	if code != 0 || stderr != "" || out != "memory service  stopped  (already stopped)\n" {
		t.Fatalf("stop exit=%d text=%q stderr=%q; want a no-op with one note", code, out, stderr)
	}
}

func TestServiceCLIReportsARunningServiceAsRunning(t *testing.T) {
	state, _ := seedCLIOwnedService(t, false)
	installServiceHookStub(t, true, true)

	code, out, stderr := runCLI("service", "start", "--state", state)
	if code != 0 || stderr != "" || out != "memory service  running  (already running)\n" {
		t.Fatalf("start exit=%d text=%q stderr=%q; want a no-op with one note", code, out, stderr)
	}
}

func TestServiceCLIPrintsEachNoteOfAnEditedUnitOnce(t *testing.T) {
	state, unit := seedCLIOwnedService(t, false)
	installServiceHookStub(t, false, false)
	if err := os.WriteFile(unit, []byte("# edited by the user\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, stderr := runCLI("service", "status", "--state", state)
	if code != 0 || stderr != "" || out != "memory service  stopped  (edited, unit file was edited after setup; preserved)\n" {
		t.Fatalf("status exit=%d text=%q stderr=%q; want the edited note and its detail", code, out, stderr)
	}

	code, out, stderr = runCLI("service", "stop", "--state", state)
	if code != 0 || stderr != "" || out != "memory service  stopped  (already stopped, edited)\n" {
		t.Fatalf("stop exit=%d text=%q stderr=%q; want the note of the edited unit file after the no-op note", code, out, stderr)
	}
}

func TestServiceCLIControlsTheHubService(t *testing.T) {
	state, unit := seedCLIOwnedService(t, true)
	installServiceHookStub(t, true, true)
	if filepath.Base(unit) != "ohya-serve.service" {
		t.Fatalf("hub unit = %q; want ohya-serve.service on this platform", unit)
	}

	code, out, stderr := runCLI("service", "status", "--state", state, "--hub", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("status exit=%d stderr=%q", code, stderr)
	}
	env := decodeEnvelope(t, out)
	if env.Command != "ohya service status" || env.Error != nil {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	var st setup.ServiceStatus
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Service != "hub-service" || !st.Installed || !st.Loaded || !st.Running || st.Changed || st.Path != unit {
		t.Fatalf("hub status data = %+v", st)
	}

	code, out, stderr = runCLI("service", "status", "--state", state, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("status of the memory service exit=%d stderr=%q", code, stderr)
	}
	env = decodeEnvelope(t, out)
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Service != "service" || st.Installed {
		t.Fatalf("the state holds a hub receipt only, so the memory service must report not configured: %+v", st)
	}

	code, out, stderr = runCLI("service", "stop", "--state", state, "--hub", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("stop exit=%d stderr=%q", code, stderr)
	}
	env = decodeEnvelope(t, out)
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Service != "hub-service" || !st.Changed || st.Loaded || st.Running {
		t.Fatalf("hub stop data = %+v", st)
	}

	code, out, stderr = runCLI("service", "start", "--state", state, "--hub")
	if code != 0 || stderr != "" {
		t.Fatalf("start exit=%d stderr=%q", code, stderr)
	}
	if out != "hub service  running  (started)\n" {
		t.Fatalf("start text = %q", out)
	}
}

func TestServiceCLIUnconfiguredErrorJSON(t *testing.T) {
	state := t.TempDir()
	code, out, _ := runCLI("service", "stop", "--state", state, "--json")
	if code != 1 {
		t.Fatalf("exit=%d; want 1", code)
	}
	env := decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "service_not_configured" {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
	if !strings.Contains(env.Error.Hint, "ohya setup") {
		t.Fatalf("hint = %q; want ohya setup guidance", env.Error.Hint)
	}
}

func TestServiceCLIUsageErrors(t *testing.T) {
	code, _, stderr := runCLI("service", "bogus")
	if code != 2 || !strings.Contains(stderr, "unknown service subcommand") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runCLI("service", "status", "extra")
	if code != 2 || !strings.Contains(stderr, "unexpected argument") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func runChildRotateStderr() error {
	path := os.Getenv(setup.StderrLogEnv)
	stderrRotationInterval = 10 * time.Millisecond
	startStderrRotation()
	for i := 0; ; i++ {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 && info.Size() <= setup.StderrLogMaxBytes {
			fmt.Fprintln(os.Stderr, "final")
			return nil
		}
		if i == 1000 {
			return errors.New("the service log was not rotated")
		}
		fmt.Fprintf(os.Stderr, "line %d\n", i)
		time.Sleep(5 * time.Millisecond)
	}
}

func TestServiceLogRotatesWhileTheServiceRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "com.nibzard.ohya.stderr.log")
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	old := bytes.Repeat([]byte("o"), int(setup.StderrLogMaxBytes+1))
	if _, err := log.Write(old); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "child-rotate-stderr")
	cmd.Env = append(os.Environ(), setup.StderrLogEnv+"="+path)
	cmd.Stderr = log
	if err := cmd.Run(); err != nil {
		rotated, _ := os.ReadFile(path + ".1")
		current, _ := os.ReadFile(path)
		t.Fatalf("service child: %v; rotated log %d bytes, current log %q", err, len(rotated), current)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(current), "final\n") {
		t.Fatalf("log after the rotation = %q; want the lines that the service wrote after it", current)
	}
	rotated, err := os.ReadFile(path + ".1")
	if err != nil || !bytes.HasPrefix(rotated, old) {
		t.Fatalf("rotated log = %d bytes, %v; want the oversize file first", len(rotated), err)
	}
	var numbers []int
	for _, raw := range [][]byte{rotated[len(old):], current} {
		for _, line := range strings.Split(string(raw), "\n") {
			if line == "" || line == "final" {
				continue
			}
			var n int
			if _, err := fmt.Sscanf(line, "line %d", &n); err != nil {
				t.Fatalf("unexpected log line %q", line)
			}
			numbers = append(numbers, n)
		}
	}
	for i, n := range numbers {
		if n != i {
			t.Fatalf("line numbers = %v; want 0 to %d with no line lost or repeated", numbers, len(numbers)-1)
		}
	}
}

func TestMainStartsTheStderrRotation(t *testing.T) {
	dir := t.TempDir()
	dbPath, _ := seedMcpDatabase(t)
	path := filepath.Join(dir, "com.nibzard.ohya.stderr.log")
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if _, err := log.Write(bytes.Repeat([]byte("o"), int(setup.StderrLogMaxBytes+1))); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "child-main", "mcp", "--db", dbPath, "--state", filepath.Join(dir, "state"), "--observe", "off")
	cmd.Env = append(os.Environ(), setup.StderrLogEnv+"="+path)
	cmd.Stderr = log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	until := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path + ".1"); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("main did not start the rotation of the service log")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
}
