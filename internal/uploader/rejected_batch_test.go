package uploader

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/registry"
)

func TestUploaderStopsASourceAfterTheHubRejectsItsBatch(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	hub := openHubDB(t, filepath.Join(t.TempDir(), "hub.db"))
	h := serve(t, hub, reg, hubsync.Options{})

	alice := newPurgeDevice(t, "alice", reg, h.addr)
	aliceFile := filepath.Join(alice.dir, "a.jsonl")
	deep := `{"type":"user","sessionId":"` + sessA + `","toolUseResult":` +
		strings.Repeat("[", 1100) + strings.Repeat("]", 1100) +
		`,"message":{"role":"user","content":"nested deeper than the hub tables read"}}` + "\n"
	writeFile(t, aliceFile, line(sessA, "before the refused record")+deep)

	alice.mustSync(t)
	for _, want := range []string{"stops uploading", "a table check refuses this record"} {
		if !strings.Contains(alice.log.String(), want) {
			t.Fatalf("alice's log lacks %q:\n%s", want, alice.log)
		}
	}
	if got := alice.dialer.batches.Load(); got != 1 {
		t.Fatalf("data batches after the first pass = %d, want 1", got)
	}

	alice.mustSync(t)
	if got := alice.dialer.batches.Load(); got != 1 {
		t.Fatalf("the device sent %d data batches in two passes; want 1: a rejected batch is not sent again", got)
	}
	if got := count(t, hub, `SELECT count(*) FROM events`); got != 0 {
		t.Fatalf("hub events = %d, want 0: the rejected batch changed nothing", got)
	}
}
