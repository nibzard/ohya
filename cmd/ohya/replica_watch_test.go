package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/replica"
)

func TestRepeatedReplicaSyncKeepsTheReplicaAndPrintsOnlyChanges(t *testing.T) {
	_, srv := setupCLIFakeReplica(t, "hub-watch", "ohya_rep_cli")
	state := t.TempDir()
	repDir := filepath.Join(state, "replica")
	var out bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-watch", "--token", "ohya_rep_cli", "--state", repDir}, &out, &out); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, out.String())
	}

	var log bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		repeatReplicaSync(ctx, repDir, 20*time.Millisecond, &log)
	}()
	waitForAttempt(t, repDir, func(a replica.Attempt) bool { return a.OK })
	published, err := os.ReadFile(replica.DBPath(repDir))
	if err != nil {
		t.Fatal(err)
	}

	srv.Close()
	waitForAttempt(t, repDir, func(a replica.Attempt) bool { return !a.OK && a.AtMS > a.Since })
	cancel()
	<-done

	if got := strings.Count(log.String(), "replica sync ok"); got != 1 {
		t.Fatalf("the loop printed %d ok lines; want one for the first success:\n%s", got, log.String())
	}
	if got := strings.Count(log.String(), "replica sync failed"); got != 1 {
		t.Fatalf("the loop printed %d failure lines over several failed attempts; want one:\n%s", got, log.String())
	}
	after, err := os.ReadFile(replica.DBPath(repDir))
	if err != nil || !bytes.Equal(after, published) {
		t.Fatalf("the failed attempts changed the published replica.db (%v)", err)
	}

	data, err := buildStatus(context.Background(), statusOptions{
		stateDir:   state,
		setupState: state,
		dbPath:     filepath.Join(state, "hub.db"),
		home:       state,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
		probePID:   func(int) string { return "running" },
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := data.Replica
	if r == nil || r.HubID != "hub-watch" || r.LastAttempt == nil || r.LastAttempt.OK || r.LastAttempt.Code == "" {
		t.Fatalf("status replica = %+v; want hub-watch with the failed last attempt and its code", r)
	}
	var text bytes.Buffer
	writeStatusText(&text, data)
	if !strings.Contains(text.String(), "Replica") || !strings.Contains(text.String(), "last sync failed") {
		t.Fatalf("status text lacks the replica row with the failure:\n%s", text.String())
	}
}

func TestReplicaSyncRejectsEveryWithJSON(t *testing.T) {
	var out bytes.Buffer
	err := run([]string{"replica", "sync", "--state", t.TempDir(), "--every", "1m", "--json"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "--every and --json") {
		t.Fatalf("sync --every --json = %v; want the usage error", err)
	}
}

func TestSetupInstallsTheReplicaServiceOnlyForAnEnrolledReplica(t *testing.T) {
	state := t.TempDir()
	if _, ok := replicaServiceArgs(state); ok {
		t.Fatal("setup planned the replica service without replica_config.json")
	}
	repDir := filepath.Join(state, "replica")
	if err := replica.SaveConfig(repDir, replica.Config{EndpointURL: "https://example.invalid", HubID: "hub_x", Token: "ohya_rep_x"}); err != nil {
		t.Fatal(err)
	}
	args, ok := replicaServiceArgs(state)
	if !ok || strings.Join(args, " ") != "replica sync --state "+repDir+" --every 5m0s" {
		t.Fatalf("replica service args = %q (%v)", args, ok)
	}
}

func waitForAttempt(t *testing.T, dir string, done func(replica.Attempt) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if a, err := replica.LoadAttempt(dir); err == nil && done(a) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the loop did not reach the expected attempt within 10 s")
}
