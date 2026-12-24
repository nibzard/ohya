package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/replica"
	"github.com/nibzard/ohya/internal/store"
)

type switchableHub struct {
	down      bool
	hubID     string
	queries   int
	annotates int
	diagnosed int
}

func (h *switchableHub) Query(ctx context.Context, query string) (memory.Result, error) {
	h.queries++
	if h.down {
		return memory.Result{}, hubsync.ErrTransport
	}
	return memory.Result{Columns: []string{"from"}, Rows: [][]any{{"hub"}}, RowCount: 1}, nil
}

func (h *switchableHub) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	h.annotates++
	if h.down {
		return store.AnnotateResult{}, hubsync.ErrTransport
	}
	return store.AnnotateResult{Applied: 1}, nil
}

func (h *switchableHub) Diagnostics(ctx context.Context) (hubsync.RemoteStatus, error) {
	h.diagnosed++
	if h.down {
		return hubsync.RemoteStatus{}, hubsync.ErrTransport
	}
	return hubsync.RemoteStatus{HubID: h.hubID}, nil
}

func offlineDevice(t *testing.T) (joinDir, repDir string) {
	t.Helper()
	joinDir = filepath.Join(t.TempDir(), "join")
	repDir = replicaDirOfJoinState(joinDir)
	seedFallbackReplica(t, seedRecallDatabase(t), repDir, 2*time.Hour)
	if err := os.MkdirAll(joinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return joinDir, repDir
}

func TestRemoteMCPFallsBackToTheReplicaOfTheJoinedHub(t *testing.T) {
	joinDir, repDir := offlineDevice(t)
	hub := &switchableHub{hubID: "hub_test"}
	b := newRemoteFallbackBackend(hub, joinDir, memory.Options{})
	defer b.close()

	if _, err := b.Query(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if got, err := device.LoadHubID(joinDir); err != nil || got != "hub_test" {
		t.Fatalf("after one query on the reachable hub the join state holds hub id %q (%v); want hub_test", got, err)
	}
	if _, err := b.Query(t.Context(), "SELECT 1"); err != nil || hub.diagnosed != 1 {
		t.Fatalf("the backend asked the hub for its id %d times (%v); want one time", hub.diagnosed, err)
	}

	hub.down = true
	res, err := b.Query(t.Context(), "SELECT count(*) AS n FROM sessions")
	if err != nil {
		t.Fatalf("query with the hub down and a replica of the same hub: %v", err)
	}
	if res.Source != "replica" || res.ReplicaAgeSeconds == nil || *res.ReplicaAgeSeconds < 7100 || *res.ReplicaAgeSeconds > 7300 {
		t.Fatalf("result = %+v; want source replica and an age of about 7200 s", res)
	}
	if !strings.Contains(res.Hint, "primary hub is unreachable") || res.RowCount != 1 || res.Rows[0][0] != int64(2) {
		t.Fatalf("result = %+v; want the 2 sessions of the replica and a hint that names the unreachable primary", res)
	}

	if _, err := b.AnnotateAs(t.Context(), "", json.RawMessage(`{"operations":[]}`)); !errors.Is(err, hubsync.ErrTransport) {
		t.Fatalf("annotate with the hub down = %v; want the transport failure of the hub", err)
	}
	if _, err := os.Stat(replica.DBPath(repDir) + "-wal"); err == nil {
		t.Fatal("annotate with the hub down left a WAL file next to the replica")
	}

	hub.down = false
	res, err = b.Query(t.Context(), "SELECT 1")
	if err != nil || res.Source != "" || res.Rows[0][0] != "hub" {
		t.Fatalf("query after the hub returns = (%+v, %v); want the answer of the hub", res, err)
	}
}

func TestRemoteMCPRefusesAReplicaOfAnotherHub(t *testing.T) {
	for _, tc := range []struct{ name, bound string }{
		{"no hub id recorded", ""},
		{"another hub", "hub_other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			joinDir, _ := offlineDevice(t)
			if tc.bound != "" {
				bindJoinState(t, joinDir, tc.bound)
			}
			b := newRemoteFallbackBackend(&switchableHub{down: true}, joinDir, memory.Options{})
			defer b.close()
			res, err := b.Query(t.Context(), "SELECT count(*) FROM sessions")
			if !errors.Is(err, hubsync.ErrTransport) || !strings.Contains(err.Error(), "not bound to this hub") || res.RowCount != 0 {
				t.Fatalf("query = (%+v, %v); want the failure of the hub and the hint about the binding", res, err)
			}
		})
	}
}

func TestRemoteMCPWithoutAReplicaReportsTheHub(t *testing.T) {
	joinDir := filepath.Join(t.TempDir(), "join")
	bindJoinState(t, joinDir, "hub_test")
	b := newRemoteFallbackBackend(&switchableHub{down: true}, joinDir, memory.Options{})
	defer b.close()
	_, err := b.Query(t.Context(), "SELECT 1")
	if !errors.Is(err, hubsync.ErrTransport) || strings.Contains(err.Error(), "bound") {
		t.Fatalf("query without a replica = %v; want only the failure of the hub", err)
	}
}

func TestBindingSkipsADeviceWithoutAReplica(t *testing.T) {
	joinDir := filepath.Join(t.TempDir(), "join")
	if err := os.MkdirAll(joinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hub := &switchableHub{hubID: "hub_test"}
	bindReplicaToJoinedHub(t.Context(), hub, joinDir, replicaDirOfJoinState(joinDir))
	if hub.diagnosed != 0 {
		t.Fatalf("a device without a replica asked the hub for its id %d times", hub.diagnosed)
	}
	if _, err := device.LoadHubID(joinDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a device without a replica recorded a hub id (%v)", err)
	}
}

func TestRemoteRecallFindsTheReplicaNextToTheJoinState(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "elsewhere", "join")
	target, err := resolveRecallTargetWithReplica(home, state, filepath.Join(home, ".ohya", "hub.db"), true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "elsewhere", "replica"); target.replicaDir != want {
		t.Fatalf("replica directory = %s; want %s next to the join state", target.replicaDir, want)
	}
}
