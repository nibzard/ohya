package uploader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/watch"
)

const ablBatches = 3

func ablBatchEnds(data []byte) []int64 {
	var ends []int64
	start := int64(0)
	for start < int64(len(data)) {
		limit := min(start+hubsync.MaxBatchBytes, int64(len(data)))
		records, end := 0, start
		for offset := start; offset < limit; offset++ {
			if data[offset] != '\n' {
				continue
			}
			records++
			end = offset + 1
			if records == hubsync.MaxRecords {
				break
			}
		}
		ends = append(ends, end)
		start = end
	}
	return ends
}

func ablWriteBatchedFile(t *testing.T, path string) []int64 {
	t.Helper()
	data := []byte(strings.Repeat(line(sessA, "deferred"), 2*hubsync.MaxRecords+5))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ends := ablBatchEnds(data)
	if len(ends) != ablBatches {
		t.Fatalf("the fixture splits into %d batches; want %d", len(ends), ablBatches)
	}
	return ends
}

type ablFaults struct {
	dial    Dialer
	mu      sync.Mutex
	batches int
	cutAt   int
	loseAt  int
}

func (g *ablFaults) dialHub(ctx context.Context) (net.Conn, error) {
	c, err := g.dial(ctx)
	if err != nil {
		return nil, err
	}
	return &ablConn{Conn: c, faults: g, atStart: true}, nil
}

type ablConn struct {
	net.Conn
	faults  *ablFaults
	atStart bool
	data    bool
	sent    int
}

func (c *ablConn) SyscallConn() (syscall.RawConn, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return nil, errors.New("underlying connection does not expose syscall.Conn")
	}
	return sc.SyscallConn()
}

func (c *ablConn) Write(p []byte) (int, error) {
	if c.atStart && len(p) > 0 {
		c.atStart = false
		c.data = false
		switch p[0] {
		case 'Z':
			c.data = true
		case 'B':
			c.data = bytes.IndexByte(p, '{') >= 0
		}
		if c.data {
			c.faults.mu.Lock()
			c.faults.batches++
			c.sent = c.faults.batches
			c.faults.mu.Unlock()
			if c.faults.cutAt > 0 && c.sent == c.faults.cutAt {
				c.Conn.Close()
				return 0, errors.New("injected: the connection broke before the batch reached the hub")
			}
		}
	}
	return c.Conn.Write(p)
}

func (c *ablConn) Read(p []byte) (int, error) {
	c.atStart = true
	if c.data {
		c.data = false
		if c.faults.loseAt > 0 && c.sent == c.faults.loseAt {
			_, _ = c.Conn.Read(p)
			c.Conn.Close()
			return 0, errors.New("injected: the acknowledgment was lost after the hub committed the batch")
		}
	}
	return c.Conn.Read(p)
}

func ablUploader(t *testing.T, f *fixture, faults *ablFaults, maxDeferred int64) *Uploader {
	t.Helper()
	w, err := watch.New(f.stateDir, claudecode.AgentName, watch.Options{CheckpointInterval: time.Hour, Observer: f.obs})
	if err != nil {
		t.Fatal(err)
	}
	up, err := New(w, f.cred, faults.dialHub, Options{
		Agent: claudecode.AgentName, Log: f.log, Observer: f.obs,
		RequestTimeout: DefaultRequestTimeout, MaxDeferredAckBytes: maxDeferred,
	})
	if err != nil {
		t.Fatalf("New: %v; the Options field MaxDeferredAckBytes must exist", err)
	}
	t.Cleanup(func() { up.Close() })
	return up
}

func ablSync(t *testing.T, up *Uploader, path string) (Stats, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*DefaultRequestTimeout)
	defer cancel()
	return up.Sync(ctx, []string{path})
}

func ablHub(t *testing.T, f *fixture) *testHub {
	t.Helper()
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	return h
}

func TestAblationHiddenB01CheckpointPersistedBeforeTheNextBatch(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	faults := &ablFaults{dial: f.dialer.dial, cutAt: ablBatches}
	up := ablUploader(t, f, faults, 1)
	path := filepath.Join(f.dir, "a.jsonl")
	ends := ablWriteBatchedFile(t, path)

	if _, err := ablSync(t, up, path); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Sync error = %v; want ErrDisconnected at the injected partition", err)
	}
	if got, want := f.checkpoint(path), ends[1]; got != want {
		t.Fatalf("checkpoint after the partition = %d; want %d, the end of the last acknowledged batch", got, want)
	}
	if got, want := count(t, h.db, `SELECT count(*) FROM events`), int64(2*hubsync.MaxRecords); got != want {
		t.Fatalf("hub events = %d; want %d", got, want)
	}
}

func TestAblationHiddenB02RestartAfterALostAcknowledgmentReplaysLittle(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	faults := &ablFaults{dial: f.dialer.dial, loseAt: 2}
	up := ablUploader(t, f, faults, 1)
	path := filepath.Join(f.dir, "a.jsonl")
	ends := ablWriteBatchedFile(t, path)

	if _, err := ablSync(t, up, path); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Sync error = %v; want ErrDisconnected at the lost acknowledgment", err)
	}
	if got, want := f.checkpoint(path), ends[0]; got != want {
		t.Fatalf("checkpoint after the lost acknowledgment = %d; want %d: only the acknowledged bytes are persisted", got, want)
	}
	up.Close()

	restarted := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, 1)
	stats, err := ablSync(t, restarted, path)
	if err != nil {
		t.Fatalf("Sync after the restart: %v\nlog:\n%s", err, f.log)
	}
	if got, want := count(t, h.db, `SELECT count(*) FROM events`), int64(2*hubsync.MaxRecords+5); got != want {
		t.Fatalf("hub events after the restart = %d; want %d with no duplicates", got, want)
	}
	if got, want := count(t, h.db, `SELECT event_count FROM sessions`), int64(2*hubsync.MaxRecords+5); got != want {
		t.Fatalf("session event_count after the restart = %d; want %d", got, want)
	}
	if stats.Inserted != 5 {
		t.Fatalf("stats after the restart = %+v; want only the 5 events of the last batch inserted", stats)
	}
}

func TestAblationHiddenB03ZeroKeepsTheDeferredAcknowledgment(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	up := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, 0)
	path := filepath.Join(f.dir, "a.jsonl")
	ablWriteBatchedFile(t, path)

	stats, err := ablSync(t, up, path)
	if err != nil {
		t.Fatalf("Sync: %v\nlog:\n%s", err, f.log)
	}
	if stats.Inserted != int64(2*hubsync.MaxRecords+5) {
		t.Fatalf("stats = %+v; want every event inserted", stats)
	}
	if got, want := count(t, h.db, `SELECT count(*) FROM events`), int64(2*hubsync.MaxRecords+5); got != want {
		t.Fatalf("hub events = %d; want %d", got, want)
	}
	if got := f.checkpoint(path); got != 0 {
		t.Fatalf("checkpoint inside the save interval = %d; want 0: MaxDeferredAckBytes 0 keeps the deferred save", got)
	}
}

func TestAblationHiddenB04FailedPersistStopsThePass(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	path := filepath.Join(f.dir, "a.jsonl")
	first := line(sessA, "registered first")
	writeFile(t, path, first)
	f.mustSync()

	data := []byte(strings.Repeat(line(sessA, "deferred"), 2*hubsync.MaxRecords+5))
	appendFile(t, path, string(data))
	bound := int64(hubsync.MaxRecords)*int64(len(line(sessA, "deferred"))) - 1
	up := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, bound)

	statePath := filepath.Join(f.stateDir, "sources", claudecode.AgentName+".json")
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := ablSync(t, up, path)
	if err == nil {
		t.Fatalf("Sync must fail when the checkpoint cannot persist\nlog:\n%s", f.log)
	}
	if got := f.obs.Counter("upload_failures", "checkpoint"); got < 1 {
		t.Errorf("checkpoint failures = %d, want at least 1", got)
	}
	if got, want := count(t, h.db, `SELECT count(*) FROM events`), int64(hubsync.MaxRecords+1); got != want {
		t.Fatalf("hub events = %d; want %d: the pass stops before the next batch when the persist fails", got, want)
	}
}

func TestAblationHiddenB05PersistStartsWhenTheBoundIsReached(t *testing.T) {
	for _, tc := range []struct {
		name    string
		bound   func(batch int64) int64
		persist func(ends []int64) int64
	}{
		{"one batch and one byte", func(batch int64) int64 { return batch + 1 }, func(ends []int64) int64 { return ends[1] }},
		{"two batches and one byte", func(batch int64) int64 { return 2*batch + 1 }, func(ends []int64) int64 { return 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, Options{})
			ablHub(t, f)
			path := filepath.Join(f.dir, "a.jsonl")
			ends := ablWriteBatchedFile(t, path)
			bound := tc.bound(ends[0])
			up := ablUploader(t, f, &ablFaults{dial: f.dialer.dial, cutAt: ablBatches}, bound)
			if _, err := ablSync(t, up, path); !errors.Is(err, ErrDisconnected) {
				t.Fatalf("Sync error = %v; want ErrDisconnected at the injected partition", err)
			}
			if got, want := f.checkpoint(path), tc.persist(ends); got != want {
				t.Fatalf("checkpoint with bound %d = %d; want %d", bound, got, want)
			}
		})
	}
}

func TestAblationHiddenB06ReplayAfterHubRewindStoresEachEventOnce(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	path := filepath.Join(f.dir, "a.jsonl")
	first := line(sessA, "registered first")
	writeFile(t, path, first)
	f.mustSync()

	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := h.db.Writer().Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}
	data := []byte(strings.Repeat(line(sessA, "deferred"), 2*hubsync.MaxRecords+5))
	ends := ablBatchEnds(data)
	appendFile(t, path, string(data))
	uploader1 := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, 1)
	if stats, err := ablSync(t, uploader1, path); err != nil || stats.Inserted != int64(2*hubsync.MaxRecords+5) {
		t.Fatalf("second pass: %+v %v\nlog:\n%s", stats, err, f.log)
	}

	h.stop()
	restored := openHubDB(t, backup)
	h2 := serve(t, restored, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	replayer := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, 1)
	stats, err := ablSync(t, replayer, path)
	if err != nil {
		t.Fatalf("replay: %v\nlog:\n%s", err, f.log)
	}
	if stats.Inserted != int64(2*hubsync.MaxRecords+5) {
		t.Fatalf("stats = %+v; want the replayed events inserted into the restored hub", stats)
	}
	if got, want := count(t, restored, `SELECT event_count FROM sessions`), int64(2*hubsync.MaxRecords+6); got != want {
		t.Fatalf("session event_count = %d; want %d: the first event of the backup plus the replayed events", got, want)
	}
	if got := f.checkpoint(path); got < ends[1] || got > size(t, path) {
		t.Fatalf("checkpoint after the replay = %d; want at least %d, the end of the second batch", got, ends[1])
	}
	if !strings.Contains(f.log.String(), "regressed") {
		t.Fatalf("log lacks the regression report:\n%s", f.log)
	}
	if got := f.obs.UnknownAddCalls(); got != 0 {
		t.Fatalf("%d Add calls used unknown metric names or label arity", got)
	}
}

func ablPurgeRows(t *testing.T, db *store.DB) []string {
	t.Helper()
	rows, err := db.Writer().Query(`SELECT source_id, device_id, agent, path, cursor_bytes,
		coalesce(native_id, ''), coalesce(first_native_id, ''), scope, purged_at_ms
		FROM purged_sources ORDER BY source_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sourceID, deviceID, agent, path, nativeID, firstNative, scope string
		var cursor, purgedAt int64
		if err := rows.Scan(&sourceID, &deviceID, &agent, &path, &cursor, &nativeID, &firstNative, &scope, &purgedAt); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s|%s|%d", sourceID, deviceID, agent, path,
			cursor, nativeID, firstNative, scope, purgedAt))
	}
	return out
}

func TestAblationHiddenB07PurgedSourceStaysRefused(t *testing.T) {
	f := newFixture(t, Options{})
	h := ablHub(t, f)
	path := filepath.Join(f.dir, "a.jsonl")
	ablWriteBatchedFile(t, path)
	faults := &ablFaults{dial: f.dialer.dial}
	up := ablUploader(t, f, faults, 1)
	if stats, err := ablSync(t, up, path); err != nil || stats.Inserted != int64(2*hubsync.MaxRecords+5) {
		t.Fatalf("first pass: %+v %v\nlog:\n%s", stats, err, f.log)
	}

	ctx := context.Background()
	plan, err := h.db.PlanPurge(ctx, store.PurgeSelector{Session: sessA})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Sources) != 1 {
		t.Fatalf("the purge plan holds %d sources; want 1", len(plan.Sources))
	}
	if _, _, err := h.db.ApplyPurge(ctx, store.PurgeSelector{Session: sessA}); err != nil {
		t.Fatal(err)
	}
	before := ablPurgeRows(t, h.db)
	if len(before) != 1 {
		t.Fatalf("purged_sources holds %d rows after the purge; want 1", len(before))
	}
	sessionID := store.SessionID(f.cred.DeviceID, "claude-code", sessA)

	appendFile(t, path, line(sessA, "appended after the purge"))
	if _, err := ablSync(t, up, path); err != nil {
		t.Fatalf("Sync of the purged source: %v\nlog:\n%s", err, f.log)
	}
	faults.mu.Lock()
	sent := faults.batches
	faults.mu.Unlock()
	if _, err := ablSync(t, up, path); err != nil {
		t.Fatalf("second Sync of the purged source: %v\nlog:\n%s", err, f.log)
	}
	faults.mu.Lock()
	sentAfter := faults.batches - sent
	faults.mu.Unlock()
	if sentAfter != 0 {
		t.Fatalf("the purged source sent %d batches in the second Sync after the purge", sentAfter)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events WHERE session_id = ?`, sessionID); got != 0 {
		t.Fatalf("the purged session holds %d events after the refused syncs", got)
	}
	if !strings.Contains(f.log.String(), "was purged by the owner") {
		t.Fatalf("the log lacks the purge refusal:\n%s", f.log)
	}
	if after := ablPurgeRows(t, h.db); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("purged_sources changed during the refused syncs:\nbefore %v\nafter  %v", before, after)
	}

	if _, err := h.db.ReallowSource(ctx, plan.Sources[0].ID); err != nil {
		t.Fatal(err)
	}
	up.Close()
	restarted := ablUploader(t, f, &ablFaults{dial: f.dialer.dial}, 1)
	if _, err := ablSync(t, restarted, path); err != nil {
		t.Fatalf("Sync after the reallow: %v\nlog:\n%s", err, f.log)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 1 {
		t.Fatalf("hub events after the reallow = %d; want 1, the event appended after the purge\nlog:\n%s", got, f.log)
	}
}
