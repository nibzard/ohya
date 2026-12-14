package storeanalysis

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/store"
)

type DiskResult struct {
	PassiveCheckpoints, DeferredCheckpoints, MaxCheckpointedFrames             int
	MaxBatchRawBytes                                                           int
	TailReadUS                                                                 []int64
	Cold, Warm, Concurrent                                                     DiskPass
	Commits, Appended, VerifiedAfterWrites                                     int
	MedianCommitUS, P95CommitUS                                                int64
	BuildBytes, AfterWritesBytes, CheckpointBytes, WALBytes, PeakObservedBytes int64
	CacheAdvice                                                                bool
}

type DiskPass struct {
	ElapsedMS int64
	IO        *IOBytes `json:",omitempty"`
	Queries   []QueryResult
}

type IOBytes struct{ Read, Written int64 }

var evictScratch func(string) error
var processIO func() *IOBytes

func BenchmarkDisk(ctx context.Context, hub *sql.DB, ranges int, dir string) (BenchmarkReport, error) {
	if dir == "" {
		return BenchmarkReport{}, errors.New("disk benchmark needs a scratch directory")
	}
	return RunBenchmark(ctx, hub, BenchmarkOptions{Ranges: ranges, Rounds: 1, Disk: dir})
}

func scratchDirectory(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	free, err := store.FreeBytes(root)
	if err != nil {
		return "", err
	}
	if free < 2<<30 {
		return "", errors.New("disk benchmark needs 2 GiB free in the scratch directory")
	}
	return root, nil
}

func benchmarkLayout(ctx context.Context, dir string, l layout, records []sampleEvent, expected map[string][]answer) (result LayoutResult, err error) {
	if dir == "" {
		return runLayout(ctx, l, records, expected, "")
	}
	root, err := os.MkdirTemp(dir, "ohya-benchmark-")
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	return runLayout(ctx, l, records, expected, filepath.Join(root, "sample.db"))
}

func scratchDSN(path string) string {
	if path == "" {
		return ":memory:"
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_busy_timeout=5000&_synchronous=FULL"}
	return u.String()
}

func configureDisk(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("scratch database requires WAL")
	}
	_, err := db.ExecContext(ctx, "PRAGMA synchronous=FULL; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-8192; PRAGMA mmap_size=0; PRAGMA wal_autocheckpoint=0; PRAGMA max_page_count=131072")
	return err
}

func checkpoint(ctx context.Context, db *sql.DB) error {
	var busy, frames, done int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return err
	}
	if busy != 0 || frames != done {
		return errors.New("scratch checkpoint incomplete")
	}
	return nil
}

func diskPass(ctx context.Context, db *sql.DB, r *blockReader, records []sampleEvent, expected map[string][]answer, control bool, write, after func(int) error) (DiskPass, error) {
	var pass DiskPass
	var before *IOBytes
	if processIO != nil {
		before = processIO()
	}
	start := time.Now()
	for i, w := range workloads() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return pass, err
		}
		var pinned int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM markers").Scan(&pinned); err != nil {
			tx.Rollback()
			return pass, err
		}
		var done chan error
		name := w.name
		if write != nil {
			w.name = "active/" + name
			done = make(chan error, 1)
			go func() { done <- write(i) }()
		}
		queries, err := measure(ctx, tx, r, w, records, expected, control && len(expected[w.name]) == 0)
		if done != nil {
			err = errors.Join(err, <-done)
		}
		var count int
		if err == nil {
			err = tx.QueryRowContext(ctx, "SELECT count(*) FROM markers").Scan(&count)
		}
		if err != nil {
			tx.Rollback()
			return pass, fmt.Errorf("%s: %w", name, err)
		}
		if count != pinned {
			tx.Rollback()
			return pass, errors.New("scratch snapshot changed during reads")
		}
		if err = tx.Commit(); err != nil {
			return pass, err
		}
		for j := range queries {
			queries[j].Name = name
		}
		if write != nil {
			if err = after(i); err != nil {
				return pass, err
			}
		}
		pass.Queries = append(pass.Queries, queries...)
	}
	pass.ElapsedMS = time.Since(start).Milliseconds()
	if before != nil {
		if after := processIO(); after != nil {
			pass.IO = &IOBytes{after.Read - before.Read, after.Written - before.Written}
		}
	}
	return pass, nil
}

const batchEvents = 16
const batchesPerQuery = 4

func syntheticEvents(after int64) ([]sampleEvent, error) {
	batches := len(workloads()) * batchesPerQuery
	if after > math.MaxInt64-int64(batches*batchEvents) {
		return nil, errors.New("no space for synthetic Event IDs")
	}
	var extra []sampleEvent
	for group := range len(workloads()) {
		session := fmt.Sprintf("ohya-synthetic:benchmark-%d", group)
		var data strings.Builder
		for i := range batchEvents * batchesPerQuery {
			batch := i / batchEvents
			padding := []int{0, 6 << 10, 20 << 10, 70 << 10}[batch]
			if group%3 != 0 {
				padding /= 16
			}
			fmt.Fprintf(&data, "{\"sessionID\":%q,\"type\":\"user\",\"seq\":%d,\"padding\":%q,\"data\":{\"text\":\"ohyascratchbatch %d %d %s\"}}\n", session, i, strings.Repeat("x", padding), group, i, strings.Repeat("sample output ", 64))
		}
		parsed, err := events.Parse("opencode", []byte(data.String()), 0, events.Options{SourceScope: session})
		if err != nil || len(parsed.Events) != batchEvents*batchesPerQuery {
			return nil, errors.New("cannot parse scratch Events")
		}
		for _, e := range parsed.Events {
			extra = append(extra, sampleEvent{id: after + int64(len(extra)) + 1, session: session, source: session, agent: "opencode", native: e.NativeID, offset: e.Offset, version: int64(e.ParserVersion), kind: e.Kind, ordinal: sql.NullInt64{Int64: e.Ordinal, Valid: e.HasOrdinal}, role: sql.NullString{String: e.Role, Valid: true}, payload: payload{raw: e.RawJSON, text: sql.NullString{String: e.Text, Valid: true}, meta: e.Metadata}})
		}
	}
	return extra, nil
}

func benchmarkDisk(ctx context.Context, path string, db *sql.DB, r *blockReader, l layout, records []sampleEvent, expected map[string][]answer) (*DiskResult, error) {
	result := &DiskResult{}
	if _, err := db.ExecContext(ctx, "PRAGMA shrink_memory"); err != nil {
		return nil, err
	}
	if evictScratch != nil {
		if err := evictScratch(path); err != nil {
			return nil, err
		}
		result.CacheAdvice = true
	}
	var err error
	if result.Cold, err = diskPass(ctx, db, r, records, expected, l.size == 0, nil, nil); err != nil {
		return nil, err
	}
	if result.Warm, err = diskPass(ctx, db, r, records, expected, false, nil, nil); err != nil {
		return nil, err
	}
	writer, err := sql.Open("sqlite3", scratchDSN(path))
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	defer writer.Close()
	if err = configureDisk(ctx, writer); err != nil {
		return nil, err
	}
	enc, err := l.encoder()
	if err != nil {
		return nil, err
	}
	if enc != nil {
		defer enc.Close()
	}
	last := records[len(records)-1].id
	extra, err := syntheticEvents(last)
	if err != nil {
		return nil, err
	}
	catalog := newBatchCatalog()
	var times []int64
	write := func(i int) error {
		for j := range batchesPerQuery {
			offset := (i*batchesPerQuery + j) * batchEvents
			batch := extra[offset : offset+batchEvents]
			size := 0
			for _, e := range batch {
				size += len(e.raw)
			}
			result.MaxBatchRawBytes = max(result.MaxBatchRawBytes, size)
			start := time.Now()
			tx, err := writer.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if err = catalog.insertBatch(ctx, tx, l, batch, enc, len(records)+offset); err != nil {
				tx.Rollback()
				return err
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			times = append(times, time.Since(start).Microseconds())
			var busy, frames, complete int
			if err = writer.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &complete); err != nil {
				return err
			}
			result.PassiveCheckpoints++
			if busy != 0 || complete < frames {
				result.DeferredCheckpoints++
			}
			result.MaxCheckpointedFrames = max(result.MaxCheckpointedFrames, complete)
		}
		return nil
	}
	after := func(i int) error {
		want := extra[(i+1)*batchesPerQuery*batchEvents-1]
		var raw string
		start := time.Now()
		if err := db.QueryRowContext(ctx, "SELECT raw_json FROM events WHERE id=?", want.id).Scan(&raw); err != nil {
			return err
		}
		result.TailReadUS = append(result.TailReadUS, time.Since(start).Microseconds())
		if raw != want.raw {
			return errors.New("fresh reader missed committed Event")
		}
		return nil
	}
	if result.Concurrent, err = diskPass(ctx, db, r, records, expected, l.size == 0, write, after); err != nil {
		return nil, err
	}
	result.Commits = len(times)
	result.Appended = len(extra)
	slices.Sort(times)
	result.MedianCommitUS = (times[len(times)/2-1] + times[len(times)/2]) / 2
	result.P95CommitUS = times[(len(times)*95+99)/100-1]
	wal, err := os.Stat(path + "-wal")
	if err != nil {
		return nil, err
	}
	result.WALBytes = wal.Size()
	result.AfterWritesBytes, err = store.DatabaseBytes(path)
	if err != nil {
		return nil, err
	}
	if err = checkpoint(ctx, writer); err != nil {
		return nil, err
	}
	result.CheckpointBytes, err = store.DatabaseBytes(path)
	if err != nil {
		return nil, err
	}
	result.PeakObservedBytes = max(result.AfterWritesBytes, result.CheckpointBytes)
	r.block = 0
	r.slots = nil
	result.VerifiedAfterWrites, err = verifyLayout(ctx, db, append(records, extra...))
	if err != nil {
		return nil, err
	}
	var hits int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM events_fts WHERE events_fts MATCH 'ohyascratchbatch' AND rowid>?", last).Scan(&hits); err != nil {
		return nil, err
	}
	if hits != len(extra) {
		return nil, errors.New("missing synthetic search hits")
	}
	return result, nil
}
