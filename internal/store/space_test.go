package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
)

func TestReDeriveChunkNeedAndItsMessage(t *testing.T) {
	const chunk = 10 << 30
	if got, want := reDeriveChunkNeed(chunk), uint64(reDeriveChunkFactor)*chunk+reDeriveSpaceMarginBytes; got != want {
		t.Fatalf("need = %d, want %d", got, want)
	}
	err := insufficientReDeriveSpace("/db/hub.db", chunk, 1<<20)
	if !errors.Is(err, ErrReDeriveSpace) {
		t.Fatalf("error = %v, want ErrReDeriveSpace", err)
	}
	for _, want := range []string{"a chunk of about 10.0 GB needs about 40.1 GB next to the database in /db", "1.0 MB is free", "then rerun"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to name %q", err, want)
		}
	}
}

func TestReDeriveRefusesAChunkWithoutFreeSpaceAndKeepsCommittedChunks(t *testing.T) {
	ctx := context.Background()
	build := func() *DB {
		hub := ingestHub(t)
		for _, id := range []string{"s1", "s2"} {
			mustRegister(t, hub, id, "/"+id+".jsonl")
			mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, claudecode.OutputVersion)}})
		}
		chunkPerSource(hub)
		return hub
	}
	hub, whole := build(), build()
	next := claudecode.OutputVersion + 1

	if res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion, nil)}); err != nil || res.Events != 0 {
		t.Fatalf("an up-to-date hub: result %+v, err %v; want a no-op before any space check", res, err)
	}
	var cursor int64
	if err := hub.Writer().QueryRow(`SELECT cursor_bytes FROM sources WHERE id = 's2'`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	const giant = 50_000_000_000_000
	if _, err := hub.Writer().Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = 's2'`, giant); err != nil {
		t.Fatal(err)
	}
	rowsBefore := tableLines(t, hub, `SELECT id, session_id, text, parser_version FROM events WHERE source_id = 's2' ORDER BY id`)

	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if !errors.Is(err, ErrReDeriveSpace) || !errors.Is(err, ErrReDeriveStopped) {
		t.Fatalf("re-derive = %v; want ErrReDeriveSpace wrapped in ErrReDeriveStopped", err)
	}
	if res.Chunks != 1 || res.Events != 1 {
		t.Fatalf("result = %+v; want the first chunk committed and nothing else", res)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 1 {
		t.Fatalf("version-%d rows = %d, want 1: the refused chunk changed nothing", next, n)
	}
	if got := tableLines(t, hub, `SELECT id, session_id, text, parser_version FROM events WHERE source_id = 's2' ORDER BY id`); !slices.Equal(got, rowsBefore) {
		t.Fatalf("the refused chunk changed its source:\nbefore %v\nafter  %v", rowsBefore, got)
	}

	if _, err := hub.Writer().Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = 's2'`, cursor); err != nil {
		t.Fatal(err)
	}
	again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 1 || again.Chunks != 1 || again.StaleSources != 0 {
		t.Fatalf("rerun = %+v; want the refused source alone and nothing left stale", again)
	}
	if _, err := whole.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)}); err != nil {
		t.Fatal(err)
	}
	if got, want := dumpHub(t, hub), dumpHub(t, whole); got != want {
		t.Fatalf("the resumed pass differs from one uninterrupted pass:\n%s", diffSnip(want, got))
	}
}
