package main

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/replica"
)

const unboundReplicaHint = "the local replica is not bound to this hub; run one remote query while the hub is reachable, or check that the replica and the join state belong to the same hub"

type hubDiagnoser interface {
	Diagnostics(ctx context.Context) (hubsync.RemoteStatus, error)
}

func replicaDirOfJoinState(joinDir string) string {
	return filepath.Join(filepath.Dir(joinDir), "replica")
}

func hubUnreachable(err error) bool {
	var cErr *classifiedError
	return errors.Is(err, hubsync.ErrTransport) || (errors.As(err, &cErr) && cErr.code == "hub_unreachable")
}

func replicaOfJoinedHub(joinDir, replicaDir string) bool {
	hubID, err := device.LoadHubID(joinDir)
	if err != nil || hubID == "" {
		return false
	}
	st, err := replica.LoadState(replicaDir)
	return err == nil && st.HubID == hubID
}

func bindReplicaToJoinedHub(ctx context.Context, backend any, joinDir, replicaDir string) {
	if !hasLocalReplica(replicaDir) {
		return
	}
	if hubID, err := device.LoadHubID(joinDir); err == nil && hubID != "" {
		return
	}
	d, ok := backend.(hubDiagnoser)
	if !ok {
		return
	}
	st, err := d.Diagnostics(ctx)
	if err != nil || st.HubID == "" {
		return
	}
	_ = device.SaveHubID(joinDir, st.HubID)
}

func markReplicaResult(res memory.Result, replicaDir string) memory.Result {
	res.Source = "replica"
	res.ReplicaAgeSeconds = nil
	if st, err := replica.LoadState(replicaDir); err == nil {
		age := replica.AgeSeconds(st, time.Now())
		res.ReplicaAgeSeconds = &age
	}
	return res
}
