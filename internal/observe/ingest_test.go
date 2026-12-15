package observe

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const ingestWallMS = int64(1766000000000)

func ingestProbe(process string) func(int) string {
	return func(int) string { return process }
}

func writeIngestSnapshot(t *testing.T, observeDir, id string, sampledWallMS int64, mutate func(*Snapshot)) {
	t.Helper()
	writeViewSnapshot(t, observeDir, id, func(s *Snapshot) {
		s.Instance.Roles = []string{string(RoleIngest)}
		s.SampledWallMS = sampledWallMS
		if mutate != nil {
			mutate(s)
		}
	})
}

func TestReadIngestClassifiesTheNewestIngestSnapshot(t *testing.T) {
	staleMS := SnapshotStaleAge.Milliseconds()
	for _, tc := range []struct {
		name      string
		sampledMS int64
		probe     string
		mutate    func(*Snapshot)
		want      IngestState
		wantAge   *int64
	}{
		{name: "a running ingest that published now is fresh", sampledMS: ingestWallMS, probe: ProcessRunning, want: IngestFresh, wantAge: ptrInt64(0)},
		{name: "a snapshot at the stale limit is still fresh", sampledMS: ingestWallMS - staleMS, probe: ProcessRunning, want: IngestFresh, wantAge: ptrInt64(staleMS / 1000)},
		{name: "a snapshot one millisecond past the limit is stale", sampledMS: ingestWallMS - staleMS - 1, probe: ProcessRunning, want: IngestStale, wantAge: ptrInt64(staleMS / 1000)},
		{name: "a snapshot without a running process is stopped", sampledMS: ingestWallMS - time.Hour.Milliseconds(), probe: ProcessDead, want: IngestStopped, wantAge: ptrInt64(3600)},
		{name: "a running process with a stale snapshot is stale", sampledMS: ingestWallMS - 2*time.Hour.Milliseconds(), probe: ProcessRunning, want: IngestStale, wantAge: ptrInt64(7200)},
		{name: "a snapshot of a clean shutdown is stopped", sampledMS: ingestWallMS, probe: ProcessRunning, mutate: func(s *Snapshot) { s.Stopped = true }, want: IngestStopped, wantAge: ptrInt64(0)},
		{name: "a snapshot from the future counts as fresh", sampledMS: ingestWallMS + 5000, probe: ProcessRunning, want: IngestFresh, wantAge: ptrInt64(0)},
		{name: "a probed process that cannot be told apart does not stop the ingest", sampledMS: ingestWallMS, probe: ProcessUnknown, want: IngestFresh, wantAge: ptrInt64(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observeDir := filepath.Join(t.TempDir(), "observe")
			writeIngestSnapshot(t, observeDir, instanceName(1), tc.sampledMS, tc.mutate)
			got := ReadIngest(observeDir, newFakeClock(ingestWallMS), ingestProbe(tc.probe))
			if got == nil || got.State != tc.want {
				t.Fatalf("ReadIngest = %+v, want state %s", got, tc.want)
			}
			if tc.wantAge == nil {
				if got.AgeSeconds != nil {
					t.Fatalf("ReadIngest age = %d, want none", *got.AgeSeconds)
				}
			} else if got.AgeSeconds == nil || *got.AgeSeconds != *tc.wantAge {
				t.Fatalf("ReadIngest age = %v, want %d", got.AgeSeconds, *tc.wantAge)
			}
		})
	}
}

func TestReadIngestIsUnknownWithoutAnIngestSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T, observeDir string)
		noTree bool
	}{
		{name: "no observe tree", noTree: true},
		{name: "only a hub instance", seed: func(t *testing.T, observeDir string) {
			writeViewSnapshot(t, observeDir, instanceName(1), nil)
		}},
		{name: "an ingest instance that published nothing", seed: func(t *testing.T, observeDir string) {
			if err := os.MkdirAll(filepath.Join(observeDir, instanceName(1)), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an unreadable ingest snapshot", seed: func(t *testing.T, observeDir string) {
			if err := os.MkdirAll(filepath.Join(observeDir, instanceName(1)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(observeDir, instanceName(1), snapshotFileName), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observeDir := filepath.Join(t.TempDir(), "observe")
			if tc.seed != nil {
				tc.seed(t, observeDir)
			}
			got := ReadIngest(observeDir, newFakeClock(ingestWallMS), ingestProbe(ProcessRunning))
			if got == nil || got.State != IngestUnknown || got.AgeSeconds != nil {
				t.Fatalf("ReadIngest = %+v, want state %s without an age", got, IngestUnknown)
			}
		})
	}
}

func TestReadIngestIsAbsentWhenTheTreeCannotBeRead(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "observe")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadIngest(blocked, newFakeClock(ingestWallMS), ingestProbe(ProcessRunning)); got != nil {
		t.Fatalf("ReadIngest = %+v, want nil for an unreadable tree", got)
	}
}

func TestReadIngestReadsTheNewestIngestInstance(t *testing.T) {
	t.Run("a restarted ingest hides the terminated one", func(t *testing.T) {
		observeDir := filepath.Join(t.TempDir(), "observe")
		writeIngestSnapshot(t, observeDir, instanceName(1), ingestWallMS-3*time.Hour.Milliseconds(), func(s *Snapshot) { s.Instance.PID = os.Getpid() + 1 })
		writeIngestSnapshot(t, observeDir, instanceName(2), ingestWallMS, nil)
		got := ReadIngest(observeDir, newFakeClock(ingestWallMS), func(pid int) string {
			if pid == os.Getpid() {
				return ProcessRunning
			}
			return ProcessDead
		})
		if got == nil || got.State != IngestFresh || got.AgeSeconds == nil || *got.AgeSeconds != 0 {
			t.Fatalf("ReadIngest = %+v, want the fresh newest instance", got)
		}
	})
	t.Run("the newest snapshot decides", func(t *testing.T) {
		observeDir := filepath.Join(t.TempDir(), "observe")
		writeIngestSnapshot(t, observeDir, instanceName(1), ingestWallMS-5000, nil)
		writeIngestSnapshot(t, observeDir, instanceName(2), ingestWallMS-3000, func(s *Snapshot) { s.Instance.PID = os.Getpid() + 1 })
		got := ReadIngest(observeDir, newFakeClock(ingestWallMS), func(pid int) string {
			if pid == os.Getpid() {
				return ProcessRunning
			}
			return ProcessDead
		})
		if got == nil || got.State != IngestStopped || got.AgeSeconds == nil || *got.AgeSeconds != 3 {
			t.Fatalf("ReadIngest = %+v, want the stopped newest instance", got)
		}
	})
}

func TestSnapshotLivenessSharesTheStatusRule(t *testing.T) {
	snapshot := Snapshot{Instance: Instance{PID: os.Getpid()}, SampledWallMS: ingestWallMS - 10}
	l := snapshot.Liveness(ingestWallMS, func(int) string { return ProcessRunning })
	if l.AgeMS != 10 || !l.Fresh || l.Stopped || l.Probe != ProcessRunning {
		t.Fatalf("Liveness = %+v, want age 10 fresh running", l)
	}
	snapshot.SampledWallMS = ingestWallMS + 10
	if l := snapshot.Liveness(ingestWallMS, func(int) string { return ProcessRunning }); l.AgeMS != 0 || !l.Fresh {
		t.Fatalf("Liveness = %+v, want a negative age counted as 0 and fresh", l)
	}
	snapshot.Stopped = true
	if l := snapshot.Liveness(ingestWallMS, func(int) string { t.Fatal("a stopped snapshot must not probe its pid"); return "" }); !l.Stopped || l.Probe != "" {
		t.Fatalf("Liveness = %+v, want a stopped snapshot without a probe", l)
	}
}

func ptrInt64(v int64) *int64 { return &v }
