package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
)

var (
	ErrServiceNotConfigured = errors.New("owned service is not configured")
	ErrServiceUnitMissing   = errors.New("owned service unit file is missing")
)

type ServiceAction string

const (
	ServiceActionStatus  ServiceAction = "status"
	ServiceActionStart   ServiceAction = "start"
	ServiceActionStop    ServiceAction = "stop"
	ServiceActionRestart ServiceAction = "restart"
)

type ServiceControlOptions struct {
	State         string
	Kind          ServiceKind
	LoadedService func(context.Context, []string) error
	RunService    func(context.Context, []string) error
	Wait          func(context.Context, Service, func(context.Context, []string) error) error
}

type ServiceStatus struct {
	Service   string `json:"service"`
	Action    string `json:"action"`
	Installed bool   `json:"installed"`
	Edited    bool   `json:"edited"`
	Loaded    bool   `json:"loaded"`
	Running   bool   `json:"running"`
	Changed   bool   `json:"changed"`
	Path      string `json:"path,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

func ControlService(ctx context.Context, action ServiceAction, o ServiceControlOptions) (ServiceStatus, error) {
	switch action {
	case ServiceActionStatus, ServiceActionStart, ServiceActionStop, ServiceActionRestart:
	default:
		return ServiceStatus{}, fmt.Errorf("unknown service action %q", action)
	}
	loadedFn := o.LoadedService
	if loadedFn == nil {
		loadedFn = RunServiceLoaded
	}
	runFn := o.RunService
	if runFn == nil {
		runFn = RunServiceCommand
	}
	waitFn := o.Wait
	if waitFn == nil {
		waitFn = waitService
	}
	if action != ServiceActionStatus {
		unlock, err := Lock(o.State)
		if err != nil {
			return ServiceStatus{}, err
		}
		defer unlock()
	}
	status := ServiceStatus{Service: o.Kind.Component, Action: string(action)}
	receipt, err := loadFileReceipt(o.Kind.receiptPath(o.State))
	if errors.Is(err, os.ErrNotExist) {
		if action == ServiceActionStatus {
			status.Detail = "not configured; " + o.Kind.setupHint
			return status, nil
		}
		return ServiceStatus{}, fmt.Errorf("%w: %s", ErrServiceNotConfigured, o.Kind.Component)
	}
	if err != nil {
		return ServiceStatus{}, err
	}
	current, readErr := readRegular(receipt.Path)
	unitMissing := errors.Is(readErr, os.ErrNotExist)
	if readErr != nil && !unitMissing {
		return ServiceStatus{}, readErr
	}
	service, err := o.Kind.installed(o.State, receipt)
	if err != nil {
		return ServiceStatus{}, err
	}
	status.Path = receipt.Path
	status.Installed = !unitMissing
	status.Edited = !unitMissing && !bytes.Equal(current, receipt.Content) && !bytes.Equal(current, receipt.Previous)
	status.Loaded = loadedFn(ctx, service.Loaded) == nil
	status.Running = status.Loaded && runFn(ctx, service.Check) == nil

	switch {
	case action == ServiceActionStatus:
		switch {
		case unitMissing:
			status.Detail = "service unit file is missing; " + o.Kind.setupHint + " to recreate it"
		case status.Loaded && !status.Running:
			status.Detail = "the service is loaded but its check command reports no running process"
		case status.Edited:
			status.Detail = "unit file was edited after setup; preserved"
		}
		return status, nil
	case action == ServiceActionStop && !status.Loaded:
		status.Detail = "already stopped"
		return status, nil
	case action != ServiceActionStop && unitMissing:
		return ServiceStatus{}, fmt.Errorf("%w: %s", ErrServiceUnitMissing, receipt.Path)
	case action == ServiceActionStart && status.Running:
		status.Detail = "already running"
		return status, nil
	}

	if status.Loaded {
		if err := runServiceCommands(ctx, service.Stop, runFn); err != nil {
			return ServiceStatus{}, err
		}
	}
	if action != ServiceActionStop {
		if err := PrepareStderrLog(service.StderrPath); err != nil {
			return ServiceStatus{}, err
		}
		if err := runServiceCommands(ctx, service.Start, runFn); err != nil {
			return ServiceStatus{}, err
		}
		if err := waitFn(ctx, service, runFn); err != nil {
			return ServiceStatus{}, err
		}
	}
	status.Loaded = action != ServiceActionStop
	status.Running = status.Loaded
	status.Changed = true
	return status, nil
}

func runServiceCommands(ctx context.Context, commands [][]string, run func(context.Context, []string) error) error {
	for _, command := range commands {
		if err := run(ctx, command); err != nil {
			return err
		}
	}
	return nil
}
