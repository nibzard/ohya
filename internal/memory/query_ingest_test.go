package memory

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

const ingestAgeSlackSeconds = 5

func seedEngineInstance(t *testing.T, observeDir string, role observe.Role, pid int, age time.Duration) {
	t.Helper()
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
			Roles:       []string{string(role)},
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
		role    observe.Role
		pid     int
		age     time.Duration
		want    observe.IngestState
		wantAge *int64
	}{
		{name: "absent when the engine reads a replica"},
		{name: "unknown when the observe tree does not exist", want: observe.IngestUnknown},
		{name: "unknown under a tree with no ingest instance", role: observe.RoleMCP, pid: os.Getpid(), age: time.Second, want: observe.IngestUnknown},
		{name: "fresh", role: observe.RoleIngest, pid: os.Getpid(), age: time.Second, want: observe.IngestFresh, wantAge: ptrInt64(1)},
		{name: "stale", role: observe.RoleIngest, pid: os.Getpid(), age: 2 * time.Minute, want: observe.IngestStale, wantAge: ptrInt64(120)},
		{name: "stopped", role: observe.RoleIngest, pid: deadPID, age: 2 * time.Hour, want: observe.IngestStopped, wantAge: ptrInt64(7200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observeDir := ""
			if tc.want != "" {
				observeDir = filepath.Join(t.TempDir(), "observe")
			}
			e := newTestEngine(t, Options{ObserveDir: observeDir})
			if tc.role != "" {
				seedEngineInstance(t, observeDir, tc.role, tc.pid, tc.age)
			}
			r := mustQuery(t, e, `SELECT count(*) AS n FROM events`)
			switch {
			case tc.want == "" && r.Ingest != nil:
				t.Fatalf("result holds ingest %+v; want none", r.Ingest)
			case tc.want != "" && (r.Ingest == nil || r.Ingest.State != tc.want):
				t.Fatalf("result holds ingest %+v; want state %s", r.Ingest, tc.want)
			case tc.want != "" && tc.wantAge == nil && r.Ingest.AgeSeconds != nil:
				t.Fatalf("result holds age %d; want none", *r.Ingest.AgeSeconds)
			case tc.want != "" && tc.wantAge != nil && !ingestAgeWithin(r.Ingest, *tc.wantAge, *tc.wantAge+ingestAgeSlackSeconds):
				t.Fatalf("result holds age %s; want %d to %d", ageSecondsText(r.Ingest), *tc.wantAge, *tc.wantAge+ingestAgeSlackSeconds)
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
	observeDir := filepath.Join(t.TempDir(), "observe")
	e := newTestEngine(t, Options{ObserveDir: observeDir})
	seedEngineInstance(t, observeDir, observe.RoleIngest, os.Getpid(), time.Second)
	r, err := e.Query(t.Context(), `DELETE FROM events`)
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("error = %v, want ErrDenied", err)
	}
	if r.Ingest != nil {
		t.Fatalf("a refused query returns ingest %+v; want none", r.Ingest)
	}
}

func ingestAgeWithin(ingest *observe.Ingest, low, high int64) bool {
	return ingest.AgeSeconds != nil && *ingest.AgeSeconds >= low && *ingest.AgeSeconds <= high
}

func ageSecondsText(ingest *observe.Ingest) string {
	if ingest.AgeSeconds == nil {
		return "none"
	}
	return strconv.FormatInt(*ingest.AgeSeconds, 10)
}

func ptrInt64(v int64) *int64 { return &v }
