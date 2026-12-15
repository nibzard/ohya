package memory

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

func seedEngineIngest(t *testing.T, pid int, age time.Duration) string {
	t.Helper()
	observeDir := filepath.Join(t.TempDir(), "observe")
	const id = "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(observeDir, id), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	snapshot := observe.Snapshot{
		FormatVersion: observe.SnapshotFormatVersion,
		Instance: observe.Instance{
			InstanceID:  id,
			PID:         pid,
			Roles:       []string{string(observe.RoleIngest)},
			StartWallMS: now.Add(-time.Hour).UnixMilli(),
		},
		UptimeMS:      int64(time.Hour / time.Millisecond),
		SampledWallMS: now.Add(-age).UnixMilli(),
		Counters:      map[string]uint64{},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(observeDir, id, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return observeDir
}

func TestQueryResultCarriesTheIngestState(t *testing.T) {
	dead := exec.Command("sleep", "0.02")
	if err := dead.Start(); err != nil {
		t.Skipf("cannot spawn child: %v", err)
	}
	deadPID := dead.Process.Pid
	if err := dead.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		seed    bool
		pid     int
		age     time.Duration
		want    observe.IngestState
		wantAge *int64
	}{
		{name: "absent when the engine reads a replica"},
		{name: "unknown under a tree without an ingest instance", seed: true, want: observe.IngestUnknown},
		{name: "fresh", seed: true, pid: os.Getpid(), age: time.Second, want: observe.IngestFresh, wantAge: ptrInt64(1)},
		{name: "stale", seed: true, pid: os.Getpid(), age: 2 * time.Minute, want: observe.IngestStale, wantAge: ptrInt64(120)},
		{name: "stopped", seed: true, pid: deadPID, age: 2 * time.Hour, want: observe.IngestStopped, wantAge: ptrInt64(7200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observeDir := ""
			if tc.seed {
				observeDir = filepath.Join(t.TempDir(), "observe")
				if tc.pid != 0 {
					observeDir = seedEngineIngest(t, tc.pid, tc.age)
				}
			}
			e := newTestEngine(t, Options{ObserveDir: observeDir})
			r := mustQuery(t, e, `SELECT count(*) AS n FROM events`)
			switch {
			case tc.want == "" && r.Ingest != nil:
				t.Fatalf("result holds ingest %+v; want none", r.Ingest)
			case tc.want != "" && (r.Ingest == nil || r.Ingest.State != tc.want):
				t.Fatalf("result holds ingest %+v; want state %s", r.Ingest, tc.want)
			case tc.want != "" && tc.wantAge == nil && r.Ingest.AgeSeconds != nil:
				t.Fatalf("result holds age %d; want none", *r.Ingest.AgeSeconds)
			case tc.want != "" && tc.wantAge != nil && (r.Ingest.AgeSeconds == nil || *r.Ingest.AgeSeconds != *tc.wantAge):
				t.Fatalf("result holds age %v; want %d", r.Ingest.AgeSeconds, *tc.wantAge)
			}
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(string(raw), `"ingest"`); has != (tc.want != "") {
				t.Fatalf("result JSON %s holds an ingest key: %v", raw, has)
			}
		})
	}
}

func TestFailedQueryResultHoldsNoIngestState(t *testing.T) {
	e := newTestEngine(t, Options{ObserveDir: seedEngineIngest(t, os.Getpid(), time.Second)})
	r, err := e.Query(t.Context(), `DELETE FROM events`)
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("error = %v, want ErrDenied", err)
	}
	if r.Ingest != nil {
		t.Fatalf("a refused query returns ingest %+v; want none", r.Ingest)
	}
}

func ptrInt64(v int64) *int64 { return &v }
