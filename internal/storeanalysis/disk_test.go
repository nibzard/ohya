package storeanalysis

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/store"
)

func TestDiskReaders(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "private ?#")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if free, err := store.FreeBytes(parent); err != nil {
		t.Fatal(err)
	} else if free < 2<<30 {
		t.Skip("insufficient scratch space")
	}
	hub := benchmarkHub(t)
	report, err := RunBenchmark(t.Context(), hub, BenchmarkOptions{Ranges: 1, Rounds: 1, Disk: parent})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Layouts) != 22 {
		t.Fatal(len(report.Layouts))
	}
	for _, l := range report.Layouts {
		d := l.Disk
		if d == nil || l.Rejected != "" || l.Verified != report.Events {
			t.Fatal(l.Name, l.Rejected)
		}
		if d.Appended != batchEvents*batchesPerQuery*len(workloads()) || d.Commits*batchEvents != d.Appended || d.VerifiedAfterWrites != d.Appended+report.Events {
			t.Fatal(l.Name, "write accounting")
		}
		if d.PassiveCheckpoints != d.Commits || d.DeferredCheckpoints == 0 || d.MaxCheckpointedFrames == 0 || len(d.TailReadUS) != len(workloads()) || d.MaxBatchRawBytes <= 1<<20 {
			t.Fatal("missing active writer coverage", l.Name)
		}
		if d.WALBytes <= 0 || d.AfterWritesBytes < l.DatabaseBytes+d.WALBytes || d.PeakObservedBytes < d.AfterWritesBytes || d.PeakObservedBytes < d.BuildBytes || d.CheckpointBytes <= 0 {
			t.Fatal(l.Name, "space accounting")
		}
		for _, pass := range []DiskPass{d.Cold, d.Warm, d.Concurrent} {
			if len(pass.Queries) != 2*len(workloads()) {
				t.Fatal(l.Name, "missing measurements")
			}
			for _, q := range pass.Queries {
				if q.Runs != 20 {
					t.Fatal(l.Name, q)
				}
			}
		}
	}
	b, err := json.Marshal(report)
	if err != nil || strings.Contains(string(b), "private-") || strings.Contains(string(b), "ohyascratchbatch") {
		t.Fatal("unexpected report content", err)
	}
	var count int
	if err = hub.QueryRow("SELECT count(*) FROM events").Scan(&count); err != nil || count != report.Events {
		t.Fatal(count, err)
	}
	assertScratchEmpty(t, parent)
}

func assertScratchEmpty(t *testing.T, parent string) {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("remaining entries %d: %v", len(entries), err)
	}
}

func TestDiskCleanupOnFailure(t *testing.T) {
	parent := t.TempDir()
	records, err := readSample(t.Context(), benchmarkHub(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	records[1].id = records[0].id
	if _, err = benchmarkLayout(t.Context(), parent, layout{}, records, nil); err == nil {
		t.Fatal("accepted duplicate")
	}
	assertScratchEmpty(t, parent)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = benchmarkLayout(ctx, parent, layout{}, records, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertScratchEmpty(t, parent)
}

func TestDiskPassWriterFailure(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE markers(event_id INTEGER);CREATE TABLE sessions(id TEXT,agent TEXT,last_event_at_ms INTEGER);CREATE TABLE events(session_id TEXT,time_ms INTEGER)"); err != nil {
		t.Fatal(err)
	}
	want := errors.New("write failed")
	_, err = diskPass(t.Context(), db, &blockReader{}, []sampleEvent{{id: 1}}, map[string][]answer{}, true, func(int) error { return want }, nil)
	if !errors.Is(err, want) {
		t.Fatal(err)
	}
}
