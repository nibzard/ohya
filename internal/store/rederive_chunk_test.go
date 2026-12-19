package store

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
)

func userEvent(native string, offset int64, text string, version int) Event {
	raw := fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"role":"user","content":%q}}`, native, text)
	return Event{
		Offset: offset, End: offset + int64(len(raw)) + 1,
		NativeID: native, Kind: "user", Role: "user", Text: text, RawJSON: raw,
		ParserVersion: version,
	}
}

func chunkPerSource(hub *DB) {
	hub.chunking = rederiveChunking{events: 1, sources: 1, bytes: 1, hold: time.Hour, pause: 0, walCap: defaultReDeriveChunking.walCap}
}

func eventIDAt(t *testing.T, hub *DB, source string, offset int64) int64 {
	t.Helper()
	var id int64
	if err := hub.Writer().QueryRow(`SELECT id FROM events WHERE source_id = ? AND source_offset = ?`, source, offset).
		Scan(&id); err != nil {
		t.Fatalf("event %s@%d: %v", source, offset, err)
	}
	return id
}

func tableLines(t *testing.T, hub *DB, query string, args ...any) []string {
	t.Helper()
	rows, err := hub.Writer().Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(cols))
		for i, v := range vals {
			if !v.Valid {
				parts[i] = "<nil>"
				continue
			}
			parts[i] = strconv.Quote(v.String)
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func matchIDs(t *testing.T, hub *DB, term string) []int64 {
	t.Helper()
	rows, err := hub.Writer().Query(`SELECT rowid FROM events_fts WHERE events_fts MATCH ? ORDER BY rowid`, term)
	if err != nil {
		t.Fatalf("MATCH %s: %v", term, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func assertDatabaseIntact(t *testing.T, hub *DB) {
	t.Helper()
	var check string
	if err := hub.Writer().QueryRow(`PRAGMA quick_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("quick_check = %q, %v; want ok", check, err)
	}
	if broken := tableLines(t, hub, `PRAGMA foreign_key_check`); len(broken) > 0 {
		t.Fatalf("foreign_key_check returned %d rows, for example %v", len(broken), broken[:min(3, len(broken))])
	}
}

func assertSessionAggregatesMatch(t *testing.T, hub *DB) {
	t.Helper()
	broken := tableLines(t, hub, `SELECT s.id FROM sessions s
		WHERE s.event_count <> (SELECT count(*) FROM events e WHERE e.session_id = s.id AND e.duplicate_of IS NULL)
		   OR NOT EXISTS (SELECT 1 FROM events e WHERE e.session_id = s.id)
		LIMIT 5`)
	if len(broken) > 0 {
		t.Fatalf("session aggregates disagree with their events: %v", broken)
	}
	if err := hub.FTSIndexConsistent(context.Background()); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
}

func TestReDeriveCommitsOneChunkPerSourceAndLeavesCurrentSourcesAlone(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	for _, id := range []string{"s1", "s2", "s3"} {
		mustRegister(t, hub, id, "/"+id+".jsonl")
		mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, cur)}})
	}
	mustRegister(t, hub, "s4", "/s4.jsonl")
	mustIngest(t, hub, Batch{SourceID: "s4", Events: []Event{userEvent("sess-s4", 0, "note from s4", next)}})
	chunkPerSource(hub)
	const currentRows = `SELECT id, session_id, source_offset, text, duplicate_of, parser_version
	 FROM events WHERE source_id = 's4' ORDER BY id`
	currentSession := `SELECT id, event_count, started_at_ms, last_event_at_ms, first_prompt, metadata
	 FROM sessions WHERE native_id = 'sess-s4'`
	keptRows, keptSession := tableLines(t, hub, currentRows), tableLines(t, hub, currentSession)

	var stages []string
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, func(stage string, done, total int) {
		stages = append(stages, fmt.Sprintf("%s %d/%d", stage, done, total))
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 3 || res.Sessions != 3 || res.Chunks != 3 || res.StaleSources != 0 {
		t.Fatalf("re-derive = %+v; want 3 events, 3 sessions and 3 chunks with nothing left stale", res)
	}
	if got := tableLines(t, hub, currentRows); !slices.Equal(got, keptRows) {
		t.Fatalf("a source that is already current changed:\nbefore %v\nafter  %v", keptRows, got)
	}
	if got := tableLines(t, hub, currentSession); !slices.Equal(got, keptSession) {
		t.Fatalf("the session of a current source changed:\nbefore %v\nafter  %v", keptSession, got)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version <> ?`, next); n != 0 {
		t.Fatalf("%d rows are not at version %d", n, next)
	}
	want := []string{
		"re-deriving claude-code events 0/3",
		"re-deriving claude-code events 1/3",
		"re-deriving claude-code events 1/3",
		"re-deriving claude-code events 2/3",
		"re-deriving claude-code events 2/3",
		"re-deriving claude-code events 3/3",
	}
	if !slices.Equal(stages, want) {
		t.Fatalf("progress = %v; want %v", stages, want)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveExpandsAChunkUntilItRewritesWholeSessions(t *testing.T) {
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
	third := ordinalEvent(step.End, 3, rawOrdinal("third step 認証処理", 3))
	third.ParserVersion = next
	mustIngest(t, hub, Batch{SourceID: "m", Events: []Event{step, third}})
	mustIngest(t, hub, Batch{SourceID: "a", Events: []Event{first, replayed}})
	if got := eventAt(t, hub, "a", replayed.Offset); !got.DuplicateOf.Valid {
		t.Fatalf("precondition: arrival must make the row in m the original; got %+v", got)
	}
	chunkPerSource(hub)

	var notes []string
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{ordinalDeriver(next)}, func(stage string, _, _ int) {
		if strings.HasPrefix(stage, "expanding") {
			notes = append(notes, stage)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 2 || res.Sessions != 1 || res.Chunks != 1 {
		t.Fatalf("re-derive = %+v; want the 2 stale events rewritten with the current source of their session in one expanded chunk", res)
	}
	orig, dup := eventAt(t, hub, "a", replayed.Offset), eventAt(t, hub, "m", 0)
	if orig.DuplicateOf.Valid || !orig.Text.Valid || !dup.DuplicateOf.Valid || dup.DuplicateOf.Int64 != orig.ID || dup.Text.Valid {
		t.Fatalf("after the pass: a = %+v, m = %+v; want a the original and m its text-less duplicate", orig, dup)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 4 {
		t.Fatalf("version-%d rows = %d, want all 4", next, n)
	}
	if want := []string{"expanding a chunk with 1 more sources that share its sessions"}; !slices.Equal(notes, want) {
		t.Fatalf("progress notes = %v, want %v", notes, want)
	}
	if row := sessionRowFor(t, hub, SessionID(deviceHex, "claude-code", "sess-1")); row.EventCount != 3 {
		t.Fatalf("event_count = %d, want 3 (the duplicate counts once)", row.EventCount)
	}
	if n := matchCount(t, hub, "replayed"); n != 1 {
		t.Fatalf("MATCH replayed = %d, want 1", n)
	}
	if got := cjkMatch(t, hub, "認証"); !slices.Equal(got, []int64{eventIDAt(t, hub, "m", third.Offset)}) {
		t.Fatalf("CJK match = %v; want only the third step", got)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDerivePacerAdmitsSeedsWithinTheHoldTarget(t *testing.T) {
	p := newReDerivePacer(rederiveChunking{events: 100, sources: 4, bytes: 1 << 20, hold: time.Second})
	seed := staleSource{id: "s", events: 50, bytes: 256 << 10}
	cases := []struct {
		name  string
		soFar rederiveChunkState
		admit bool
	}{
		{"fits the hold", rederiveChunkState{sources: 1, elapsed: 500 * time.Millisecond}, true},
		{"the prediction crosses the hold", rederiveChunkState{sources: 1, elapsed: 960 * time.Millisecond}, false},
		{"the event cap", rederiveChunkState{sources: 1, events: 60}, false},
		{"the byte cap", rederiveChunkState{sources: 1, bytes: 900 << 10}, false},
		{"the source cap", rederiveChunkState{sources: 4}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := p.admit(seed, c.soFar); got != c.admit {
				t.Fatalf("admit = %v, want %v", got, c.admit)
			}
		})
	}

	p.learned(100, 2<<20, 4*time.Second)
	if p.admit(seed, rederiveChunkState{sources: 1, elapsed: 100 * time.Millisecond}) {
		t.Fatal("a seed that the measured 2000 ms/MiB rate places past the hold was admitted")
	}
	if !p.admit(staleSource{id: "t", events: 10, bytes: 32 << 10}, rederiveChunkState{sources: 1, elapsed: 100 * time.Millisecond}) {
		t.Fatal("a small seed that the measured rates place inside the hold was refused")
	}
	slow := p
	slow.learned(0, 0, time.Second)
	slow.learned(10, 1<<20, 0)
	if slow.msPerEvent != p.msPerEvent || slow.msPerMiB != p.msPerMiB {
		t.Fatalf("a chunk without events or time changed the rates to %v and %v", slow.msPerEvent, slow.msPerMiB)
	}
}

func TestReDerivePacesChunksByTheMeasuredWriteTime(t *testing.T) {
	ctx := context.Background()
	next := claudecode.OutputVersion + 1
	slow := func(version int) ParserDeriver {
		inner := claudeDeriver(version, nil)
		return ParserDeriver{
			Agent:         inner.Agent,
			OutputVersion: version,
			Derive: func(in DeriveInput) (Event, error) {
				time.Sleep(2 * time.Millisecond)
				return inner.Derive(in)
			},
		}
	}
	build := func(hold time.Duration) *DB {
		hub := ingestHub(t)
		for _, id := range []string{"s1", "s2", "s3"} {
			mustRegister(t, hub, id, "/"+id+".jsonl")
			var events []Event
			var offset int64
			for i := range 10 {
				ev := userEvent("sess-"+id, offset, fmt.Sprintf("line %d of %s", i, id), next-1)
				events = append(events, ev)
				offset = ev.End
			}
			mustIngest(t, hub, Batch{SourceID: id, Events: events})
		}
		hub.chunking = defaultReDeriveChunking
		hub.chunking.pause = 0
		hub.chunking.hold = hold
		return hub
	}

	roomy, err := build(time.Hour).ReDerive(ctx, []ParserDeriver{slow(next)})
	if err != nil {
		t.Fatal(err)
	}
	if roomy.Chunks != 1 {
		t.Fatalf("a hold of an hour produced %d chunks, want 1", roomy.Chunks)
	}
	tight, err := build(20*time.Millisecond).ReDerive(ctx, []ParserDeriver{slow(next)})
	if err != nil {
		t.Fatal(err)
	}
	if tight.Chunks != 3 || tight.Events != 30 {
		t.Fatalf("a hold of 20 ms produced %+v; want 3 chunks of 30 records that each take longer than the hold", tight)
	}
}

func TestReDeriveLearnsTheCostOfAChunkFromItsChunks(t *testing.T) {
	ctx := context.Background()
	next := claudecode.OutputVersion + 1
	build := func(declared int64, perSource int) *DB {
		hub := ingestHub(t)
		for _, id := range []string{"s1", "s2", "s3", "s4"} {
			mustRegister(t, hub, id, "/"+id+".jsonl")
			var events []Event
			var offset int64
			for i := range perSource {
				ev := userEvent("sess-"+id, offset, fmt.Sprintf("line %d of %s", i, id), next-1)
				events = append(events, ev)
				offset = ev.End
			}
			mustIngest(t, hub, Batch{SourceID: id, Events: events})
			if declared > 0 {
				if _, err := hub.Writer().Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = ?`, declared, id); err != nil {
					t.Fatal(err)
				}
			}
		}
		hub.chunking = defaultReDeriveChunking
		hub.chunking.pause = 0
		return hub
	}
	slow := func(version int) ParserDeriver {
		inner := claudeDeriver(version, nil)
		return ParserDeriver{
			Agent:         inner.Agent,
			OutputVersion: version,
			Derive: func(in DeriveInput) (Event, error) {
				time.Sleep(15 * time.Millisecond)
				return inner.Derive(in)
			},
		}
	}

	t.Run("a cost above the guess keeps a source out", func(t *testing.T) {
		hub := build(0, 10)
		hub.chunking.sources = 2
		hub.chunking.hold = 240 * time.Millisecond
		res, err := hub.ReDerive(ctx, []ParserDeriver{slow(next)})
		if err != nil {
			t.Fatal(err)
		}
		if res.Chunks != 3 || res.Events != 40 {
			t.Fatalf("re-derive = %+v; want 3 chunks: the first takes 2 sources, whose 10 records of 15 ms each teach the pacer to keep the fourth source out of the 240 ms hold", res)
		}
	})

	t.Run("a cost below the guess lets a source in", func(t *testing.T) {
		const declared = 20 << 20
		hub := build(declared, 1)
		hub.chunking.hold = 1500 * time.Millisecond
		res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
		if err != nil {
			t.Fatal(err)
		}
		if res.Chunks != 2 || res.Events != 4 {
			t.Fatalf("re-derive = %+v; want 2 chunks: the guess of 100 ms per MiB keeps the second source out of the first chunk, and the measured cost of that chunk lets the fourth join the third",
				res)
		}
	})
}

func twoSourceHub(t *testing.T) *DB {
	t.Helper()
	hub := ingestHub(t)
	for _, id := range []string{"s1", "s2"} {
		mustRegister(t, hub, id, "/"+id+".jsonl")
		mustIngest(t, hub, Batch{SourceID: id, Events: []Event{
			userEvent("sess-"+id, 0, "first note from "+id, claudecode.OutputVersion),
		}})
	}
	chunkPerSource(hub)
	return hub
}

func whenTheNextChunkStarts(act func() error) (ReDeriveProgress, func() error) {
	const stage = "re-deriving claude-code events"
	armed, previous := true, -1
	var failure error
	report := func(name string, done, _ int) {
		if !armed || name != stage {
			return
		}
		if done == previous {
			armed = false
			failure = act()
		}
		previous = done
	}
	return report, func() error { return failure }
}

type rederiveOutcome struct {
	res ReDeriveResult
	err error
}

type heldFinalScan struct {
	outcome chan rederiveOutcome
	pinned  []*sql.Conn
}

func (h *heldFinalScan) release(t *testing.T) {
	t.Helper()
	for _, conn := range h.pinned {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *heldFinalScan) result(t *testing.T) (ReDeriveResult, error) {
	t.Helper()
	select {
	case out := <-h.outcome:
		return out.res, out.err
	case <-time.After(20 * time.Second):
		t.Fatal("the pass did not return after its final scan was released")
		return ReDeriveResult{}, nil
	}
}

func reDeriveHeldAtTheFinalScan(ctx context.Context, t *testing.T, hub *DB, parsers []ParserDeriver) *heldFinalScan {
	t.Helper()
	pinnedReaders := make(chan []*sql.Conn, 1)
	armed := true
	pinReaders := func(name string, _, _ int) {
		if !armed || name != "re-deriving claude-code events" {
			return
		}
		armed = false
		var pinned []*sql.Conn
		for len(pinned) < readerMaxOpenConns {
			conn, err := hub.readerPool().Conn(ctx)
			if err != nil {
				break
			}
			pinned = append(pinned, conn)
		}
		pinnedReaders <- pinned
	}
	held := &heldFinalScan{outcome: make(chan rederiveOutcome, 1)}
	waitsBefore := hub.readerPool().Stats().WaitCount
	go func() {
		res, err := hub.ReDeriveWithProgress(ctx, parsers, pinReaders)
		held.outcome <- rederiveOutcome{res, err}
	}()

	deadline := time.Now().Add(20 * time.Second)
	for hub.readerPool().Stats().WaitCount == waitsBefore {
		if time.Now().After(deadline) {
			t.Fatal("the pass never waited for a reader connection; every chunk is committed, so it did not reach its final scan")
		}
		time.Sleep(2 * time.Millisecond)
	}
	held.pinned = <-pinnedReaders
	return held
}

func TestReDeriveReportsSourcesThatTurnStaleDuringThePass(t *testing.T) {
	ctx := context.Background()
	hub := twoSourceHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	first := userEvent("sess-s1", 0, "first note from s1", cur)
	arrives := userEvent("sess-s1", first.End, "a late row from a device on the old build", cur)
	report, ingestFailure := whenTheNextChunkStarts(func() error {
		_, err := hub.Ingest(ctx, Batch{SourceID: "s1", DeviceID: deviceHex, Events: []Event{arrives}})
		return err
	})

	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, report)
	if failure := ingestFailure(); failure != nil {
		t.Fatalf("the batch that arrives between the chunks: %v", failure)
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.Chunks != 2 || res.StaleSources != 1 {
		t.Fatalf("re-derive = %+v; want 2 committed chunks and 1 source that turned stale during the pass", res)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 2 {
		t.Fatalf("version-%d rows = %d, want 2; the late row must wait for the rerun", next, n)
	}
	again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 2 || again.Chunks != 1 || again.StaleSources != 0 {
		t.Fatalf("rerun = %+v; want the source with the late row rewritten (2 rows) and nothing left stale", again)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveRefusesRowsAboveItsVersionThatArriveMidPass(t *testing.T) {
	ctx := context.Background()
	hub := twoSourceHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	first := userEvent("sess-s2", 0, "first note from s2", cur)
	newer := userEvent("sess-s2", first.End, "a row from a device on a newer build", next+1)
	report, ingestFailure := whenTheNextChunkStarts(func() error {
		_, err := hub.Ingest(ctx, Batch{SourceID: "s2", DeviceID: deviceHex, Events: []Event{newer}})
		return err
	})

	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, report)
	if failure := ingestFailure(); failure != nil {
		t.Fatalf("the batch that arrives between the chunks: %v", failure)
	}
	if err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("re-derive = %v; want the upgrade refusal", err)
	}
	if !errors.Is(err, ErrReDeriveStopped) || res.Chunks != 1 {
		t.Fatalf("re-derive = %+v, %v; want a stopped pass that keeps its committed chunk", res, err)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ? AND text = ?`, next+1, newer.Text); n != 1 {
		t.Fatalf("rows that keep the newer version and text = %d, want 1", n)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveCountsStaleSourcesAfterAnInterruptDuringTheFinalScan(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := twoSourceHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	first := userEvent("sess-s2", 0, "first note from s2", cur)
	arrives := userEvent("sess-s2", first.End, "a late row from a device on the old build", cur)

	held := reDeriveHeldAtTheFinalScan(ctx, t, hub, []ParserDeriver{claudeDeriver(next, nil)})
	if _, err := hub.Ingest(context.Background(), Batch{SourceID: "s2", DeviceID: deviceHex, Events: []Event{arrives}}); err != nil {
		t.Fatalf("the batch that arrives during the final scan: %v", err)
	}
	cancel()
	held.release(t)
	res, err := held.result(t)
	if err != nil || res.Events != 2 || res.Chunks != 2 || res.StaleSources != 1 {
		t.Fatalf("re-derive = %+v, %v; want the two committed chunks and the count of the source that turned stale, with no error: every chunk was committed when the interrupt arrived", res, err)
	}
	again, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 2 || again.Chunks != 1 || again.StaleSources != 0 {
		t.Fatalf("rerun = %+v; want both rows of the late source rewritten and nothing left stale", again)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveStopsWhenRowsAboveItsVersionArriveBeforeTheFinalScan(t *testing.T) {
	ctx := context.Background()
	hub := twoSourceHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	first := userEvent("sess-s1", 0, "first note from s1", cur)
	newer := userEvent("sess-s1", first.End, "a row from a device on a newer build", next+1)

	held := reDeriveHeldAtTheFinalScan(ctx, t, hub, []ParserDeriver{claudeDeriver(next, nil)})
	if _, err := hub.Ingest(ctx, Batch{SourceID: "s1", DeviceID: deviceHex, Events: []Event{newer}}); err != nil {
		t.Fatalf("the batch that arrives before the final scan: %v", err)
	}
	held.release(t)
	res, err := held.result(t)
	if !errors.Is(err, ErrReDeriveStopped) || !strings.Contains(err.Error(), "upgrade") || res.Chunks != 2 {
		t.Fatalf("re-derive = %+v, %v; want the refusal of the final scan wrapped in ErrReDeriveStopped, because both chunks stay committed", res, err)
	}
	if again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)}); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("rerun = %+v, %v; want the refusal until the hub is upgraded", again, err)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveScansThePlanAgainOnlyAfterACommittedChunk(t *testing.T) {
	ctx := context.Background()
	hub := twoSourceHub(t)
	mustRegister(t, hub, "s3", "/s3.jsonl")
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	mustIngest(t, hub, Batch{SourceID: "s3", Events: []Event{
		userEvent("sess-s3", 0, "first note from s3", next),
	}})
	current, stale := fmt.Sprintf(`UPDATE events SET parser_version = %d WHERE source_id IN ('s1', 's2')`, next),
		fmt.Sprintf(`UPDATE events SET parser_version = %d WHERE source_id = 's3'`, cur)
	armed := true
	report := func(name string, done, _ int) {
		if !armed || name != "re-deriving claude-code events" || done != 0 {
			return
		}
		armed = false
		tx, err := hub.Writer().BeginTx(ctx, nil)
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, current); err != nil {
			t.Errorf("make s1 and s2 current: %v", err)
			return
		}
		if _, err := tx.ExecContext(ctx, stale); err != nil {
			t.Errorf("make s3 stale: %v", err)
			return
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("commit: %v", err)
		}
	}

	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, report)
	if armed {
		t.Fatal("the pass made no progress report, so the test could not change the rows before the first chunk")
	}
	if err != nil || res.Chunks != 0 || res.Events != 0 || res.StaleSources != 0 {
		t.Fatalf("re-derive = %+v, %v; want no committed chunk and no second scan of the plan, so no count of the source that turned stale", res, err)
	}
	again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 1 || again.Chunks != 1 || again.StaleSources != 0 {
		t.Fatalf("rerun = %+v; want the source that turned stale rewritten and nothing left stale", again)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveAbsorbsARowThatArrivesMidPassFromAnotherSource(t *testing.T) {
	ctx := context.Background()
	hub := twoSourceHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	mustRegister(t, hub, "s3", "/s3.jsonl")
	arrives := userEvent("sess-s2", 0, "a late row for the session of the second chunk", cur)
	report, ingestFailure := whenTheNextChunkStarts(func() error {
		_, err := hub.Ingest(ctx, Batch{SourceID: "s3", DeviceID: deviceHex, Events: []Event{arrives}})
		return err
	})

	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, report)
	if failure := ingestFailure(); failure != nil {
		t.Fatalf("the batch that arrives between the chunks: %v", failure)
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 3 || res.Chunks != 2 || res.Expansions != 1 || res.StaleSources != 0 {
		t.Fatalf("re-derive = %+v; want 2 chunks, the second one expanded to take the late source, and nothing left stale", res)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 3 {
		t.Fatalf("version-%d rows = %d, want all 3", next, n)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveWalksEveryStaleAgent(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	mustRegister(t, hub, "c1", "/c1.jsonl")
	mustIngest(t, hub, Batch{SourceID: "c1", Events: []Event{userEvent("sess-c1", 0, "note from claude code", cur)}})

	const source = "src-codex-item"
	mustRegisterAs(t, hub, source, deviceHex, "codex", "/user-message-item.jsonl")
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "codex", "user-message-item.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := codex.Parse(data, 0, codex.Options{SourceScope: source})
	if err != nil {
		t.Fatal(err)
	}
	var stored []Event
	for _, r := range parsed.Records {
		stored = append(stored, codexEvent(r, codex.OutputVersion-1))
	}
	mustIngest(t, hub, Batch{SourceID: source, Events: stored})
	chunkPerSource(hub)

	var stages, counts []string
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil), codexDeriver(codex.OutputVersion)},
		func(stage string, done, total int) {
			if !strings.HasPrefix(stage, "re-deriving") {
				return
			}
			counts = append(counts, fmt.Sprintf("%s %d/%d", stage, done, total))
			if len(stages) == 0 || stages[len(stages)-1] != fmt.Sprintf("%s of %d", stage, total) {
				stages = append(stages, fmt.Sprintf("%s of %d", stage, total))
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	stale := 1 + len(stored)
	if want := []string{
		fmt.Sprintf("re-deriving claude-code events 0/%d", stale),
		fmt.Sprintf("re-deriving claude-code events 1/%d", stale),
		fmt.Sprintf("re-deriving codex events 1/%d", stale),
		fmt.Sprintf("re-deriving codex events %d/%d", stale, stale),
	}; !slices.Equal(counts, want) {
		t.Fatalf("progress = %q; want the count of the second agent to start at the rows of the first", counts)
	}
	if want := []string{
		fmt.Sprintf("re-deriving claude-code events of %d", stale),
		fmt.Sprintf("re-deriving codex events of %d", stale),
	}; !slices.Equal(stages, want) {
		t.Fatalf("stages = %v; want both agents against the %d stale rows of the plan", stages, stale)
	}
	if res.Events != stale || res.Sessions != 2 || res.Chunks != 2 || res.StaleSources != 0 {
		t.Fatalf("re-derive = %+v; want the %d stale rows of both agents and nothing left stale", res, stale)
	}
	const byAgent = `SELECT count(*) FROM events e JOIN sessions s ON s.id = e.session_id WHERE s.agent = ? AND e.parser_version < ?`
	if n := countEvents(t, hub, byAgent, "claude-code", next); n != 0 {
		t.Fatalf("%d claude-code rows are below version %d", n, next)
	}
	if n := countEvents(t, hub, byAgent, "codex", codex.OutputVersion); n != 0 {
		t.Fatalf("%d codex rows are below version %d; the codex pass did not run", n, codex.OutputVersion)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveReadsWideRecordsInPagesBoundedByBytes(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/wide.jsonl")
	cur, next := claudecode.OutputVersion, claudecode.OutputVersion+1
	const records = 18
	var events []Event
	var raws []string
	var offset int64
	for i := range records {
		ev := userEvent("sess-wide", offset, fmt.Sprintf("record %d ", i)+strings.Repeat("wide ", 31_984), cur)
		events = append(events, ev)
		raws = append(raws, ev.RawJSON)
		offset = ev.End
	}
	if wide := len(raws[0]); 6*wide >= rederiveReadBytes || 7*wide < rederiveReadBytes || records >= rederiveReadRows {
		t.Fatalf("precondition: a page of %d-byte records must grow past the %d-byte cap with its 7th record, and %d records must stay below the %d-row cap",
			wide, rederiveReadBytes, records, rederiveReadRows)
	}
	mustIngest(t, hub, Batch{SourceID: "s1", Events: events})

	var seen []int
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, func(ev *Event) { ev.Text = strings.ToUpper(ev.Text) })},
		func(stage string, done, _ int) {
			if stage == "re-deriving claude-code events" {
				seen = append(seen, done)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{0, 7, 14, 18}; !slices.Equal(seen, want) {
		t.Fatalf("progress = %v; want three pages that end where the records cross the byte cap: %v", seen, want)
	}
	if res.Events != records || res.Chunks != 1 {
		t.Fatalf("re-derive = %+v; want the %d records in one chunk", res, records)
	}
	rows := tableLines(t, hub, `SELECT substr(text, 1, 10), length(text), parser_version FROM events WHERE source_id = 's1' ORDER BY source_offset`)
	if len(rows) != records {
		t.Fatalf("%d rows; want %d", len(rows), records)
	}
	for i, row := range rows {
		if want := fmt.Sprintf("%q %q %q", strings.ToUpper(events[i].Text[:10]), strconv.Itoa(len(events[i].Text)), strconv.Itoa(next)); row != want {
			t.Fatalf("row %d = %s; want the uppercased text of record %d at version %d", i, row, i, next)
		}
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDeriveStopsWhenAReaderKeepsTheWriteAheadLogAboveItsCap(t *testing.T) {
	ctx := context.Background()
	next := claudecode.OutputVersion + 1
	inner := claudeDeriver(next, nil)
	swell := ParserDeriver{
		Agent:         inner.Agent,
		OutputVersion: next,
		Derive: func(in DeriveInput) (Event, error) {
			ev, err := inner.Derive(in)
			if err == nil && in.SourceID == "s2" {
				ev.Text = strings.Repeat("wide note ", 1<<18)
			}
			return ev, err
		},
	}
	cases := []struct {
		name   string
		cap    int64
		chunks int
	}{
		{"a cap below the log after the first chunk", 1, 1},
		{"a cap between the first and the second chunk", 512 << 10, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hub := ingestHub(t)
			for _, id := range []string{"s1", "s2", "s3"} {
				mustRegister(t, hub, id, "/"+id+".jsonl")
				mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, next-1)}})
			}
			chunkPerSource(hub)
			hub.chunking.walCap = c.cap
			if _, err := hub.Writer().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
				t.Fatal(err)
			}

			other, err := sql.Open("sqlite3", hub.path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			reader, err := other.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if _, err := reader.ExecContext(ctx, `BEGIN`); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ExecContext(ctx, `SELECT count(*) FROM events`); err != nil {
				t.Fatal(err)
			}

			var notes []string
			res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{swell}, func(stage string, _, _ int) {
				if strings.HasPrefix(stage, "another connection still holds the database") {
					notes = append(notes, stage)
				}
			})
			if !errors.Is(err, ErrReDeriveWALBlocked) || !errors.Is(err, ErrReDeriveStopped) ||
				!strings.Contains(err.Error(), "rerun when that reader is gone") {
				t.Fatalf("re-derive with a reader on the log = %+v, %v; want a stopped pass that names the blocked log", res, err)
			}
			if res.Chunks != c.chunks || res.Events != c.chunks || len(notes) != c.chunks {
				t.Fatalf("re-derive = %+v with notes %v and a log of %s; want %d committed chunks, each followed by a note about the blocked checkpoint",
					res, notes, FormatBytes(walSize(hub.path)), c.chunks)
			}
			if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != c.chunks {
				t.Fatalf("version-%d rows = %d, want the %d rows of the committed chunks", next, n, c.chunks)
			}
			assertSessionAggregatesMatch(t, hub)
			if _, err := reader.ExecContext(ctx, `ROLLBACK`); err != nil {
				t.Fatal(err)
			}

			again, err := hub.ReDerive(ctx, []ParserDeriver{swell})
			if err != nil {
				t.Fatal(err)
			}
			if again.Events != 3-c.chunks || again.Chunks != 3-c.chunks || again.StaleSources != 0 {
				t.Fatalf("rerun after the reader left = %+v; want the remaining %d sources and nothing left stale", again, 3-c.chunks)
			}
			assertSessionAggregatesMatch(t, hub)
		})
	}
}

func holdWriterLock(t *testing.T, database string) (release func()) {
	t.Helper()
	holder, err := sql.Open("sqlite3", database)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(context.Background())
	if err != nil {
		holder.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		holder.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
			conn.Close()
			holder.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func TestReDeriveWaitsForAWriterThatHoldsTheLockLongerThanTheBusyTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("holds the write lock for 7 seconds")
	}
	t.Parallel()
	ctx := context.Background()
	var waits int
	hub, err := Open(ctx, filepath.Join(t.TempDir(), "hub.db"), WaitForLock(func(error) { waits++ }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	next := claudecode.OutputVersion + 1
	for _, id := range []string{"s1", "s2"} {
		mustRegister(t, hub, id, "/"+id+".jsonl")
		mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, next-1)}})
	}
	hub.chunking = rederiveChunking{events: 1, sources: 1, bytes: 1, hold: time.Hour, pause: 0, walCap: defaultReDeriveChunking.walCap}

	var release func()
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, func(stage string, done, _ int) {
		if release == nil && stage == "re-deriving claude-code events" && done == 0 {
			release = holdWriterLock(t, hub.path)
			time.AfterFunc(7*time.Second, release)
		}
	})
	if err != nil {
		t.Fatalf("re-derive under a writer that holds the lock for 7 seconds = %+v, %v; want the pass to wait for the lock", res, err)
	}
	if res.Events != 2 || res.Chunks != 2 || waits == 0 {
		t.Fatalf("re-derive = %+v after %d lock reports; want both chunks committed after at least one report", res, waits)
	}
	assertSessionAggregatesMatch(t, hub)
}

type synthRecord struct {
	SID     string `json:"sid"`
	Text    string `json:"text"`
	Prompt  bool   `json:"prompt"`
	Ordinal *int64 `json:"ordinal"`
	MS      *int64 `json:"ms"`
	In      *int64 `json:"in"`
	Out     *int64 `json:"out"`
	Msg     string `json:"msg"`
	Cwd     string `json:"cwd"`
	Model   string `json:"model"`
	Branch  string `json:"branch"`
}

func synthDeriver(version int, rename func(string) string, retext func(string) string) ParserDeriver {
	return ParserDeriver{
		Agent:         "claude-code",
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			var r synthRecord
			if err := json.Unmarshal([]byte(in.RawJSON), &r); err != nil {
				return Event{}, err
			}
			native, text := r.SID, r.Text
			if rename != nil {
				native = rename(native)
			}
			if retext != nil {
				text = retext(text)
			}
			ev := Event{
				Offset: in.SourceOffset, End: in.SourceOffset + int64(len(in.RawJSON)) + 1,
				NativeID: native, Kind: "user", Role: "user", Text: text, RawJSON: in.RawJSON,
				Metadata: "{}", Cwd: r.Cwd, Model: r.Model, GitBranch: r.Branch,
				ParserVersion: version,
			}
			if r.Prompt {
				ev.Prompt = text
			}
			if r.Ordinal != nil {
				ev.Ordinal, ev.HasOrdinal = *r.Ordinal, true
			}
			if r.MS != nil {
				ev.TimeMS, ev.HasTime = *r.MS, true
			}
			if r.Msg != "" {
				ev.MessageID, ev.HasUsage = r.Msg, true
				ev.Usage = Usage{InputTokens: derefInt(r.In), OutputTokens: derefInt(r.Out)}
			}
			return ev, nil
		},
	}
}

func derefInt(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

const (
	mixStale   = claudecode.OutputVersion
	mixCurrent = claudecode.OutputVersion + 1
)

func mixRename(native string) string {
	if native == "s-m" {
		return "s-m2"
	}
	return native
}

func mixRetext(text string) string {
	switch {
	case strings.Contains(text, "認証"):
		return strings.ReplaceAll(text, "認証", "更新")
	case text != "":
		return text + " nineteen"
	}
	return text
}

func mixPass() []ParserDeriver {
	return []ParserDeriver{synthDeriver(mixCurrent, mixRename, mixRetext)}
}

func mixRaw(native, text, fields string) string {
	return fmt.Sprintf(`{"sid":%q,"text":%q%s}`, native, text, fields)
}

func ingestMixSource(t *testing.T, hub *DB, id string, version int, records ...string) {
	t.Helper()
	var derive Deriver
	if version == mixStale {
		derive = synthDeriver(version, nil, nil).Derive
	} else {
		derive = synthDeriver(version, mixRename, mixRetext).Derive
	}
	mustRegister(t, hub, id, "/"+id+".jsonl")
	var events []Event
	var offset int64
	for _, raw := range records {
		ev, err := derive(DeriveInput{SourceID: id, SourceOffset: offset, RawJSON: raw})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
		offset = ev.End
	}
	mustIngest(t, hub, Batch{SourceID: id, Events: events})
}

func mixedHub(t *testing.T) *DB {
	t.Helper()
	return mixedHubAt(t, filepath.Join(t.TempDir(), "hub.db"))
}

func mixedHubAt(t *testing.T, path string) *DB {
	t.Helper()
	hub, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	threadA := []string{
		mixRaw("s-a", "alpha prompt", `,"prompt":true,"ms":1000,"cwd":"/w/a","model":"mx","branch":"main"`),
		mixRaw("s-a", "beta usage", `,"ms":2000,"in":10,"out":2,"msg":"a-resp"`),
		mixRaw("s-a", "", `,"ms":2500`),
		mixRaw("s-a", "delta 認証処理", `,"ms":3000,"in":7,"out":1,"msg":"a-resp-2"`),
	}
	ingestMixSource(t, hub, "g-new", mixCurrent,
		mixRaw("s-g", "beta", `,"ordinal":2,"ms":200`),
		mixRaw("s-g", "gamma 認証", `,"ordinal":3,"ms":300,"in":3,"out":4,"msg":"g-resp"`))
	ingestMixSource(t, hub, "m-new", mixCurrent,
		mixRaw("s-m2", "already renamed", `,"prompt":true,"ms":700,"cwd":"/w/m2"`),
		mixRaw("s-m2", "renamed usage", `,"ms":800,"in":9,"out":9,"msg":"m-resp"`))
	ingestMixSource(t, hub, "k-only", mixCurrent,
		mixRaw("s-k", "untouched session", `,"prompt":true,"ms":900,"in":1,"out":1,"msg":"k-resp"`))
	ingestMixSource(t, hub, "a-copy", mixStale, threadA...)
	ingestMixSource(t, hub, "a-orig", mixStale, threadA...)
	ingestMixSource(t, hub, "g-old", mixStale,
		mixRaw("s-g", "alpha", `,"ordinal":1,"ms":100,"prompt":true`),
		mixRaw("s-g", "beta", `,"ordinal":2,"ms":200`),
		mixRaw("s-g", "beta", `,"ordinal":2,"ms":200`))
	ingestMixSource(t, hub, "m-old", mixStale,
		mixRaw("s-m", "moved prompt", `,"prompt":true,"ms":500,"cwd":"/w/m","model":"mz"`),
		mixRaw("s-m", "moved body", `,"ms":600,"in":5,"out":5,"msg":"m-resp"`))
	return hub
}

func TestReDeriveMatchesASingleTransactionRebuild(t *testing.T) {
	ctx := context.Background()
	whole := mixedHub(t)
	if err := oracleReDerive(ctx, whole, mixPass()); err != nil {
		t.Fatal(err)
	}
	untouched := SessionID(deviceHex, "claude-code", "s-k")
	eventsQuery := `SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text,
		 metadata, ordinal, duplicate_of, parser_version
		 FROM events WHERE source_id <> 'k-only' ORDER BY id`
	sessionsQuery := `SELECT id, event_count, started_at_ms, last_event_at_ms, cwd, branch, repo, model, first_prompt, metadata
		 FROM sessions WHERE id <> '` + untouched + `' ORDER BY id`
	keptRowsQuery := `SELECT * FROM events WHERE source_id = 'k-only' ORDER BY id`
	keptSessionQuery := `SELECT * FROM sessions WHERE id = '` + untouched + `'`
	keptUsageQuery := `SELECT * FROM session_token_usage WHERE session_id = '` + untouched + `'`

	cases := []struct {
		name       string
		bounds     rederiveChunking
		chunks     int
		events     int
		expansions int
	}{
		{"one source per chunk",
			rederiveChunking{events: 1, sources: 1, bytes: 1, hold: time.Hour, walCap: defaultReDeriveChunking.walCap},
			3, 13, 3},
		{"two sources per chunk",
			rederiveChunking{events: 16, sources: 2, bytes: 1 << 20, hold: time.Hour, walCap: defaultReDeriveChunking.walCap},
			2, 13, 1},
		{"the default bounds", defaultReDeriveChunking, 1, 13, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			chunked := mixedHub(t)
			chunked.chunking = c.bounds
			chunked.chunking.pause = 0
			keptRows := tableLines(t, chunked, keptRowsQuery)
			keptSession := tableLines(t, chunked, keptSessionQuery)
			keptUsage := tableLines(t, chunked, keptUsageQuery)

			res, err := chunked.ReDerive(ctx, mixPass())
			if err != nil {
				t.Fatal(err)
			}
			if res.Chunks != c.chunks || res.Events != c.events || res.Expansions != c.expansions || res.StaleSources != 0 {
				t.Fatalf("chunked re-derive = %+v; want %d chunks, %d events, %d expansions and nothing left stale",
					res, c.chunks, c.events, c.expansions)
			}

			compare := func(what, query string, args ...any) {
				t.Helper()
				got, want := tableLines(t, chunked, query, args...), tableLines(t, whole, query, args...)
				if slices.Equal(got, want) {
					return
				}
				t.Fatalf("the chunked pass and the single-transaction rebuild disagree on %s:\nchunked %v\nwhole   %v", what, got, want)
			}
			compare("events", eventsQuery)
			compare("sessions", sessionsQuery)
			compare("token usage", `SELECT session_id, message_id, input_tokens, cache_creation_input_tokens, cache_read_input_tokens, output_tokens
			 FROM session_token_usage WHERE session_id <> ? ORDER BY session_id, message_id`, untouched)
			for _, term := range []string{"alpha", "beta", "gamma", "delta", "moved", "renamed", "nineteen", "prompt", "usage", "body"} {
				got, want := matchIDs(t, chunked, term), matchIDs(t, whole, term)
				if !slices.Equal(got, want) {
					t.Fatalf("MATCH %s: chunked %v, whole %v", term, got, want)
				}
			}
			for _, word := range []string{"認証", "更新"} {
				got, want := cjkMatch(t, chunked, word), cjkMatch(t, whole, word)
				if !slices.Equal(got, want) {
					t.Fatalf("CJK match %s: chunked %v, whole %v", word, got, want)
				}
			}

			if got := tableLines(t, chunked, keptRowsQuery); !slices.Equal(got, keptRows) {
				t.Fatalf("the current source changed:\nbefore %v\nafter  %v", keptRows, got)
			}
			if got := tableLines(t, chunked, keptSessionQuery); !slices.Equal(got, keptSession) {
				t.Fatalf("the session without a stale source changed:\nbefore %v\nafter  %v", keptSession, got)
			}
			if got := tableLines(t, chunked, keptUsageQuery); !slices.Equal(got, keptUsage) {
				t.Fatalf("the usage of the session without a stale source changed:\nbefore %v\nafter  %v", keptUsage, got)
			}
			assertSessionAggregatesMatch(t, chunked)
		})
	}

	var renamed, emptied int
	if err := whole.Writer().QueryRow(`SELECT count(*) FROM events WHERE session_id = ?`,
		SessionID(deviceHex, "claude-code", "s-m2")).Scan(&renamed); err != nil {
		t.Fatal(err)
	}
	if err := whole.Writer().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`,
		SessionID(deviceHex, "claude-code", "s-m")).Scan(&emptied); err != nil {
		t.Fatal(err)
	}
	if renamed != 4 || emptied != 0 {
		t.Fatalf("the renamed session holds %d rows and the emptied one survives %d times; want 4 and 0", renamed, emptied)
	}
}

func TestReDeriveResumesAfterAnInterruptedPass(t *testing.T) {
	ctx := context.Background()
	reference := mixedHub(t)
	chunkPerSource(reference)
	if _, err := reference.ReDerive(ctx, mixPass()); err != nil {
		t.Fatal(err)
	}
	want := dumpHub(t, reference)

	cases := []struct {
		name       string
		cancelAt   int
		chunks     int
		remaining  int
		chunksLeft int
	}{
		{"inside the first chunk", 2, 0, 13, 3},
		{"inside the second chunk", 6, 1, 5, 2},
		{"inside the expanded third chunk", 11, 2, 2, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hub := mixedHub(t)
			chunkPerSource(hub)
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			calls := 0
			res, err := hub.ReDeriveWithProgress(cctx, mixPass(), func(stage string, _, _ int) {
				if stage != "re-deriving claude-code events" {
					return
				}
				calls++
				if calls == c.cancelAt {
					cancel()
				}
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupted pass = %+v, %v; want context.Canceled", res, err)
			}
			if res.Chunks != c.chunks {
				t.Fatalf("interrupted pass committed %d chunks, want %d", res.Chunks, c.chunks)
			}
			if c.chunks == 0 && errors.Is(err, ErrReDeriveStopped) {
				t.Fatalf("an interrupt before the first commit = %v; want the bare cancel, because nothing is committed to keep", err)
			}
			assertDatabaseIntact(t, hub)
			assertSessionAggregatesMatch(t, hub)

			again, err := hub.ReDerive(ctx, mixPass())
			if err != nil {
				t.Fatal(err)
			}
			if again.Events != c.remaining || again.Chunks != c.chunksLeft || again.StaleSources != 0 {
				t.Fatalf("rerun = %+v; want %d events in %d chunks and nothing left stale", again, c.remaining, c.chunksLeft)
			}
			if got := dumpHub(t, hub); got != want {
				t.Fatalf("the resumed pass differs from one uninterrupted pass:\n%s", diffSnip(want, got))
			}
		})
	}
}

func TestReDeriveSurvivesAProcessKill(t *testing.T) {
	ctx := context.Background()
	reference := mixedHub(t)
	chunkPerSource(reference)
	if _, err := reference.ReDerive(ctx, mixPass()); err != nil {
		t.Fatal(err)
	}
	stopped := []*DB{mixedHub(t), passStoppedAtWalk(t, secondChunkBeginsAtWalk)}

	const (
		parked     = "ready for the kill"
		checkpoint = "the checkpoint begins"
		passed     = "the pass passed the checkpoint"
	)
	cases := []struct {
		name       string
		at         string
		sign       string
		committed  int
		chunksLeft int
		expansions int
	}{
		{name: "inside the first chunk", at: "chunk 1 record 3", sign: parked, chunksLeft: 3, expansions: 3},
		{name: "inside the second chunk", at: "chunk 2 record 3", sign: parked, committed: 1, chunksLeft: 2, expansions: 2},
		{name: "in the commit of the second chunk", at: "commit 2", sign: parked, committed: 1, chunksLeft: 2, expansions: 2},
		{name: "after a commit and before its checkpoint", at: "pause", committed: 1, chunksLeft: 2, expansions: 2},
		{name: "in the checkpoint that a reader blocks", at: "reader", sign: checkpoint, committed: 1, chunksLeft: 2, expansions: 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hub.db")
			seeded := mixedHubAt(t, path)
			if err := seeded.Close(); err != nil {
				t.Fatal(err)
			}
			left := countEvents(t, stopped[c.committed], `SELECT count(*) FROM events WHERE parser_version < ?`, mixCurrent)

			cmd := exec.Command(os.Args[0], "-test.run=^TestReDeriveCrashHelper$", "-test.timeout=2m")
			cmd.Env = append(os.Environ(), "OHYA_REDERIVE_CRASH_DB="+path, "OHYA_REDERIVE_CRASH_AT="+c.at)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waited := false
			t.Cleanup(func() {
				if !waited {
					cmd.Process.Kill()
					cmd.Wait()
				}
			})
			scanner := bufio.NewScanner(out)
			var lines []string
			if c.sign == "" {
				waitForStaleRows(t, path, left)
			} else {
				for scanner.Err() == nil && scanner.Scan() {
					lines = append(lines, scanner.Text())
					if scanner.Text() == c.sign {
						break
					}
				}
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			waited = true
			rest, _ := io.ReadAll(out)
			if c.at == "reader" && strings.Contains(strings.Join(lines, "\n")+string(rest), passed) {
				t.Fatalf("the kill came after the checkpoint that the reader blocks; the parent was too slow to kill inside that checkpoint")
			}
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the helper ended with %v, want the SIGKILL after it stopped at %q. Its output:\n%s%s",
					err, c.at, rest, tailLines(stderr.String(), 5))
			}
			if got := walSize(path); got == 0 {
				t.Fatalf("the log of the killed helper is empty; want the frames that the reopened database recovers from")
			}

			hub, err := Open(ctx, path)
			if err != nil {
				t.Fatalf("open the database after the kill: %v", err)
			}
			t.Cleanup(func() { hub.Close() })
			assertDatabaseIntact(t, hub)
			assertSessionAggregatesMatch(t, hub)
			if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version < ?`, mixCurrent); n != left {
				t.Fatalf("rows left stale after the kill at %q = %d, want %d: the kill must keep every chunk committed before it and no part of the open chunk",
					c.at, n, left)
			}
			assertSameDerivedState(t, hub, stopped[c.committed], fmt.Sprintf("a pass that stopped with %d committed chunks", c.committed))

			chunkPerSource(hub)
			again, err := hub.ReDerive(ctx, mixPass())
			if err != nil {
				t.Fatalf("resume after the kill: %v", err)
			}
			if again.Events != left || again.Chunks != c.chunksLeft || again.Expansions != c.expansions || again.StaleSources != 0 {
				t.Fatalf("rerun after the kill at %q = %+v; want the remaining %d events in %d chunks with %d expansions and nothing left stale",
					c.at, again, left, c.chunksLeft, c.expansions)
			}
			assertSameDerivedState(t, hub, reference, "one uninterrupted pass")
			assertDatabaseIntact(t, hub)
			assertSessionAggregatesMatch(t, hub)
		})
	}
}

func passStoppedAtWalk(t *testing.T, cancelAt int) *DB {
	t.Helper()
	hub := mixedHub(t)
	chunkPerSource(hub)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	if _, err := hub.ReDeriveWithProgress(ctx, mixPass(), func(stage string, _, _ int) {
		if stage != walkingStage {
			return
		}
		calls++
		if calls == cancelAt {
			cancel()
		}
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pass stopped at walk %d = %v; want context.Canceled", cancelAt, err)
	}
	return hub
}

func waitForStaleRows(t *testing.T, path string, want int) {
	t.Helper()
	watcher, err := sql.Open("sqlite3", path+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		if err := watcher.QueryRow(`SELECT count(*) FROM events WHERE parser_version < ?`, mixCurrent).Scan(&n); err != nil {
			t.Fatalf("count the stale rows from another process: %v", err)
		}
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d rows are still stale after 30 seconds, want %d: the helper did not commit its chunk", n, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func assertSameDerivedState(t *testing.T, got, want *DB, wantIs string) {
	t.Helper()
	if g, w := dumpHub(t, got), dumpHub(t, want); g != w {
		t.Fatalf("the database differs from %s in the events and the sessions:\n%s", wantIs, diffSnip(w, g))
	}
	for _, part := range []struct{ name, query string }{
		{"token usage", `SELECT session_id, message_id, input_tokens, cache_creation_input_tokens, cache_read_input_tokens, output_tokens
			 FROM session_token_usage ORDER BY session_id, message_id`},
		{"the full-text index", `SELECT rowid FROM events_fts ORDER BY rowid`},
		{"the CJK index", `SELECT event_id, bigrams FROM event_cjk ORDER BY event_id`},
		{"the CJK full-text index", `SELECT rowid FROM events_cjk_fts ORDER BY rowid`},
	} {
		g, w := tableLines(t, got, part.query), tableLines(t, want, part.query)
		if !slices.Equal(g, w) {
			t.Fatalf("the database differs from %s in %s:\ngot  %v\nwant %v", wantIs, part.name, g, w)
		}
	}
}

func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func TestReDeriveCrashHelper(t *testing.T) {
	at := os.Getenv("OHYA_REDERIVE_CRASH_AT")
	if at == "" {
		t.Skip("helper of TestReDeriveSurvivesAProcessKill")
	}
	ctx := context.Background()
	hub, err := Open(ctx, os.Getenv("OHYA_REDERIVE_CRASH_DB"))
	if err != nil {
		t.Fatal(err)
	}
	chunkPerSource(hub)
	if _, err := hub.Writer().Exec(`PRAGMA cache_size = 8`); err != nil {
		t.Fatal(err)
	}
	stay := func() {
		fmt.Println("ready for the kill")
		for {
			time.Sleep(time.Hour)
		}
	}
	var chunk, record, commit int
	_, scanErr := fmt.Sscanf(at, "chunk %d record %d", &chunk, &record)
	_, commitErr := fmt.Sscanf(at, "commit %d", &commit)
	keepsLog := at == "reader"
	if keepsLog {
		conn, err := hub.readerPool().Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `SELECT count(*) FROM events`); err != nil {
			t.Fatal(err)
		}
	}
	commits, records := 0, 0
	conn, err := hub.Writer().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterCommitHook(func() int {
			commits++
			records = 0
			switch {
			case commitErr == nil && commits == commit:
				stay()
			case at == "pause":
				hub.chunking.pause = time.Hour
			}
			return 0
		})
		if keepsLog {
			raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, arg1, _, _ string) int {
				if action == sqlite3.SQLITE_PRAGMA && arg1 == "wal_checkpoint" && commits == 1 {
					fmt.Println("the checkpoint begins")
				}
				return sqlite3.SQLITE_OK
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	inner := mixPass()[0]
	res, err := hub.ReDerive(ctx, []ParserDeriver{{
		Agent:         inner.Agent,
		OutputVersion: inner.OutputVersion,
		Derive: func(in DeriveInput) (Event, error) {
			records++
			if (scanErr == nil && commits == chunk-1 && records == record) || (keepsLog && commits == 1) {
				if keepsLog {
					fmt.Println("the pass passed the checkpoint")
				}
				stay()
			}
			return inner.Derive(in)
		},
	}})
	fmt.Printf("the pass ended with %+v, %v before it stopped at %q\n", res, err, at)
}

func movedRowHub(t *testing.T) *DB {
	t.Helper()
	hub := ingestHub(t)
	ingestMixSource(t, hub, "a", mixStale,
		mixRaw("s-m2", "first", `,"ms":100`),
		mixRaw("s-m2", "second", `,"ms":200`),
		mixRaw("s-m2", "third", `,"ms":300`))
	ingestMixSource(t, hub, "m", mixStale,
		mixRaw("s-m", "moved prompt", `,"prompt":true,"ms":500,"cwd":"/w/m","model":"mz"`))
	return hub
}

const walkingStage = "re-deriving claude-code events"

const secondChunkBeginsAtWalk = 6

func TestReDeriveCountsEachStaleRowOnce(t *testing.T) {
	ctx := context.Background()
	hub := movedRowHub(t)
	chunkPerSource(hub)

	var seen []int
	res, err := hub.ReDeriveWithProgress(ctx, mixPass(), func(stage string, done, _ int) {
		if stage == walkingStage {
			seen = append(seen, done)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 4 || res.Chunks != 2 || res.Expansions != 1 || res.StaleSources != 0 {
		t.Fatalf("re-derive = %+v; want the 4 stale rows in 2 chunks around 1 expansion and nothing left stale", res)
	}
	if want := []int{0, 3, 3, 4, 3, 3, 4}; !slices.Equal(seen, want) {
		t.Fatalf("progress = %v; want %v: the expanded chunk rewrites the 3 current rows of source a without counting them again", seen, want)
	}
	assertSessionAggregatesMatch(t, hub)
}

func TestReDerivePausesAfterEachCommitAndEachRollback(t *testing.T) {
	ctx := context.Background()
	hub := movedRowHub(t)
	const pause = 100 * time.Millisecond
	hub.chunking = rederiveChunking{events: 1, sources: 1, bytes: 1, hold: time.Hour, pause: pause, walCap: defaultReDeriveChunking.walCap}

	type report struct {
		stage string
		done  int
		at    time.Time
	}
	var log []report
	_, err := hub.ReDeriveWithProgress(ctx, mixPass(), func(stage string, done, _ int) {
		log = append(log, report{stage: stage, done: done, at: time.Now()})
	})
	if err != nil {
		t.Fatal(err)
	}
	var expanded int
	for expanded < len(log) && !strings.HasPrefix(log[expanded].stage, "expanding") {
		expanded++
	}
	if len(log) != 8 || expanded != 4 || log[2].done != 3 || log[3].done != 4 || log[5].done != 3 {
		t.Fatalf("progress = %+v; want a committed chunk, a rolled-back chunk, its expansion note and the expanded chunk", log)
	}
	if gaps := []time.Duration{log[2].at.Sub(log[1].at), log[5].at.Sub(log[4].at)}; gaps[0] < pause || gaps[1] < pause {
		t.Fatalf("the pass waited %v between the last report of a chunk and the next chunk; want at least %v after the commit and after the rollback", gaps, pause)
	}
}

func TestReDeriveStopsWhenAnExpansionCannotGrow(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	next := claudecode.OutputVersion + 1
	mustRegister(t, hub, "a", "/a.jsonl")
	mustRegister(t, hub, "b", "/b.jsonl")
	kept := userEvent("sess-1", 0, "kept by another agent", next)
	mustIngest(t, hub, Batch{SourceID: "b", Events: []Event{kept}})
	mustIngest(t, hub, Batch{SourceID: "a", Events: []Event{userEvent("sess-1", 0, "stale row", next-1)}})
	if _, err := hub.Writer().Exec(`UPDATE sources SET agent = 'codex' WHERE id = 'b'`); err != nil {
		t.Fatal(err)
	}
	chunkPerSource(hub)
	const rows = `SELECT id, session_id, source_id, text, duplicate_of, parser_version FROM events ORDER BY id`
	before := tableLines(t, hub, rows)

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	notes := 0
	res, err := hub.ReDeriveWithProgress(cctx, []ParserDeriver{claudeDeriver(next, nil)}, func(stage string, _, _ int) {
		if strings.HasPrefix(stage, "expanding") {
			if notes++; notes > 3 {
				cancel()
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "sessions hold rows from sources [b], which the chunk cannot absorb") {
		t.Fatalf("re-derive = %v; want the refusal of an expansion that adds no source", err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrReDeriveStopped) || res.Chunks != 0 {
		t.Fatalf("re-derive = %+v, %v; want the pass to stop with that error before its first chunk", res, err)
	}
	if got := tableLines(t, hub, rows); !slices.Equal(got, before) {
		t.Fatalf("the refused pass changed the rows:\nbefore %v\nafter  %v", before, got)
	}
}

func TestReDeriveRefillsARowInPlaceWhenItsKeysStay(t *testing.T) {
	hub := ingestHub(t)
	opcodes := func(query string, literals ...string) []string {
		t.Helper()
		for _, literal := range literals {
			query = strings.Replace(query, "?", literal, 1)
		}
		rows, err := hub.Writer().Query(`EXPLAIN ` + query)
		if err != nil {
			t.Fatalf("explain %s: %v", query, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var addr, p1, p2, p3, p5 int
			var opcode string
			var p4, comment any
			if err := rows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment); err != nil {
				t.Fatalf("explain %s: %v", query, err)
			}
			out = append(out, opcode)
		}
		return out
	}
	refill := opcodes(rederiveRewriteQuery, "0", "'user'", "'user'", "'tool'", "'text'", "'{}'", "1", "5", "1")
	move := opcodes(rederiveMoveQuery, "'claude-code:dev:sess'", "0", "'user'", "'user'", "'tool'", "'text'", "'{}'", "1", "NULL", "5", "1")
	if slices.Contains(refill, "Delete") {
		t.Fatalf("the refill of a row with unchanged keys deletes the stored row first; setting a foreign-key column of events makes SQLite rewrite every page of the row and journal the statement:\n%v", refill)
	}
	if !slices.Contains(move, "Delete") {
		t.Fatalf("moving a row to another session or replay original no longer deletes the stored row first; SQLite changed its update plan, so re-measure the rewrite cost:\n%v", move)
	}
}

func TestReDeriveMovesOnlyTheRowsWhoseKeysChange(t *testing.T) {
	ctx := context.Background()
	probe := func(hub *DB) func() int {
		t.Helper()
		for _, q := range []string{
			`CREATE TABLE moved_rows (event_id INTEGER)`,
			`CREATE TRIGGER moved_rows_probe AFTER UPDATE OF session_id, duplicate_of ON events
			 BEGIN INSERT INTO moved_rows(event_id) VALUES (OLD.id); END`,
		} {
			if _, err := hub.Writer().Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		return func() int { return countEvents(t, hub, `SELECT count(*) FROM moved_rows`) }
	}

	t.Run("rows that keep their session and replay original", func(t *testing.T) {
		next := claudecode.OutputVersion + 1
		hub := twoSourceHub(t)
		moved := probe(hub)
		if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)}); err != nil {
			t.Fatal(err)
		}
		if n := moved(); n != 0 {
			t.Fatalf("%d rows with unchanged keys ran the statement that sets session_id and duplicate_of; want the refill of the derived columns only", n)
		}
	})

	t.Run("a row that moves to another session", func(t *testing.T) {
		hub := movedRowHub(t)
		chunkPerSource(hub)
		moved := probe(hub)
		if _, err := hub.ReDerive(ctx, mixPass()); err != nil {
			t.Fatal(err)
		}
		if n := moved(); n != 1 {
			t.Fatalf("rows that ran the statement that sets session_id and duplicate_of = %d; want 1 for the record that moves to its own session", n)
		}
	})
}

func holdReaderLock(t *testing.T, database string) (release func()) {
	t.Helper()
	holder, err := sql.Open("sqlite3", database)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(context.Background())
	if err != nil {
		holder.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN`); err != nil {
		conn.Close()
		holder.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `SELECT count(*) FROM events`); err != nil {
		conn.Close()
		holder.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
			conn.Close()
			holder.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func useRollbackJournal(t *testing.T, hub *DB) (restore func()) {
	t.Helper()
	if err := hub.readers.Close(); err != nil {
		t.Fatal(err)
	}
	hub.readers = nil
	var mode string
	if err := hub.Writer().QueryRow(`PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("journal_mode = %q, %v; want delete, the mode where a reader blocks a commit", mode, err)
	}
	return func() {
		t.Helper()
		if err := hub.Writer().QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal_mode = %q, %v; want wal", mode, err)
		}
		readers, err := openReaderPool(hub.path)
		if err != nil {
			t.Fatal(err)
		}
		hub.readers = readers
	}
}

func joiningRowHub(t *testing.T) *DB {
	t.Helper()
	hub := ingestHub(t)
	ingestMixSource(t, hub, "a", mixStale,
		mixRaw("s-m", "moved prompt", `,"prompt":true,"ms":500,"cwd":"/w/m","model":"mz"`))
	ingestMixSource(t, hub, "z", mixStale,
		mixRaw("s-m2", "first", `,"ms":100`),
		mixRaw("s-m2", "second", `,"ms":200`),
		mixRaw("s-m2", "third", `,"ms":300`))
	return hub
}

func TestReDeriveRestartsAChunkAfterABusyCommit(t *testing.T) {
	ctx := context.Background()
	next := claudecode.OutputVersion + 1
	cases := []struct {
		name      string
		build     func(*testing.T) *DB
		parser    ParserDeriver
		blockedAt int
		blocked   int
	}{
		{name: "a seeded chunk with one stale source", build: twoSourceHub, parser: claudeDeriver(next, nil), blockedAt: 0, blocked: 1},
		{name: "a seeded chunk that an expanded chunk revisits", build: movedRowHub, parser: mixPass()[0], blockedAt: 0, blocked: 3},
		{name: "an expanded chunk", build: joiningRowHub, parser: mixPass()[0], blockedAt: 1, blocked: 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var walks []string
			beforeWalk := func(int) {}
			counting := c.parser
			counting.Derive = func(in DeriveInput) (Event, error) {
				beforeWalk(len(walks))
				walks = append(walks, in.SourceID)
				return c.parser.Derive(in)
			}
			reference := c.build(t)
			chunkPerSource(reference)
			want, err := reference.ReDerive(ctx, []ParserDeriver{counting})
			if err != nil {
				t.Fatal(err)
			}
			once := slices.Clone(walks)
			walks = nil

			hub := c.build(t)
			chunkPerSource(hub)
			restore := useRollbackJournal(t, hub)
			if _, err := hub.Writer().Exec(`PRAGMA busy_timeout = 50`); err != nil {
				t.Fatal(err)
			}
			release := holdReaderLock(t, hub.path)
			beforeWalk = func(walked int) {
				if walked == c.blockedAt+c.blocked {
					release()
				}
			}
			res, err := hub.ReDerive(ctx, []ParserDeriver{counting})
			release()
			if err != nil {
				t.Fatalf("re-derive after a commit that a reader blocked = %+v, %v", res, err)
			}
			repeated := append(slices.Clone(once[:c.blockedAt+c.blocked]), once[c.blockedAt:]...)
			if !slices.Equal(walks, repeated) {
				t.Fatalf("the pass walked %v; want %v, the uninterrupted pass with the blocked chunk walked once more", walks, repeated)
			}
			if res != want {
				t.Fatalf("re-derive = %+v; want %+v, the result of one uninterrupted pass", res, want)
			}
			restore()
			assertSameDerivedState(t, hub, reference, "one uninterrupted pass")
			assertDatabaseIntact(t, hub)
			assertSessionAggregatesMatch(t, hub)
		})
	}
}
