package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

type serviceSetupPhase uint8

const (
	servicePhasePreflight serviceSetupPhase = iota
	servicePhaseStopped
	servicePhaseRecovered
	servicePhaseMigrated
	servicePhaseUnitWritten
	servicePhaseRunning
)

type serviceSetupState struct {
	phase          serviceSetupPhase
	wasActive      bool
	stopped        bool
	recoveryPath   string
	schemaMigrated bool
	unitWritten    bool
}

func configureService(ctx context.Context, o Options, service Service) []Result {
	return configureOwnedService(ctx, o, service, "service", "service.json", true)
}

func configureOwnedService(ctx context.Context, o Options, service Service, component, receiptName string, withRecovery bool) (results []Result) {
	result := Result{Component: component, Status: "failed"}
	receipt := filepath.Join(o.Clients.State, "setup", receiptName)
	if service.StderrPath != "" {
		if err := PrepareStderrLog(service.StderrPath); err != nil {
			result.Detail = err.Error()
			return append(results, result)
		}
	}
	_ = observe.CleanStaleInstances(filepath.Join(o.Clients.State, "observe"), observe.NewSystemClock())
	state := serviceSetupState{
		phase:     servicePhasePreflight,
		wasActive: o.LoadedService(ctx, service.Loaded) == nil,
	}
	original, readErr := readRegular(service.Path)
	owned, receiptErr := loadFileReceipt(receipt)
	var err error
	switch {
	case receiptErr != nil && !os.IsNotExist(receiptErr):
		err = receiptErr
	case state.wasActive && os.IsNotExist(receiptErr):
		err = errors.New("an unowned ohya service is already loaded")
	case readErr != nil && !os.IsNotExist(readErr):
		err = readErr
	case readErr == nil && os.IsNotExist(receiptErr):
		err = fmt.Errorf("%s is not owned by setup", service.Path)
	case receiptErr == nil && owned.Path != service.Path:
		err = errors.New("setup receipt belongs to another service")
	case readErr == nil && !bytes.Equal(original, owned.Content) && !bytes.Equal(original, owned.Previous):
		err = fmt.Errorf("%s has been edited; preserve it", service.Path)
	}
	if err == nil && state.wasActive {
		if err = runServiceCommands(ctx, service.Stop, o.RunService); err == nil {
			state.stopped = true
			state.phase = servicePhaseStopped
		}
	}
	if err == nil && withRecovery {
		var recovery Result
		recovery, err = recoveryPoint(ctx, o)
		if recovery.Component != "" {
			results = append(results, recovery)
		}
		if err == nil {
			state.phase = servicePhaseRecovered
			if recovery.Status == "saved" {
				state.recoveryPath, _, _ = strings.Cut(recovery.Detail, "; ")
			}
		}
	}
	if err == nil && withRecovery {
		var migration Result
		migration, err = migrateDatabase(ctx, o)
		if migration.Component != "" {
			results = append(results, migration)
		}
		if err == nil {
			state.phase = servicePhaseMigrated
			if migration.Status == "updated" {
				state.schemaMigrated = true
			}
		}
	}
	if err == nil {
		result.Changed, err = ApplyFile(service.Path, receipt, service.Content)
		if err == nil {
			state.unitWritten = result.Changed
			state.phase = servicePhaseUnitWritten
		}
	}
	if err == nil {
		err = runServiceCommands(ctx, service.Start, o.RunService)
	}
	if err == nil {
		if err = waitService(ctx, service, o.RunService); err == nil {
			state.phase = servicePhaseRunning
		}
	}
	if err != nil {
		result.Detail = err.Error()
		if (state.stopped && len(original) > 0) || (len(original) == 0 && state.unitWritten) {
			recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
			defer cancel()
			if state.stopped && len(original) > 0 {
				if restoreErr := restoreService(recoveryCtx, o, service, receipt, original); restoreErr != nil {
					result.Detail += "; previous service could not restart: " + restoreErr.Error()
				} else {
					result.Detail += "; previous service restored"
				}
			} else if len(original) == 0 && state.unitWritten {
				if cleanupErr := cleanupInstalledService(recoveryCtx, o, service, receipt); cleanupErr != nil {
					result.Detail += "; newly installed service could not be removed: " + cleanupErr.Error()
				} else {
					result.Changed = false
					result.Detail += "; newly installed service removed"
				}
			}
		}
		if state.schemaMigrated {
			result.Detail += schemaMigratedDetail(state.recoveryPath)
		}
	} else {
		result.Status = "running"
		result.Detail = "History imports in the background; run ohya doctor to check sources."
		if component == "hub-service" {
			result.Detail = "The hub serves devices; run ohya devices invite for another code."
		}
	}
	return append(results, result)
}

func cleanupInstalledService(ctx context.Context, o Options, service Service, receipt string) error {
	if o.LoadedService(ctx, service.Loaded) == nil {
		if err := runServiceCommands(ctx, service.Stop, o.RunService); err != nil {
			return err
		}
	}
	_, err := RemoveFile(receipt)
	return err
}

func schemaMigratedDetail(recoveryPath string) string {
	if recoveryPath != "" {
		return fmt.Sprintf("; database schema was already migrated (recovery point: %s)", recoveryPath)
	}
	return "; database schema was already migrated"
}

func restoreService(ctx context.Context, o Options, service Service, receipt string, original []byte) error {
	if _, err := ApplyFile(service.Path, receipt, original); err != nil {
		return err
	}
	if o.LoadedService(ctx, service.Loaded) == nil {
		if err := runServiceCommands(ctx, service.Stop, o.RunService); err != nil {
			return err
		}
	}
	if err := runServiceCommands(ctx, service.Start, o.RunService); err != nil {
		return err
	}
	return waitService(ctx, service, o.RunService)
}
