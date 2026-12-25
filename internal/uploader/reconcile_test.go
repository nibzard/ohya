package uploader

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func skipForRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file that has no permission bits, so the test cannot make a file unreadable")
	}
}

func makeUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
}

func restartAfterLostAcknowledgment(t *testing.T, f *fixture, path string, opts Options) {
	t.Helper()
	f.dialer.fault.Store(int32(loseAck))
	f.wantDisconnected()
	f.up.Close()
	f.up = f.newUploader(opts)
	if got := f.checkpoint(path); got != 0 {
		t.Fatalf("checkpoint of the next process = %d; want 0 with the hub ahead of it", got)
	}
}

func wantCheckpointFailures(t *testing.T, events *eventCollector, want int) {
	t.Helper()
	got := 0
	for _, code := range events.codes() {
		if code == observe.EventCheckpointFailed {
			got++
		}
	}
	if got != want {
		t.Fatalf("checkpoint_failed events = %d, want %d", got, want)
	}
}

func wantOneReport(t *testing.T, f *fixture, text string) {
	t.Helper()
	if got := strings.Count(f.log.String(), text); got != 1 {
		t.Fatalf("the log reports %q %d times; want once:\n%s", text, got, f.log)
	}
}

func TestReconcileRetriesWhileTheRetainedFileIsUnreadable(t *testing.T) {
	skipForRoot(t)
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one, two := line(sessA, "one"), line(sessA, "two")
	writeFile(t, a, one)
	restartAfterLostAcknowledgment(t, f, a, Options{})

	makeUnreadable(t, a)
	for range 3 {
		f.mustSync()
	}
	if got := len(f.up.blocked); got != 0 {
		t.Fatalf("blocked sources after three passes over an unreadable file = %d; want 0:\n%s", got, f.log)
	}
	wantOneReport(t, f, "cannot be acknowledged")
	if got := f.obs.Counter("upload_failures", "checkpoint"); got != 3 {
		t.Errorf("checkpoint failures = %d, want 3, one for each pass over the unreadable file", got)
	}

	if err := os.Chmod(a, 0o600); err != nil {
		t.Fatal(err)
	}
	appendFile(t, a, two)
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after the file is readable again = %+v; want the one new event", stats)
	}
	if got := count(t, db, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
}

func TestReconcileReportsAFailureAgainAfterItClears(t *testing.T) {
	skipForRoot(t)
	events := &eventCollector{}
	f := newFixture(t, Options{Events: events})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	writeFile(t, a, one)
	restartAfterLostAcknowledgment(t, f, a, Options{Events: events})
	outcomes, err := f.up.watcher.Poll([]string{a})
	if err != nil || len(outcomes) != 1 {
		t.Fatalf("Poll = %+v, %v; want one outcome", outcomes, err)
	}
	o := outcomes[0]
	hub := int64(len(one))

	makeUnreadable(t, a)
	if cursor, ok, err := f.up.reconcile(context.Background(), o, hub); err != nil || ok || cursor != 0 {
		t.Fatalf("reconcile over an unreadable file = %d, %v, %v; want no cursor and no upload", cursor, ok, err)
	}
	if cursor, ok, err := f.up.reconcile(context.Background(), o, hub); err != nil || ok || cursor != 0 {
		t.Fatalf("reconcile over the unreadable file again = %d, %v, %v; want no cursor and no upload", cursor, ok, err)
	}
	wantOneReport(t, f, "cannot be acknowledged")
	wantCheckpointFailures(t, events, 1)
	if got := f.obs.Counter("upload_failures", "checkpoint"); got != 2 {
		t.Fatalf("checkpoint failures after two passes with the same cause = %d, want 2, one for each pass", got)
	}

	if cursor, ok, err := f.up.reconcile(context.Background(), o, o.Cursor); err != nil || !ok || cursor != o.Cursor {
		t.Fatalf("reconcile of an equal cursor = %d, %v, %v; want the cursor", cursor, ok, err)
	}
	if cursor, ok, err := f.up.reconcile(context.Background(), o, hub); err != nil || ok || cursor != 0 {
		t.Fatalf("reconcile over the unreadable file after a pass cleared the cause = %d, %v, %v; want no cursor and no upload", cursor, ok, err)
	}
	if got := strings.Count(f.log.String(), "cannot be acknowledged"); got != 2 {
		t.Fatalf("the log reports the failure %d times; want 2, one for each failure after a pass cleared it:\n%s", got, f.log)
	}
	wantCheckpointFailures(t, events, 2)
	if got := f.obs.Counter("upload_failures", "checkpoint"); got != 3 {
		t.Fatalf("checkpoint failures after three failed passes = %d, want 3", got)
	}
}

func TestRewindRetriesWhileTheRetainedFileIsUnreadable(t *testing.T) {
	skipForRoot(t)
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one, two := line(sessA, "one"), line(sessA, "two")
	writeFile(t, a, one+two)
	f.mustSync()

	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Writer().Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}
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
	makeUnreadable(t, a)

	for range 3 {
		f.mustSync()
	}
	if got := len(f.up.blocked); got != 0 {
		t.Fatalf("blocked sources after three passes over an unreadable file = %d; want 0:\n%s", got, f.log)
	}
	wantOneReport(t, f, "cannot be read to replay it")
	if got := f.obs.Counter("upload_failures", "checkpoint"); got < 3 {
		t.Errorf("checkpoint failures = %d, want at least one for each pass over the unreadable file", got)
	}

	if err := os.Chmod(a, 0o600); err != nil {
		t.Fatal(err)
	}
	if stats := f.mustSync(); stats.Inserted != 1 {
		t.Fatalf("stats after the file is readable again = %+v; want the one replayed event", stats)
	}
	if got := count(t, restored, `SELECT count(*) FROM events`); got != 2 {
		t.Fatalf("hub events = %d; want 2", got)
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("checkpoint = %d; want %d", got, want)
	}
}

func TestReconcileBlocksAFileThatNoLongerHoldsTheAcknowledgedBytes(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)
	a := filepath.Join(f.dir, "a.jsonl")
	one, two := line(sessA, "one"), line(sessA, "two")
	writeFile(t, a, one+two)
	f.mustSync()
	outcomes, err := f.up.watcher.Poll([]string{a})
	if err != nil || len(outcomes) != 1 {
		t.Fatalf("Poll = %+v, %v; want one outcome", outcomes, err)
	}
	o := outcomes[0]

	writeFile(t, a, line(sessA, "other")+line(sessA, "bytes"))
	cursor, ok, err := f.up.reconcile(context.Background(), o, int64(len(one)))
	if err != nil || ok || cursor != 0 {
		t.Fatalf("reconcile over rewritten bytes = %d, %v, %v; want no cursor and no upload", cursor, ok, err)
	}
	if got := len(f.up.blocked); got != 1 {
		t.Fatalf("blocked sources after a rewind over rewritten bytes = %d; want 1:\n%s", got, f.log)
	}
	gap := fmt.Sprintf("unrecoverable gap: the hub lost bytes [%d, %d)", len(one), len(one)+len(two))
	if !strings.Contains(f.log.String(), gap) {
		t.Fatalf("log lacks %q:\n%s", gap, f.log)
	}
}

type badCursorHub struct {
	probeOnly   atomic.Value
	t           *testing.T
	ln          net.Listener
	caps        hubsync.Capabilities
	ackCursor   atomic.Int64
	probeCursor atomic.Int64
}

func (h *badCursorHub) overrides(sourceID string) bool {
	only, ok := h.probeOnly.Load().(string)
	return !ok || only == sourceID
}

func serveBadCursorHub(t *testing.T, caps hubsync.Capabilities) *badCursorHub {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &badCursorHub{t: t, ln: ln, caps: caps}
	h.ackCursor.Store(-1)
	h.probeCursor.Store(-1)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go h.serve(c)
		}
	}()
	return h
}

func (h *badCursorHub) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	hello, _, err := hubsync.ReadAuthFrame(br)
	if err != nil || hello == nil {
		return
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	for {
		frame, err := hubsync.ReadFrame(br)
		if err != nil {
			return
		}
		switch {
		case frame.Capabilities != nil:
			_ = hubsync.WriteWelcome(c, *frame.Capabilities&h.caps)
		case frame.Registration != nil:
			_ = hubsync.WriteAck(c, hubsync.Ack{})
		case frame.Probes != nil:
			entries := make([]store.SourceProbe, len(frame.Probes.SourceIDs))
			cur := h.probeCursor.Load()
			for i, id := range frame.Probes.SourceIDs {
				if cur >= 0 && h.overrides(id) {
					entries[i] = store.SourceProbe{Status: hubsync.ProbeKnown, Cursor: cur}
				} else {
					entries[i] = store.SourceProbe{Status: hubsync.ProbeKnown}
				}
			}
			_ = hubsync.WriteProbesReply(c, hubsync.ProbesReply{Entries: entries})
		case frame.Batch != nil:
			b := frame.Batch
			if len(b.Records) == 0 {
				cur := b.Start
				if override := h.probeCursor.Load(); override >= 0 && h.overrides(b.SourceID) {
					cur = override
				}
				_ = hubsync.WriteAck(c, hubsync.Ack{Cursor: cur})
				continue
			}
			cur := b.End
			if override := h.ackCursor.Load(); override >= 0 {
				cur = override
			}
			_ = hubsync.WriteAck(c, hubsync.Ack{Cursor: cur, Inserted: int64(len(b.Records))})
		case frame.Workspaces != nil:
			_ = hubsync.WriteWorkspacesReply(c, hubsync.WorkspacesReply{})
		default:
			return
		}
	}
}

func TestSyncSourceRejectsAckBeyondBatchEnd(t *testing.T) {
	f := newFixture(t, Options{})
	h := serveBadCursorHub(t, 0)
	f.dialer.point(h.ln.Addr().String())
	a := filepath.Join(f.dir, "a.jsonl")
	one := line(sessA, "one")
	two := line(sessA, "two")
	incomplete := strings.TrimSuffix(two, "\n")
	writeFile(t, a, one+incomplete)
	h.ackCursor.Store(int64(len(one) + len(incomplete)))

	_, err := f.sync()
	if !errors.Is(err, ErrDisconnected) || !strings.Contains(err.Error(), "exceeds batch end") {
		t.Fatalf("Sync error = %v; want ErrDisconnected reporting out-of-range ack cursor", err)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint = %d; want 0 when hub ack cursor exceeds batch end", got)
	}
	if f.up.conn != nil {
		t.Fatal("connection remained open after out-of-range ack cursor")
	}
	if got := f.obs.Counter("upload_failures", "read"); got != 1 {
		t.Fatalf("read failures = %d; want 1", got)
	}
	if got := f.obs.Counter("upload_batches", "successful"); got != 0 {
		t.Fatalf("successful batches = %d; want 0", got)
	}

	h.ackCursor.Store(-1)
	if stats := f.mustSync(); stats.Inserted != 1 || stats.Acknowledged != int64(len(one)) {
		t.Fatalf("recovery stats = %+v; want 1 record (%d bytes)", stats, len(one))
	}
	if got, want := f.checkpoint(a), int64(len(one)); got != want {
		t.Fatalf("checkpoint after valid ack = %d; want %d", got, want)
	}
	appendFile(t, a, "\n")
	if stats := f.mustSync(); stats.Inserted != 1 || stats.Acknowledged != int64(len(two)) {
		t.Fatalf("trailing record stats = %+v; want 1 record (%d bytes)", stats, len(two))
	}
	if got, want := f.checkpoint(a), size(t, a); got != want {
		t.Fatalf("final checkpoint = %d; want %d", got, want)
	}
}

func TestProbeCursorBeyondPolledEndHoldsOnlyItsSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps hubsync.Capabilities
	}{
		{name: "single probe", caps: 0},
		{name: "batch probes", caps: hubsync.CapBatchProbes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, Options{})
			h := serveBadCursorHub(t, tc.caps)
			f.dialer.point(h.ln.Addr().String())
			a := filepath.Join(f.dir, "a.jsonl")
			one := line(sessA, "one")
			writeFile(t, a, one)
			f.mustSync()
			if err := f.up.Close(); err != nil {
				t.Fatal(err)
			}

			f.up = f.newUploader(Options{})
			appendFile(t, a, line(sessA, "two"))
			polledEnd := size(t, a)
			h.probeCursor.Store(polledEnd + 1)
			held, err := f.up.watcher.Poll([]string{a})
			if err != nil || len(held) != 1 {
				t.Fatalf("Poll = %+v, %v; want one outcome", held, err)
			}
			h.probeOnly.Store(held[0].SourceID)
			b := filepath.Join(f.dir, "b.jsonl")
			writeFile(t, b, line(sessB, "other source"))

			for pass := range 2 {
				if _, err := f.sync(); err != nil {
					t.Fatalf("pass %d: Sync error = %v; a source that the hub holds past the file end must not stop the other sources", pass, err)
				}
			}
			if got, want := f.checkpoint(a), int64(len(one)); got != want {
				t.Fatalf("checkpoint = %d; want %d without advancing past polled end", got, want)
			}
			if got, want := f.checkpoint(b), size(t, b); got != want {
				t.Fatalf("checkpoint of the other source = %d; want %d", got, want)
			}
			if got := f.obs.Counter("upload_failures", "checkpoint"); got < 2 {
				t.Fatalf("checkpoint failures = %d; want at least one for each pass", got)
			}
			if n := strings.Count(f.log.String(), "past the end"); n != 1 {
				t.Fatalf("the log reports the held source %d times, want once:\n%s", n, f.log.String())
			}

			h.probeCursor.Store(int64(len(one)))
			if stats := f.mustSync(); stats.Inserted != 1 {
				t.Fatalf("recovery stats = %+v; want 1 event", stats)
			}
			if got, want := f.checkpoint(a), polledEnd; got != want {
				t.Fatalf("checkpoint after recovery = %d; want %d", got, want)
			}
		})
	}
}

func TestReconcileNeverMovesTheCheckpointOutOfTheFile(t *testing.T) {
	f := newFixture(t, Options{})
	a := filepath.Join(f.dir, "a.jsonl")
	writeFile(t, a, line(sessA, "one"))
	outcomes, err := f.up.watcher.Poll([]string{a})
	if err != nil || len(outcomes) != 1 {
		t.Fatalf("Poll = %+v, %v; want one outcome", outcomes, err)
	}
	o := outcomes[0]
	if cursor, ok, err := f.up.reconcile(context.Background(), o, -1); ok || cursor != 0 || !errors.Is(err, ErrDisconnected) {
		t.Fatalf("reconcile(-1) = %d, %v, %v; want 0, false, ErrDisconnected", cursor, ok, err)
	}
	if cursor, ok, err := f.up.reconcile(context.Background(), o, o.End+1); ok || cursor != 0 || err != nil {
		t.Fatalf("reconcile(%d) = %d, %v, %v; want 0, false, nil", o.End+1, cursor, ok, err)
	}
	if got := f.checkpoint(a); got != 0 {
		t.Fatalf("checkpoint = %d; want 0", got)
	}
}
