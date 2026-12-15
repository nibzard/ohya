package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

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
