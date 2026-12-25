package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/transport/address/addresstest"
)

func observeTreeExists(t *testing.T, stateDir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(stateDir, "observe"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func TestTelemetryOffCreatesNothing(t *testing.T) {
	for _, role := range []observe.Role{observe.RoleServe, observe.RoleMCP} {
		state := filepath.Join(t.TempDir(), "state")
		telem := startTelemetry(state, false, nil, role)
		telem.close()
		if observeTreeExists(t, state) {
			t.Fatalf("%s with --observe off created an observe tree under %s", role, state)
		}
		if telem.usageSink() != nil {
			t.Fatalf("%s with --observe off exposes a usage sink", role)
		}
	}
}

func TestTelemetryOnCreatesTheUsageSink(t *testing.T) {
	for _, role := range []observe.Role{observe.RoleServe, observe.RoleMCP} {
		state := filepath.Join(t.TempDir(), "state")
		telem := startTelemetry(state, true, nil, role)
		telem.close()
		if !observeTreeExists(t, state) {
			t.Fatalf("%s with --observe on created no observe tree under %s", role, state)
		}
		if telem.usageSink() == nil {
			t.Fatalf("%s with --observe on exposes no usage sink", role)
		}
	}
}

func TestMcpObserveOffWritesNoInstanceDirectory(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	cmd := exec.Command(os.Args[0], "child-mcp", "--db", dbPath, "--state", stateDir, "--observe", "off")
	session := connectMcpProcess(t, cmd)

	if result := callSql(t, session, "SELECT count(*) FROM events"); result.IsError {
		t.Fatalf("query failed: %+v", result)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close client session: %v", err)
	}
	if observeTreeExists(t, stateDir) {
		t.Fatalf("mcp with --observe off created an observe tree under %s", stateDir)
	}
}

func TestServeObserveOffCreatesNoInstanceDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end stack test")
	}
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub-state")
	hubDB := filepath.Join(dir, "hub", "hub.db")
	regionFile := writeDERPRegionFile(t, addresstest.StartDERP(t))

	serveCmd, serveLog, _ := startServeChild(t, hubDB, hubState, regionFile, "--observe", "off")
	stopChild(t, serveCmd, serveLog, 30*time.Second)
	if observeTreeExists(t, hubState) {
		t.Fatalf("serve with --observe off created an observe tree under %s", hubState)
	}
}
