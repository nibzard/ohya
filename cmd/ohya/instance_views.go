package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/nibzard/ohya/internal/observe"
)

func checkInstanceFilter(c *commandFlagSet, role, instanceID string) error {
	if _, ok := observe.ParseRole(role); role != "" && !ok {
		return c.usageErrorf("--role must be one of serve, join, ingest, mcp")
	}
	if instanceID != "" && !observe.ValidInstanceID(instanceID) {
		return c.usageErrorf("--instance must be the id of one instance: 32 lowercase hex characters")
	}
	return nil
}

func loadInstanceViews(stateDir, instanceID string) (views []observe.InstanceView, truncated bool, findings []statusFinding, err error) {
	dir := filepath.Join(stateDir, "observe")
	if instanceID != "" {
		view, err := observe.LoadInstanceView(dir, instanceID)
		if errors.Is(err, observe.ErrInstanceNotFound) {
			return nil, false, []statusFinding{instanceNotFoundFinding(stateDir, instanceID)}, nil
		}
		if err != nil {
			return nil, false, nil, err
		}
		return []observe.InstanceView{view}, false, nil, nil
	}
	views, truncated, err = observe.DiscoverInstances(dir)
	if truncated {
		findings = []statusFinding{{
			Code: "discovery_truncated", Severity: sevWarn,
			Evidence: fmt.Sprintf("more than %d live instances publish under %s", observe.MaxLiveInstances, stateDir),
			Hint:     "pass --instance or --role to select one instance explicitly",
		}}
	}
	return views, truncated, findings, err
}
