package uploader

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/watch"
)

type testHub struct {
	t      *testing.T
	db     *store.DB
	addr   string
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
}

func (h *testHub) stop() {
	h.cancel()
	h.once.Do(func() {
		select {
		case err := <-h.done:
			if err != nil {
				h.t.Errorf("serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			h.t.Error("serve did not stop within 10 s")
		}
	})
}

func openHubDB(t *testing.T, path string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func serve(t *testing.T, db *store.DB, reg *registry.DB, opts hubsync.Options) *testHub {
	t.Helper()
	opts.Retry = hubsync.RetryPolicy{Base: time.Millisecond}
	ep, err := hubsync.NewEndpoint(db, &registry.Authenticator{DB: reg, PollInterval: 20 * time.Millisecond}, opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &testHub{t: t, db: db, addr: ln.Addr().String(), cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- ep.Serve(ctx, ln) }()
	t.Cleanup(h.stop)
	return h
}

type fault int32

const (
	noFault fault = iota
	loseAck
	stallAck
	closedHub
	dropBatch
)

type testDialer struct {
	addr             atomic.Pointer[string]
	fault            atomic.Int32
	batches          atomic.Int32
	dials            atomic.Int32
	registrations    atomic.Int32
	sourceWorkspaces atomic.Int32
	onDataBatch      func()
}

func (d *testDialer) point(addr string) { d.addr.Store(&addr) }

func (d *testDialer) dial(ctx context.Context) (net.Conn, error) {
	d.dials.Add(1)
	if fault(d.fault.Load()) == closedHub {
		return nil, errors.New("injected: hub unreachable")
	}
	var nd net.Dialer
	c, err := nd.DialContext(ctx, "tcp", *d.addr.Load())
	if err != nil {
		return nil, err
	}
	return &faultConn{Conn: c, d: d, frameStart: true}, nil
}

type faultConn struct {
	net.Conn
	d          *testDialer
	frameStart bool
	dataBatch  bool
}

func (c *faultConn) SyscallConn() (syscall.RawConn, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return nil, errors.New("underlying connection does not expose syscall.Conn")
	}
	return sc.SyscallConn()
}

func (c *faultConn) Write(p []byte) (int, error) {
	if c.frameStart && len(p) > 0 {
		c.frameStart = false
		switch p[0] {
		case 'R':
			c.d.registrations.Add(1)
		case 'F':
			c.d.sourceWorkspaces.Add(1)
		case 'Z':
			c.dataBatch = true
			c.d.batches.Add(1)
		case 'B':
			c.dataBatch = bytes.IndexByte(p, '{') >= 0
			if c.dataBatch {
				c.d.batches.Add(1)
			}
		}
		if c.dataBatch && c.d.onDataBatch != nil {
			c.d.onDataBatch()
		}
		if c.dataBatch && fault(c.d.fault.Load()) == dropBatch {
			c.d.fault.Store(int32(noFault))
			c.Conn.Close()
			return 0, errors.New("injected: batch lost in flight")
		}
	}
	return c.Conn.Write(p)
}

func (c *faultConn) Read(p []byte) (int, error) {
	c.frameStart = true
	if !c.dataBatch {
		return c.Conn.Read(p)
	}
	c.dataBatch = false
	switch fault(c.d.fault.Load()) {
	case loseAck:
		c.d.fault.Store(int32(noFault))
		if _, err := c.Conn.Read(p); err != nil {
			return 0, err
		}
		c.Conn.Close()
		return 0, errors.New("injected: acknowledgment lost")
	case stallAck:
		c.d.fault.Store(int32(noFault))
		if _, err := c.Conn.Read(p); err != nil {
			return 0, err
		}
		return c.Conn.Read(p)
	}
	return c.Conn.Read(p)
}

type fixture struct {
	t        *testing.T
	dir      string
	stateDir string
	reg      *registry.DB
	cred     device.Credential
	dialer   *testDialer
	log      *syncBuffer
	up       *Uploader
	obs      *observertest.Recorder
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newFixture(t *testing.T, opts Options) *fixture {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	f := &fixture{t: t, dir: t.TempDir(), stateDir: t.TempDir(), reg: reg, dialer: &testDialer{}, log: &syncBuffer{}, obs: observertest.New()}
	deviceID, err := device.LoadOrCreate(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	inv, err := reg.Issue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c, err := reg.Consume(ctx, inv.Secret, deviceID)
	if err != nil {
		t.Fatal(err)
	}
	f.cred = device.Credential{DeviceID: c.DeviceID, Secret: c.Secret}
	f.dialer.point("127.0.0.1:1")
	f.up = f.newUploader(opts)
	return f
}

func (f *fixture) newUploader(opts Options) *Uploader {
	f.t.Helper()
	if opts.Agent == "" {
		opts.Agent = claudecode.AgentName
	}
	w, err := watch.New(f.stateDir, opts.Agent, watch.Options{Observer: f.obs})
	if err != nil {
		f.t.Fatal(err)
	}
	opts.Log = f.log
	opts.Observer = f.obs
	if opts.RequestTimeout == 0 {
		opts.RequestTimeout = 10 * time.Second
	}
	up, err := New(w, f.cred, f.dialer.dial, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { up.Close() })
	return up
}

func (f *fixture) candidates() []string {
	f.t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.dir, "*.jsonl"))
	if err != nil {
		f.t.Fatal(err)
	}
	return paths
}

func (f *fixture) sync() (Stats, error) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return f.up.Sync(ctx, f.candidates())
}

func (f *fixture) mustSync() Stats {
	f.t.Helper()
	return f.mustSyncWithin(30 * time.Second)
}

func (f *fixture) mustSyncWithin(timeout time.Duration) Stats {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stats, err := f.up.Sync(ctx, f.candidates())
	if err != nil {
		f.t.Fatalf("Sync: %v\nlog:\n%s", err, f.log)
	}
	return stats
}

func (f *fixture) mustSyncCandidates(candidates []string) Stats {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stats, err := f.up.Sync(ctx, candidates)
	if err != nil {
		f.t.Fatalf("Sync: %v\nlog:\n%s", err, f.log)
	}
	return stats
}

func (f *fixture) wantDisconnected() {
	f.t.Helper()
	if _, err := f.sync(); !errors.Is(err, ErrDisconnected) {
		f.t.Fatalf("Sync error = %v; want ErrDisconnected", err)
	}
}

func (f *fixture) checkpoint(path string) int64 {
	f.t.Helper()
	w, err := watch.New(f.stateDir, claudecode.AgentName, watch.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	outcomes, err := w.Poll([]string{path})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, o := range outcomes {
		if o.Path == path || filepath.Base(o.Path) == filepath.Base(path) {
			return o.Cursor
		}
	}
	f.t.Fatalf("no checkpoint for %s", path)
	return 0
}

func line(session, content string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"role":"user","content":%q}}`+"\n", session, content)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *store.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Writer().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func size(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

const (
	sessA = "00000000-0000-4000-8000-0000000000a1"
	sessB = "00000000-0000-4000-8000-0000000000b1"
)

func TestOfflineCatchUp(t *testing.T) {
	f := newFixture(t, Options{})
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one")+line(sessA, "two"))
	writeFile(t, b, line(sessB, "three"))

	f.dialer.fault.Store(int32(closedHub))
	f.wantDisconnected()
	if got := f.obs.Counter("upload_failures", "connect"); got < 1 {
		t.Errorf("connect failures = %d, want at least 1 while the hub is unreachable", got)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint while offline = %d; want 0", got)
	}

	f.dialer.fault.Store(int32(noFault))
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	stats := f.mustSync()
	if stats.Inserted != 3 || stats.Sources != 2 {
		t.Fatalf("stats = %+v; want 3 events from 2 sources", stats)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 3 {
		t.Fatalf("hub events = %d; want 3", got)
	}
	for _, p := range []string{a, b} {
		if got, want := f.checkpoint(p), size(t, p); got != want {
			t.Fatalf("checkpoint %s = %d; want %d", p, got, want)
		}
	}
	if !strings.Contains(f.log.String(), "reconnected") {
		t.Fatalf("log lacks the reconnect line:\n%s", f.log)
	}

	appendFile(t, a, line(sessA, "four"))
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("incremental stats = %+v; want 1 event", stats)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint after append = %d; want %d", got, want)
	}
}

func TestLostAcknowledgment(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one")+line(sessA, "two"))

	f.dialer.fault.Store(int32(loseAck))
	f.wantDisconnected()
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want the committed 2", got)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint after a lost ack = %d; want 0: success was inferred from sending", got)
	}

	appendFile(t, a, line(sessA, "three"))
	stats := f.mustSync()
	if stats.Inserted != 1 {
		t.Fatalf("stats = %+v; want only the new event inserted", stats)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 3 {
		t.Fatalf("hub events = %d; want 3 with no duplicates", got)
	}
	if got := count(t, h.db, `SELECT event_count FROM sessions`); got != 3 {
		t.Fatalf("session event_count = %d; want 3", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
	if got := f.dialer.batches.Load(); got != 2 {
		t.Fatalf("data batches sent = %d; want 2 (the lost one, then only the new bytes)", got)
	}

	one, two, three := line(sessA, "one"), line(sessA, "two"), line(sessA, "three")
	if got := f.obs.Counter("upload_payload_bytes"); got != uint64(len(one)+len(two)+len(three)) {
		t.Errorf("upload_payload_bytes = %d, want %d: attempted bytes cover both sends", got, len(one)+len(two)+len(three))
	}
	if got := f.obs.Counter("upload_events_inserted"); got != 1 {
		t.Errorf("upload_events_inserted = %d, want 1: attempted bytes grew while newly reported events did not duplicate", got)
	}
	if got := f.obs.Counter("upload_ack_bytes"); got != uint64(len(one)+len(two)+len(three)) {
		t.Errorf("upload_ack_bytes = %d, want the full file %d", got, len(one)+len(two)+len(three))
	}
	if got := f.obs.Counter("upload_checkpoint_advances"); got != 2 {
		t.Errorf("upload_checkpoint_advances = %d, want 2 (probe reconcile, final acknowledgment)", got)
	}
	if got := f.obs.Counter("upload_batches", "attempted"); got != 2 {
		t.Errorf("attempted batches = %d, want 2", got)
	}
	if got := f.obs.Counter("upload_batches", "successful"); got != 1 {
		t.Errorf("successful batches = %d, want 1: the lost batch is attempted but never acknowledged", got)
	}
	if got := f.obs.UnknownAddCalls(); got != 0 {
		t.Errorf("%d Add calls used unknown metric names or label arity", got)
	}
}

func TestTimeoutRetries(t *testing.T) {
	f := newFixture(t, Options{RequestTimeout: 2 * time.Second})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))

	f.dialer.fault.Store(int32(stallAck))
	_, err := f.sync()
	if !errors.Is(err, ErrDisconnected) || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("Sync error = %v; want a timeout wrapping ErrDisconnected", err)
	}
	if got := f.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches before the timeout = %d; want 1: the stalled acknowledgment, not an earlier round trip, must consume the fault\nlog:\n%s", got, f.log)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint after a timeout = %d; want 0", got)
	}
	f.mustSync()
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 1 {
		t.Fatalf("hub events = %d; want 1", got)
	}
	if got := f.obs.Counter("upload_failures", "read"); got != 1 {
		t.Errorf("read failures = %d, want 1 from the stalled acknowledgment", got)
	}
	if got := f.obs.DurationCount("upload_round_trip_duration"); got < 2 {
		t.Errorf("round trips observed = %d, want at least the failed batch and the recovery probe", got)
	}
	if got := f.obs.Counter("upload_events_inserted"); got != 0 {
		t.Errorf("upload_events_inserted = %d, want 0: the lost acknowledgment reported no insertions", got)
	}
	if got := f.obs.Counter("upload_checkpoint_advances"); got != 1 {
		t.Errorf("upload_checkpoint_advances = %d, want 1 from the recovery probe", got)
	}
}

func TestReconnectAfterHubRestart(t *testing.T) {
	f := newFixture(t, Options{})
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db := openHubDB(t, dbPath)
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	h.stop()
	appendFile(t, a, line(sessA, "two"))
	f.wantDisconnected()
	if got := f.checkpoint(a); got != int64(len(line(sessA, "one"))) {
		t.Fatalf("checkpoint while the hub is down = %d; want the first record's end", got)
	}

	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats = %+v; want the one pending event", stats)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
	if got := f.obs.Counter("upload_events_inserted"); got != 2 {
		t.Errorf("upload_events_inserted = %d, want 2 across the restart with no duplicates", got)
	}
	if got, want := f.obs.Counter("upload_ack_bytes"), size(t, a); got != uint64(want) {
		t.Errorf("upload_ack_bytes = %d, want the full file %d", got, want)
	}
}

func TestBusyHubRetries(t *testing.T) {
	f := newFixture(t, Options{})
	hubObs := observertest.New()
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{MaxConns: 1, Observer: hubObs})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))

	holder, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := hubsync.WriteHello(holder, f.cred.Secret); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for hubObs.Counter("hub_connections", "active") != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the hub did not take the holder connection within 10 s")
		}
		time.Sleep(2 * time.Millisecond)
	}
	_, err = f.sync()
	if !errors.Is(err, ErrDisconnected) || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("Sync error = %v; want busy wrapping ErrDisconnected", err)
	}
	if got := f.obs.Counter("upload_failures", "retry"); got != 1 {
		t.Errorf("busy refusals counted as retry failures = %d, want 1", got)
	}
	holder.Close()

	deadline = time.Now().Add(5 * time.Second)
	for {
		_, err := f.sync()
		if err == nil {
			break
		}
		if !errors.Is(err, ErrDisconnected) || time.Now().After(deadline) {
			t.Fatalf("Sync error = %v; want success once the slot frees", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
}

func TestRunRetriesUntilHubAppears(t *testing.T) {
	f := newFixture(t, Options{})
	f.up = f.newUploader(Options{
		Interval:  10 * time.Millisecond,
		Reconnect: hubsync.RetryPolicy{Base: 5 * time.Millisecond, Cap: 20 * time.Millisecond},
	})
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one")+line(sessA, "two"))
	f.dialer.fault.Store(int32(closedHub))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- f.up.Run(ctx, func() ([]string, error) {
			return filepath.Glob(filepath.Join(f.dir, "*.jsonl"))
		})
	}()
	time.Sleep(100 * time.Millisecond)
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	f.dialer.fault.Store(int32(noFault))

	deadline := time.Now().Add(10 * time.Second)
	for count(t, db, `SELECT count(*) FROM events`) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("hub never caught up; log:\n%s", f.log)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v; want nil after cancel", err)
	}
	if n := strings.Count(f.log.String(), "retrying with backoff"); n != 1 {
		t.Fatalf("outage reported %d times; want once:\n%s", n, f.log)
	}
}

func TestHubRestoreReplaysRetainedFiles(t *testing.T) {
	f := newFixture(t, Options{})
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db := openHubDB(t, dbPath)
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "two"))
	f.mustSync()

	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Writer().Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}

	c := filepath.Join(f.dir, "c.jsonl")
	writeFile(t, c, line(sessA+"c", "three"))
	appendFile(t, a, line(sessA, "four"))
	appendFile(t, b, line(sessB, "five"))
	f.mustSync()
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}

	h.stop()
	restored := openHubDB(t, backup)
	h2 := serve(t, restored, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	stats := f.mustSync()
	if stats.Inserted != 2 {
		t.Fatalf("stats = %+v; want 2 replayed events (a's second record, c's record)", stats)
	}
	if got := count(t, restored, `SELECT count(*) FROM events`); got != 4 {
		t.Fatalf("restored hub events = %d; want 4 (a: 2, b: 1 from the backup, c: 1)", got)
	}
	for _, p := range []string{a, c} {
		if got, want := f.checkpoint(p), size(t, p); got != want {
			t.Fatalf("checkpoint %s = %d; want %d", p, got, want)
		}
	}
	log := f.log.String()
	if !strings.Contains(log, "regressed") || !strings.Contains(log, "replaying the retained file") {
		t.Fatalf("log lacks the regression report:\n%s", log)
	}
	gap := fmt.Sprintf("unrecoverable gap: the hub lost bytes [%d, %d)", len(line(sessB, "two")), len(line(sessB, "two"))+len(line(sessB, "five")))
	if !strings.Contains(log, gap) {
		t.Fatalf("log lacks %q:\n%s", gap, log)
	}

	f.mustSync()
	if n := strings.Count(f.log.String(), "unrecoverable gap"); n != 1 {
		t.Fatalf("gap reported %d times; want once", n)
	}
}

func TestReplacementBeforeUploadReported(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "uploaded"))
	f.mustSync()

	h.stop()
	lost := line(sessA, "never-uploaded")
	appendFile(t, a, lost)
	f.wantDisconnected()

	tmp := a + ".tmp"
	writeFile(t, tmp, line(sessB, "replacement"))
	if err := os.Rename(tmp, a); err != nil {
		t.Fatal(err)
	}
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	f.mustSync()

	want := fmt.Sprintf("%d bytes after acknowledged offset %d were never uploaded and are lost", len(lost), len(line(sessA, "uploaded")))
	if !strings.Contains(f.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, f.log)
	}
	if got := count(t, db, `SELECT count(*) FROM events WHERE raw_json LIKE '%never-uploaded%'`); got != 0 {
		t.Fatalf("lost record reached the hub %d times", got)
	}
	if got := count(t, db, `SELECT count(*) FROM sources`); got != 2 {
		t.Fatalf("hub sources = %d; want the old and the new incarnation", got)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
}

func TestDeletionBeforeUploadReported(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.dialer.fault.Store(int32(closedHub))
	f.wantDisconnected()
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	f.dialer.fault.Store(int32(noFault))
	f.mustSync()
	f.mustSync()
	want := fmt.Sprintf("disappeared before upload: bytes [0, %d) were never uploaded", len(line(sessA, "one")))
	if n := strings.Count(f.log.String(), want); n != 1 {
		t.Fatalf("log reports %q %d times; want once:\n%s", want, n, f.log)
	}
}

func TestAcknowledgedSourceDisappearanceReported(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()
	f.mustSync()
	if got := f.checkpoint(a); got != int64(len(line(sessA, "one"))) {
		t.Fatalf("checkpoint = %d, want the uploaded bytes acknowledged", got)
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	f.mustSync()
	f.mustSync()
	want := fmt.Sprintf("%s: source", a)
	for _, phrase := range []string{want, "disappeared; the checkpoint is kept and upload resumes if the file returns"} {
		if n := strings.Count(f.log.String(), phrase); n != 1 {
			t.Fatalf("log reports %q %d times, want once:\n%s", phrase, n, f.log)
		}
	}
	if strings.Contains(f.log.String(), "never uploaded") {
		t.Fatalf("an acknowledged source was reported as lost:\n%s", f.log)
	}
}

func TestObserverCountsCheckpointPersistFailure(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	statePath := filepath.Join(f.stateDir, "sources", claudecode.AgentName+".json")
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	appendFile(t, a, line(sessA, "two"))
	if _, err := f.sync(); err == nil {
		t.Fatal("Sync must fail when the checkpoint cannot persist")
	}
	if got := f.obs.Counter("upload_failures", "checkpoint"); got != 1 {
		t.Errorf("checkpoint failures = %d, want 1 from the failed persist", got)
	}
	if got := f.obs.Counter("upload_checkpoint_advances"); got != 1 {
		t.Errorf("upload_checkpoint_advances = %d, want 1: only the first pass persisted", got)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d, want 2: the hub committed both records", got)
	}
}

func TestParseStopIsNotResent(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	good := line(sessA, "one")
	writeFile(t, a, good+"{not json\n"+line(sessA, "two"))

	f.mustSync()
	if got := f.checkpoint(a); got != int64(len(good)) {
		t.Fatalf("checkpoint = %d; want the valid prefix %d", got, len(good))
	}
	f.mustSync()
	if got := f.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches = %d; want 1: a stopped source must not resend unchanged bytes", got)
	}
	if n := strings.Count(f.log.String(), "claudecode: source stops"); n != 1 {
		t.Fatalf("stop reported %d times; want once:\n%s", n, f.log)
	}
	appendFile(t, a, line(sessA, "three"))
	f.mustSync()
	if got := f.dialer.batches.Load(); got != 2 {
		t.Fatalf("data batches = %d; want one resend after growth", got)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 1 {
		t.Fatalf("hub events = %d; want 1", got)
	}
	if got := f.obs.Gauge("watch_sources", "stopped"); got != 1 {
		t.Errorf("stopped sources gauge = %v, want 1", got)
	}
	if got := f.obs.Counter("upload_events_inserted"); got != 1 {
		t.Errorf("upload_events_inserted = %d, want 1: resends past a stop do not duplicate", got)
	}
	if got := f.obs.Counter("upload_batches", "attempted"); got != 2 {
		t.Errorf("attempted batches = %d, want 2", got)
	}
}

func TestStopCacheRetriesAfterInPlaceRepair(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	good := line(sessA, "one")
	validTail := line(sessA, "two")
	brokenIdx := len(validTail) - 2
	torn := validTail[:brokenIdx] + "X" + validTail[brokenIdx+1:]
	writeFile(t, a, good+torn)

	f.mustSync()
	if got := f.checkpoint(a); got != int64(len(good)) {
		t.Fatalf("checkpoint = %d; want the valid prefix %d", got, len(good))
	}
	f.mustSync()
	if got := f.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches = %d; want 1: the stop cache must not resend unchanged bytes", got)
	}

	info, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	priorModTime := info.ModTime()

	fh, err := os.OpenFile(a, os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteAt([]byte("}"), int64(len(good)+brokenIdx)); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(a, priorModTime.Add(time.Second), priorModTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(a); err != nil || info.Size() != int64(len(good)+len(torn)) {
		t.Fatalf("repair changed the file size: %+v, %v", info, err)
	}

	f.mustSync()
	if got := f.dialer.batches.Load(); got != 2 {
		t.Fatalf("data batches = %d; want one resend after the same-size in-place repair", got)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
}

func TestIncompleteTailNotReReadUntilGrowth(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	good := line(sessA, "one")
	full := line(sessA, "two")
	partial := full[:len(full)-3]
	writeFile(t, a, good+partial)

	f.mustSync()
	if got := f.checkpoint(a); got != int64(len(good)) {
		t.Fatalf("checkpoint = %d; want the complete-record prefix %d", got, len(good))
	}
	if got := f.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches = %d; want 1", got)
	}

	if err := os.Chmod(a, 0); err != nil {
		t.Fatal(err)
	}
	if fh, err := os.Open(a); err == nil {
		fh.Close()
		t.Skipf("chmod 0 left %s readable", a)
	}

	f.mustSync()
	if strings.Contains(f.log.String(), "permission denied") {
		t.Fatalf("incomplete tail was re-read though nothing changed:\n%s", f.log)
	}
	if got := f.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches = %d; want still 1: the unchanged partial tail must not resend", got)
	}

	if err := os.Chmod(a, 0o600); err != nil {
		t.Fatal(err)
	}
	appendFile(t, a, full[len(full)-3:])
	f.mustSync()
	if got := f.dialer.batches.Load(); got != 2 {
		t.Fatalf("data batches = %d; want one resend after the tail completed", got)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
}

func TestOversizedRecordStopsLocally(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	big := line(sessA, strings.Repeat("x", int(hubsync.MaxRecordBytes)))
	writeFile(t, filepath.Join(f.dir, "a.jsonl"), line(sessA, "one")+big)
	writeFile(t, filepath.Join(f.dir, "b.jsonl"), line(sessB, "two"))

	f.mustSync()
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
	if !strings.Contains(f.log.String(), "record size limit") {
		t.Fatalf("log lacks the size-limit stop:\n%s", f.log)
	}
}

func TestLargeFileUploadsInBoundedBatches(t *testing.T) {
	f := newFixture(t, Options{RequestTimeout: DefaultRequestTimeout})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	var sb strings.Builder
	n := 0
	for sb.Len() <= hubsync.MaxBatchBytes+1 {
		sb.WriteString(line(sessA, strings.Repeat("y", 200<<10)))
		n++
	}
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, sb.String())
	if stats := f.mustSyncWithin(2 * DefaultRequestTimeout); stats.Inserted != int64(n) {
		t.Fatalf("stats = %+v; want %d events", stats, n)
	}
	if got := f.dialer.batches.Load(); got != 2 {
		t.Fatalf("data batches = %d; want 2 for a file just above the batch bound", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
}

func TestRevokedDeviceStops(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	writeFile(t, filepath.Join(f.dir, "a.jsonl"), line(sessA, "one"))
	if err := f.reg.Revoke(context.Background(), f.cred.DeviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync(); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Sync error = %v; want ErrUnauthorized", err)
	}
	err := f.up.Run(context.Background(), func() ([]string, error) { return f.candidates(), nil })
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Run error = %v; want ErrUnauthorized", err)
	}
}

func TestForeignSourceBlocksOnlyThatSource(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "two"))

	w, err := watch.New(f.stateDir, claudecode.AgentName, watch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := w.Poll([]string{a})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterSource(context.Background(), outcomes[0].SourceID,
		"ffffffffffffffffffffffffffffffff", claudecode.AgentName, "/elsewhere"); err != nil {
		t.Fatal(err)
	}
	f.up = f.newUploader(Options{})
	f.mustSync()
	if got := count(t, db, `SELECT count(*) FROM events`); got != 1 {
		t.Fatalf("hub events = %d; want only b's", got)
	}
	if !strings.Contains(f.log.String(), "ownership") {
		t.Fatalf("log lacks the ownership refusal:\n%s", f.log)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("refused source checkpoint = %d; want 0", got)
	}
}

func TestNewRejectsIncompleteConfig(t *testing.T) {
	w, err := watch.New(t.TempDir(), claudecode.AgentName, watch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(context.Context) (net.Conn, error) { return nil, io.EOF }
	cred := device.Credential{DeviceID: "0123456789abcdef0123456789abcdef", Secret: "s"}
	for name, tc := range map[string]struct {
		w    *watch.Watcher
		cred device.Credential
		dial Dialer
		opts Options
	}{
		"no watcher":    {nil, cred, dial, Options{Agent: "claude-code"}},
		"no dialer":     {w, cred, nil, Options{Agent: "claude-code"}},
		"no credential": {w, device.Credential{}, dial, Options{Agent: "claude-code"}},
		"no agent":      {w, cred, dial, Options{}},
	} {
		if _, err := New(tc.w, tc.cred, tc.dial, tc.opts); err == nil {
			t.Fatalf("%s: New succeeded", name)
		}
	}
}

func TestRecordAboveEightMiBSyncs(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one")+line(sessA, strings.Repeat("z", 10<<20))+line(sessA, "three"))

	f.mustSync()
	if got := count(t, db, `SELECT count(*) FROM events`); got != 3 {
		t.Fatalf("hub events = %d; want 3\n%s", got, f.log)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
}

func TestBatchWindowHoldsLargestRecord(t *testing.T) {
	if hubsync.MaxBatchBytes <= hubsync.MaxRecordBytes+1 {
		t.Fatalf("batch window %d cannot hold a %d-byte record and its newline", hubsync.MaxBatchBytes, hubsync.MaxRecordBytes)
	}
}

func TestBacklogProgressReportedWhileDraining(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	var big strings.Builder
	for big.Len() < backlogLogFloor+4096 {
		fmt.Fprintf(&big, "%s", line(sessA, "backlog payload"))
	}
	writeFile(t, a, big.String())

	f.mustSync()
	f.mustSync()

	logged := f.log.String()
	if !strings.Contains(logged, "upload backlog for claude-code:") {
		t.Fatalf("log misses the backlog report:\n%s", logged)
	}
	if !strings.Contains(logged, fmt.Sprintf("complete, %d bytes acknowledged", size(t, a))) {
		t.Fatalf("log misses the completion line with the drained byte count:\n%s", logged)
	}
	total := size(t, a)
	for _, noise := range []string{
		fmt.Sprintf(": 0 of %d bytes acknowledged", total),
		fmt.Sprintf(": %d of %d bytes acknowledged", total, total),
		"rate unknown",
	} {
		if strings.Contains(logged, noise) {
			t.Fatalf("log repeats a progress line without news (%q):\n%s", noise, logged)
		}
	}
	agent := claudecode.AgentName
	if got := f.obs.Gauge("upload_backlog_bytes", agent); got != 0 {
		t.Fatalf("backlog gauge after completion = %v; want 0", got)
	}
	if got := f.obs.Gauge("upload_backlog_sent_bytes", agent); int64(got) != size(t, a) {
		t.Fatalf("sent gauge = %v; want %d", got, size(t, a))
	}
	if got := f.obs.Gauge("upload_backlog_rate_bytes", agent); got != 0 {
		t.Fatalf("rate gauge after completion = %v; want 0", got)
	}
	if got := f.obs.Gauge("upload_backlog_eta_ms", agent); got != 0 {
		t.Fatalf("eta gauge after completion = %v; want 0", got)
	}
}

func TestBacklogRateAndETA(t *testing.T) {
	f := newFixture(t, Options{})
	now := time.Now()
	mib := int64(1 << 20)
	f.up.drain = &backlogDrain{
		start: now.Add(-30 * time.Second),
		left:  5 * mib,
		total: 10 * mib,
		sent:  5 * mib,
		samples: []drainSample{
			{at: now.Add(-5 * time.Second), sent: 4 * mib},
			{at: now, sent: 5 * mib},
		},
	}
	f.up.reportBacklog(now, false)

	agent := claudecode.AgentName
	rate := f.obs.Gauge("upload_backlog_rate_bytes", agent)
	if rate <= 0 {
		t.Fatalf("rate gauge = %v; want a measured rate", rate)
	}
	eta := f.obs.Gauge("upload_backlog_eta_ms", agent)
	wantETA := 25000.0
	if eta < wantETA*0.99 || eta > wantETA*1.01 {
		t.Fatalf("eta gauge = %v; want about %v ms", eta, wantETA)
	}
	if got := f.obs.Gauge("upload_backlog_bytes", agent); int64(got) != 5*mib {
		t.Fatalf("backlog gauge = %v; want %d", got, 5*mib)
	}
	logged := f.log.String()
	if !strings.Contains(logged, "bytes/s, about") || !strings.Contains(logged, "left") {
		t.Fatalf("log misses the rate and estimate:\n%s", logged)
	}
}

func TestBacklogSmallAppendStaysQuiet(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()
	f.log.mu.Lock()
	f.log.buf.Reset()
	f.log.mu.Unlock()

	appendFile(t, a, line(sessA, "two"))
	f.mustSync()
	if strings.Contains(f.log.String(), "upload backlog") {
		t.Fatalf("a small steady-state append must not log backlog lines:\n%s", f.log)
	}
	agent := claudecode.AgentName
	if got := f.obs.Gauge("upload_backlog_bytes", agent); got != 0 {
		t.Fatalf("backlog gauge after a small drained append = %v; want 0", got)
	}
}

func TestCompressedUploadNegotiated(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	two := line(sessA, "two")
	writeFile(t, a, strings.Repeat(one, 200)+two)

	stats := f.mustSync()
	if stats.Inserted != 201 {
		t.Fatalf("stats = %+v; want 201 events", stats)
	}
	wire := f.obs.Counter("upload_wire_bytes")
	payload := f.obs.Counter("upload_payload_bytes")
	if wire == 0 || wire >= payload {
		t.Fatalf("wire bytes = %d, payload bytes = %d; want compression on the wire", wire, payload)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 201 {
		t.Fatalf("hub events = %d, want 201", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d, want %d", got, want)
	}
}

func TestCompressionDisabledUploadsPlainFrames(t *testing.T) {
	f := newFixture(t, Options{DisableCompression: true})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	writeFile(t, a, strings.Repeat(one, 200))

	stats := f.mustSync()
	if stats.Inserted != 200 {
		t.Fatalf("stats = %+v; want 200 events", stats)
	}
	wire := f.obs.Counter("upload_wire_bytes")
	payload := f.obs.Counter("upload_payload_bytes")
	if wire < payload {
		t.Fatalf("wire bytes = %d, payload bytes = %d; want plain frames (wire at or above payload)", wire, payload)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 200 {
		t.Fatalf("hub events = %d, want 200", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d, want %d", got, want)
	}
}

type oldHub struct {
	caps              hubsync.Capabilities
	refuseWorkspace   atomic.Bool
	readOnly          atomic.Bool
	registrationError atomic.Uint32
	ln                net.Listener
	mu                sync.Mutex
	conns             map[net.Conn]struct{}
	order             []byte
	offered           atomic.Uint32
	refused           atomic.Int32
	plain             atomic.Int32
	compressed        atomic.Int32
}

func serveOldHub(t *testing.T, caps hubsync.Capabilities) *oldHub {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &oldHub{caps: caps, ln: ln, conns: map[net.Conn]struct{}{}}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			h.mu.Lock()
			h.conns[c] = struct{}{}
			h.mu.Unlock()
			go h.serve(c)
		}
	}()
	return h
}

func (h *oldHub) kick() {
	h.mu.Lock()
	conns := make([]net.Conn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

func (h *oldHub) markers() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.order)
}

func (h *oldHub) saw(marker byte) {
	h.mu.Lock()
	h.order = append(h.order, marker)
	h.mu.Unlock()
}

func (h *oldHub) forget(c net.Conn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *oldHub) readOnlyCode() hubsync.ErrorCode {
	if hubsync.Capabilities(h.offered.Load())&hubsync.CapReadOnlyCode != 0 {
		return hubsync.CodeReadOnly
	}
	return hubsync.CodeRejected
}

func (h *oldHub) serve(c net.Conn) {
	defer c.Close()
	defer h.forget(c)
	br := bufio.NewReader(c)
	hello, _, err := hubsync.ReadAuthFrame(br)
	if err != nil || hello == nil {
		return
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	for {
		head, err := br.Peek(1)
		if err != nil {
			return
		}
		if head[0] == 'V' && h.caps == 0 {
			h.refused.Add(1)
			_ = hubsync.WriteError(c, hubsync.CodeMalformed,
				fmt.Sprintf("hubsync: bad frame marker %q", head[0]))
			return
		}
		if head[0] == 'Z' && h.caps&hubsync.CapZstdBatches == 0 {
			h.compressed.Add(1)
			return
		}
		marker := head[0]
		frame, err := hubsync.ReadFrame(br)
		if err != nil {
			return
		}
		h.saw(marker)
		switch {
		case frame.Registration != nil:
			if code := hubsync.ErrorCode(h.registrationError.Load()); code != 0 {
				_ = hubsync.WriteError(c, code, "registration refused")
				continue
			}
			if h.readOnly.Load() {
				_ = hubsync.WriteError(c, h.readOnlyCode(), "hub is in read-only mode")
				continue
			}
			_ = hubsync.WriteAck(c, hubsync.Ack{})
		case frame.SourceWorkspace != nil:
			if h.refuseWorkspace.Load() {
				_ = hubsync.WriteError(c, hubsync.CodeRejected, "hubsync: injected refusal")
			} else {
				_ = hubsync.WriteAck(c, hubsync.Ack{})
			}
		case frame.Capabilities != nil:
			h.offered.Store(uint32(*frame.Capabilities))
			_ = hubsync.WriteWelcome(c, *frame.Capabilities&h.caps)
		case frame.Batch != nil:
			b := frame.Batch
			if len(b.Records) > 0 && h.readOnly.Load() {
				_ = hubsync.WriteError(c, h.readOnlyCode(), "hub is in read-only mode")
				continue
			}
			if len(b.Records) == 0 && h.registrationError.Load() != 0 {
				_ = hubsync.WriteError(c, hubsync.CodeUnknownSource, "registration did not commit")
				continue
			}
			if len(b.Records) > 0 {
				h.plain.Add(1)
			}
			_ = hubsync.WriteAck(c, hubsync.Ack{Cursor: b.End, Inserted: int64(len(b.Records))})
		case frame.Workspaces != nil:
			_ = hubsync.WriteError(c, hubsync.CodeUnsupported, "agent has no parser at this hub")
		default:
			return
		}
	}
}

func TestOldHubFallsBackToPlainFrames(t *testing.T) {
	f := newFixture(t, Options{})
	old := serveOldHub(t, 0)
	f.dialer.point(old.ln.Addr().String())
	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	two := line(sessA, "two")
	writeFile(t, a, one+two)

	stats := f.mustSync()
	if stats.Inserted != 2 {
		t.Fatalf("stats = %+v; want 2 events", stats)
	}
	if got := old.refused.Load(); got != 1 {
		t.Fatalf("capability refusals = %d, want exactly one on first contact", got)
	}
	if got := old.compressed.Load(); got != 0 {
		t.Fatalf("compressed batches = %d, want none against an old hub", got)
	}
	if got := old.plain.Load(); got != 1 {
		t.Fatalf("plain data batches = %d, want 1", got)
	}
	if !strings.Contains(f.log.String(), "capability negotiation") {
		t.Fatalf("log misses the fallback line:\n%s", f.log)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d, want %d", got, want)
	}

	old.kick()
	appendFile(t, a, two)
	f.mustSync()
	if got := old.refused.Load(); got != 1 {
		t.Fatalf("capability refusals after reconnect = %d, want the process to stay plain", got)
	}
	if got := old.plain.Load(); got != 2 {
		t.Fatalf("plain data batches after reconnect = %d, want 2", got)
	}
}

func TestExcludedSourceReportedAsExclusion(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "one"))
	f.mustSync()
	f.mustSync()
	if got := count(t, h.db, `SELECT count(*) FROM sources`); got != 2 {
		t.Fatalf("hub sources = %d, want 2", got)
	}

	excluded := func(path string) bool { return filepath.Base(path) == "a.jsonl" }
	f.up = f.newUploader(Options{Excluded: excluded})
	f.mustSyncCandidates([]string{b})
	f.mustSyncCandidates([]string{b})
	log := f.log.String()
	for _, phrase := range []string{"now matches --exclude and stops uploading going forward", "the checkpoint is kept and upload resumes only if the exclusion is removed"} {
		if n := strings.Count(log, phrase); n != 1 {
			t.Fatalf("log reports %q %d times, want once:\n%s", phrase, n, log)
		}
	}
	if strings.Contains(log, "disappeared") {
		t.Fatalf("an excluded source was reported as disappeared:\n%s", log)
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d, want the 2 stored events preserved", got)
	}
}

func TestExcludedSourceWithPendingBytesNamesThem(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	excluded := func(path string) bool { return filepath.Base(path) == "a.jsonl" }
	f.up = f.newUploader(Options{Excluded: excluded})
	f.dialer.fault.Store(int32(closedHub))
	f.wantDisconnected()
	f.dialer.fault.Store(int32(noFault))
	f.mustSyncCandidates([]string{})
	f.mustSyncCandidates([]string{})
	want := fmt.Sprintf("bytes [0, %d) were never uploaded and never will be", len(line(sessA, "one")))
	if n := strings.Count(f.log.String(), want); n != 1 {
		t.Fatalf("log reports %q %d times, want once:\n%s", want, n, f.log.String())
	}
	if got := count(t, h.db, `SELECT count(*) FROM events`); got != 0 {
		t.Fatalf("hub events = %d, want nothing from the excluded source", got)
	}
}

func TestSourcesMissingAtStartupReportedAsOneCount(t *testing.T) {
	f := newFixture(t, Options{})
	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "two"))
	f.mustSync()
	f.mustSync()
	f.up.Close()
	for _, path := range []string{a, b} {
		if err := os.Rename(path, path+".gone"); err != nil {
			t.Fatal(err)
		}
	}

	f.up = f.newUploader(Options{})
	f.mustSync()
	f.mustSync()
	log := f.log.String()
	if n := strings.Count(log, "2 sources with saved checkpoints were already missing at startup"); n != 1 {
		t.Fatalf("startup count reported %d times, want once:\n%s", n, log)
	}
	if strings.Contains(log, "disappeared") {
		t.Fatalf("sources missing at startup were reported one by one:\n%s", log)
	}

	c := filepath.Join(f.dir, "c.jsonl")
	writeFile(t, c, line(sessA, "three"))
	f.mustSync()
	if err := os.Remove(c); err != nil {
		t.Fatal(err)
	}
	f.mustSync()
	if n := strings.Count(f.log.String(), c+": source"); n != 1 {
		t.Fatalf("a source that disappeared while running was reported %d times, want once:\n%s", n, f.log)
	}
}

func TestIdleKeepalivePreventsReconnectProbeStorm(t *testing.T) {
	f := newFixture(t, Options{KeepaliveInterval: 40 * time.Millisecond})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{IdleTimeout: 2 * time.Second})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	c := filepath.Join(f.dir, "c.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "two"))
	writeFile(t, c, line(sessA+"c", "three"))
	f.mustSync()

	rttsAfterInit := f.obs.DurationCount("upload_round_trip_duration")
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(35 * time.Millisecond)
		f.mustSync()
	}
	if got := f.obs.DurationCount("upload_round_trip_duration"); got != rttsAfterInit {
		t.Fatalf("idle syncs triggered %d extra source round trips (total %d, initial %d); want 0 with keepalive",
			got-rttsAfterInit, got, rttsAfterInit)
	}

	appendFile(t, a, line(sessA, "four"))
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after idle period = %+v; want 1 inserted event", stats)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 4 {
		t.Fatalf("hub events = %d; want 4", got)
	}
}

func TestReconnectProbesExistingSourceWithoutReRegistering(t *testing.T) {
	f := newFixture(t, Options{})
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db := openHubDB(t, dbPath)
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	h.stop()
	if err := f.up.Close(); err != nil {
		t.Fatal(err)
	}
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	before := f.obs.DurationCount("upload_round_trip_duration")
	f.mustSync()
	after := f.obs.DurationCount("upload_round_trip_duration")
	if delta := after - before; delta != 2 {
		t.Fatalf("reconnect round trips = %d (1 probe + 1 workspace check); want 2, not 3 with redundant registration", delta)
	}
}

type eventCollector struct {
	mu     sync.Mutex
	events []observe.EventCode
}

func (c *eventCollector) Event(_ string, _ observe.Level, code observe.EventCode, _ string, _ map[string]int64) bool {
	c.mu.Lock()
	c.events = append(c.events, code)
	c.mu.Unlock()
	return true
}

func (c *eventCollector) codes() []observe.EventCode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]observe.EventCode(nil), c.events...)
}

func TestHalfOpenAcceptDoesNotPrematurelyEmitTransportOnline(t *testing.T) {
	events := &eventCollector{}
	f := newFixture(t, Options{Events: events})
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))

	f.dialer.fault.Store(int32(closedHub))
	f.wantDisconnected()

	halfOpen, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer halfOpen.Close()
	go func() {
		for {
			c, err := halfOpen.Accept()
			if err != nil {
				return
			}
			_, _ = io.CopyN(io.Discard, c, 66)
			_ = c.Close()
		}
	}()

	f.dialer.fault.Store(int32(noFault))
	f.dialer.point(halfOpen.Addr().String())
	f.wantDisconnected()

	if strings.Contains(f.log.String(), "reconnected") {
		t.Fatalf("half-open connection prematurely logged reconnect:\n%s", f.log)
	}
	gotCodes := events.codes()
	if len(gotCodes) != 1 || gotCodes[0] != observe.EventTransportOffline {
		t.Fatalf("events after half-open drop = %v, want [transport_offline]", gotCodes)
	}

	h := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	f.mustSync()

	if n := strings.Count(f.log.String(), "reconnected"); n != 1 {
		t.Fatalf("reconnect log count = %d, want 1:\n%s", n, f.log)
	}
	gotCodes = events.codes()
	if len(gotCodes) != 2 || gotCodes[0] != observe.EventTransportOffline || gotCodes[1] != observe.EventTransportOnline {
		t.Fatalf("events after real recovery = %v, want [transport_offline transport_online]", gotCodes)
	}
}

func TestReconnectBatchesManySourceProbesIntoOneRoundTrip(t *testing.T) {
	f := newFixture(t, Options{})
	basePath := filepath.Join(t.TempDir(), "hub.db")
	db := openHubDB(t, basePath)
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	const total = 50
	paths := make([]string, total)
	for i := range total {
		paths[i] = filepath.Join(f.dir, fmt.Sprintf("s-%02d.jsonl", i))
		writeFile(t, paths[i], line(fmt.Sprintf("sess-%02d", i), "one"))
	}
	if stats := f.mustSync(); stats.Inserted != total {
		t.Fatalf("initial stats = %+v, want %d inserted", stats, total)
	}

	backupPath := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Writer().Exec(`VACUUM INTO ?`, backupPath); err != nil {
		t.Fatal(err)
	}

	appendFile(t, paths[0], line("sess-00", "after-backup"))
	appendFile(t, paths[1], line("sess-01", "deleted-after-backup"))
	if stats := f.mustSync(); stats.Inserted != 2 {
		t.Fatalf("post-backup stats = %+v, want 2 inserted", stats)
	}
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}

	h.stop()
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	before := f.obs.DurationCount("upload_round_trip_duration")
	f.mustSync()
	after := f.obs.DurationCount("upload_round_trip_duration")
	if delta := after - before; delta != 2 {
		t.Fatalf("reconnect round trips for %d sources = %d; want 2 (1 batched probes frame + 1 workspace check)", total, delta)
	}

	h2.stop()
	restoredDB := openHubDB(t, backupPath)
	h3 := serve(t, restoredDB, f.reg, hubsync.Options{})
	f.dialer.point(h3.addr)

	stats := f.mustSync()
	if stats.Inserted != 1 {
		t.Fatalf("replay after backup restore inserted = %d, want 1", stats.Inserted)
	}
	if !strings.Contains(f.log.String(), "unrecoverable gap") {
		t.Fatalf("missing source regression was not reported via batched probe:\n%s", f.log)
	}
}

func TestReconcileClearsStopsOnCursorRegression(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	two := line(sessA, "two")
	writeFile(t, a, one+two)
	f.mustSync()

	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Writer().Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}

	appendFile(t, a, "{bad json\n")
	f.mustSync()
	if got := f.obs.Gauge("watch_sources", "stopped"); got != 1 {
		t.Fatalf("stopped gauge before regression = %v, want 1", got)
	}

	writeFile(t, a, one+two+line(sessA, "three"))
	h.stop()
	restored := openHubDB(t, backup)
	if _, err := restored.Writer().Exec(`UPDATE sources SET cursor_bytes = ?`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Writer().Exec(`DELETE FROM events WHERE source_offset >= ?`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	h2 := serve(t, restored, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	stopsAtFirstBatch := -1
	f.dialer.onDataBatch = func() {
		if stopsAtFirstBatch < 0 {
			stopsAtFirstBatch = len(f.up.stops)
		}
	}
	stats := f.mustSync()
	f.dialer.onDataBatch = nil
	if stats.Inserted != 2 {
		t.Fatalf("stats after regression replay = %+v, want 2", stats)
	}
	if stopsAtFirstBatch != 0 {
		t.Fatalf("the stop cache holds %d entries when the first replayed batch leaves; want 0: the rewind must clear it before the replay", stopsAtFirstBatch)
	}
	if got := f.obs.Gauge("watch_sources", "stopped"); got != 0 {
		t.Fatalf("stopped gauge after regression = %v, want 0", got)
	}
	if got := len(f.up.stops); got != 0 {
		t.Fatalf("stops map size after regression = %d, want 0", got)
	}
}

func TestCompressionOffStillNegotiatesBatchProbes(t *testing.T) {
	f := newFixture(t, Options{DisableCompression: true})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	const total = 10
	for i := range total {
		p := filepath.Join(f.dir, fmt.Sprintf("s-%02d.jsonl", i))
		writeFile(t, p, line(fmt.Sprintf("sess-%02d", i), "one"))
	}
	if stats := f.mustSync(); stats.Inserted != total {
		t.Fatalf("initial stats = %+v, want %d", stats, total)
	}
	if f.up.hubCaps&hubsync.CapBatchProbes == 0 {
		t.Fatalf("hubCaps = %#x; want CapBatchProbes negotiated with compression off", uint16(f.up.hubCaps))
	}

	h.stop()
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	before := f.obs.DurationCount("upload_round_trip_duration")
	f.mustSync()
	after := f.obs.DurationCount("upload_round_trip_duration")
	if delta := after - before; delta != 2 {
		t.Fatalf("reconnect round trips = %d; want 2 (batched probes + workspace check)", delta)
	}
}

func hubSourceColumn(t *testing.T, db *store.DB, column string) string {
	t.Helper()
	var value sql.NullString
	err := db.Writer().QueryRow(`SELECT ` + column + ` FROM sources`).Scan(&value)
	if err != nil {
		t.Fatalf("read sources.%s: %v", column, err)
	}
	return value.String
}

func watchedPath(t *testing.T, path string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, filepath.Base(path))
}

func renameAndSync(t *testing.T, f *fixture, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	f.mustSync()
}

func TestRenamedSourceIsRegisteredAtItsNewPath(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats before the rename = %+v; want 1 event", stats)
	}

	renameAndSync(t, f, a, b)
	if got, want := hubSourceColumn(t, db, "path"), watchedPath(t, b); got != want {
		t.Fatalf("hub path after the rename = %s; want %s\nlog:\n%s", got, want, f.log)
	}

	appendFile(t, b, line(sessA, "two"))
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after the rename = %+v; want 1 event from the new path", stats)
	}
	if got, want := f.checkpoint(b), size(t, b); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
	if got, want := f.dialer.registrations.Load(), int32(2); got != want {
		t.Fatalf("registrations = %d; want %d, one for each path", got, want)
	}
}

func TestRenameIsRegisteredAfterAFailedPass(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	h.stop()
	if err := os.Rename(a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sync(); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Sync error while the hub is down = %v; want ErrDisconnected", err)
	}

	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	f.mustSync()
	if got, want := hubSourceColumn(t, db, "path"), watchedPath(t, b); got != want {
		t.Fatalf("hub path after the failed pass = %s; want %s\nlog:\n%s", got, want, f.log)
	}
}

func TestRenameBetweenProcessesIsRegisteredAtStartup(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()
	if err := f.up.Close(); err != nil {
		t.Fatal(err)
	}

	f.up = f.newUploader(Options{})
	renameAndSync(t, f, a, b)
	if got, want := hubSourceColumn(t, db, "path"), watchedPath(t, b); got != want {
		t.Fatalf("hub path after a rename between processes = %s; want %s\nlog:\n%s", got, want, f.log)
	}
	if got, want := f.dialer.registrations.Load(), int32(2); got != want {
		t.Fatalf("registrations = %d; want %d, one in each process", got, want)
	}
}

func TestRenamedSourceSendsTheWorkspaceAgain(t *testing.T) {
	f := newFixture(t, Options{SourceWorkspace: workspaceAt("/work/agy")})
	old := serveOldHub(t, hubsync.CapSourceWorkspace)
	f.dialer.point(old.ln.Addr().String())
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	renameAndSync(t, f, a, b)
	if got, want := old.markers(), "VRFBBWRF"; got != want {
		t.Fatalf("frames = %s; want %s: the new path is registered and its workspace follows", got, want)
	}

	appendFile(t, b, line(sessA, "two"))
	f.mustSync()
	if got, want := old.markers(), "VRFBBWRFB"; got != want {
		t.Fatalf("frames = %s; want %s: one registration and one workspace frame for the rename", got, want)
	}
}

func TestCursorRewindResendsTheSourceWorkspace(t *testing.T) {
	f := newFixture(t, Options{SourceWorkspace: workspaceAt("/work/agy")})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	writeFile(t, a, one+line(sessA, "two"))
	f.mustSync()
	if got, want := f.dialer.sourceWorkspaces.Load(), int32(1); got != want {
		t.Fatalf("workspace frames = %d; want %d", got, want)
	}

	h.stop()
	if _, err := db.Writer().Exec(`UPDATE sources SET cursor_bytes = ?, workspace_path = NULL`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec(`DELETE FROM events WHERE source_offset >= ?`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)

	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after the rewind = %+v; want the replayed event", stats)
	}
	if got, want := f.dialer.sourceWorkspaces.Load(), int32(2); got != want {
		t.Fatalf("workspace frames = %d; want %d: the hub that lost bytes gets the workspace again", got, want)
	}
	if got := hubSourceColumn(t, db, "workspace_path"); got != "/work/agy" {
		t.Fatalf("hub workspace after the rewind = %q; want /work/agy", got)
	}
}

func TestRejectedBatchAfterAHubRewindResendsTheSourceWorkspace(t *testing.T) {
	f := newFixture(t, Options{SourceWorkspace: workspaceAt("/work/agy")})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	writeFile(t, a, one+line(sessA, "two"))
	f.mustSync()

	if _, err := db.Writer().Exec(`UPDATE sources SET cursor_bytes = ?, workspace_path = NULL`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec(`DELETE FROM events WHERE source_offset >= ?`, int64(len(one))); err != nil {
		t.Fatal(err)
	}
	appendFile(t, a, line(sessA, "three"))
	if stats := f.mustSync(); stats.Inserted != 2 {
		t.Fatalf("stats after the hub rewinds under an open connection = %+v; want 2 replayed events", stats)
	}
	if got, want := f.dialer.sourceWorkspaces.Load(), int32(2); got != want {
		t.Fatalf("workspace frames = %d; want %d: the rewind sends the workspace before the replay", got, want)
	}
	if got := hubSourceColumn(t, db, "workspace_path"); got != "/work/agy" {
		t.Fatalf("hub workspace after the rewind = %q; want /work/agy", got)
	}
	if got, want := f.dialer.registrations.Load(), int32(1); got != want {
		t.Fatalf("registrations = %d; want %d: a rewind keeps the source registered", got, want)
	}
}

func TestUnknownSourceIsRegisteredAgainWithItsWorkspace(t *testing.T) {
	f := newFixture(t, Options{SourceWorkspace: workspaceAt("/work/agy")})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	f.mustSync()

	for _, q := range []string{
		`DELETE FROM events WHERE source_id IN (SELECT id FROM sources)`,
		`DELETE FROM sources`,
	} {
		if _, err := db.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	appendFile(t, a, line(sessA, "two"))
	if stats := f.mustSync(); stats.Inserted != 0 {
		t.Fatalf("stats on the pass that the hub refuses = %+v; want no insert", stats)
	}
	if got, want := f.dialer.sourceWorkspaces.Load(), int32(1); got != want {
		t.Fatalf("workspace frames on the refused pass = %d; want %d", got, want)
	}

	f.mustSync()
	if got, want := f.dialer.registrations.Load(), int32(2); got != want {
		t.Fatalf("registrations = %d; want %d: the hub that forgot the source gets the registration again", got, want)
	}
	if got, want := f.dialer.sourceWorkspaces.Load(), int32(2); got != want {
		t.Fatalf("workspace frames = %d; want %d: the registered source carries its workspace", got, want)
	}
	if got := hubSourceColumn(t, db, "workspace_path"); got != "/work/agy" {
		t.Fatalf("hub workspace after the registration = %q; want /work/agy", got)
	}
}

func TestSourceKnownToTheHubIsNotRegisteredAgainByANewProcess(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	writeFile(t, filepath.Join(f.dir, "a.jsonl"), line(sessA, "one"))
	f.mustSync()

	if err := f.up.Close(); err != nil {
		t.Fatal(err)
	}
	f.up = f.newUploader(Options{})
	if stats := f.mustSync(); stats.Inserted != 0 {
		t.Fatalf("stats of the new process = %+v; want no insert", stats)
	}
	if got, want := f.dialer.registrations.Load(), int32(1); got != want {
		t.Fatalf("registrations = %d; want %d: a source at the path the hub knows sends no registration", got, want)
	}
}

func TestSyncWithoutSourcesConnectsOnceThenStaysIdle(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	f.mustSync()
	if got, want := f.dialer.dials.Load(), int32(1); got != want {
		t.Fatalf("dials after the first pass = %d; want %d for the workspace exchange", got, want)
	}
	if got := f.obs.DurationCount("upload_round_trip_duration"); got == 0 {
		t.Fatal("the first pass made no round trip for the workspace exchange")
	}

	before := f.obs.DurationCount("upload_round_trip_duration")
	for range 3 {
		f.mustSync()
	}
	if got := f.obs.DurationCount("upload_round_trip_duration"); got != before {
		t.Fatalf("round trips of idle passes = %d; want 0", got-before)
	}

	h.stop()
	f.mustSync()
	f.dialer.fault.Store(int32(closedHub))
	if _, err := f.sync(); err != nil {
		t.Fatalf("Sync error without sources and without a hub = %v; want nil", err)
	}
	if got, want := f.dialer.dials.Load(), int32(1); got != want {
		t.Fatalf("dials = %d; want %d: an uploader without sources does not reconnect on its own", got, want)
	}

	f.dialer.fault.Store(int32(noFault))
	h2 := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after a source appears = %+v; want 1 event", stats)
	}
	if got, want := f.dialer.dials.Load(), int32(2); got != want {
		t.Fatalf("dials = %d; want %d: the first source connects the uploader", got, want)
	}
}

func TestRegistrationRetriesAfterTemporaryFailure(t *testing.T) {
	f := newFixture(t, Options{})
	hub := serveOldHub(t, hubsync.CapZstdBatches)
	hub.registrationError.Store(uint32(hubsync.CodeInternal))
	f.dialer.point(hub.ln.Addr().String())
	writeFile(t, filepath.Join(f.dir, "a.jsonl"), line(sessA, "one"))
	if got := f.mustSync(); got.Inserted != 0 || strings.Contains(hub.markers(), "B") {
		t.Fatalf("sync after registration refusal = %+v, frames %q", got, hub.markers())
	}
	hub.registrationError.Store(0)
	if got := f.mustSync(); got.Inserted != 1 {
		t.Fatalf("sync after recovery = %+v", got)
	}
}

func TestUnsupportedOpenCodeResumesAfterHubUpgrade(t *testing.T) {
	f := newFixture(t, Options{Agent: "opencode"})
	old := serveOldHub(t, hubsync.CapZstdBatches)
	old.registrationError.Store(uint32(hubsync.CodeUnsupported))
	f.dialer.point(old.ln.Addr().String())
	writeFile(t, filepath.Join(f.dir, "a.jsonl"), `{"type":"session","sessionID":"review"}`+"\n")
	if got := f.mustSync(); got.Inserted != 0 || strings.Contains(old.markers(), "B") {
		t.Fatalf("sync against old hub = %+v, frames %q", got, old.markers())
	}
	if err := f.up.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := serve(t, openHubDB(t, filepath.Join(t.TempDir(), "hub.db")), f.reg, hubsync.Options{})
	f.dialer.point(upgraded.addr)
	if got := f.mustSync(); got.Inserted != 1 {
		t.Fatalf("sync after upgrade = %+v", got)
	}
}

func TestRunSavesDeferredAcknowledgmentsOnShutdown(t *testing.T) {
	f := newFixture(t, Options{})
	w, err := watch.New(f.stateDir, claudecode.AgentName, watch.Options{CheckpointInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	up, err := New(w, f.cred, f.dialer.dial, Options{
		Agent: claudecode.AgentName, Log: f.log, Observer: f.obs,
		RequestTimeout: 10 * time.Second, Interval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { up.Close() })
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one")+line(sessA, "two"))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- up.Run(ctx, func() ([]string, error) { return []string{a}, nil })
	}()
	want := size(t, a)
	deadline := time.Now().Add(10 * time.Second)
	for f.obs.Counter("upload_ack_bytes") != uint64(want) {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("acknowledged %d bytes, want %d; log:\n%s", f.obs.Counter("upload_ack_bytes"), want, f.log)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.checkpoint(a); got != 0 {
		cancel()
		<-done
		t.Fatalf("checkpoint = %d inside the interval, want the acknowledgment deferred at 0", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v; want nil after cancel", err)
	}
	if got := f.checkpoint(a); got != want {
		t.Fatalf("checkpoint after shutdown = %d; want %d", got, want)
	}
}

func TestUploadInterval(t *testing.T) {
	for _, tc := range []struct{ idle, elapsed, want time.Duration }{
		{2 * time.Second, 0, 500 * time.Millisecond},
		{2 * time.Second, 5*time.Second - time.Nanosecond, 500 * time.Millisecond},
		{2 * time.Second, 5 * time.Second, 2 * time.Second},
		{2 * time.Second, time.Duration(1<<63 - 1), 2 * time.Second},
		{time.Millisecond, time.Second, time.Millisecond},
	} {
		if got := uploadInterval(tc.idle, tc.elapsed); got != tc.want {
			t.Errorf("uploadInterval(%v, %v) = %v, want %v", tc.idle, tc.elapsed, got, tc.want)
		}
	}
}
