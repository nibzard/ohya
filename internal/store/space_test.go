package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"

	"github.com/nibzard/ohya/internal/claudecode"
)

const giantSourceBytes = 50_000_000_000_000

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
	next := claudecode.OutputVersion + 1
	build := func(bounds rederiveChunking) *DB {
		hub := ingestHub(t)
		for _, id := range []string{"s1", "s2"} {
			mustRegister(t, hub, id, "/"+id+".jsonl")
			mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, claudecode.OutputVersion)}})
		}
		hub.chunking = bounds
		return hub
	}
	cases := []struct {
		name   string
		bounds rederiveChunking
		joins  bool
	}{
		{"a source that starts the second chunk",
			rederiveChunking{events: 1, sources: 1, bytes: 1, hold: time.Hour, walCap: defaultReDeriveChunking.walCap}, false},
		{"a source that joins the first chunk",
			rederiveChunking{events: 5000, sources: 64, bytes: 1 << 50, hold: 2400 * time.Hour, walCap: defaultReDeriveChunking.walCap}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hub, whole := build(c.bounds), build(c.bounds)

			if res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion, nil)}); err != nil || res.Events != 0 {
				t.Fatalf("an up-to-date hub: result %+v, err %v; want a no-op before any space check", res, err)
			}
			var cursor int64
			if err := hub.Writer().QueryRow(`SELECT cursor_bytes FROM sources WHERE id = 's2'`).Scan(&cursor); err != nil {
				t.Fatal(err)
			}
			if _, err := hub.Writer().Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = 's2'`, giantSourceBytes); err != nil {
				t.Fatal(err)
			}
			pacer := newReDerivePacer(c.bounds)
			if got := pacer.admit(staleSource{id: "s2", events: 1, bytes: giantSourceBytes},
				rederiveChunkState{sources: 1, events: 1, bytes: cursor}); got != c.joins {
				t.Fatalf("precondition: the bounds admit the giant source into the first chunk = %v, want %v", got, c.joins)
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
		})
	}
}

func TestReDeriveRefusesAnExpandedChunkWithoutFreeSpace(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "a", "/a.jsonl")
	mustRegister(t, hub, "m", "/m.jsonl")
	next := claudecode.OutputVersion + 1
	replay := rawOrdinal("replayed across files", 2)
	first := ordinalEvent(0, 1, rawOrdinal("first step", 1))
	replayed := ordinalEvent(first.End, 2, replay)
	step := ordinalEvent(0, 2, replay)
	step.ParserVersion = next
	mustIngest(t, hub, Batch{SourceID: "m", Events: []Event{step}})
	mustIngest(t, hub, Batch{SourceID: "a", Events: []Event{first, replayed}})
	chunkPerSource(hub)
	if _, err := hub.Writer().Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = 'm'`, giantSourceBytes); err != nil {
		t.Fatal(err)
	}
	const rows = `SELECT id, session_id, source_offset, text, duplicate_of, parser_version FROM events ORDER BY id`
	before := tableLines(t, hub, rows)

	res, err := hub.ReDerive(ctx, []ParserDeriver{ordinalDeriver(next)})
	if !errors.Is(err, ErrReDeriveSpace) || errors.Is(err, ErrReDeriveStopped) || res.Chunks != 0 || res.Expansions != 1 {
		t.Fatalf("re-derive = %+v, %v; want the expanded chunk refused for space after one expansion and before any commit", res, err)
	}
	if got := tableLines(t, hub, rows); !slices.Equal(got, before) {
		t.Fatalf("the refused pass changed the rows:\nbefore %v\nafter  %v", before, got)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestDiskFullMapsOnlyAFullDiskToInsufficientSpace(t *testing.T) {
	cases := []struct {
		name string
		err  error
		full bool
	}{
		{"a full database below two wrapped errors", fmt.Errorf("store: re-derive: commit chunk: %w",
			fmt.Errorf("begin: %w", sqlite3.Error{Code: sqlite3.ErrFull})), true},
		{"a write that ran out of space", fmt.Errorf("commit chunk: %w",
			sqlite3.Error{Code: sqlite3.ErrIoErr, ExtendedCode: sqlite3.ErrIoErrWrite, SystemErrno: syscall.ENOSPC}), true},
		{"a sync that ran out of space",
			sqlite3.Error{Code: sqlite3.ErrIoErr, ExtendedCode: sqlite3.ErrIoErrFsync, SystemErrno: syscall.ENOSPC}, true},
		{"a write that spent the quota of the user",
			sqlite3.Error{Code: sqlite3.ErrIoErr, ExtendedCode: sqlite3.ErrIoErrWrite, SystemErrno: syscall.EDQUOT}, true},
		{"a sync after the quota of the user was spent",
			sqlite3.Error{Code: sqlite3.ErrIoErr, ExtendedCode: sqlite3.ErrIoErrFsync, SystemErrno: syscall.EDQUOT}, true},
		{"a busy database", sqlite3.Error{Code: sqlite3.ErrBusy}, false},
		{"an I/O error with another cause", sqlite3.Error{Code: sqlite3.ErrIoErr, ExtendedCode: sqlite3.ErrIoErrFsync, SystemErrno: syscall.EIO}, false},
		{"an error without a SQLite code", errors.New("plain"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := diskFull(c.err, "inside a chunk")
			if errors.Is(got, ErrReDeriveSpace) != c.full {
				t.Fatalf("error = %v; want ErrReDeriveSpace = %v", got, c.full)
			}
			if !c.full {
				if got != c.err {
					t.Fatalf("error = %v, want the error unchanged: %v", got, c.err)
				}
				return
			}
			if !errors.Is(got, c.err) || !strings.Contains(got.Error(), "SQLite stopped a write inside a chunk: ") {
				t.Fatalf("error = %v; want the SQLite error kept below the cause and the place", got)
			}
		})
	}
}

func TestReDeriveReportsAFullDiskInsideAChunkAsInsufficientSpace(t *testing.T) {
	ctx := context.Background()
	next := claudecode.OutputVersion + 1
	hub := ingestHub(t)
	for _, id := range []string{"s1", "s2"} {
		mustRegister(t, hub, id, "/"+id+".jsonl")
		mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, claudecode.OutputVersion)}})
	}
	hub.chunking = rederiveChunking{events: 1, sources: 1, bytes: 1 << 50, hold: time.Hour, walCap: defaultReDeriveChunking.walCap}
	var pages int
	if err := hub.Writer().QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)); err != nil {
		t.Fatal(err)
	}
	rowsBefore := tableLines(t, hub, `SELECT id, session_id, text, parser_version FROM events WHERE source_id = 's2' ORDER BY id`)
	growSecondSource := func(e *Event) {
		if e.Text == "note from s2" {
			e.Text += strings.Repeat("x", 1<<16)
		}
	}

	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, growSecondSource)})
	if !errors.Is(err, ErrReDeriveSpace) || !errors.Is(err, ErrReDeriveStopped) ||
		!strings.Contains(err.Error(), "database or disk is full") {
		t.Fatalf("re-derive on a full disk = %v; want the SQLite error wrapped in ErrReDeriveSpace and in ErrReDeriveStopped", err)
	}
	if res.Chunks != 1 || res.Events != 1 {
		t.Fatalf("result = %+v; want the first chunk committed and nothing else", res)
	}
	if got := tableLines(t, hub, `SELECT id, session_id, text, parser_version FROM events WHERE source_id = 's2' ORDER BY id`); !slices.Equal(got, rowsBefore) {
		t.Fatalf("the failed chunk changed its source:\nbefore %v\nafter  %v", rowsBefore, got)
	}
	var check string
	if err := hub.Writer().QueryRow(`PRAGMA quick_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("quick_check = %q, %v; want ok after the failed chunk", check, err)
	}

	if _, err := hub.Writer().Exec(`PRAGMA max_page_count = 1073741823`); err != nil {
		t.Fatal(err)
	}
	again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, growSecondSource)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 1 || again.Chunks != 1 || again.StaleSources != 0 {
		t.Fatalf("rerun on free space = %+v; want the failed source alone and nothing left stale", again)
	}
}
