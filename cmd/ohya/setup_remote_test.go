package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/registry"
)

var remotePairingFiles = []string{
	"join/device.json",
	"join/credential.json",
	"join/hub-address.json",
	"join/setup/connection.json",
	"setup/connection.json",
}

func readRemotePairing(t *testing.T, state string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range remotePairingFiles {
		raw, err := os.ReadFile(filepath.Join(state, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(raw)
	}
	return files
}

func hubDeviceIDs(t *testing.T, hubState string) []string {
	t.Helper()
	regDB, err := sql.Open("sqlite3", "file:"+filepath.Join(hubState, registry.FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer regDB.Close()
	rows, err := regDB.Query(`SELECT device_id FROM devices`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestRemoteSetupPairsAndResumes(t *testing.T) {
	if testing.Short() {
		t.Skip("remote setup transport test")
	}
	t.Parallel()
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub-state")
	hubDB := filepath.Join(dir, "hub.db")
	regionFile := writeDERPRegionFile(t, startLocalDERP(t))
	serveCmd, _, _, _ := startServeChild(t, hubDB, hubState, regionFile)
	defer func() {
		if serveCmd.ProcessState == nil {
			_ = serveCmd.Process.Kill()
			serveCmd.Wait()
		}
	}()
	code := inviteCode(t, hubState)
	env := map[string]string{"OHYA_SETUP_TEST_CODE": code}
	rt := setupRuntime{
		getenv:   func(k string) string { return env[k] },
		unsetenv: func(k string) error { delete(env, k); return nil },
	}
	wrapper := filepath.Join(dir, "ohya-wrapper")
	quoted := "'" + strings.ReplaceAll(os.Args[0], "'", "'\\''") + "'"
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+quoted+" child-run \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "setup-state")
	base := []string{"--state", state, "--binary", wrapper, "--no-agents", "--no-service", "--no-modify-path", "--json"}
	var stdout, stderr bytes.Buffer
	first := append(append([]string{}, base...), "--join-code-env", "OHYA_SETUP_TEST_CODE")
	if err := runSetupCommandWith(first, &stdout, &stderr, rt); err != nil {
		t.Fatalf("remote setup: %v; %s %s", err, stdout.String(), stderr.String())
	}
	if env["OHYA_SETUP_TEST_CODE"] != "" {
		t.Fatal("code remains in process environment")
	}
	if bytes.Contains(stdout.Bytes(), []byte(code)) || bytes.Contains(stderr.Bytes(), []byte(code)) {
		t.Fatal("join code leaked to setup output")
	}
	settings, err := os.ReadFile(filepath.Join(state, "setup", "connection.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(settings, []byte(code)) {
		t.Fatal("join code persisted in setup settings")
	}
	if _, err := os.Stat(filepath.Join(state, "hub.db")); !os.IsNotExist(err) {
		t.Fatal("remote setup created local memory")
	}
	if _, err := os.Stat(filepath.Join(state, "join", "credential.json")); err != nil {
		t.Fatal("remote setup paired no device")
	}
	if _, err := os.Stat(filepath.Join(state, "join", "hub-address.json")); err != nil {
		t.Fatal("remote setup saved no hub address")
	}
	paired := readRemotePairing(t, state)
	deviceID := readDeviceID(t, filepath.Join(state, "join"))
	if ids := hubDeviceIDs(t, hubState); len(ids) != 1 || ids[0] != deviceID {
		t.Fatalf("the hub holds devices %v after the first setup; want the paired device %s alone", ids, deviceID)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runSetupCommandWith(base, &stdout, &stderr, rt); err != nil {
		t.Fatalf("resume setup: %v; %s %s", err, stdout.String(), stderr.String())
	}
	resumed := readRemotePairing(t, state)
	for _, name := range remotePairingFiles {
		if resumed[name] != paired[name] {
			t.Fatalf("the resume changed %s; the device must keep its identity, credential, hub address, and binding", name)
		}
	}
	if ids := hubDeviceIDs(t, hubState); len(ids) != 1 || ids[0] != deviceID {
		t.Fatalf("the hub holds devices %v after the resume; want the device %s alone", ids, deviceID)
	}
	if logged := stderr.String(); !strings.Contains(logged, "hub answers through a") {
		t.Fatalf("the resume did not reach the hub with the kept pairing; want the transport report of the join in stderr:\n%s", logged)
	}
}
