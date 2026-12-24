package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/store"
)

func TestSetupRestoresServiceAfterFailedUpgrade(t *testing.T) {
	for _, failure := range []string{"backup", "start"} {
		t.Run(failure, func(t *testing.T) {
			o := engineOptions(t)
			o.NoService = false
			o.NoAgents = true
			old, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, []string{"ingest", "--state", "/previous"})
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(o.Clients.State, "setup", "service.json")
			if _, err := ApplyFile(old.Path, receipt, old.Content); err != nil {
				t.Fatal(err)
			}
			if failure == "backup" {
				o.Database = filepath.Join(o.Clients.State, "hub.db")
				if err := os.WriteFile(o.Database, []byte("invalid database"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			o.LoadedService = func(context.Context, []string) error { return nil }
			starts := 0
			o.RunService = func(_ context.Context, args []string) error {
				if strings.Contains(strings.Join(args, " "), "restart ohya.service") {
					starts++
					if failure == "start" && starts == 1 {
						return errors.New("new service failed")
					}
				}
				return nil
			}
			o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }
			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("report %+v %v", report, err)
			}
			current, err := os.ReadFile(old.Path)
			if err != nil || !bytes.Equal(current, old.Content) {
				t.Fatal("lost previous service configuration")
			}
			last := report.Results[len(report.Results)-1]
			if !strings.Contains(last.Detail, "previous service restored") || starts == 0 {
				t.Fatalf("recovery %+v starts=%d", last, starts)
			}
		})
	}
}

func TestSetupRestartsAServiceItStoppedWhenItsUnitFileIsMissing(t *testing.T) {
	for _, refuseRestart := range []bool{false, true} {
		name := "restored"
		if refuseRestart {
			name = "restart refused"
		}
		t.Run(name, func(t *testing.T) {
			o := engineOptions(t)
			o.NoService = false
			o.NoAgents = true
			old, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, []string{"ingest", "--state", "/previous"})
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(o.Clients.State, "setup", "service.json")
			if _, err := ApplyFile(old.Path, receipt, old.Content); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(old.Path); err != nil {
				t.Fatal(err)
			}
			o.Database = filepath.Join(o.Clients.State, "hub.db")
			if err := os.WriteFile(o.Database, []byte("invalid database"), 0600); err != nil {
				t.Fatal(err)
			}
			dir := fakeSystemctl(t, "active")
			if refuseRestart {
				if err := os.WriteFile(filepath.Join(dir, "refuse-restart"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }
			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("report %+v %v", report, err)
			}
			last := report.Results[len(report.Results)-1]
			commands := systemctlCommands(t, dir)
			if !slices.Contains(commands, "--user disable --now ohya.service") {
				t.Fatalf("setup did not stop the service that the manager holds: %q", commands)
			}
			if refuseRestart {
				if last.Changed || !strings.Contains(last.Detail, "the memory service is stopped and could not restart") {
					t.Fatalf("a service left stopped is not named: %+v", last)
				}
				return
			}
			current, err := os.ReadFile(old.Path)
			if err != nil || !bytes.Equal(current, old.Content) {
				t.Fatalf("the owned unit file was not restored: %v", err)
			}
			if last.Changed || !strings.Contains(last.Detail, "previous service restored") {
				t.Fatalf("recovery %+v", last)
			}
			if !slices.Contains(commands, "--user restart ohya.service") {
				t.Fatalf("the service was not started again: %q", commands)
			}
		})
	}
}

func TestSetupCleansUpInitialInstallAfterStartFailure(t *testing.T) {
	for _, loadedOnStart := range []bool{false, true} {
		name := "unloaded"
		if loadedOnStart {
			name = "loaded"
		}
		t.Run(name, func(t *testing.T) {
			o := engineOptions(t)
			o.NoService = false
			o.NoAgents = true
			service, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, o.ServiceArgs)
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(o.Clients.State, "setup", "service.json")
			loaded := false
			stopped := false
			o.LoadedService = func(context.Context, []string) error {
				if loaded {
					return nil
				}
				return errors.New("not loaded")
			}
			o.RunService = func(_ context.Context, args []string) error {
				joined := strings.Join(args, " ")
				if !loadedOnStart && strings.Contains(joined, "enable ohya.service") {
					return errors.New("enable failed")
				}
				if loadedOnStart && strings.Contains(joined, "enable ohya.service") {
					loaded = true
				}
				if strings.Contains(joined, "restart ohya.service") {
					return errors.New("start failed")
				}
				if strings.Contains(joined, "disable --now ohya.service") {
					stopped = true
					loaded = false
				}
				return nil
			}
			o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }
			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("report %+v %v", report, err)
			}
			if _, err := os.Stat(service.Path); !os.IsNotExist(err) {
				t.Fatalf("half-installed unit survived: %v", err)
			}
			if _, err := os.Stat(receipt); !os.IsNotExist(err) {
				t.Fatalf("half-installed receipt survived: %v", err)
			}
			if stopped != loadedOnStart {
				t.Fatalf("stopped = %v, want %v", stopped, loadedOnStart)
			}
			last := report.Results[len(report.Results)-1]
			if last.Status != "failed" || last.Changed || !strings.Contains(last.Detail, "newly installed service removed") {
				t.Fatalf("cleanup result = %+v", last)
			}
		})
	}
}

func TestSetupUpgradeFailureNotesMigratedSchemaAndRecoveryPoint(t *testing.T) {
	o := serviceOptionsWithDatabase(t)
	createSchema9Database(t, o.Database)
	old, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, []string{"ingest", "--state", "/previous"})
	if err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(o.Clients.State, "setup", "service.json")
	if _, err := ApplyFile(old.Path, receipt, old.Content); err != nil {
		t.Fatal(err)
	}
	o.LoadedService = func(context.Context, []string) error { return nil }
	starts := 0
	o.RunService = func(_ context.Context, args []string) error {
		if strings.Contains(strings.Join(args, " "), "restart ohya.service") {
			starts++
			if starts == 1 {
				return errors.New("new service failed")
			}
		}
		return nil
	}
	o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }
	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("report %+v %v", report, err)
	}
	current, err := store.SchemaCurrent(context.Background(), o.Database)
	if err != nil || !current {
		t.Fatalf("schema current = %v, %v", current, err)
	}
	backup := backupResult(t, report)
	if backup.Status != "saved" || backup.Detail == "" {
		t.Fatalf("backup = %+v", backup)
	}
	last := report.Results[len(report.Results)-1]
	for _, want := range []string{"previous service restored", "database schema was already migrated", "see the backup result for the recovery point"} {
		if !strings.Contains(last.Detail, want) {
			t.Fatalf("detail %q missing %q", last.Detail, want)
		}
	}
}

func TestSetupCleansUpInitialInstallDisablesFailedOrInactiveLinuxUnit(t *testing.T) {
	for _, activeState := range []string{"failed", "inactive"} {
		t.Run(activeState, func(t *testing.T) {
			o := engineOptions(t)
			o.NoService = false
			o.NoAgents = true
			o.Platform = "linux"
			service, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, o.ServiceArgs)
			if err != nil {
				t.Fatal(err)
			}
			wantsLink := filepath.Join(o.Clients.Home, ".config", "systemd", "user", "default.target.wants", "ohya.service")
			receipt := filepath.Join(o.Clients.State, "setup", "service.json")

			dir := t.TempDir()
			script := `#!/bin/sh
dir="` + dir + `"
echo "$*" >> "$dir/commands"
active=$(cat "$dir/active")
case "$*" in
*" enable ohya.service"*)
	mkdir -p "` + filepath.Dir(wantsLink) + `"
	ln -s "` + service.Path + `" "` + wantsLink + `" ;;
*" disable --now ohya.service"*)
	rm -f "` + wantsLink + `"
	echo inactive > "$dir/active" ;;
*" restart ohya.service"*)
	echo ` + activeState + ` > "$dir/active"
	exit 1 ;;
esac
case "$*" in
*"--property=ActiveState --value"*) echo "$active" ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "active"), []byte("inactive\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			o.LoadedService = RunServiceLoaded
			o.RunService = RunServiceCommand
			o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }

			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("report %+v %v", report, err)
			}
			commands := systemctlCommands(t, dir)
			if !slices.Contains(commands, "--user disable --now ohya.service") {
				t.Fatalf("cleanup skipped disable --now for %s unit: %q", activeState, commands)
			}
			if _, err := os.Lstat(wantsLink); !os.IsNotExist(err) {
				t.Fatalf("dangling default.target.wants symlink remains: %v", err)
			}
			if _, err := os.Stat(service.Path); !os.IsNotExist(err) {
				t.Fatalf("unit file survived: %v", err)
			}
			if _, err := os.Stat(receipt); !os.IsNotExist(err) {
				t.Fatalf("receipt survived: %v", err)
			}
			last := report.Results[len(report.Results)-1]
			if last.Status != "failed" || last.Changed || !strings.Contains(last.Detail, "newly installed service removed") {
				t.Fatalf("cleanup result = %+v", last)
			}
		})
	}
}

func TestSetupRestoresRegisteredBinaryOnServiceFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wasLoaded bool
		failure   string
	}{
		{name: "loaded_migration", wasLoaded: true, failure: "migration"},
		{name: "loaded_start", wasLoaded: true, failure: "start"},
		{name: "stopped_migration", wasLoaded: false, failure: "migration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := engineOptions(t)
			o.NoService = false
			o.NoAgents = true
			old, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, []string{"ingest", "--state", "/previous"})
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(o.Clients.State, "setup", "service.json")
			if _, err := ApplyFile(old.Path, receipt, old.Content); err != nil {
				t.Fatal(err)
			}
			if tc.failure == "migration" {
				o.Database = filepath.Join(o.Clients.State, "hub.db")
				hub, err := store.Open(context.Background(), o.Database)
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
			binaryState := "old"
			o.InstallBinary = func(ctx context.Context) error {
				binaryState = "new"
				RegisterBinaryRollback(ctx, func(context.Context) error {
					binaryState = "old"
					return nil
				})
				return nil
			}
			o.LoadedService = func(context.Context, []string) error {
				if tc.wasLoaded {
					return nil
				}
				return errors.New("not loaded")
			}
			starts := 0
			restartedState := ""
			o.RunService = func(_ context.Context, args []string) error {
				if strings.Contains(strings.Join(args, " "), "restart ohya.service") {
					starts++
					if tc.failure == "start" && starts == 1 {
						return errors.New("start failed")
					}
					restartedState = binaryState
				}
				return nil
			}
			o.Verify = func(context.Context, Command) error { t.Fatal("verified failed setup"); return nil }

			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("report %+v %v", report, err)
			}
			if binaryState != "old" {
				t.Fatalf("binaryState = %q, want old", binaryState)
			}
			if tc.wasLoaded && restartedState != "old" {
				t.Fatalf("service restarted with binaryState = %q, want old", restartedState)
			}
			last := report.Results[len(report.Results)-1]
			if !strings.Contains(last.Detail, "previous executable restored") {
				t.Fatalf("detail %q missing binary restoration notice", last.Detail)
			}
		})
	}
}
