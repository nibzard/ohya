package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/setup"
)

type statusEnvelope struct {
	SchemaVersion int        `json:"schema_version"`
	Command       string     `json:"command"`
	Data          statusData `json:"data"`
	Error         *jsonError `json:"error"`
}

func runStatusForTest(t *testing.T, args ...string) (statusEnvelope, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runStatusCommand(args, &stdout, &stderr)
	var envelope statusEnvelope
	if jsonErr := json.Unmarshal(stdout.Bytes(), &envelope); jsonErr != nil && stdout.Len() > 0 {
		t.Fatalf("status output must decode as one JSON envelope: %v: %s", jsonErr, stdout.String())
	}
	return envelope, stdout.String(), err
}

func writeStatusFixture(t *testing.T, stateDir, id string, pid int, sampleAge time.Duration, mutate func(*observe.Snapshot)) string {
	t.Helper()
	instanceDir := filepath.Join(stateDir, "observe", id)
	if err := os.MkdirAll(instanceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	snapshot := observe.Snapshot{
		FormatVersion: observe.SnapshotFormatVersion,
		Instance: observe.Instance{
			InstanceID:    id,
			PID:           pid,
			Roles:         []string{"ingest"},
			StartWallMS:   now.Add(-time.Minute).UnixMilli(),
			BuildRevision: "d63898e",
			Scope:         stateDir,
		},
		UptimeMS:      int64(time.Minute / time.Millisecond),
		SampledWallMS: now.Add(-sampleAge).UnixMilli(),
		Counters:      map[string]uint64{"ingest_events{event_result=inserted}": 5},
		Gauges: map[string]float64{
			"watch_sources{state=active}":  3,
			"watch_sources{state=stopped}": 0,
			"watch_pending_complete_bytes": 0,
		},
		Durations: map[string]observe.HistogramData{},
		Resources: map[string]observe.Reading{
			observe.ResourceGoroutines: observe.Supported(0),
			observe.ResourceRSSBytes:   observe.Unsupported("resident set size is unavailable on this platform"),
		},
	}
	if mutate != nil {
		mutate(&snapshot)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return instanceDir
}

func statusArgs(stateDir, dbPath string, extra ...string) []string {
	return append([]string{"--state", stateDir, "--db", dbPath, "--json"}, extra...)
}

func TestStatusHealthyInstanceExitsZero(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(dbPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	progress := observe.IngestProgress{LastCompletedAtMS: time.Now().Add(-2 * time.Second).UnixMilli()}
	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.IngestProgress = &progress
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatalf("healthy status must exit zero: %v (%s)", err, raw)
	}
	if envelope.SchemaVersion != jsonSchemaVersion || envelope.Command != statusSpec.name || envelope.Error != nil {
		t.Fatalf("envelope wrong: %+v", envelope)
	}
	if envelope.Data.FormatVersion != statusFormatVersion {
		t.Errorf("data.format_version = %d", envelope.Data.FormatVersion)
	}
	if len(envelope.Data.Instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(envelope.Data.Instances))
	}
	instance := envelope.Data.Instances[0]
	if instance.IngestProgress == nil || *instance.IngestProgress != progress {
		t.Fatalf("status progress = %+v, want %+v", instance.IngestProgress, progress)
	}
	if !instance.Fresh || instance.Process != "running" {
		t.Errorf("instance must be fresh and running: %+v", instance)
	}
	if instance.SampleAgeMS == nil || *instance.SampleAgeMS > int64(observe.SnapshotStaleAge) {
		t.Errorf("sample age must be reported and fresh: %+v", instance.SampleAgeMS)
	}
	if instance.Sources.Active == nil || *instance.Sources.Active != 3 {
		t.Errorf("source summary must come from gauges: %+v", instance.Sources)
	}
	if instance.Counters["ingest_events{event_result=inserted}"] != 5 {
		t.Errorf("counters must carry through: %+v", instance.Counters)
	}
	if envelope.Data.Storage.Location != "local" || envelope.Data.Storage.Files["db"] != 1 {
		t.Errorf("storage must report the local database size: %+v", envelope.Data.Storage)
	}
	if !hasFindingCode(envelope.Data.Findings, "observation_current", sevOK) {
		t.Errorf("a healthy report carries the observation_current finding: %+v", envelope.Data.Findings)
	}
}

func TestStatusResolvesStoragePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defaultDB := filepath.Join(home, ".ohya", "hub.db")
	state := t.TempDir()
	stateDB := filepath.Join(state, "hub.db")
	customDB := filepath.Join(t.TempDir(), "custom.db")
	for _, path := range []string{defaultDB, stateDB, customDB} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, "db")
	}

	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, defaultDB},
		{"state only", []string{"--state", state}, stateDB},
		{"database only", []string{"--db", customDB}, customDB},
		{"both flags", []string{"--state", state, "--db", defaultDB}, defaultDB},
	} {
		t.Run(tt.name, func(t *testing.T) {
			envelope, raw, err := runStatusForTest(t, append([]string{"--json"}, tt.args...)...)
			if err != nil && err != errDegraded {
				t.Fatalf("status: %v (%s)", err, raw)
			}
			storage := envelope.Data.Storage
			if storage.Path == nil || *storage.Path != tt.want || storage.Files["db"] != 2 {
				t.Fatalf("want storage at %q with size 2: %s", tt.want, raw)
			}
		})
	}
}

func TestStatusStaleKilledInstanceExitsThree(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	cmd := exec.Command("sleep", "0.02")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn a child process: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, dir, strings.Repeat("2", 32), pid, time.Minute, nil)
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("a stale killed instance must exit three: %v (%s)", err, raw)
	}
	if envelope.Error != nil {
		t.Errorf("degraded output stays parseable with no command error: %+v", envelope.Error)
	}
	if !hasFindingCode(envelope.Data.Findings, "instance_terminated", sevWarn) {
		t.Errorf("findings must report the terminated instance: %+v", envelope.Data.Findings)
	}
	if envelope.Data.Instances[0].Fresh {
		t.Error("a minute-old snapshot must be stale")
	}
}

func TestStatusStaleRunningPIDReportsUnknown(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("3", 32), os.Getpid(), time.Minute, nil)
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("a stale snapshot must degrade: %v (%s)", err, raw)
	}
	instance := envelope.Data.Instances[0]
	if instance.Process != "unknown" {
		t.Errorf("process = %s, want unknown", instance.Process)
	}
	if !strings.Contains(instance.ProcessDetail, "pid reuse") {
		t.Errorf("process detail must name pid reuse: %s", instance.ProcessDetail)
	}
}

func TestStatusCorruptAndUnsupportedSnapshots(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("4", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.FormatVersion = 99
	})
	corruptDir := filepath.Join(dir, "observe", strings.Repeat("5", 32))
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "snapshot.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("broken snapshots must degrade: %v (%s)", err, raw)
	}
	if !hasFindingCode(envelope.Data.Findings, "instance_unsupported_version", sevError) {
		t.Errorf("an unsupported snapshot version is its own finding: %+v", envelope.Data.Findings)
	}
	if !hasFindingCode(envelope.Data.Findings, "instance_unreadable", sevWarn) {
		t.Errorf("corrupt JSON is its own finding: %+v", envelope.Data.Findings)
	}
	codes := map[string]bool{}
	for _, instance := range envelope.Data.Instances {
		codes[instance.DecodeError] = true
	}
	if len(codes) != 2 {
		t.Errorf("both broken instances must appear with their decode errors: %v", envelope.Data.Instances)
	}
}

func TestStatusDuplicateRoleListsInstancesSeparately(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("6", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Counters["ingest_events{event_result=inserted}"] = 1
	})
	writeStatusFixture(t, dir, strings.Repeat("7", 32), os.Getpid(), 2*time.Second, func(s *observe.Snapshot) {
		s.Counters["ingest_events{event_result=inserted}"] = 100
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("two live instances of one role must degrade: %v (%s)", err, raw)
	}
	if !hasFindingCode(envelope.Data.Findings, "multiple_instances", sevWarn) {
		t.Errorf("duplicate role must be called out: %+v", envelope.Data.Findings)
	}
	if len(envelope.Data.Instances) != 2 {
		t.Fatalf("instances = %d, want 2", len(envelope.Data.Instances))
	}
	counters := map[uint64]bool{}
	for _, instance := range envelope.Data.Instances {
		counters[instance.Counters["ingest_events{event_result=inserted}"]] = true
	}
	if len(counters) != 2 {
		t.Error("instance counters must never be merged")
	}
}

func TestStatusNoInstancesMentionsDisabledCollection(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("no instances must degrade: %v (%s)", err, raw)
	}
	finding := findFinding(envelope.Data.Findings, "no_instances")
	if finding == nil || !strings.Contains(finding.Hint, "--observe off") {
		t.Fatalf("the no-instances hint must mention disabled observation: %+v", finding)
	}
	if !containsString(envelope.Data.Coverage.Missing, "instances") {
		t.Errorf("coverage must list missing instances: %+v", envelope.Data.Coverage)
	}
}

func TestStatusRemoteReportsCapabilityGap(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("8", 32), os.Getpid(), time.Second, nil)
	data, err := buildStatus(context.Background(), statusOptions{
		remote:     true,
		dbPath:     dbPath,
		stateDir:   dir,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
		probePID:   func(int) string { return "running" },
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
		remoteFetch: func(context.Context, string) (remoteStatusFetchResult, error) {
			return remoteStatusFetchResult{TransportPath: "direct"}, hubsync.ErrRemoteStatusUnsupported
		},
	})
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if !findingsDegraded(data.Findings) {
		t.Fatalf("an unsupported remote hub must degrade: %+v", data.Findings)
	}
	if !hasFindingCode(data.Findings, "remote_status_unsupported", sevWarn) {
		t.Errorf("remote gap must be explicit: %+v", data.Findings)
	}
	if !containsString(data.Coverage.Unsupported, "remote_hub_aggregates") {
		t.Errorf("coverage must name the unsupported probe: %+v", data.Coverage)
	}
	if data.RemoteHub == nil || !data.RemoteHub.Reachable || data.RemoteHub.Supported {
		t.Errorf("remote_hub = %+v; want reachable=true supported=false", data.RemoteHub)
	}
}

func TestStatusRemoteHubSuccessAndFailure(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(dbPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, dir, strings.Repeat("8", 32), os.Getpid(), time.Second, nil)
	uptime := int64(42000)
	sampled := time.Now().UnixMilli()

	data, err := buildStatus(context.Background(), statusOptions{
		remote:     true,
		dbPath:     dbPath,
		stateDir:   dir,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
		probePID:   func(int) string { return "running" },
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
		remoteFetch: func(context.Context, string) (remoteStatusFetchResult, error) {
			return remoteStatusFetchResult{
				TransportPath: "direct",
				Status: hubsync.RemoteStatus{
					FormatVersion: hubsync.DiagnosticsFormatVersion,
					Hub:           hubsync.RemoteIdentity{Version: "v0.3.0", Schema: 8, DeviceID: strings.Repeat("ab", 16)},
					UptimeMS:      &uptime,
					SampledWallMS: &sampled,
					Roles:         []string{"serve"},
					StorageFiles:  map[string]int64{"db": 8192, "wal": 1024},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if findingsDegraded(data.Findings) {
		t.Fatalf("healthy remote hub must not degrade: %+v", data.Findings)
	}
	if data.RemoteHub == nil || !data.RemoteHub.Reachable || !data.RemoteHub.Supported || data.RemoteHub.StorageFiles["db"] != 8192 {
		t.Fatalf("remote_hub = %+v", data.RemoteHub)
	}
	if !containsString(data.Coverage.Present, "remote_hub") {
		t.Fatalf("coverage missing remote_hub: %+v", data.Coverage)
	}
	var text bytes.Buffer
	writeStatusText(&text, data)
	if !strings.Contains(text.String(), "version=v0.3.0 schema=8") || !strings.Contains(text.String(), "uptime=42s") || !strings.Contains(text.String(), "path=direct") || !strings.Contains(text.String(), "db 8.0 KiB, wal 1.0 KiB") {
		t.Fatalf("text output lacks remote hub lines:\n%s", text.String())
	}
	if !strings.Contains(text.String(), "device="+strings.Repeat("ab", 16)) {
		t.Fatalf("text output lacks the hub device ID:\n%s", text.String())
	}

	failed, err := buildStatus(context.Background(), statusOptions{
		remote:     true,
		dbPath:     dbPath,
		stateDir:   dir,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
		probePID:   func(int) string { return "running" },
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
		remoteFetch: func(context.Context, string) (remoteStatusFetchResult, error) {
			return remoteStatusFetchResult{}, fmt.Errorf("hub offline")
		},
	})
	if err != nil {
		t.Fatalf("buildStatus failed fetch: %v", err)
	}
	if !findingsDegraded(failed.Findings) || !hasFindingCode(failed.Findings, "remote_status_failed", sevWarn) {
		t.Fatalf("failed remote fetch must degrade cleanly: %+v", failed.Findings)
	}
	if failed.RemoteHub == nil || failed.RemoteHub.Reachable || !strings.Contains(failed.RemoteHub.Error, "hub offline") {
		t.Fatalf("failed remote_hub = %+v", failed.RemoteHub)
	}
}

func TestHubDiagnosticsProviderExposesAggregatesWithoutPaths(t *testing.T) {
	ctx := context.Background()
	ingest := newSliceEnv(t)
	ingest.dbPath = filepath.Join(t.TempDir(), "secret-dir-name", "hub.db")
	copyFixture(t, ingest.session("main-session.jsonl"), "main-session.jsonl")
	serveState := filepath.Join(t.TempDir(), "serve")
	hubDevice, err := device.LoadOrCreate(serveState)
	if err != nil {
		t.Fatal(err)
	}

	stats, _ := ingest.runPass(t)
	if stats.inserted != 16 {
		t.Fatalf("seeded %d events, want 16", stats.inserted)
	}
	ingestDevice := ingest.deviceID(t)
	hub := openHub(t, ingest.dbPath)
	provider := hubDiagnosticsProvider{db: hub, dbPath: ingest.dbPath, deviceID: hubDevice}
	before, err := provider.RemoteStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ids := before.Hub.LocalIngestDeviceIDs; ids == nil || len(ids) != 0 {
		t.Fatalf("local ingest devices before registration = %#v, want an empty list", ids)
	}

	var stdout bytes.Buffer
	options := ingestOptions{
		dbPath: ingest.dbPath, stateDir: ingest.stateDir, roots: ingest.claudeRoots(),
		once: true, stdout: &stdout, stderr: io.Discard,
	}
	for range 2 {
		stdout.Reset()
		if err := runIngest(ctx, options); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout.String(), "imported 0 events") {
			t.Fatalf("existing session should need no reimport: %s", stdout.String())
		}
	}
	var sessionDevice string
	if err := hub.Writer().QueryRowContext(ctx, `SELECT device_id FROM sessions`).Scan(&sessionDevice); err != nil {
		t.Fatal(err)
	}
	if sessionDevice != ingestDevice || sessionDevice == hubDevice {
		t.Fatalf("session device = %q, want ingest device %q distinct from serve device %q", sessionDevice, ingestDevice, hubDevice)
	}
	got, err := provider.RemoteStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hub.DeviceID != hubDevice {
		t.Fatalf("hub device ID = %q, want %q", got.Hub.DeviceID, hubDevice)
	}
	if ids := got.Hub.LocalIngestDeviceIDs; len(ids) != 1 || ids[0] != sessionDevice {
		t.Fatalf("local ingest devices = %v, want only %q after two ingest runs", ids, sessionDevice)
	}
	if got.FormatVersion != hubsync.DiagnosticsFormatVersion || got.StorageFiles["db"] <= 0 || got.Limits.MaxConns != hubsync.DefaultMaxConns {
		t.Fatalf("diagnostics = %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-dir-name") {
		t.Fatalf("remote status leaked filesystem path: %s", string(raw))
	}
}

func TestStatusRemoteTopologyResolvesJoinState(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "setup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "setup", "connection.json"), []byte(`{"mode":"remote"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	joinState := filepath.Join(dir, "join")
	writeStatusFixture(t, joinState, strings.Repeat("9", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"join"}
	})
	joinDevice, err := device.LoadOrCreate(joinState)
	if err != nil {
		t.Fatal(err)
	}
	data, err := buildStatus(context.Background(), statusOptions{
		dbPath:     filepath.Join(dir, "hub.db"),
		stateDir:   joinState,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { return time.Now().UnixMilli() },
		probePID:   func(int) string { return "running" },
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
	})
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if data.Topology.Mode != "remote" {
		t.Errorf("mode = %s, want remote", data.Topology.Mode)
	}
	if data.Topology.DeviceID != joinDevice {
		t.Errorf("device ID = %q, want the join identity %q", data.Topology.DeviceID, joinDevice)
	}
	if data.Storage.Location != "remote-hub" {
		t.Errorf("a joined client must not report its old local database as the hub: %+v", data.Storage)
	}
	if data.Instances[0].Roles[0] != "join" {
		t.Errorf("the join instance must be the primary report: %+v", data.Instances)
	}
	if !containsString(data.Coverage.Notes, "joined device: hub-side aggregates are outside this build's local visibility") {
		t.Errorf("coverage must state the remote visibility limit: %+v", data.Coverage)
	}
}

func TestStatusCommandResolvesRemoteJoinState(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "setup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "setup", "connection.json"), []byte(`{"mode":"remote"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	joinState := filepath.Join(dir, "join")
	writeStatusFixture(t, joinState, strings.Repeat("e", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"join"}
	})
	var stdout bytes.Buffer
	err := runStatusCommand([]string{"--db", filepath.Join(dir, "ignored.db"), "--json", "--remote"}, &stdout, &stdout)
	if err != nil && err != errDegraded {
		t.Fatalf("status on a remote-setup state must not fail hard: %v", err)
	}
	var envelope statusEnvelope
	if jsonErr := json.Unmarshal(stdout.Bytes(), &envelope); jsonErr != nil {
		t.Fatalf("decode: %v: %s", jsonErr, stdout.String())
	}
	if envelope.Data.Topology.Mode != "remote" {
		t.Errorf("mode = %s, want remote", envelope.Data.Topology.Mode)
	}
	if hasFindingCode(envelope.Data.Findings, "no_instances", sevWarn) {
		t.Errorf("the join state must be discovered: %+v", envelope.Data.Findings)
	}
}

func TestStatusStandaloneJoinStateWithoutSetupConnection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		writeCred     bool
		writeHubAddr  bool
		explicitLocal bool
		wantMode      string
		wantStorage   string
	}{
		{name: "credential_only", writeCred: true, wantMode: "remote", wantStorage: "remote-hub"},
		{name: "hub_address_only", writeHubAddr: true, wantMode: "remote", wantStorage: "remote-hub"},
		{name: "both", writeCred: true, writeHubAddr: true, wantMode: "remote", wantStorage: "remote-hub"},
		{name: "explicit_local_connection_wins", writeCred: true, explicitLocal: true, wantMode: "local", wantStorage: "local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			joinState := filepath.Join(home, ".ohya", "join")
			writeStatusFixture(t, joinState, strings.Repeat("f", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
				s.Instance.Roles = []string{"join"}
			})
			deviceID, err := device.LoadOrCreate(joinState)
			if err != nil {
				t.Fatal(err)
			}
			if tc.writeCred {
				if err := device.SaveCredential(joinState, device.Credential{DeviceID: deviceID, Secret: "s3cret"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.writeHubAddr {
				if err := device.SaveHubAddress(joinState, "ohya-test-addr"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.explicitLocal {
				if err := os.MkdirAll(filepath.Join(joinState, "setup"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(joinState, "setup", "connection.json"), []byte(`{"mode":"local"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			envelope, _, err := runStatusForTest(t, "--state", joinState, "--json")
			if err != nil && err != errDegraded {
				t.Fatalf("status error: %v", err)
			}
			if envelope.Data.Topology.Mode != tc.wantMode {
				t.Fatalf("topology.mode = %q, want %q", envelope.Data.Topology.Mode, tc.wantMode)
			}
			if envelope.Data.Storage.Location != tc.wantStorage {
				t.Fatalf("storage.location = %q, want %q", envelope.Data.Storage.Location, tc.wantStorage)
			}
			if len(envelope.Data.OtherStates) != 0 {
				t.Fatalf("other_states = %+v, want empty for standalone join state", envelope.Data.OtherStates)
			}
		})
	}
}

func TestStatusGoldensSeparateUnavailableFromZero(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("a", 32), os.Getpid(), time.Second, nil)
	_, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatalf("healthy status must exit zero: %v", err)
	}
	if !strings.Contains(raw, `"value":null`) {
		t.Error("an unsupported resource must serialize as a null value")
	}
	if !strings.Contains(raw, `"goroutines":{"value":0`) {
		t.Error("a supported zero must serialize as a present zero")
	}
	if !strings.Contains(raw, `"watch_sources{state=stopped}":0`) {
		t.Error("a zero gauge must serialize as zero, not null")
	}
}

func TestStatusRoleFilterAndTextOutput(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("b", 32), os.Getpid(), time.Second, nil)
	writeStatusFixture(t, dir, strings.Repeat("c", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"mcp"}
	})
	var stdout bytes.Buffer
	err := runStatusCommand([]string{"--state", dir, "--db", dbPath, "--role", "mcp"}, &stdout, &stdout)
	if err != nil {
		t.Fatalf("role filter must not degrade a fresh report: %v", err)
	}
	text := stdout.String()
	if !strings.Contains(text, "mcp") || strings.Contains(text, "ingest") {
		t.Errorf("text output must respect the role filter: %s", text)
	}
	if !strings.Contains(text, "observation_current") {
		t.Errorf("text output must print findings: %s", text)
	}
}

func TestStatusRejectsBadFlags(t *testing.T) {
	var stdout bytes.Buffer
	if err := runStatusCommand([]string{"--role", "scheduler", "--state", t.TempDir()}, &stdout, &stdout); err == nil {
		t.Error("an unknown role must be a usage error")
	}
	if err := runStatusCommand([]string{"--instance", "nope", "--state", t.TempDir()}, &stdout, &stdout); err == nil {
		t.Error("an invalid instance id must be a usage error")
	}
	if err := runStatusCommand([]string{"extra", "--state", t.TempDir()}, &stdout, &stdout); err == nil {
		t.Error("unexpected arguments must be a usage error")
	}
}

func hasFindingCode(findings []statusFinding, code, severity string) bool {
	for _, f := range findings {
		if f.Code == code && f.Severity == severity {
			return true
		}
	}
	return false
}

func findFinding(findings []statusFinding, code string) *statusFinding {
	for i := range findings {
		if findings[i].Code == code {
			return &findings[i]
		}
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func TestStatusBacklogFindingCarriesBytes(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("d", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Gauges["watch_pending_complete_bytes"] = 4096
		s.Gauges["watch_partial_tail_bytes"] = 128
		s.Gauges["upload_backlog_bytes{agent=codex}"] = 1048576
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("a pending backlog must degrade: %v (%s)", err, raw)
	}
	pending := findFinding(envelope.Data.Findings, "pending_backlog")
	if pending == nil || !strings.Contains(pending.Evidence, "4.0 KiB") {
		t.Errorf("the backlog finding must show bytes: %+v", pending)
	}
	upload := findFinding(envelope.Data.Findings, "upload_backlog")
	if upload == nil || !strings.Contains(upload.Evidence, "codex") {
		t.Errorf("per-agent upload backlog must be reported: %+v", upload)
	}
	backlog := envelope.Data.Instances[0].Backlog
	if backlog == nil || backlog.PartialTailBytes == nil || *backlog.PartialTailBytes != 128 {
		t.Errorf("partial tail bytes must be surfaced separately: %+v", backlog)
	}
	if fmt.Sprintf("%.0f", backlog.UploadBytes["codex"]) != "1048576" {
		t.Errorf("upload bytes per agent must be surfaced: %+v", backlog.UploadBytes)
	}
}

func TestStatusServicesDetectsDarwinFromReceiptPath(t *testing.T) {
	dir := t.TempDir()
	setupDir := filepath.Join(dir, "setup")
	if err := os.MkdirAll(setupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := `{"path":"/Users/dev/Library/LaunchAgents/com.nibzard.ohya.plist","content":"PHBsaXN0Lz4="}`
	if err := os.WriteFile(filepath.Join(setupDir, "service.json"), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotCmd []string
	services := statusServices(context.Background(), statusOptions{
		setupState: dir,
		loadedRun: func(_ context.Context, args []string) error {
			gotCmd = append([]string(nil), args...)
			return nil
		},
		checkRun: func(context.Context, []string) error { return nil },
	})
	if len(services) != 1 || services[0].Loaded == nil || !*services[0].Loaded || services[0].Running == nil || !*services[0].Running {
		t.Fatalf("services = %+v", services)
	}
	if len(gotCmd) == 0 || gotCmd[0] != "launchctl" {
		t.Fatalf("darwin receipt ran %q, want launchctl", gotCmd)
	}
}

func TestStatusServicesReportsAnUnreadableReceipt(t *testing.T) {
	dir := t.TempDir()
	setupDir := filepath.Join(dir, "setup")
	if err := os.MkdirAll(setupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(setupDir, "hub-service.json"), []byte(`{"path":`), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := false
	services := statusServices(context.Background(), statusOptions{
		setupState: dir,
		loadedRun: func(context.Context, []string) error {
			ran = true
			return nil
		},
		checkRun: func(context.Context, []string) error { return nil },
	})
	if len(services) != 1 || services[0].Name != "hub-service" || services[0].Loaded != nil || services[0].Detail == "" {
		t.Fatalf("services = %+v; want one hub-service entry that reports the receipt error", services)
	}
	if ran {
		t.Fatal("a corrupt receipt must not guess a platform and query a service manager")
	}
}

func TestStatusReportsExcludedCountsPerAgent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(dbPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, dir, strings.Repeat("f", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Gauges["discovery_excluded{agent=codex}"] = 3
		s.Gauges["discovery_excluded{agent=claude-code}"] = 0
	})
	envelope, _, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatalf("an active exclusion is not degradation: %v", err)
	}
	excluded := envelope.Data.Instances[0].Excluded
	if excluded["codex"] != 3 || excluded["claude-code"] != 0 {
		t.Fatalf("excluded = %v, want per-agent counts", excluded)
	}
	var stdout bytes.Buffer
	if err := runStatusCommand([]string{"--state", dir, "--db", dbPath}, &stdout, &stdout); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "excluded claude-code=0 codex=3") {
		t.Fatalf("text output lacks the excluded line: %s", stdout.String())
	}
}

func TestStatusWithoutExclusionsOmitsField(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(dbPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, nil)
	_, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "excluded") {
		t.Fatalf("no exclusion configured, but output mentions excluded: %s", raw)
	}
}

func TestStatusFoldsSupersededAndEphemeralDeadInstances(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(dbPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "0.02")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	deadPID := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"ingest"}
	})
	writeStatusFixture(t, dir, strings.Repeat("2", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"serve"}
	})
	writeStatusFixture(t, dir, strings.Repeat("3", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"mcp"}
	})
	writeStatusFixture(t, dir, strings.Repeat("4", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"mcp"}
	})
	writeStatusFixture(t, dir, strings.Repeat("5", 32), deadPID, time.Hour, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"ingest"}
	})
	writeStatusFixture(t, dir, strings.Repeat("6", 32), deadPID, time.Hour, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"serve"}
	})
	writeStatusFixture(t, dir, strings.Repeat("7", 32), deadPID, time.Hour, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"mcp"}
		s.Stopped = true
	})

	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != nil {
		t.Fatalf("healthy host with retained dead dirs and two live mcps must exit zero: %v (%s)", err, raw)
	}
	if len(envelope.Data.Instances) != 4 {
		t.Fatalf("live instances = %d, want 4: %+v", len(envelope.Data.Instances), envelope.Data.Instances)
	}
	if envelope.Data.Retained == nil || envelope.Data.Retained.Total != 3 {
		t.Fatalf("retained = %+v, want total 3", envelope.Data.Retained)
	}
	if hasFindingCode(envelope.Data.Findings, "multiple_instances", sevWarn) {
		t.Fatalf("dead instances and concurrent mcps must not trigger multiple_instances: %+v", envelope.Data.Findings)
	}
	if hasFindingCode(envelope.Data.Findings, "instance_terminated", sevWarn) {
		t.Fatalf("superseded/ephemeral dead instances must not trigger instance_terminated: %+v", envelope.Data.Findings)
	}

	allEnv, allRaw, err := runStatusForTest(t, statusArgs(dir, dbPath, "--all")...)
	if err != nil {
		t.Fatalf("--all on healthy host must still exit zero: %v (%s)", err, allRaw)
	}
	if len(allEnv.Data.Instances) != 7 {
		t.Fatalf("--all instances = %d, want 7", len(allEnv.Data.Instances))
	}
	retainedFlagged := 0
	for _, inst := range allEnv.Data.Instances {
		if inst.Retained {
			retainedFlagged++
		}
	}
	if retainedFlagged != 3 {
		t.Fatalf("retained-flagged instances = %d, want 3", retainedFlagged)
	}
}

func TestStatusUnreplacedDeadDaemonShowsNewestOnly(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	cmd := exec.Command("sleep", "0.02")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	deadPID := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	older := writeStatusFixture(t, dir, strings.Repeat("a", 32), deadPID, 2*time.Hour, nil)
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(older, "snapshot.json"), oldTime, oldTime)
	writeStatusFixture(t, dir, strings.Repeat("b", 32), deadPID, time.Minute, nil)

	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("unreplaced dead ingest must exit three: %v (%s)", err, raw)
	}
	if len(envelope.Data.Instances) != 1 || envelope.Data.Instances[0].InstanceID != strings.Repeat("b", 32) {
		t.Fatalf("want only newest dead ingest in instances, got %+v", envelope.Data.Instances)
	}
	if envelope.Data.Retained == nil || envelope.Data.Retained.Total != 1 {
		t.Fatalf("older dead ingest must fold into retained, got %+v", envelope.Data.Retained)
	}
	terminatedCount := 0
	for _, f := range envelope.Data.Findings {
		if f.Code == "instance_terminated" {
			terminatedCount++
		}
	}
	if terminatedCount != 1 {
		t.Fatalf("terminated findings = %d, want 1: %+v", terminatedCount, envelope.Data.Findings)
	}
}

func TestByteTextUsesStandardBinaryThresholds(t *testing.T) {
	cases := []struct {
		bytes float64
		want  string
	}{
		{0, "0 B"},
		{1024, "1.0 KiB"},
		{100 * 1024, "100.0 KiB"},
		{100 * 1024 * 1024, "100.0 MiB"},
		{2 * 1024 * 1024 * 1024, "2.0 GiB"},
	}
	for _, tc := range cases {
		if got := byteText(tc.bytes); got != tc.want {
			t.Errorf("byteText(%.0f) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}

func TestStatusBeforeSetupNamesTheSetupStep(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath)...)
	if err != errDegraded {
		t.Fatalf("status before setup must degrade: %v (%s)", err, raw)
	}
	finding := findFinding(envelope.Data.Findings, "not_set_up")
	if finding == nil || finding.Severity != sevWarn || !strings.Contains(finding.Hint, "run ohya setup") {
		t.Fatalf("status before setup must name ohya setup: %+v", envelope.Data.Findings)
	}

	writeStatusFixture(t, dir, strings.Repeat("9", 32), os.Getpid(), time.Second, nil)
	envelope, raw, _ = runStatusForTest(t, statusArgs(dir, dbPath)...)
	if findFinding(envelope.Data.Findings, "not_set_up") != nil {
		t.Fatalf("a running instance is not a missing setup: %s", raw)
	}
}

func TestStatusTopologyDeviceIdentity(t *testing.T) {
	const local = "0123456789abcdef0123456789abcdef"
	const paired = "fedcba9876543210fedcba9876543210"
	cases := []struct {
		name        string
		identity    string
		credential  string
		wantID      string
		wantFinding string
	}{
		{name: "absent"},
		{name: "local", identity: local, wantID: local},
		{name: "unusable", identity: "{not json", wantFinding: "device_identity_unusable"},
		{name: "paired", identity: local, credential: local, wantID: local},
		{name: "paired without identity file", credential: paired, wantID: paired},
		{name: "paired as another device", identity: local, credential: paired, wantID: paired, wantFinding: "device_identity_mismatch"},
		{name: "paired with unusable identity file", identity: "{not json", credential: paired, wantID: paired, wantFinding: "device_identity_unusable"},
		{name: "unusable credential", identity: local, credential: "{not json", wantFinding: "device_identity_unusable"},
		{name: "unusable credential without identity file", credential: "{not json", wantFinding: "device_identity_unusable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			switch {
			case tc.identity == "":
			case strings.HasPrefix(tc.identity, "{"):
				if err := os.WriteFile(filepath.Join(dir, device.FileName), []byte(tc.identity), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				identity := fmt.Sprintf(`{"version":1,"device_id":%q}`, tc.identity)
				if err := os.WriteFile(filepath.Join(dir, device.FileName), []byte(identity), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case strings.HasPrefix(tc.credential, "{"):
				if err := os.WriteFile(filepath.Join(dir, device.CredentialFileName), []byte(tc.credential), 0o600); err != nil {
					t.Fatal(err)
				}
			case tc.credential != "":
				if err := device.SaveCredential(dir, device.Credential{DeviceID: tc.credential, Secret: "s3cret"}); err != nil {
					t.Fatal(err)
				}
			}
			data, err := buildStatus(context.Background(), statusOptions{
				dbPath:     filepath.Join(dir, "hub.db"),
				stateDir:   dir,
				setupState: dir,
				home:       dir,
				nowMS:      func() int64 { return time.Now().UnixMilli() },
				probePID:   func(int) string { return "running" },
				loadedRun:  func(context.Context, []string) error { return nil },
				checkRun:   func(context.Context, []string) error { return nil },
			})
			if err != nil {
				t.Fatalf("buildStatus: %v", err)
			}
			if data.Topology.DeviceID != tc.wantID {
				t.Errorf("device ID = %q, want %q", data.Topology.DeviceID, tc.wantID)
			}
			for _, code := range []string{"device_identity_unusable", "device_identity_mismatch"} {
				if got, want := hasFindingCode(data.Findings, code, sevError), code == tc.wantFinding; got != want {
					t.Errorf("%s error finding = %v, want %v: %+v", code, got, want, data.Findings)
				}
			}
			if tc.wantFinding == "device_identity_unusable" {
				for _, finding := range data.Findings {
					if finding.Code != tc.wantFinding {
						continue
					}
					switch {
					case strings.HasPrefix(tc.credential, "{"):
						if !strings.Contains(finding.Hint, "restore credential.json from a backup") ||
							strings.Contains(finding.Evidence+" "+finding.Hint, "start over") {
							t.Errorf("misleading credential recovery: %+v", finding)
						}
					case tc.credential != "":
						if !strings.Contains(finding.Hint, "credential.json preserves the device identity") ||
							strings.Contains(finding.Evidence+" "+finding.Hint, "start over") {
							t.Errorf("misleading paired recovery: %+v", finding)
						}
					default:
						if !strings.Contains(finding.Hint, "start over as a new device") {
							t.Errorf("missing unpaired recovery: %+v", finding)
						}
					}
				}
			}
			if tc.wantFinding != "" && !findingsDegraded(data.Findings) {
				t.Errorf("an identity finding must degrade the status: %+v", data.Findings)
			}
			var text bytes.Buffer
			writeStatusText(&text, data)
			if got := strings.Contains(text.String(), "\nDevice "); got != (tc.wantID != "") {
				t.Errorf("text report Device row = %v, want %v:\n%s", got, tc.wantID != "", text.String())
			}
			if tc.wantID != "" && !strings.Contains(text.String(), tc.wantID) {
				t.Errorf("text report lacks the device ID %s:\n%s", tc.wantID, text.String())
			}
			if strings.Contains(text.String(), "s3cret") {
				t.Errorf("text report leaks the credential secret:\n%s", text.String())
			}
		})
	}
}

func TestStatusSnapshotPublishedDuringTheReportIsFresh(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeFile(t, dbPath, "db")
	writeFile(t, filepath.Join(dir, "setup", "service.json"), `{"path":"/nonexistent/.config/systemd/user/ohya.service","content":"eA=="}`)
	id := strings.Repeat("1", 32)
	var clock, published int64
	loaded := func(context.Context, []string) error {
		time.Sleep(2 * time.Millisecond)
		published = time.Now().UnixMilli()
		writeStatusFixture(t, dir, id, os.Getpid(), 0, func(s *observe.Snapshot) { s.SampledWallMS = published })
		return nil
	}
	data, err := buildStatus(context.Background(), statusOptions{
		dbPath:     dbPath,
		stateDir:   dir,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { clock = time.Now().UnixMilli(); return clock },
		probePID:   observe.ProbePID,
		loadedRun:  loaded,
		checkRun:   func(context.Context, []string) error { return nil },
	})
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if published == 0 {
		t.Fatal("the fixture must publish its snapshot while the report is built")
	}
	instance := data.Instances[0]
	if !instance.Fresh || instance.Process != "running" || findingsDegraded(data.Findings) {
		t.Errorf("a snapshot published during the report is the newest sample: fresh=%v process=%s age=%d findings=%+v",
			instance.Fresh, instance.Process, *instance.SampleAgeMS, data.Findings)
	}
	if data.GeneratedWallMS < published {
		t.Errorf("the report clock %d is before the sample it reports (%d)", data.GeneratedWallMS, published)
	}
}

func TestStatusCountsASampleAfterTheClockAsFresh(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeFile(t, dbPath, "db")
	now := time.Now()
	writeStatusFixture(t, dir, strings.Repeat("2", 32), os.Getpid(), 0, func(s *observe.Snapshot) {
		s.SampledWallMS = now.Add(500 * time.Millisecond).UnixMilli()
	})
	data, err := buildStatus(context.Background(), statusOptions{
		dbPath:     dbPath,
		stateDir:   dir,
		setupState: dir,
		home:       dir,
		nowMS:      func() int64 { return now.UnixMilli() },
		probePID:   func(int) string { return "running" },
	})
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	instance := data.Instances[0]
	if !instance.Fresh || instance.Process != "running" || findingsDegraded(data.Findings) {
		t.Errorf("a sample that the publisher stamped after the clock is fresh: fresh=%v process=%s age=%d findings=%+v",
			instance.Fresh, instance.Process, *instance.SampleAgeMS, data.Findings)
	}
	if *instance.SampleAgeMS != 0 {
		t.Errorf("sample age = %d, want 0 for a sample after the clock", *instance.SampleAgeMS)
	}
}

const statusUnknownInstance = "fedcba9876543210fedcba9876543210"

func TestStatusRejectsAMalformedInstanceIDAsAUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, id := range []string{"nope", "abc12345", "../escape", "FEDCBA9876543210FEDCBA9876543210"} {
		for _, asJSON := range []string{"", "--json"} {
			var stdout, stderr bytes.Buffer
			args := []string{"status", "--state", t.TempDir(), "--instance", id}
			if asJSON != "" {
				args = append(args, asJSON)
			}
			code := cliMain(args, &stdout, &stderr)
			if code != 2 || stdout.Len() > 0 {
				t.Errorf("--instance %q (%s) exits %d with %q on stdout; want a usage error on stderr", id, asJSON, code, stdout.String())
			}
			if !strings.Contains(stderr.String(), "--instance must be the id of one instance") || !strings.Contains(stderr.String(), "'ohya status --help'") {
				t.Errorf("stderr = %q", stderr.String())
			}
		}
	}
}

func TestStatusReportsAnUnknownInstanceAsNotFound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, nil)
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath, "--instance", statusUnknownInstance)...)
	if err != errDegraded {
		t.Fatalf("an unknown instance id must exit three: %v (%s)", err, raw)
	}
	if envelope.Error != nil {
		t.Errorf("an unknown instance is a degraded report, not a command error: %+v", envelope.Error)
	}
	if len(envelope.Data.Instances) != 0 {
		t.Errorf("an unknown instance must not appear as an instance: %s", raw)
	}
	if !hasFindingCode(envelope.Data.Findings, "instance_not_found", sevWarn) {
		t.Errorf("findings must name the unknown instance: %+v", envelope.Data.Findings)
	}
	var stdout bytes.Buffer
	if err := runStatusCommand([]string{"--state", dir, "--db", dbPath, "--instance", statusUnknownInstance}, &stdout, &stdout); err != errDegraded {
		t.Fatalf("text mode must exit three for an unknown instance: %v", err)
	}
	if !strings.Contains(stdout.String(), "instance_not_found") || strings.Contains(stdout.String(), "instance_no_snapshot") {
		t.Errorf("text report must name the unknown instance:\n%s", stdout.String())
	}
}

func TestStatusNamedInstanceBypassesTheLiveInstanceCap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stateDir := t.TempDir()
	target := fmt.Sprintf("%032x", 1)
	for i := 1; i <= observe.MaxLiveInstances+2; i++ {
		seedObservedInstance(t, stateDir, fmt.Sprintf("%032x", i), int64(i*1000), nil)
	}
	envelope, raw, err := runStatusForTest(t, statusArgs(stateDir, filepath.Join(stateDir, "hub.db"), "--instance", target)...)
	if err != nil && err != errDegraded {
		t.Fatalf("status --instance with more instances than the bound must not fail: %v (%s)", err, raw)
	}
	if envelope.Data.Coverage.TruncatedDiscovery || hasFindingCode(envelope.Data.Findings, "discovery_truncated", sevWarn) {
		t.Errorf("the live instance bound must not apply to a named instance: %s", raw)
	}
	if len(envelope.Data.Instances) != 1 || envelope.Data.Instances[0].InstanceID != target {
		t.Errorf("instances = %+v, want the named one", envelope.Data.Instances)
	}
}

func quietStatusOptions(stateDir, dbPath, home string, nowMS func() int64) statusOptions {
	return statusOptions{
		dbPath:     dbPath,
		stateDir:   stateDir,
		setupState: stateDir,
		home:       home,
		nowMS:      nowMS,
		probePID:   observe.ProbePID,
		loadedRun:  func(context.Context, []string) error { return nil },
		checkRun:   func(context.Context, []string) error { return nil },
	}
}

func TestStatusExplicitJoinStateReadsTheSetupStateOfItsParent(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".ohya")
	join := filepath.Join(root, "join")
	if err := setup.SaveConnection(root, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	if err := setup.SaveConnection(join, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "setup", "service.json"), `{"path":"/nonexistent/.config/systemd/user/ohya.service","content":"eA=="}`)
	writeStatusFixture(t, join, strings.Repeat("9", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"join"}
	})
	stateDir, setupState, err := resolveObserveStateDir(join, filepath.Join(join, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !sameDir(stateDir, join) || !sameDir(setupState, root) {
		t.Fatalf("--state <setup>/join resolves the state %s and the setup state %s, want %s and %s", stateDir, setupState, join, root)
	}
	tenant := filepath.Join(root, "tenant")
	if err := os.MkdirAll(tenant, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, tenantSetup, err := resolveObserveStateDir(tenant, filepath.Join(tenant, "hub.db")); err != nil || !sameDir(tenantSetup, tenant) {
		t.Fatalf("a state directory with another name keeps its own setup state: %s, %v", tenantSetup, err)
	}

	o := quietStatusOptions(stateDir, filepath.Join(join, "hub.db"), home, func() int64 { return time.Now().UnixMilli() })
	o.setupState = setupState
	o.role = "join"
	data, err := buildStatus(context.Background(), o)
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if data.Topology.Mode != "remote" || data.Storage.Location != "remote-hub" {
		t.Errorf("the join state of a remote setup is a joined device: mode %q, storage %q", data.Topology.Mode, data.Storage.Location)
	}
	if len(data.Topology.Services) != 1 || data.Topology.Services[0].Name != "service" {
		t.Errorf("services = %+v, want the receipt of the parent setup state", data.Topology.Services)
	}
	if len(data.OtherStates) != 0 {
		t.Errorf("the primary state is listed as another state: %+v", data.OtherStates)
	}
	if findFinding(data.Findings, "not_set_up") != nil || findFinding(data.Findings, "no_instances") != nil {
		t.Errorf("a device whose parent holds the service receipt is set up: %+v", data.Findings)
	}
}

func TestStatusOwnStateIsNotListedAsAnotherState(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".ohya")
	if err := setup.SaveConnection(root, setup.Connection{Mode: "remote"}); err != nil {
		t.Fatal(err)
	}
	writeStatusFixture(t, root, strings.Repeat("a", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"serve"}
	})
	stateDir, setupState, err := resolveObserveStateDir(root, filepath.Join(root, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	o := quietStatusOptions(stateDir, filepath.Join(root, "hub.db"), home, func() int64 { return time.Now().UnixMilli() })
	o.setupState = setupState
	data, err := buildStatus(context.Background(), o)
	if err != nil {
		t.Fatalf("buildStatus: %v", err)
	}
	if len(data.Instances) != 1 {
		t.Fatalf("instances = %+v, want the instance of the state directory", data.Instances)
	}
	if len(data.OtherStates) != 0 {
		t.Errorf("the state directory of the report is listed as another state: %+v", data.OtherStates)
	}
}

func TestStatusRoleFilterWithoutAMatchIsNotNotSetUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeFile(t, dbPath, "db")
	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Instance.Roles = []string{"serve"}
	})
	envelope, raw, err := runStatusForTest(t, statusArgs(dir, dbPath, "--role", "ingest")...)
	if err != errDegraded {
		t.Fatalf("a filter that matches nothing gives a degraded report: %v (%s)", err, raw)
	}
	for _, code := range []string{"not_set_up", "no_instances"} {
		if findFinding(envelope.Data.Findings, code) != nil {
			t.Errorf("%s is wrong for a directory where an instance runs: %+v", code, envelope.Data.Findings)
		}
	}
	finding := findFinding(envelope.Data.Findings, "no_matching_instance")
	if finding == nil || finding.Severity != sevWarn || !strings.Contains(finding.Evidence, "ingest") || !strings.Contains(finding.Evidence, "1 instances") {
		t.Fatalf("findings = %+v, want no_matching_instance for role ingest", envelope.Data.Findings)
	}
	if len(envelope.Data.Instances) != 0 || !containsString(envelope.Data.Coverage.Missing, "instances") {
		t.Errorf("instances = %+v, coverage = %+v", envelope.Data.Instances, envelope.Data.Coverage)
	}
	if _, control, err := runStatusForTest(t, statusArgs(dir, dbPath)...); err != nil || !strings.Contains(control, "observation_current") {
		t.Errorf("control without the filter: err = %v, report %s", err, control)
	}
	var text bytes.Buffer
	if err := runStatusCommand([]string{"--state", dir, "--db", dbPath, "--role", "ingest"}, &text, &text); err != errDegraded {
		t.Errorf("the text report of a filter without a match must exit three, got %v", err)
	}
	if !strings.Contains(text.String(), "no_matching_instance") {
		t.Errorf("the text report must name the filter without a match:\n%s", text.String())
	}
}

func TestStatusUploadBacklogFindingsFollowTheAgentOrder(t *testing.T) {
	sampled := time.Now().UnixMilli()
	instance := statusInstance{
		InstanceID: strings.Repeat("a", 32),
		PID:        1,
		Roles:      []string{"join"},
		Fresh:      true,
		Process:    "running",
		Backlog:    &statusBacklog{UploadBytes: map[string]float64{"pi": 30, "claude-code": 10, "codex": 20}},
	}
	instance.SampledWallMS = &sampled
	want := []string{"claude-code", "codex", "pi"}
	for report := 0; report < 200; report++ {
		var agents []string
		for _, finding := range instanceFindings([]statusInstance{instance}) {
			if finding.Code != "upload_backlog" {
				t.Fatalf("unexpected finding %+v", finding)
			}
			agents = append(agents, strings.TrimSuffix(strings.SplitN(finding.Evidence, " of ", 2)[1], " records to upload"))
		}
		if !slices.Equal(agents, want) {
			t.Fatalf("upload_backlog findings follow the order %v in report %d, want %v", agents, report, want)
		}
	}
}

func TestStatusStorageSizesComeFromTheReportedDatabase(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	writeFile(t, dbPath, "12345")
	writeStatusFixture(t, dir, strings.Repeat("1", 32), os.Getpid(), time.Second, func(s *observe.Snapshot) {
		s.Gauges["sqlite_file_bytes{file=db}"] = 987654321
	})
	clock := time.Now().UnixMilli()
	data, err := buildStatus(context.Background(), quietStatusOptions(dir, dbPath, dir, func() int64 { return clock }))
	if err != nil {
		t.Fatal(err)
	}
	if data.Storage.Source != "stat" || data.Storage.ObservedWallMS != clock || data.Storage.Files["db"] != 5 {
		t.Errorf("storage = %+v, want the 5 bytes of %s measured when the report is built", data.Storage, dbPath)
	}
	missing := filepath.Join(dir, "absent.db")
	data, err = buildStatus(context.Background(), quietStatusOptions(dir, missing, dir, func() int64 { return clock }))
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Storage.Files) != 0 || data.Storage.Path == nil || *data.Storage.Path != missing {
		t.Errorf("storage = %+v, want no sizes for a database that does not exist", data.Storage)
	}
}

func TestArchiveStatusDetails(t *testing.T) {
	inst := statusInstance{Gauges: map[string]float64{"archive_live_events": 42, "archive_paused": 1}, Counters: map[string]uint64{"archive_events_packed": 10, "archive_input_bytes": 1200, "archive_output_bytes": 400}}
	got := formatInstanceDetails(cliStyle{}, inst)
	for _, want := range []string{"42 live events", "packing paused", "10 packed since start (3.00×)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}
