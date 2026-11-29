package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/watch"
)

func TestRunIngestObserverMeasuresPassesAndIdleIO(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "projects")
	if err := os.MkdirAll(filepath.Join(root, "fixture-project"), 0o700); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(root, "fixture-project", "main-session.jsonl")
	copyFixture(t, session, "main-session.jsonl")
	info, err := os.Stat(session)
	if err != nil {
		t.Fatal(err)
	}
	size := uint64(info.Size())

	opts := func(obs observe.Observer) ingestOptions {
		return ingestOptions{
			dbPath:         filepath.Join(dir, "hub", "hub.db"),
			stateDir:       filepath.Join(dir, "state"),
			roots:          []agentRoot{{agent: claudecode.AgentName, flag: "claude-root", dirs: []agentDir{{dir: root}}}},
			interval:       time.Second,
			once:           true,
			maxRecordBytes: claudecode.DefaultMaxRecordBytes,
			stdout:         io.Discard,
			stderr:         io.Discard,
			observer:       obs,
		}
	}
	obs := observertest.New()
	if err := runIngest(context.Background(), opts(obs)); err != nil {
		t.Fatal(err)
	}

	if got := obs.Counter("ingest_passes"); got != 1 {
		t.Errorf("ingest passes = %d, want 1", got)
	}
	if got := obs.DurationCount("ingest_pass_duration"); got != 1 {
		t.Errorf("pass durations = %d, want 1", got)
	}
	if got := obs.Counter("discovery_scans"); got != 1 {
		t.Errorf("discovery scans = %d, want 1", got)
	}
	if got := obs.Counter("discovery_candidates"); got != 1 {
		t.Errorf("discovery candidates = %d, want 1", got)
	}
	if got := obs.Counter("parse_records", "attempted"); got != 16 {
		t.Errorf("records attempted = %d, want 16", got)
	}
	if got := obs.Counter("parse_records", "normalized"); got != 16 {
		t.Errorf("records normalized = %d, want 16", got)
	}
	if got := obs.Counter("parse_bytes"); got != size {
		t.Errorf("parse bytes = %d, want the %d fixture bytes", got, size)
	}
	if got := obs.Counter("ingest_events", "inserted"); got != 16 {
		t.Errorf("events inserted = %d, want 16", got)
	}
	if got := obs.Counter("ingest_bytes"); got != size {
		t.Errorf("ingest bytes = %d, want the %d accepted fixture bytes", got, size)
	}
	if got := obs.Counter("ingest_batches", "committed"); got != 1 {
		t.Errorf("committed batches = %d, want 1", got)
	}
	if got := obs.Counter("watch_checkpoint_saves"); got != 2 {
		t.Errorf("checkpoint saves = %d, want 2 (source registration, acknowledgment)", got)
	}
	if got := obs.Counter("sqlite_outcomes", "ok"); got < 2 {
		t.Errorf("sqlite ok outcomes = %d, want at least 2 (register, ingest)", got)
	}
	if got := obs.UnknownAddCalls(); got != 0 {
		t.Errorf("%d Add calls used unknown metric names or label arity", got)
	}

	readsAfterImport := obs.Counter("watch_read_bytes")
	if err := runIngest(context.Background(), opts(obs)); err != nil {
		t.Fatal(err)
	}
	if got := obs.Counter("ingest_passes"); got != 2 {
		t.Errorf("ingest passes = %d, want 2", got)
	}
	if got := obs.Counter("ingest_events", "inserted"); got != 16 {
		t.Errorf("events inserted after the idle pass = %d, want the original 16", got)
	}
	if got := obs.Counter("watch_checkpoint_saves"); got != 2 {
		t.Errorf("checkpoint saves after the idle pass = %d, want 2: an idle pass rewrites no state", got)
	}
	if got := obs.Counter("watch_read_bytes") - readsAfterImport; got != 4096 {
		t.Errorf("restarted ingest read %d bytes, want exactly one 4096-byte fingerprint window: a fresh watcher re-verifies every source once",
			got)
	}
	if got := obs.Counter("parse_bytes"); got != size {
		t.Errorf("parse bytes after the idle pass = %d, want the unchanged %d", got, size)
	}
}

func TestIngestIdlePassSkipsRegistrationAndFingerprintReads(t *testing.T) {
	e := newSliceEnv(t)
	session := e.session("main-session.jsonl")
	copyFixture(t, session, "main-session.jsonl")
	obs := observertest.New()
	if err := os.MkdirAll(filepath.Dir(e.dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), e.dbPath, store.WithObserver(obs))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	deviceID, err := device.LoadOrCreate(e.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := watch.New(e.stateDir, claudecode.AgentName, watch.Options{Observer: obs})
	if err != nil {
		t.Fatal(err)
	}
	r := newIngestor(hub, w, claudecode.AgentName, deviceID, e.maxRecordBytes, nil, io.Discard, obs, nil)

	if _, err := r.poll(context.Background(), e.dirs(), false); err != nil {
		t.Fatal(err)
	}
	reads := obs.Counter("watch_read_bytes")
	okTx := obs.Counter("sqlite_outcomes", "ok")
	saves := obs.Counter("watch_checkpoint_saves")

	stats, err := r.poll(context.Background(), e.dirs(), false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.sources != 1 || stats.inserted != 0 || stats.failed != 0 {
		t.Fatalf("idle pass = %+v, want one quiet source", stats)
	}
	if got := obs.Counter("watch_read_bytes") - reads; got != 0 {
		t.Errorf("idle pass read %d bytes, want 0: the fingerprint read is skipped while identity, size, and modification time hold", got)
	}
	if got := obs.Counter("sqlite_outcomes", "ok") - okTx; got != 0 {
		t.Errorf("idle pass ran %d store transactions, want 0: an unchanged source is not re-registered", got)
	}
	if got := obs.Counter("watch_checkpoint_saves") - saves; got != 0 {
		t.Errorf("idle pass wrote the checkpoint %d times, want 0", got)
	}

	moved := e.session("renamed-session.jsonl")
	if err := os.Rename(session, moved); err != nil {
		t.Fatal(err)
	}
	stats, err = r.poll(context.Background(), e.dirs(), false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.sources != 1 || stats.failed != 0 {
		t.Fatalf("pass after the rename = %+v, want the moved source continued", stats)
	}
	if got := obs.Counter("sqlite_outcomes", "ok") - okTx; got != 1 {
		t.Errorf("pass after the rename ran %d store transactions, want 1: a path move re-registers the source", got)
	}
	if got := obs.Counter("watch_read_bytes") - reads; got != 0 {
		t.Errorf("pass after the rename read %d bytes, want 0: a move keeps the file unchanged", got)
	}
	var stored string
	if err := rawOpen(t, e.dbPath).QueryRow(`SELECT path FROM sources`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(stored, "renamed-session.jsonl") {
		t.Fatalf("stored source path = %q, want the renamed path", stored)
	}
}

func TestMultiAgentIngestSumsWatchGaugesAcrossAgents(t *testing.T) {
	dir := t.TempDir()
	claudeRoot := filepath.Join(dir, "claude")
	agyRoot := filepath.Join(dir, "brain")
	agyLogs := filepath.Join(agyRoot, "00000000-0000-4000-8000-000000000001", ".system_generated", "logs")
	if err := os.MkdirAll(claudeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyLogs, 0o700); err != nil {
		t.Fatal(err)
	}
	goodClaude := filepath.Join(claudeRoot, "good.jsonl")
	copyFixture(t, goodClaude, "main-session.jsonl")
	stoppedClaude := filepath.Join(claudeRoot, "stopped.jsonl")
	if err := os.WriteFile(stoppedClaude, []byte("{bad-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agyTranscript := filepath.Join(agyLogs, "transcript_full.jsonl")
	if err := os.WriteFile(agyTranscript, []byte(`{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>hi</USER_REQUEST>"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	obs := observertest.New()
	opts := ingestOptions{
		dbPath:   filepath.Join(dir, "hub", "hub.db"),
		stateDir: filepath.Join(dir, "state"),
		roots: []agentRoot{
			{agent: claudecode.AgentName, flag: "claude-root", dirs: []agentDir{{dir: claudeRoot}}},
			{agent: antigravity.AgentName, flag: "antigravity-root", dirs: []agentDir{{dir: agyRoot}}},
		},
		once:           true,
		maxRecordBytes: claudecode.DefaultMaxRecordBytes,
		stdout:         io.Discard,
		stderr:         io.Discard,
		observer:       obs,
	}
	if err := runIngest(context.Background(), opts); err != errDegraded {
		t.Fatalf("runIngest = %v, want errDegraded for stopped source", err)
	}
	if got := obs.Gauge("watch_sources", "active"); got != 3 {
		t.Errorf("active sources = %v, want 3 across claude-code and antigravity", got)
	}
	if got := obs.Gauge("watch_sources", "stopped"); got != 1 {
		t.Errorf("stopped sources = %v, want 1 (later antigravity pass must not overwrite claude-code stop)", got)
	}

	if err := os.Remove(goodClaude); err != nil {
		t.Fatal(err)
	}
	if err := runIngest(context.Background(), opts); err != errDegraded {
		t.Fatalf("second runIngest = %v, want errDegraded", err)
	}
	if got := obs.Gauge("watch_sources", "active"); got != 2 {
		t.Errorf("active sources after removal = %v, want 2", got)
	}
	if got := obs.Gauge("watch_sources", "missing"); got != 1 {
		t.Errorf("missing sources after removal = %v, want 1", got)
	}
	if got := obs.Gauge("watch_sources", "stopped"); got != 1 {
		t.Errorf("stopped sources after removal = %v, want 1", got)
	}
}

func TestJoinDiscoverRecordsScanMetrics(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := observe.NewFakeClock(1_000_000)
	clock.Advance(42 * time.Millisecond)
	inst, err := observe.NewInstance(dir, "rev", false, clock, observe.RoleJoin)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := observe.NewRecorder(inst, clock)
	if err != nil {
		t.Fatal(err)
	}
	discover, _ := joinDiscover(context.Background(), nil, []agentDir{{dir: dir}}, claudecode.AgentName, nil, false, rec, io.Discard)
	candidates, err := discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}
	snap := rec.Snapshot()
	if snap.Counters["discovery_scans"] != 1 || snap.Counters["discovery_candidates"] != 1 {
		t.Errorf("counters = %+v, want 1 scan and 1 candidate", snap.Counters)
	}
	if snap.Durations["discovery_duration"].Count != 1 {
		t.Errorf("discovery_duration missing: %+v", snap.Durations)
	}
	if snap.Gauges["discovery_last_scan_ms"] != 42 {
		t.Errorf("discovery_last_scan_ms = %v, want 42", snap.Gauges["discovery_last_scan_ms"])
	}
}

type sinkRecorder struct {
	codes []observe.EventCode
}

func (r *sinkRecorder) Event(_ string, _ observe.Level, code observe.EventCode, _ string, _ map[string]int64) bool {
	r.codes = append(r.codes, code)
	return true
}

func TestJoinEventGateCoalescesMultiAgentTransportTransitions(t *testing.T) {
	rec := &sinkRecorder{}
	gate := newJoinEventGate(rec)
	claudeSink := gate.sink("claude-code")
	codexSink := gate.sink("codex")
	piSink := gate.sink("pi")

	claudeSink.Event("uploader", observe.LevelWarn, observe.EventTransportOffline, "connect", nil)
	codexSink.Event("uploader", observe.LevelWarn, observe.EventTransportOffline, "connect", nil)
	piSink.Event("uploader", observe.LevelWarn, observe.EventTransportOffline, "connect", nil)
	codexSink.Event("uploader", observe.LevelWarn, observe.EventSourceStopped, "malformed", nil)

	claudeSink.Event("uploader", observe.LevelInfo, observe.EventTransportOnline, "", nil)
	claudeSink.Event("uploader", observe.LevelWarn, observe.EventTransportOffline, "connect", nil)
	claudeSink.Event("uploader", observe.LevelInfo, observe.EventTransportOnline, "", nil)
	codexSink.Event("uploader", observe.LevelInfo, observe.EventTransportOnline, "", nil)
	piSink.Event("uploader", observe.LevelInfo, observe.EventTransportOnline, "", nil)

	piSink.Event("uploader", observe.LevelWarn, observe.EventTransportOffline, "connect", nil)
	piSink.Event("uploader", observe.LevelInfo, observe.EventTransportOnline, "", nil)

	want := []observe.EventCode{
		observe.EventTransportOffline,
		observe.EventSourceStopped,
		observe.EventTransportOnline,
		observe.EventTransportOffline,
		observe.EventTransportOnline,
	}
	if len(rec.codes) != len(want) {
		t.Fatalf("emitted %v, want %v", rec.codes, want)
	}
	for i := range want {
		if rec.codes[i] != want[i] {
			t.Fatalf("emitted[%d] = %q, want %q (all: %v)", i, rec.codes[i], want[i], rec.codes)
		}
	}
}

func TestDiscoveryCacheDetectsNewRenamedAndDeletedSessionFiles(t *testing.T) {
	root := t.TempDir()
	coldDir := filepath.Join(root, "2026", "01", "15")
	hotDir := filepath.Join(root, "2026", "11", "26")
	for _, d := range []string{coldDir, hotDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	coldFile := filepath.Join(coldDir, "cold.jsonl")
	hotFile := filepath.Join(hotDir, "hot.jsonl")
	for _, f := range []string{coldFile, hotFile} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-10 * time.Second)
	for _, d := range []string{coldDir, filepath.Dir(coldDir), filepath.Dir(filepath.Dir(coldDir)), root} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}

	cache := newDiscoveryCache()
	dirs := []agentDir{{dir: root}}
	checkMatchesUncached := func(step string, now time.Time) {
		t.Helper()
		got, _, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, dirs, nil, false, now)
		if err != nil {
			t.Fatalf("%s cached: %v", step, err)
		}
		want, _, err := discoverAgentSessionFiles(claudecode.AgentName, dirs, nil, false)
		if err != nil {
			t.Fatalf("%s uncached: %v", step, err)
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s mismatch:\ngot:  %v\nwant: %v", step, got, want)
		}
	}

	settled := time.Now().Add(3 * time.Second)
	checkMatchesUncached("initial", settled)
	if len(cache.dirs) == 0 {
		t.Fatal("settled directories were not cached")
	}
	checkMatchesUncached("second-pass", settled)

	addedInCold := filepath.Join(coldDir, "added.jsonl")
	if err := os.WriteFile(addedInCold, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("added-in-cold-dir", time.Now().Add(3*time.Second))

	renamedHot := filepath.Join(hotDir, "renamed.jsonl")
	if err := os.Rename(hotFile, renamedHot); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("renamed-in-hot-dir", time.Now())

	if err := os.Remove(coldFile); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("deleted-cold-file", time.Now())
}
