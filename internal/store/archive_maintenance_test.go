package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestArchiveMaintenance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hub := ingestHub(t)
	hub.MaintainArchive(ctx, func(int, error) { t.Fatal("plain database") })
	mustRegister(t, hub, "src", "/tmp/auto.jsonl")
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	var events []Event
	var offset int64
	for i := 0; i < 19; i++ {
		e := mkEvent(offset, rawUser(strings.Repeat("data", 10000)))
		events = append(events, e)
		offset = e.End
	}
	mustIngest(t, hub, Batch{SourceID: "src", Events: events})
	before := collectAllPayloads(t, ctx, hub)
	var first int64
	if err := hub.readerPool().QueryRowContext(ctx, "SELECT min(id) FROM event_records").Scan(&first); err != nil {
		t.Fatal(err)
	}
	res, err := hub.packThrough(ctx, ArchivePackOptions{}, first)
	if err != nil || res.EventsPacked != 1 {
		t.Fatalf("cutoff: %+v %v", res, err)
	}
	if _, err := hub.writer.ExecContext(ctx, "CREATE TRIGGER broken BEFORE INSERT ON event_blocks BEGIN SELECT RAISE(ABORT,'pack failed'); END"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	run, stop := context.WithCancel(ctx)
	defer stop()
	hub.maintainArchive(run, func(n int, err error) {
		calls++
		switch calls {
		case 1:
			if n != 0 || err == nil || !strings.Contains(err.Error(), "pack failed") {
				t.Fatalf("failure: %d %v", n, err)
			}
			if _, err := hub.writer.ExecContext(ctx, "DROP TRIGGER broken"); err != nil {
				t.Fatal(err)
			}
		case 2:
			if n != 18 || err != nil {
				t.Fatalf("retry: %d %v", n, err)
			}
		case 3:
			if n != 0 || err != nil {
				t.Fatalf("idle: %d %v", n, err)
			}
			stop()
		}
	}, time.Millisecond, time.Millisecond)
	if calls != 3 || ctx.Err() != nil {
		t.Fatalf("passes: %d %v", calls, ctx.Err())
	}
	if !reflect.DeepEqual(before, collectAllPayloads(t, ctx, hub)) {
		t.Fatal("payloads changed")
	}
}

func TestArchivePackSpace(t *testing.T) {
	if checkPackSpace(archivePackReserve-1) == nil || checkPackSpace(archivePackReserve) != nil {
		t.Fatal("unexpected automatic packing threshold")
	}
}
