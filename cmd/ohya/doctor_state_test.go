package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/setup"
)

func TestDoctorExplicitJoinStateTakesTheParentAsTheSetupState(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".ohya")
	join := filepath.Join(root, "join")
	if err := setup.SaveConnection(root, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(home, "ohya.service")
	writeFile(t, unit, "x")
	writeFile(t, filepath.Join(root, "setup", "service.json"), `{"path":"`+unit+`","content":"eA=="}`)
	var stdout, stderr bytes.Buffer
	inspect := func(context.Context, []string) error { return nil }
	if err := runDoctorCommandWith([]string{"--state", join, "--json"}, &stdout, &stderr, doctorRuntime{home: home, inspectRun: inspect}); err != nil {
		t.Fatalf("doctor: %v (stderr %q, stdout %s)", err, stderr.String(), stdout.String())
	}
	env := decodeEnvelope(t, stdout.String())
	var data doctorJSONData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	database := soleFinding(t, data.Findings, "database")
	if database.Severity != sevOK || !strings.Contains(database.Detail, "remote memory uses the paired hub") {
		t.Fatalf("database finding = %+v; want the finding of a joined device, because the parent of the join state is a remote setup", database)
	}
	integration := soleFinding(t, data.Findings, "setup:service")
	if integration.Severity != sevOK {
		t.Fatalf("setup:service finding = %+v; want the receipt of the parent setup state", integration)
	}
}

func TestDoctorUnusableCredentialIsAnIdentityError(t *testing.T) {
	stateDir := t.TempDir()
	id, err := device.LoadOrCreate(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(stateDir, device.CredentialFileName)
	writeFile(t, credential, "{not json")

	f := checkDeviceIdentity(stateDir)
	if f.Severity != sevError || !strings.Contains(f.Detail, device.CredentialFileName) || strings.Contains(f.Detail, id) {
		t.Fatalf("finding = %+v; want an error that names the credential and no device ID", f)
	}
	_, findings := checkJoinState(doctorOptions{stateDir: stateDir})
	if join := soleFinding(t, findings, "join_state"); f.Remedy != credentialRemedy || join.Remedy != credentialRemedy {
		t.Fatalf("remedies = %q and %q; want the remedy of the credential in both checks", f.Remedy, join.Remedy)
	}

	if err := os.Remove(credential); err != nil {
		t.Fatal(err)
	}
	f = checkDeviceIdentity(stateDir)
	if f.Severity != sevOK || !strings.Contains(f.Detail, id) {
		t.Fatalf("finding = %+v; want the device that %s names", f, device.FileName)
	}
}
