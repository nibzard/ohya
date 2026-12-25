package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/install"
	"github.com/nibzard/ohya/internal/setup"
	"github.com/nibzard/ohya/internal/store"
)

func TestParseInstallArgsAgreesWithSetup(t *testing.T) {
	for _, test := range []struct {
		args    []string
		wantDry bool
	}{
		{args: []string{"-dry-run"}, wantDry: true},
		{args: []string{"--dry-run"}, wantDry: true},
		{args: []string{"-dry-run=TRUE", "--"}, wantDry: true},
		{args: []string{"--dry-run=1", "--no-agents"}, wantDry: true},
		{args: []string{"--dry-run", "-dry-run=false"}},
		{args: []string{"--dry-run", "--dry-run=0"}},
		{args: []string{"--state", "-dry-run"}},
	} {
		_, _, dry, setupArgs, err := parseInstallArgs(test.args, "/default/bin")
		if err != nil {
			t.Fatalf("parseInstallArgs(%q): %v", test.args, err)
		}
		c, flags := newSetupFlags("", "")
		if err := c.parse(setupArgs, io.Discard); err != nil {
			t.Fatalf("setup parse(%q): %v", setupArgs, err)
		}
		if dry != test.wantDry || *flags.dry != test.wantDry {
			t.Fatalf("args %q: install dry run = %v, setup dry run = %v, want %v", test.args, dry, *flags.dry, test.wantDry)
		}
	}
}

func TestParseInstallArgsForwardsSetupFlags(t *testing.T) {
	args := []string{"-bin-dir", "/opt/bin", "--exclude", "old", "-version=v1.2.3",
		"--exclude=", "--exclude", "first", "-dry-run", "--exclude", "second"}
	dir, version, dry, setupArgs, err := parseInstallArgs(args, "/default/bin")
	if err != nil || dir != "/opt/bin" || version != "v1.2.3" || !dry {
		t.Fatalf("parseInstallArgs = %q, %q, %v, %v", dir, version, dry, err)
	}
	c, flags := newSetupFlags("", "")
	if err := c.parse(setupArgs, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !*flags.dry || !slices.Equal(*flags.excludes, []string{"first", "second"}) {
		t.Fatalf("setup dry run = %v, excludes = %q", *flags.dry, *flags.excludes)
	}
}

func TestParseInstallArgsRejectsInvalidFlagsBeforeInstall(t *testing.T) {
	for _, args := range [][]string{
		{"-bin-dir"}, {"--version"}, {"-dry-run=invalid"},
		{"---dry-run"}, {"--", "-dry-run"}, {"--no-such-flag", "-dry-run"},
	} {
		if _, _, _, _, err := parseInstallArgs(args, "/default/bin"); err == nil {
			t.Fatalf("parseInstallArgs(%q) succeeded", args)
		}
	}
}

func TestInstallCommandRestoresPreviousExecutableOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wasLoaded bool
		failure   string
	}{
		{name: "migration_failure", wasLoaded: true, failure: "migration"},
		{name: "start_failure", wasLoaded: true, failure: "start"},
		{name: "stopped_service_migration_failure", wasLoaded: false, failure: "migration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			binDir := filepath.Join(root, "bin")
			stateDir := filepath.Join(home, ".ohya")
			if err := os.MkdirAll(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}

			oldSrc := filepath.Join(root, "old-ohya")
			newSrc := filepath.Join(root, "new-ohya")
			oldBytes := []byte("#!/bin/sh\necho old-binary\n")
			newBytes := []byte("#!/bin/sh\necho new-binary\n")
			if err := os.WriteFile(oldSrc, oldBytes, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(newSrc, newBytes, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := install.Binary(context.Background(), oldSrc, binDir); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(binDir, "ohya")
			receiptBefore, err := os.ReadFile(filepath.Join(binDir, ".ohya-install.json"))
			if err != nil {
				t.Fatal(err)
			}

			oldUnit, err := setup.MemoryService.Plan(runtime.GOOS, home, stateDir, target, []string{"ingest", "--state", stateDir})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := setup.ApplyFile(oldUnit.Path, filepath.Join(stateDir, "setup", "service.json"), oldUnit.Content); err != nil {
				t.Fatal(err)
			}
			if tc.failure == "migration" {
				hub, err := store.Open(context.Background(), filepath.Join(stateDir, "hub.db"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := hub.Writer().Exec(`DELETE FROM schema_migrations WHERE version = (SELECT max(version) FROM schema_migrations)`); err != nil {
					t.Fatal(err)
				}
				if _, err := hub.Writer().Exec(`UPDATE schema_migrations SET checksum = 'bad' WHERE version = 1`); err != nil {
					t.Fatal(err)
				}
				if err := hub.Close(); err != nil {
					t.Fatal(err)
				}
			}

			previous := serviceRunnersHook
			var restartedWith []byte
			starts := 0
			serviceRunnersHook = func() (func(context.Context, []string) error, func(context.Context, []string) error) {
				run := func(_ context.Context, args []string) error {
					if command := strings.Join(args, " "); strings.Contains(command, "restart ohya.service") || strings.Contains(command, "kickstart -k") {
						starts++
						if tc.failure == "start" && starts == 1 {
							return errors.New("new service failed")
						}
						restartedWith, _ = os.ReadFile(target)
					}
					return nil
				}
				loaded := func(context.Context, []string) error {
					if tc.wasLoaded {
						return nil
					}
					return errors.New("not loaded")
				}
				return run, loaded
			}
			t.Cleanup(func() { serviceRunnersHook = previous })

			var stdout, stderr bytes.Buffer
			args := []string{"--bin-dir", binDir, "--state", stateDir, "--no-agents", "--no-modify-path"}
			err = runInstallCommandWith(args, &stdout, &stderr, home, newSrc, setupRuntime{home: home})
			if !errors.Is(err, errSetupIncomplete) {
				t.Fatalf("install err = %v, want errSetupIncomplete (stdout=%s stderr=%s)", err, stdout.String(), stderr.String())
			}

			gotBytes, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(gotBytes, oldBytes) {
				t.Fatalf("installed binary = %q, want restored %q", gotBytes, oldBytes)
			}
			if tc.wasLoaded && !bytes.Equal(restartedWith, oldBytes) {
				t.Fatalf("rollback restarted service with %q, want %q", restartedWith, oldBytes)
			}
			receiptAfter, err := os.ReadFile(filepath.Join(binDir, ".ohya-install.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(receiptAfter, receiptBefore) {
				t.Fatalf("install receipt = %s, want %s", receiptAfter, receiptBefore)
			}
			if !strings.Contains(stderr.String(), "previous executable restored at "+target) {
				t.Fatalf("stderr missing restore notice: %s", stderr.String())
			}
		})
	}
}
