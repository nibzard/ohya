package uploader

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/observe"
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
	if cursor, ok := f.up.reconcile(o, hub); ok || cursor != 0 {
		t.Fatalf("reconcile over an unreadable file = %d, %v; want no cursor and no upload", cursor, ok)
	}
	if cursor, ok := f.up.reconcile(o, hub); ok || cursor != 0 {
		t.Fatalf("reconcile over the unreadable file again = %d, %v; want no cursor and no upload", cursor, ok)
	}
	wantOneReport(t, f, "cannot be acknowledged")
	wantCheckpointFailures(t, events, 1)
	if got := f.obs.Counter("upload_failures", "checkpoint"); got != 2 {
		t.Fatalf("checkpoint failures after two passes with the same cause = %d, want 2, one for each pass", got)
	}

	if cursor, ok := f.up.reconcile(o, o.Cursor); !ok || cursor != o.Cursor {
		t.Fatalf("reconcile of an equal cursor = %d, %v; want the cursor", cursor, ok)
	}
	if cursor, ok := f.up.reconcile(o, hub); ok || cursor != 0 {
		t.Fatalf("reconcile over the unreadable file after a pass cleared the cause = %d, %v; want no cursor and no upload", cursor, ok)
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
	cursor, ok := f.up.reconcile(o, int64(len(one)))
	if ok || cursor != 0 {
		t.Fatalf("reconcile over rewritten bytes = %d, %v; want no cursor and no upload", cursor, ok)
	}
	if got := len(f.up.blocked); got != 1 {
		t.Fatalf("blocked sources after a rewind over rewritten bytes = %d; want 1:\n%s", got, f.log)
	}
	gap := fmt.Sprintf("unrecoverable gap: the hub lost bytes [%d, %d)", len(one), len(one)+len(two))
	if !strings.Contains(f.log.String(), gap) {
		t.Fatalf("log lacks %q:\n%s", gap, f.log)
	}
}
