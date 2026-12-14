package uploader

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/watch"
)

func sentDataBatch(frames string) bool {
	return strings.ContainsAny(frames, "BZ")
}

func TestReadOnlyHubPausesSourcesUntilTheHubAcceptsWrites(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	ro := serve(t, db, f.reg, hubsync.Options{ReadOnly: true})
	f.dialer.point(ro.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	b := filepath.Join(f.dir, "b.jsonl")
	writeFile(t, a, line(sessA, "one"))
	writeFile(t, b, line(sessB, "two"))

	for range 3 {
		if got := f.mustSync(); got.Inserted != 0 || got.Acknowledged != 0 {
			t.Fatalf("a pass against a read-only hub = %+v; want no acknowledgment", got)
		}
	}
	if got := f.dialer.registrations.Load(); got != 2 {
		t.Fatalf("registrations = %d, want 2: one per source, and the pause sends no frame", got)
	}
	if got := f.dialer.batches.Load(); got != 0 {
		t.Fatalf("data batches sent to a read-only hub = %d, want 0", got)
	}
	for _, path := range []string{a, b} {
		if got := f.checkpoint(path); got != 0 {
			t.Fatalf("checkpoint of %s = %d after a read-only hub; want 0", path, got)
		}
	}
	log := f.log.String()
	if strings.Contains(log, "stops uploading") {
		t.Fatalf("a read-only hub blocked a source for the rest of the process:\n%s", log)
	}
	if n := strings.Count(log, "hub is in read-only mode"); n != 2 {
		t.Fatalf("the read-only pause is reported %d times, want once per source:\n%s", n, log)
	}

	ro.stop()
	rw := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(rw.addr)
	f.up.Close()
	if got := f.mustSync(); got.Inserted != 2 {
		t.Fatalf("a pass after the hub accepts writes again = %+v, frames %d\nlog:\n%s", got, f.dialer.batches.Load(), f.log)
	}
	for _, path := range []string{a, b} {
		if got, want := f.checkpoint(path), size(t, path); got != want {
			t.Fatalf("checkpoint of %s = %d, want %d", path, got, want)
		}
	}
}

func TestQuotaRefusalAfterAReadOnlyPauseIsReported(t *testing.T) {
	f := newFixture(t, Options{QuotaRecheckInterval: 20 * time.Millisecond})
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	db := openHubDB(t, dbPath)
	ro := serve(t, db, f.reg, hubsync.Options{ReadOnly: true, DBPath: dbPath})
	f.dialer.point(ro.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	nothingInserted := func(step string) {
		t.Helper()
		if got := f.mustSync(); got.Inserted != 0 || got.Acknowledged != 0 {
			t.Fatalf("%s = %+v; want no acknowledgment", step, got)
		}
	}

	nothingInserted("a pass against a read-only hub")
	ro.stop()
	quota := serve(t, db, f.reg, hubsync.Options{DBPath: dbPath, MaxDBBytes: 1})
	f.dialer.point(quota.addr)
	time.Sleep(25 * time.Millisecond)
	nothingInserted("a pass against an over-quota hub")
	wantOneReport(t, f, "hub storage quota reached for source")

	time.Sleep(25 * time.Millisecond)
	nothingInserted("a second pass against the same over-quota hub")
	f.up.Close()
	nothingInserted("a pass on a new connection to the same over-quota hub")
	if got, want := f.dialer.batches.Load(), int32(3); got != want {
		t.Fatalf("data batches sent to the over-quota hub = %d, want %d, one for each pass that reaches the hub", got, want)
	}
	if got := strings.Count(f.log.String(), "hub is in read-only mode"); got != 1 {
		t.Fatalf("the read-only pause is reported %d times, want once:\n%s", got, f.log)
	}
	wantOneReport(t, f, "hub storage quota reached for source")
	if strings.Contains(f.log.String(), "stops uploading") {
		t.Fatalf("a refusal that pauses the source blocked it:\n%s", f.log)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint = %d after refusals; want 0", got)
	}
}

func TestReadOnlyPauseEndsOnTheOpenConnection(t *testing.T) {
	f := newFixture(t, Options{QuotaRecheckInterval: 20 * time.Millisecond})
	hub := serveOldHub(t, hubsync.CapZstdBatches)
	hub.readOnly.Store(true)
	f.dialer.point(hub.ln.Addr().String())
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))

	if got := f.mustSync(); got.Inserted != 0 || sentDataBatch(hub.markers()) {
		t.Fatalf("a pass against a read-only hub = %+v, frames %q", got, hub.markers())
	}
	sent := hub.markers()
	f.mustSync()
	if got := hub.markers(); got != sent {
		t.Fatalf("a source refused at its registration sent frames before its retry was due: %q, want %q", got, sent)
	}

	hub.readOnly.Store(false)
	time.Sleep(25 * time.Millisecond)
	if got := f.mustSync(); got.Inserted != 1 {
		t.Fatalf("a pass after the hub accepts registrations again = %+v, frames %q\nlog:\n%s", got, hub.markers(), f.log)
	}

	appendFile(t, a, line(sessA, "two"))
	hub.readOnly.Store(true)
	if got := f.mustSync(); got.Inserted != 0 {
		t.Fatalf("a pass with a batch refused by a read-only hub = %+v", got)
	}
	sent = hub.markers()
	f.mustSync()
	if got := hub.markers(); got != sent {
		t.Fatalf("a source refused at its batch sent frames before its retry was due: %q, want %q", got, sent)
	}

	hub.readOnly.Store(false)
	time.Sleep(25 * time.Millisecond)
	if got := f.mustSync(); got.Inserted != 1 {
		t.Fatalf("a pass after the hub accepts batches again = %+v, frames %q\nlog:\n%s", got, hub.markers(), f.log)
	}
	if got, want := f.dialer.dials.Load(), int32(1); got != want {
		t.Fatalf("dials = %d, want %d: each retry uses the open connection", got, want)
	}
	if strings.Contains(f.log.String(), "stops uploading") {
		t.Fatalf("a read-only hub blocked a source:\n%s", f.log)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d, want %d", got, want)
	}
}

func TestRunPassesAReadOnlyWindowWithoutStopping(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	ro := serve(t, db, f.reg, hubsync.Options{ReadOnly: true})
	f.dialer.point(ro.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))

	w, err := watch.New(f.stateDir, claudecode.AgentName, watch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	up, err := New(w, f.cred, f.dialer.dial, Options{
		Agent: claudecode.AgentName, Log: f.log, Observer: f.obs,
		RequestTimeout: 10 * time.Second, Interval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { up.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- up.Run(ctx, func() ([]string, error) { return []string{a}, nil })
	}()

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(f.log.String(), "hub is in read-only mode") {
		if time.Now().After(deadline) {
			t.Fatalf("Run did not reach the read-only hub:\n%s", f.log)
		}
		time.Sleep(time.Millisecond)
	}

	ro.stop()
	rw := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(rw.addr)
	want := size(t, a)
	deadline = time.Now().Add(10 * time.Second)
	for f.obs.Counter("upload_ack_bytes") != uint64(want) {
		if time.Now().After(deadline) {
			t.Fatalf("Run did not upload after the hub accepted writes again; log:\n%s", f.log)
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v after a read-only window; want no error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
	if strings.Contains(f.log.String(), "stops uploading") {
		t.Fatalf("a read-only hub blocked a source for the rest of the process:\n%s", f.log)
	}
}
