package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

func TestStatusReportsFailedTelemetryWrites(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("a", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Counters["instrumentation_write_errors{write_target=history}"] = 2
		s.Counters["instrumentation_write_errors{write_target=snapshot}"] = 1
		s.WriteErrors = map[string]observe.WriteError{
			"history":  {Code: observe.WriteErrorPermission, Count: 2},
			"snapshot": {Code: observe.WriteErrorTooLarge, Count: 1},
		}
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("failed telemetry writes must degrade the report: %v (%s)", err, raw)
	}
	finding := findFinding(envelope.Data.Findings, "telemetry_write_failed")
	if finding == nil || finding.Severity != sevWarn {
		t.Fatalf("findings must report failed telemetry writes as a warning: %+v", envelope.Data.Findings)
	}
	for _, want := range []string{"3 failed telemetry writes", "history 2 permission", "snapshot 1 too_large"} {
		if !strings.Contains(finding.Evidence, want) {
			t.Errorf("evidence %q must name %q", finding.Evidence, want)
		}
	}
	if finding.Hint == "" {
		t.Error("the finding must carry a hint")
	}
	if hasFindingCode(envelope.Data.Findings, "observation_current", sevOK) {
		t.Error("a degraded report must not claim that no component is degraded")
	}
	instance := envelope.Data.Instances[0]
	if instance.WriteErrors["history"].Code != observe.WriteErrorPermission || instance.WriteErrors["snapshot"].Code != observe.WriteErrorTooLarge {
		t.Errorf("the instance must carry the cause codes: %+v", instance.WriteErrors)
	}
	var text, stderr bytes.Buffer
	if err := runStatusCommand([]string{"--state", dir, "--db", dbPath}, &text, &stderr); err != errDegraded {
		t.Fatalf("the text report must exit three: %v (%s)", err, text.String())
	}
	if !strings.Contains(text.String(), "telemetry_write_failed") || !strings.Contains(text.String(), "history 2 permission") {
		t.Errorf("the text report must print the finding with its causes: %s", text.String())
	}
}

func TestStatusNamesATargetThatHoldsNoCauseCode(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("b", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Counters["instrumentation_write_errors{write_target=log}"] = 2
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("a counted write failure must degrade the report: %v (%s)", err, raw)
	}
	finding := findFinding(envelope.Data.Findings, "telemetry_write_failed")
	if finding == nil {
		t.Fatalf("the counter alone must raise the finding: %+v", envelope.Data.Findings)
	}
	if !strings.Contains(finding.Evidence, "2 failed telemetry writes since start (log 2)") {
		t.Errorf("evidence = %q, want the count of the target that holds no code", finding.Evidence)
	}
}

func TestStatusReportsNoFailedTelemetryWritesForACleanInstance(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("c", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Counters["instrumentation_write_errors{write_target=snapshot}"] = 0
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatalf("an instance without failed writes must exit zero: %v (%s)", err, raw)
	}
	if findFinding(envelope.Data.Findings, "telemetry_write_failed") != nil {
		t.Errorf("a zero counter must not raise the finding: %+v", envelope.Data.Findings)
	}
}
