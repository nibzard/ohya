package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/setup"
)

func TestSetupCommandDryRun(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	state := filepath.Join(t.TempDir(), "state")
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"setup", "--dry-run", "--no-agents", "--no-service", "--state", state, "--json"}, &stdout, &stderr)
	if code != 0 || !bytes.Contains(stdout.Bytes(), []byte(`"dry_run":true`)) {
		t.Fatalf("dry run = %d %s %s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("created state: %v", err)
	}
}

func TestSetupRejectsArguments(t *testing.T) {
	for _, command := range []string{"setup", "uninstall"} {
		var stdout, stderr bytes.Buffer
		if code := cliMain([]string{command, "extra"}, &stdout, &stderr); code != 2 {
			t.Fatalf("%s code = %d: %s", command, code, stderr.String())
		}
	}
}

func TestSetupHubFlagValidation(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"remote", []string{"setup", "--hub", "--remote", "--state", state}, "cannot be combined with remote setup"},
		{"code env", []string{"setup", "--hub", "--join-code-env", "OHYA_X", "--state", state}, "cannot be combined with remote setup"},
		{"no service", []string{"setup", "--hub", "--no-service", "--state", state}, "omit --no-service"},
		{"zero ttl", []string{"setup", "--hub", "--ttl", "0s", "--state", state}, "--ttl must be at least 1ms"},
		{"short ttl", []string{"setup", "--hub", "--ttl", "500us", "--state", state}, "--ttl must be at least 1ms"},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		if code := cliMain(tc.args, &stdout, &stderr); code != 2 || !bytes.Contains(stderr.Bytes(), []byte(tc.want)) {
			t.Fatalf("%s: code %d stderr %q; want usage error naming %q", tc.name, code, stderr.String(), tc.want)
		}
	}
}

func TestSetupHubDryRunPlansServeService(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"setup", "--hub", "--dry-run", "--no-agents", "--no-modify-path", "--state", state, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("hub dry run %d %s %s", code, stdout.String(), stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte("ohya-serve.service")) && !bytes.Contains(stdout.Bytes(), []byte("com.nibzard.ohya.serve")) {
		t.Fatalf("dry run planned no hub service: %s", stdout.String())
	}
	if bytes.Contains(stdout.Bytes(), []byte("code_secret")) {
		t.Fatalf("dry run issued a join code: %s", stdout.String())
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("dry run created state: %v", err)
	}
}

func TestManagedIngestWaitsForMissingRoots(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"ingest", "--once", "--allow-empty", "--db", filepath.Join(dir, "hub.db"), "--state", filepath.Join(dir, "state"), "--claude-root", filepath.Join(dir, "not-yet-created"), "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", ""}
	if code := cliMain(args, &stdout, &stderr); code != 0 {
		t.Fatalf("empty managed ingest = %d %s %s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "not-yet-created")); !os.IsNotExist(err) {
		t.Fatalf("created agent root: %v", err)
	}
}

func TestRemoteSetupDryRunAndSecretHandling(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	home := t.TempDir()
	savedHome := filepath.Join(home, ".ohya", "setup")
	if err := os.MkdirAll(savedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savedHome, "connection.json"), []byte("not a connection file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("OHYA_TEST_JOIN_CODE", "ohya1.synthetic-one-time-code.tcaddress")
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"setup", "--dry-run", "--no-agents", "--no-service", "--no-modify-path", "--state", state, "--join-code-env", "OHYA_TEST_JOIN_CODE", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("remote plan %d %s %s", code, stdout.String(), stderr.String())
	}
	if bytes.Contains(stdout.Bytes(), []byte("synthetic-one-time")) || bytes.Contains(stderr.Bytes(), []byte("synthetic-one-time")) {
		t.Fatal("join code leaked")
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("dry run created state")
	}
	t.Setenv("OHYA_TEST_JOIN_CODE", "retired-format:code")
	stdout.Reset()
	stderr.Reset()
	code = cliMain([]string{"setup", "--no-agents", "--no-service", "--no-modify-path", "--state", state, "--join-code-env", "OHYA_TEST_JOIN_CODE", "--json"}, &stdout, &stderr)
	if code != 2 || !bytes.Contains(stderr.Bytes(), []byte("ohya1")) {
		t.Fatalf("retired code format exit %d: %s %s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = cliMain([]string{"setup", "--local", "--remote", "--dry-run", "--state", state, "--json"}, &stdout, &stderr)
	if code != 2 || !bytes.Contains(stderr.Bytes(), []byte("--local cannot be combined with remote setup")) {
		t.Fatalf("conflicting mode exit %d: %s %s", code, stdout.String(), stderr.String())
	}
}

func TestDoctorUnderstandsRemoteSetupWithoutCreatingLocalMemory(t *testing.T) {
	state := t.TempDir()
	if err := setup.SaveConnection(state, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"doctor", "--state", state, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("remote doctor %d %s %s", code, stdout.String(), stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte("no local database is required")) {
		t.Fatal(stdout.String())
	}
	if _, err := os.Stat(filepath.Join(state, "hub.db")); !os.IsNotExist(err) {
		t.Fatal("created local database")
	}
	if _, err := os.Stat(filepath.Join(state, "join")); !os.IsNotExist(err) {
		t.Fatal("created remote state")
	}
}

func TestSetupPreservesStablePackageManagerLink(t *testing.T) {
	dir := t.TempDir()
	actual := filepath.Join(dir, "Cellar", "ohya", "0.1.0", "ohya")
	if err := os.MkdirAll(filepath.Dir(actual), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(actual, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "ohya")
	if err := os.Symlink(actual, link); err != nil {
		t.Fatal(err)
	}
	if got := stableBinaryPath(actual, link); got != link {
		t.Fatalf("registered %s instead of stable link", got)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("different"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := stableBinaryPath(actual, other); got != actual {
		t.Fatalf("adopted another executable: %s", got)
	}
}

func childRunWrapper(t *testing.T, dir string) string {
	t.Helper()
	wrapper := filepath.Join(dir, "ohya-wrapper")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\\''") + "'"
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+quoted+" child-run \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func serviceArgs(args ...string) string {
	if runtime.GOOS == "darwin" {
		return "<string>" + strings.Join(args, "</string><string>") + "</string>"
	}
	return `"` + strings.Join(args, `" "`) + `"`
}

func setupServiceHarness(t *testing.T) (run func(extra ...string) string, state string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	state = filepath.Join(t.TempDir(), "state")
	previous := serviceRunnersHook
	serviceRunnersHook = func() (func(context.Context, []string) error, func(context.Context, []string) error) {
		notLoaded := func(context.Context, []string) error { return errors.New("not loaded in tests") }
		noOp := func(context.Context, []string) error { return nil }
		return noOp, notLoaded
	}
	t.Cleanup(func() { serviceRunnersHook = previous })
	binary := childRunWrapper(t, t.TempDir())
	service, err := setup.MemoryService.Plan(runtime.GOOS, home, state, binary, nil)
	if err != nil {
		t.Fatal(err)
	}
	run = func(extra ...string) string {
		t.Helper()
		args := append([]string{"setup", "--state", state, "--binary", binary, "--no-agents", "--no-modify-path"}, extra...)
		var stdout, stderr bytes.Buffer
		if code := cliMain(args, &stdout, &stderr); code != 0 {
			t.Fatalf("setup exited with %d; stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
		unit, err := os.ReadFile(service.Path)
		if err != nil {
			t.Fatalf("service file: %v", err)
		}
		return string(unit)
	}
	return run, state
}

func TestSetupServicePreservesExcludeFlags(t *testing.T) {
	run, state := setupServiceHarness(t)

	guardian := filepath.Join(t.TempDir(), "guardian", "*")
	secret := "/opt/sessions/secret-*.jsonl"
	first := run("--exclude", guardian, "--exclude", secret)
	for _, want := range []string{"--exclude", guardian, secret} {
		if !strings.Contains(first, want) {
			t.Fatalf("planned unit lacks %s:\n%s", want, first)
		}
	}

	if regenerated := run(); regenerated != first {
		t.Fatalf("a regenerated service lost the exclude flags:\n%s\n%s", first, regenerated)
	}
	saved, err := setup.LoadPreferences(state)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Flags["exclude"] != guardian+"\n"+secret {
		t.Fatalf("saved excludes = %q", saved.Flags["exclude"])
	}
}

func TestSetupServicePassesTheCodexArchivedRoot(t *testing.T) {
	run, state := setupServiceHarness(t)
	codexHome := filepath.Join(t.TempDir(), "codex")
	t.Setenv("CODEX_HOME", codexHome)
	unit := run()
	for _, want := range []string{serviceArgs("--codex-root", filepath.Join(codexHome, "sessions")), serviceArgs("--codex-archived-root", filepath.Join(codexHome, "archived_sessions"))} {
		if !strings.Contains(unit, want) {
			t.Fatalf("the unit lacks %s:\n%s", want, unit)
		}
	}

	t.Setenv("CODEX_HOME", "")
	if rerun := run(); rerun != unit {
		t.Fatalf("a rerun without CODEX_HOME changed the roots of the service:\n%s\n%s", unit, rerun)
	}
	saved, err := setup.LoadPreferences(state)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Flags["codex-archived-root"] != filepath.Join(codexHome, "archived_sessions") {
		t.Fatalf("saved archived root = %q", saved.Flags["codex-archived-root"])
	}
}

func TestSetupServicePassesAnEmptyCodexArchivedRoot(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	run, _ := setupServiceHarness(t)
	unit := run("--codex-archived-root", "")
	if !strings.Contains(unit, serviceArgs("--codex-archived-root", "")) {
		t.Fatalf("the unit lacks the empty archived root:\n%s", unit)
	}

	if rerun := run(); rerun != unit {
		t.Fatalf("a rerun without the flag lost the saved opt-out:\n%s\n%s", unit, rerun)
	}
}

func TestSetupServiceOmitsTheDefaultCodexArchivedRoot(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	run, _ := setupServiceHarness(t)
	if unit := run(); strings.Contains(unit, "--codex-archived-root") {
		t.Fatalf("the default archived root was passed to the service:\n%s", unit)
	}
}

func TestPrintSetupResultMarksHealthyStatusesAsSuccess(t *testing.T) {
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("NO_COLOR", "")
	cases := map[string]string{
		"running":    "✓",
		"ready":      "✓",
		"saved":      "✓",
		"configured": "✓",
		"not needed": "·",
		"unchanged":  "·",
		"failed":     "✗",
		"planned":    "○",
		"warning":    "▲",
		"changed":    "▲",
	}
	for status, mark := range cases {
		var out bytes.Buffer
		printSetupResult(&out, setup.Result{Component: "service", Status: status})
		if !strings.Contains(out.String(), mark) {
			t.Errorf("status %q printed %q; want mark %q", status, out.String(), mark)
		}
	}
}
