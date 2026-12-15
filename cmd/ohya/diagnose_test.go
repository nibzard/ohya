package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/setup"
)

func runDiagnoseForTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runDiagnoseCommand(args, &stdout, &stderr)
	return stderr.String(), err
}

func readDiagnoseArtifact(t *testing.T, path string) diagnoseData {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data diagnoseData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("artifact must decode: %v", err)
	}
	return data
}

func runDiagnoseInto(t *testing.T, output string, args ...string) diagnoseData {
	t.Helper()
	if _, err := runDiagnoseForTest(t, append(args, "--output", output, "--force")...); err != nil && !errors.Is(err, errDegraded) {
		t.Fatalf("diagnose failed: %v", err)
	}
	return readDiagnoseArtifact(t, output)
}

func TestDiagnoseStateDirectorySelectsItsHubDatabase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeDB := filepath.Join(home, ".ohya", "hub.db")
	writeFile(t, homeDB, strings.Repeat("h", 4096))
	stateDir := t.TempDir()
	stateDB := filepath.Join(stateDir, "hub.db")
	writeFile(t, stateDB, strings.Repeat("s", 300000))
	output := filepath.Join(stateDir, "diag.json")

	data := runDiagnoseInto(t, output, "--state", stateDir)
	if data.Status == nil {
		t.Fatal("status section missing")
	}
	if data.Status.Storage.Path == nil || *data.Status.Storage.Path != stateDB || data.Status.Storage.Files["db"] != 300000 {
		t.Fatalf("storage = %+v; want the sizes of %s, the hub.db of --state", data.Status.Storage, stateDB)
	}

	data = runDiagnoseInto(t, output, "--state", stateDir, "--db", homeDB)
	if data.Status.Storage.Path == nil || *data.Status.Storage.Path != homeDB || data.Status.Storage.Files["db"] != 4096 {
		t.Fatalf("storage = %+v; want the sizes of the --db database", data.Status.Storage)
	}
}

func TestDiagnoseExplicitJoinStateTakesTheParentAsTheSetupState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), ".ohya")
	join := filepath.Join(root, "join")
	if err := setup.SaveConnection(root, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, join, strings.Repeat("b", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"join"}
	})

	data := runDiagnoseInto(t, filepath.Join(t.TempDir(), "diagnose.json"), "--state", join)
	if data.Status == nil {
		t.Fatal("status section missing")
	}
	if data.Status.Topology.Mode != "remote" || data.Status.Storage.Location != "remote-hub" {
		t.Fatalf("topology = %+v, storage = %+v; want a joined device, because the parent of the join state is a remote setup",
			data.Status.Topology, data.Status.Storage)
	}
}

func TestDiagnoseExportsPrivateArtifactWithSections(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("1", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelInfo, observe.EventStartup, now.Add(-time.Minute)),
		logEntryAt(id, "ingest", observe.LevelWarn, observe.EventSourceStopped, now.Add(-30*time.Second)),
	})
	writeHistory(t, stateDir, id, []observe.Snapshot{historySample(now, 1000, nil)})

	output := filepath.Join(stateDir, "diag.json")
	if _, err := runDiagnoseForTest(t, "--state", stateDir, "--db", filepath.Join(stateDir, "hub.db"), "--output", output); err != nil {
		t.Fatalf("diagnose failed: %v", err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(output)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact mode = %o, want 0600", info.Mode().Perm())
	}
	var data diagnoseData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("artifact must decode: %v", err)
	}
	if data.FormatVersion != diagnoseFormatVersion || data.GeneratedUTC == "" {
		t.Fatalf("artifact header = %+v", data)
	}
	if data.Status == nil {
		t.Fatal("status section missing")
	}
	if len(data.Metrics) != 3 {
		t.Fatalf("metrics windows = %d, want 3: %+v", len(data.Metrics), data.Metrics)
	}
	if len(data.Logs) != 1 || data.Logs[0].EventCode != string(observe.EventSourceStopped) {
		t.Fatalf("logs section = %+v", data.Logs)
	}
	if data.Capabilities.RemoteAggregates {
		t.Fatal("remote aggregates must be reported unsupported")
	}
	if data.Limits.QueryDeadlineMS != 5000 || data.Limits.LogFileMaxBytes != observe.LogMaxFileBytes {
		t.Fatalf("limits = %+v", data.Limits)
	}
	if instanceDir != "" && strings.Contains(string(raw), instanceDir) {
		t.Fatal("the artifact leaked an instance directory path")
	}

	if _, err := runDiagnoseForTest(t, "--state", stateDir, "--db", filepath.Join(stateDir, "hub.db"), "--output", output); err == nil {
		t.Fatal("a second export must refuse to overwrite without --force")
	}
	if _, err := runDiagnoseForTest(t, "--state", stateDir, "--db", filepath.Join(stateDir, "hub.db"), "--output", output, "--force"); err != nil {
		t.Fatalf("export with --force failed: %v", err)
	}
}

func TestDiagnoseRejectsSymlinkDestination(t *testing.T) {
	stateDir := t.TempDir()
	target := filepath.Join(stateDir, "real.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(stateDir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := runDiagnoseForTest(t, "--state", stateDir, "--db", filepath.Join(stateDir, "hub.db"), "--output", link, "--force"); err == nil {
		t.Fatal("a symlink destination must be rejected even with --force")
	}
}

func TestDiagnoseRemoteGapYieldsPartialArtifact(t *testing.T) {
	stateDir := t.TempDir()
	output := filepath.Join(stateDir, "diag.json")
	if _, err := runDiagnoseForTest(t, "--state", stateDir, "--db", filepath.Join(stateDir, "hub.db"), "--output", output, "--remote"); err != errDegraded {
		t.Fatalf("--remote without hub support must be partial (exit 3), got %v", err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var data diagnoseData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, finding := range data.Findings {
		if finding.Code == "remote_diagnostics_unsupported" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the remote capability gap was not recorded: %+v", data.Findings)
	}
	if data.Status == nil {
		t.Fatal("the local status must still be exported")
	}
}

func TestDiagnoseDropsSectionsForSizeCap(t *testing.T) {
	stateDir := t.TempDir()
	id := strings.Repeat("2", 32)
	started := time.Now()
	seedLogInstance(t, stateDir, id, "ingest", started.Add(-time.Hour).UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelWarn, observe.EventSourceStopped, started.Add(-time.Minute)),
	})
	writeHistory(t, stateDir, id, []observe.Snapshot{historySample(started, 3_600_000, nil)})
	nowMS := time.Now().UnixMilli()
	build := func(cap int) (diagnoseData, int) {
		t.Helper()
		data := buildDiagnose(context.Background(), diagnoseOptions{
			stateDir:   stateDir,
			setupState: stateDir,
			dbPath:     filepath.Join(stateDir, "hub.db"),
			home:       stateDir,
			nowMS:      func() int64 { return nowMS },
		}, cap)
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return data, len(raw)
	}
	all := []string{"metrics.1h", "metrics.5m", "metrics.1m", "logs", "status.instance_details"}
	steps := []struct {
		dropped []string
		remains func(d *diagnoseData) bool
	}{
		{nil, func(d *diagnoseData) bool {
			return len(d.Metrics) == 3 && d.Logs != nil && len(d.Status.Instances) == 1
		}},
		{all[:1], func(d *diagnoseData) bool {
			_, has1h := d.Metrics["1h"]
			return !has1h && len(d.Metrics) == 2 && d.Logs != nil && len(d.Status.Instances) == 1
		}},
		{all[:2], func(d *diagnoseData) bool {
			_, has5m := d.Metrics["5m"]
			return !has5m && len(d.Metrics) == 1 && d.Logs != nil && len(d.Status.Instances) == 1
		}},
		{all[:3], func(d *diagnoseData) bool {
			return d.Metrics == nil && d.Logs != nil && len(d.Status.Instances) == 1
		}},
		{all[:4], func(d *diagnoseData) bool {
			return d.Metrics == nil && d.Logs == nil && len(d.Status.Instances) == 1
		}},
		{all, func(d *diagnoseData) bool {
			return d.Metrics == nil && d.Logs == nil && len(d.Status.Instances) == 0
		}},
	}
	_, full := build(diagnoseMaxBytes)
	cap, prev := full, full
	for i, step := range steps {
		data, size := build(cap)
		if data.Status == nil || !slices.Equal(data.Dropped, step.dropped) {
			t.Fatalf("cap %d: dropped = %q; want %q", cap, data.Dropped, step.dropped)
		}
		if !step.remains(&data) {
			t.Fatalf("cap %d: the sections that stay after %q are not intact: %+v", cap, data.Dropped, data)
		}
		if i > 0 && size >= prev {
			t.Fatalf("cap %d: the artifact is %d bytes after the drop of %s; want fewer than %d",
				cap, size, step.dropped[len(step.dropped)-1], prev)
		}
		prev, cap = size, size-1
	}
	_, floor := build(0)
	if floor != prev {
		t.Fatalf("a cap of 0 leaves an artifact of %d bytes; want the %d bytes of the artifact without its five sections", floor, prev)
	}
}

func TestDiagnoseNeverExportsSeededSecrets(t *testing.T) {
	stateDir := t.TempDir()
	const (
		transcriptSecret = "sk-ant-t096-transcript-secret"
		sqlSecret        = "sk-ant-t096-sql-literal-secret"
		annotationSecret = "sk-ant-t096-annotation-secret"
		pathSecret       = "sk-ant-t096-source-path-secret"
		pairingSecret    = "sk-ant-t096-pairing-secret"
		transportSecret  = "sk-ant-t096-transport-secret"
	)
	logFields := []string{"error", "error_text", "err", "message", "reason", "detail", "path", "source_path", "sql", "query", "text", "raw", "stack"}
	secrets := []string{transcriptSecret, sqlSecret, annotationSecret, pathSecret, pairingSecret, transportSecret}
	for _, field := range logFields {
		secrets = append(secrets, "sk-ant-t096-log-"+field+"-secret")
	}
	assertNoSecret := func(out string) {
		t.Helper()
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Fatalf("the output leaked %q", secret)
			}
		}
	}
	id := strings.Repeat("3", 32)
	now := time.Now()
	instanceDir := seedLogInstance(t, stateDir, id, "ingest", now.UnixMilli(), []observe.LogEntry{
		logEntryAt(id, "ingest", observe.LevelWarn, observe.EventCommitFailed, now.Add(-time.Minute)),
	})
	entry := map[string]any{
		"format_version": observe.LogFormatVersion,
		"time_ms":        now.Add(-30 * time.Second).UnixMilli(),
		"instance_id":    id,
		"component":      "ingest",
		"level":          "error",
		"event_code":     string(observe.EventCommitFailed),
	}
	for _, field := range logFields {
		entry[field] = "sk-ant-t096-log-" + field + "-secret"
	}
	line, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	logFile, err := os.OpenFile(filepath.Join(instanceDir, "events.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := logFile.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	logFile.Close()

	secretRoot := filepath.Join(stateDir, "projects", pathSecret+"-dir", "projects")
	if err := os.MkdirAll(secretRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(secretRoot, "session.jsonl")
	if err := os.WriteFile(transcript, []byte(`{"type":"user","message":"`+transcriptSecret+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(stateDir, "hub.db")
	dbBlob := []byte(`sqlite format 3 ... insert into events values ('` + sqlSecret +
		`') ... annotation value '` + annotationSecret + `' ... transport error: ` + transportSecret)
	if err := os.WriteFile(dbFile, dbBlob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "device.json"), []byte(`{"secret":"`+pairingSecret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var logsOut, logsErr bytes.Buffer
	if err := runLogsCommand([]string{"--state", stateDir, "--since", "1h", "--json"}, &logsOut, &logsErr); err != nil && err != errDegraded {
		t.Fatalf("logs failed: %v", err)
	}
	var logs logsEnvelope
	if err := json.Unmarshal(logsOut.Bytes(), &logs); err != nil {
		t.Fatalf("logs output must decode as one JSON envelope: %v: %s", err, logsOut.String())
	}
	if len(logs.Data.Entries) != 2 {
		t.Fatalf("logs exported %d entries; want the seeded entry and the valid entry that carries the secrets: %+v",
			len(logs.Data.Entries), logs.Data.Instances)
	}
	assertNoSecret(logsOut.String() + logsErr.String())

	output := filepath.Join(stateDir, "diag.json")
	diagStderr, err := runDiagnoseForTest(t, "--state", stateDir, "--db", dbFile, "--output", output, "--force")
	if err != nil && err != errDegraded {
		t.Fatalf("diagnose failed: %v", err)
	}
	data := readDiagnoseArtifact(t, output)
	if len(data.Logs) != 2 {
		t.Fatalf("the artifact holds %d log entries; want both seeded entries: %+v", len(data.Logs), data.Logs)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecret(string(raw) + diagStderr)
}
