package uploader

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/hubsync"
)

func TestBacklogETAStaysPositiveForAHugeBacklog(t *testing.T) {
	f := newFixture(t, Options{})
	now := time.Now()
	mib := int64(1 << 20)
	f.up.drain = &backlogDrain{
		start:   now.Add(-30 * time.Second),
		left:    1 << 62,
		total:   1 << 62,
		sent:    mib,
		samples: []drainSample{{at: now.Add(-5 * time.Second), sent: mib - 1}, {at: now, sent: mib}},
	}
	f.up.reportBacklog(now, false)

	agent := claudecode.AgentName
	eta := f.obs.Gauge("upload_backlog_eta_ms", agent)
	if eta <= 0 || eta > 1e13 {
		t.Fatalf("eta gauge = %v ms; want a positive value that fits a duration", eta)
	}
	logged := f.log.String()
	if !strings.Contains(logged, "bytes/s, about ") || !strings.Contains(logged, " left") {
		t.Fatalf("log misses the estimate:\n%s", logged)
	}
	if strings.Contains(logged, "about -") {
		t.Fatalf("the estimate is negative:\n%s", logged)
	}
}

func TestBacklogStaysPositiveWhenTheHubCursorRegresses(t *testing.T) {
	f := newFixture(t, Options{})
	db := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, db, f.reg, hubsync.Options{})
	f.dialer.point(h.addr)

	x := filepath.Join(f.dir, "x.jsonl")
	offline := line(sessA, "three")
	writeFile(t, x, line(sessA, "one"))
	f.mustSync()

	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := db.Writer().Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}
	appendFile(t, x, line(sessA, "two"))
	f.mustSync()
	f.mustSync()

	h.stop()
	_ = f.up.Close()
	appendFile(t, x, offline)
	restored := openHubDB(t, backup)
	h2 := serve(t, restored, f.reg, hubsync.Options{})
	f.dialer.point(h2.addr)
	f.mustSync()

	if log := f.log.String(); !strings.Contains(log, "regressed") {
		t.Fatalf("log misses the regression of x:\n%s", log)
	}
	if got, want := f.checkpoint(x), size(t, x); got != want {
		t.Fatalf("checkpoint x = %d; want %d after the replay", got, want)
	}
	agent := claudecode.AgentName
	if got := f.obs.Gauge("upload_backlog_bytes", agent); got != 0 {
		t.Fatalf("backlog gauge = %v; want 0: the %d bytes appended offline are on the hub", got, len(offline))
	}
	if got := f.obs.Gauge("upload_backlog_sent_bytes", agent); int64(got) != int64(len(offline)) {
		t.Fatalf("sent gauge = %v; want %d: a replay of bytes before the checkpoint is not backlog", got, len(offline))
	}
}

func TestAdvanceBacklogCountsEachMeasuredByteOnce(t *testing.T) {
	f := newFixture(t, Options{})
	f.up.advanceBacklog("s", 10)
	f.up.drain = &backlogDrain{
		left:     100,
		total:    100,
		measured: map[string]int64{"s": 40},
		samples:  []drainSample{{at: time.Now()}},
	}
	steps := []struct {
		name   string
		source string
		cursor int64
		left   int64
		sent   int64
	}{
		{"a cursor behind the measured one adds nothing", "s", 20, 100, 0},
		{"the measured cursor adds nothing", "s", 40, 100, 0},
		{"progress counts from the measured cursor", "s", 70, 70, 30},
		{"the same cursor counts once", "s", 70, 70, 30},
		{"a source outside the measurement adds nothing", "other", 500, 70, 30},
		{"the last measured byte drains the backlog", "s", 140, 0, 100},
	}
	for _, s := range steps {
		f.up.advanceBacklog(s.source, s.cursor)
		if gotLeft, gotSent := f.up.drain.left, f.up.drain.sent; gotLeft != s.left || gotSent != s.sent {
			t.Fatalf("%s: left = %d, sent = %d; want %d, %d", s.name, gotLeft, gotSent, s.left, s.sent)
		}
	}
}
