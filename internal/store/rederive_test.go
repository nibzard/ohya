package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/record"
	"github.com/nibzard/ohya/internal/workspace"
)

func claudeDeriver(version int, mutate func(*Event)) ParserDeriver {
	return ParserDeriver{
		Agent:         "claude-code",
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			res, err := claudecode.Parse([]byte(in.RawJSON+"\n"), in.SourceOffset,
				claudecode.Options{SourceScope: in.SourceID, MaxRecordBytes: int64(len(in.RawJSON))})
			if err != nil {
				return Event{}, err
			}
			if len(res.Records) != 1 {
				return Event{}, fmt.Errorf("record at offset %d re-parsed into %d records", in.SourceOffset, len(res.Records))
			}
			ev := eventFromRecord(res.Records[0])
			ev.ParserVersion = version
			if mutate != nil {
				mutate(&ev)
			}
			return ev, nil
		},
	}
}

func ingestFixtureHub(t *testing.T) (*DB, []Event) {
	t.Helper()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/main-session.jsonl")
	events, err := parseFixture(t, "main-session.jsonl", "s1")
	if err != nil {
		t.Fatalf("fixture parse stopped: %v", err)
	}
	mustIngest(t, hub, Batch{SourceID: "s1", Events: events})
	return hub, events
}

func dumpHub(t *testing.T, hub *DB) string {
	t.Helper()
	var b strings.Builder
	rows, err := hub.Writer().Query(
		`SELECT e.id, e.session_id, e.source_id, e.source_offset, e.time_ms, e.kind, e.role,
		        e.tool_name, e.text, e.ordinal, e.duplicate_of, e.parser_version
		 FROM events e ORDER BY e.id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, offset, pv int64
		var sid, src, kind string
		var timeMS, ordinal, dup any
		var role, tool, text any
		if err := rows.Scan(&id, &sid, &src, &offset, &timeMS, &kind, &role, &tool, &text, &ordinal, &dup, &pv); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "event %d %s %s@%d time=%v kind=%s role=%v tool=%v text=%q ordinal=%v dup=%v pv=%d\n",
			id, sid, src, offset, timeMS, kind, role, tool, text, ordinal, dup, pv)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	srows, err := hub.Writer().Query(
		`SELECT id, event_count, started_at_ms, last_event_at_ms, cwd, branch, repo, model, first_prompt, metadata
		 FROM sessions ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for srows.Next() {
		var id string
		var count int
		var started, last any
		var cwd, branch, repo, model, prompt any
		var metadata string
		if err := srows.Scan(&id, &count, &started, &last, &cwd, &branch, &repo, &model, &prompt, &metadata); err != nil {
			srows.Close()
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "session %s count=%d started=%v last=%v cwd=%v branch=%v repo=%v model=%v prompt=%q md=%s\n",
			id, count, started, last, cwd, branch, repo, model, prompt, metadata)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		t.Fatal(err)
	}

	urows, err := hub.Writer().Query(
		`SELECT session_id, message_id, input_tokens, cache_creation_input_tokens, cache_read_input_tokens, output_tokens
		 FROM session_token_usage ORDER BY session_id, message_id`)
	if err != nil {
		t.Fatal(err)
	}
	for urows.Next() {
		var sid, mid string
		var in, cc, cr, out int64
		if err := urows.Scan(&sid, &mid, &in, &cc, &cr, &out); err != nil {
			urows.Close()
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "usage %s %s %d %d %d %d\n", sid, mid, in, cc, cr, out)
	}
	urows.Close()
	if err := urows.Err(); err != nil {
		t.Fatal(err)
	}

	b.WriteString(ftsDocuments(t, hub))
	return b.String()
}

func ftsDocuments(t *testing.T, hub *DB) string {
	t.Helper()
	if _, err := hub.Writer().Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("FTS integrity-check: %v", err)
	}
	rows, err := hub.Writer().Query(
		`SELECT rowid FROM events_fts WHERE events_fts MATCH 'prime OR fixture OR verify OR token OR nineteen' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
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
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("fts %v\n", ids)
}

func matchCount(t *testing.T, hub *DB, term string) int {
	t.Helper()
	var n int
	if err := hub.Writer().QueryRow(
		`SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, term).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReDeriveIsNoOpWhenCurrent(t *testing.T) {
	hub, events := ingestFixtureHub(t)
	if len(events) == 0 {
		t.Fatal("fixture produced no events")
	}
	before := dumpHub(t, hub)

	res, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 0 || res.Sessions != 0 {
		t.Fatalf("no-op result = %+v, want zero counts", res)
	}
	if after := dumpHub(t, hub); after != before {
		t.Fatalf("no-op changed the hub:\n%s", diffSnip(before, after))
	}
}

func TestReDeriveReproducesRowsAndIsIdempotent(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	before := dumpHub(t, hub)
	cur := claudecode.OutputVersion
	next := cur + 1

	res, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events == 0 || res.Sessions == 0 {
		t.Fatalf("rebuild result = %+v, want work done", res)
	}
	rebuilt := dumpHub(t, hub)
	curTag := fmt.Sprintf("pv=%d", cur)
	nextTag := fmt.Sprintf("pv=%d", next)
	if strings.Count(rebuilt, curTag) != 0 || strings.Count(rebuilt, nextTag) != strings.Count(before, curTag) {
		t.Fatalf("rebuild did not stamp version %d everywhere:\n%s", next, rebuilt)
	}
	if stripVersions(rebuilt) != stripVersions(before) {
		t.Fatalf("rebuild changed derived state beyond the version stamp:\n%s", diffSnip(before, rebuilt))
	}

	res2, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Events != 0 || res2.Sessions != 0 {
		t.Fatalf("second pass = %+v, want zero counts", res2)
	}
	if after := dumpHub(t, hub); after != rebuilt {
		t.Fatalf("second pass changed the hub:\n%s", diffSnip(rebuilt, after))
	}
}

func TestReDeriveRewritesTextSessionsAndFTS(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	ctx := context.Background()

	var eventID int64
	if err := hub.Writer().QueryRow(`SELECT id FROM events WHERE kind = 'user' ORDER BY id LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Annotate(ctx, deviceHex, []AnnotationOp{{
		Op: AnnotationUpsert, EventID: eventID, Namespace: "review", Key: "status", Value: `"ok"`,
	}}); err != nil {
		t.Fatal(err)
	}
	var rawBefore, cursorBefore string
	var cursorBytes int64
	if err := hub.Writer().QueryRow(`SELECT raw_json FROM events WHERE id = ?`, eventID).Scan(&rawBefore); err != nil {
		t.Fatal(err)
	}
	if err := hub.Writer().QueryRow(`SELECT path, cursor_bytes FROM sources WHERE id = 's1'`).Scan(&cursorBefore, &cursorBytes); err != nil {
		t.Fatal(err)
	}

	if matchCount(t, hub, "nineteen") != 0 {
		t.Fatal("precondition: the new term must not exist yet")
	}
	oldPrime := matchCount(t, hub, "prime")

	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		if ev.Text != "" {
			ev.Text = ev.Text + " nineteen"
		}
	})})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events == 0 {
		t.Fatal("rebuild did no work")
	}

	var textRows int
	if err := hub.Writer().QueryRow(
		`SELECT count(*) FROM events WHERE text IS NOT NULL AND length(text) > 0`).Scan(&textRows); err != nil {
		t.Fatal(err)
	}
	if n := matchCount(t, hub, "nineteen"); n != textRows {
		t.Fatalf("MATCH nineteen = %d, want every text-bearing row (%d)", n, textRows)
	}
	if n := matchCount(t, hub, "prime"); n != oldPrime {
		t.Fatalf("MATCH prime = %d after rebuild, want the pre-rebuild %d", n, oldPrime)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("FTS integrity-check after rebuild: %v", err)
	}

	var rawAfter string
	if err := hub.Writer().QueryRow(`SELECT raw_json FROM events WHERE id = ?`, eventID).Scan(&rawAfter); err != nil {
		t.Fatal(err)
	}
	if rawAfter != rawBefore {
		t.Fatal("re-derivation rewrote raw_json")
	}
	var pathAfter string
	var cursorAfter int64
	if err := hub.Writer().QueryRow(`SELECT path, cursor_bytes FROM sources WHERE id = 's1'`).Scan(&pathAfter, &cursorAfter); err != nil {
		t.Fatal(err)
	}
	if pathAfter != cursorBefore || cursorAfter != cursorBytes {
		t.Fatal("re-derivation moved a source cursor")
	}
	var annotation int
	if err := hub.Writer().QueryRow(
		`SELECT count(*) FROM event_annotations a JOIN events e ON e.id = a.event_id
		 WHERE a.event_id = ? AND a.writer_id = ?`, eventID, deviceHex).Scan(&annotation); err != nil || annotation != 1 {
		t.Fatalf("annotation after rebuild = %d, %v; want 1", annotation, err)
	}
}

func TestReDeriveMovesSessions(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	old := SessionID(deviceHex, "claude-code", "00000000-0000-4000-8000-0000000000a1")
	if _, err := hub.ObserveWorkspaces(context.Background(), deviceHex, []workspace.Observation{
		{Path: "/home/dev/fixture-project", Repo: "github.com/org/fixture"},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		ev.NativeID = "thread-renamed"
	})})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events == 0 {
		t.Fatal("rebuild did no work")
	}

	var n int
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM sessions WHERE id = ?`, old).Scan(&n); err != nil || n != 0 {
		t.Fatalf("old session survives = %d, %v; want deleted", n, err)
	}
	row := sessionRowFor(t, hub, SessionID(deviceHex, "claude-code", "thread-renamed"))
	if row.EventCount != 16 || row.FirstPrompt.String != "Find the highest prime below 20." ||
		row.Cwd.String != "/home/dev/fixture-project" || row.Model.String != "fixture-model-v1" {
		t.Fatalf("moved session = %+v", row)
	}
	if row.Repo.String != "github.com/org/fixture" {
		t.Fatalf("repository of the moved session = %q; the renamed session still uses the observed directory", row.Repo.String)
	}
	if got := hubCount(t, hub, `SELECT count(*) FROM workspaces WHERE path = '/home/dev/fixture-project'`); got != 1 {
		t.Fatalf("workspaces rows for the directory of the renamed session = %d, want 1", got)
	}
	if u := tokenTotals(t, hub, SessionID(deviceHex, "claude-code", "thread-renamed")); u.InputTokens != 180 {
		t.Fatalf("moved token totals = %+v", u)
	}
}

func TestReDerivePrunesTheWorkspaceOfADroppedSession(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	for _, src := range []struct{ id, native, cwd string }{
		{"src-w1", "ws-1", "/work/secret"},
		{"src-w2", "ws-2", "/work/shared"},
		{"src-w3", "ws-3", "/work/shared"},
	} {
		mustRegisterAs(t, hub, src.id, deviceHex, "claude-code", "/c/"+src.id+".jsonl")
		raw := fmt.Sprintf(`{"type":"user","cwd":%q,"sessionId":%q,"message":{"role":"user","content":"one record of %s"}}`,
			src.cwd, src.native, src.native)
		event := mkEvent(0, raw)
		event.NativeID, event.Cwd = src.native, src.cwd
		mustIngest(t, hub, Batch{SourceID: src.id, DeviceID: deviceHex, Events: []Event{event}})
	}
	if _, err := hub.ObserveWorkspaces(ctx, deviceHex, []workspace.Observation{
		{Path: "/work/secret", Repo: "github.com/org/secret"},
		{Path: "/work/shared", Repo: "github.com/org/shared"},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		switch ev.NativeID {
		case "ws-1":
			ev.NativeID, ev.Cwd = "ws-1-renamed", "/work/moved"
		case "ws-3":
			ev.NativeID, ev.Cwd = "ws-3-renamed", "/work/moved"
		}
	})}); err != nil {
		t.Fatal(err)
	}

	if got := hubCount(t, hub, `SELECT count(*) FROM sessions WHERE native_id IN ('ws-1', 'ws-3')`); got != 0 {
		t.Fatalf("the sessions that lost all their rows survive the re-derive: %d", got)
	}
	if got := hubCount(t, hub, `SELECT count(*) FROM sessions WHERE native_id IN ('ws-1-renamed', 'ws-2', 'ws-3-renamed')`); got != 3 {
		t.Fatalf("%d of the three rebuilt sessions exist, want 3", got)
	}
	if got := hubCount(t, hub, `SELECT count(*) FROM workspaces WHERE path = '/work/secret'`); got != 0 {
		t.Fatalf("the workspace of the dropped session ws-1 survives the re-derive: %d rows; no session uses the directory now", got)
	}
	if got := hubCount(t, hub, `SELECT count(*) FROM workspaces WHERE path = '/work/shared'`); got != 1 {
		t.Fatalf("workspaces rows for /work/shared = %d, want 1: session ws-2 still uses the directory", got)
	}
}

func rawOrdinal(content string, ordinal int64) string {
	return fmt.Sprintf(`{"type":"user","sessionId":"sess-1","ordinal":%d,"message":{"role":"user","content":%q}}`, ordinal, content)
}

func ordinalDeriver(version int) ParserDeriver {
	inner := claudeDeriver(version, nil)
	return ParserDeriver{
		Agent:         "claude-code",
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			ev, err := inner.Derive(in)
			if err != nil {
				return Event{}, err
			}
			var o struct {
				Ordinal int64 `json:"ordinal"`
			}
			if err := json.Unmarshal([]byte(in.RawJSON), &o); err != nil {
				return Event{}, err
			}
			ev.Ordinal, ev.HasOrdinal = o.Ordinal, true
			return ev, nil
		},
	}
}

func TestReDeriveReassignsDuplicatesInWalkOrder(t *testing.T) {
	hub := ingestHub(t)
	mustRegister(t, hub, "orig", "/orig.jsonl")
	mustRegister(t, hub, "page", "/page.jsonl")

	o1 := ordinalEvent(0, 1, rawOrdinal("replayed text", 1))
	p1 := ordinalEvent(0, 1, o1.RawJSON)
	mustIngest(t, hub, Batch{SourceID: "page", Events: []Event{p1}})
	mustIngest(t, hub, Batch{SourceID: "orig", Events: []Event{o1}})
	pageRow, origRow := eventAt(t, hub, "page", 0), eventAt(t, hub, "orig", 0)
	if pageRow.DuplicateOf.Valid || !origRow.DuplicateOf.Valid || origRow.DuplicateOf.Int64 != pageRow.ID {
		t.Fatalf("precondition: arrival made page %d the original of orig %d", pageRow.ID, origRow.ID)
	}

	if _, err := hub.ReDerive(context.Background(), []ParserDeriver{ordinalDeriver(claudecode.OutputVersion + 1)}); err != nil {
		t.Fatal(err)
	}
	pageRow, origRow = eventAt(t, hub, "page", 0), eventAt(t, hub, "orig", 0)
	if origRow.DuplicateOf.Valid || pageRow.DuplicateOf.Int64 != origRow.ID {
		t.Fatalf("after rebuild: orig = %+v, page = %+v; want orig the original", origRow, pageRow)
	}
	if !origRow.Text.Valid || pageRow.Text.Valid {
		t.Fatalf("text after reassignment: orig = %+v, page = %+v; want text once", origRow, pageRow)
	}
	if n := matchCount(t, hub, "replayed"); n != 1 {
		t.Fatalf("MATCH replayed = %d, want 1", n)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("FTS integrity-check: %v", err)
	}
	row := sessionRowFor(t, hub, SessionID(deviceHex, "claude-code", "sess-1"))
	if row.EventCount != 1 {
		t.Fatalf("event_count = %d, want 1 (the duplicate counts once)", row.EventCount)
	}
}

func TestReDeriveKeepsDistinctRecordsAtOneOrdinal(t *testing.T) {
	hub := ingestHub(t)
	mustRegister(t, hub, "orig", "/orig.jsonl")
	mustRegister(t, hub, "page", "/page.jsonl")
	mustRegister(t, hub, "replay", "/replay.jsonl")

	o2 := ordinalEvent(0, 2, rawOrdinal("aborted end", 2))
	p2 := ordinalEvent(0, 2, rawOrdinal("regenerated answer", 2))
	r2 := ordinalEvent(0, 2, o2.RawJSON)
	mustIngest(t, hub, Batch{SourceID: "page", Events: []Event{p2}})
	mustIngest(t, hub, Batch{SourceID: "orig", Events: []Event{o2}})
	mustIngest(t, hub, Batch{SourceID: "replay", Events: []Event{r2}})

	if _, err := hub.ReDerive(context.Background(), []ParserDeriver{ordinalDeriver(claudecode.OutputVersion + 1)}); err != nil {
		t.Fatal(err)
	}
	oRow, pRow, rRow := eventAt(t, hub, "orig", 0), eventAt(t, hub, "page", 0), eventAt(t, hub, "replay", 0)
	if oRow.DuplicateOf.Valid || pRow.DuplicateOf.Valid || !oRow.Text.Valid || !pRow.Text.Valid {
		t.Fatalf("distinct records at ordinal 2 = orig %+v, page %+v; want two text-bearing originals", oRow, pRow)
	}
	if !rRow.DuplicateOf.Valid || rRow.DuplicateOf.Int64 != oRow.ID || rRow.Text.Valid {
		t.Fatalf("byte-identical replay = %+v; want a text-less duplicate of orig %d", rRow, oRow.ID)
	}
	if n := matchCount(t, hub, "aborted"); n != 1 {
		t.Fatalf("MATCH aborted = %d, want 1", n)
	}
	if n := matchCount(t, hub, "regenerated"); n != 1 {
		t.Fatalf("MATCH regenerated = %d, want 1", n)
	}
	if row := sessionRowFor(t, hub, SessionID(deviceHex, "claude-code", "sess-1")); row.EventCount != 2 {
		t.Fatalf("event_count = %d, want 2 (the duplicate counts once)", row.EventCount)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("FTS integrity-check: %v", err)
	}
}

func TestReDeriveRefusesNewerStoredVersions(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	if _, err := hub.Writer().Exec(`UPDATE events SET parser_version = ?`, claudecode.OutputVersion+2); err != nil {
		t.Fatal(err)
	}
	before := dumpHub(t, hub)

	_, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)})
	if err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("newer-version error = %v, want an upgrade refusal", err)
	}
	if after := dumpHub(t, hub); after != before {
		t.Fatalf("refusal changed the hub:\n%s", diffSnip(before, after))
	}
}

func TestReDeriveRollsBackOnDeriveFailure(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	before := dumpHub(t, hub)

	_, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		if ev.Offset > 0 {
			ev.Text = ""
			ev.NativeID = ""
		}
	})})
	if err == nil {
		t.Fatal("a deriver that drops the native ID must fail the pass")
	}
	if after := dumpHub(t, hub); after != before {
		t.Fatalf("failed pass changed the hub:\n%s", diffSnip(before, after))
	}
}

func TestReDeriveRejectsBadBindings(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	good := claudeDeriver(1, nil)
	fails := func(p []ParserDeriver) {
		t.Helper()
		if _, err := hub.ReDerive(context.Background(), p); err == nil {
			t.Fatalf("binding %v accepted", p)
		}
	}
	fails(nil)
	fails([]ParserDeriver{{Agent: "claude-code", OutputVersion: 1}})
	fails([]ParserDeriver{{Agent: "claude-code", OutputVersion: 0, Derive: good.Derive}})
	fails([]ParserDeriver{{Agent: "Claude Code", OutputVersion: 1, Derive: good.Derive}})
	fails([]ParserDeriver{good, {Agent: "claude-code", OutputVersion: 2, Derive: good.Derive}})
}

func TestReDeriveWalksMoreThanOnePage(t *testing.T) {
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/big.jsonl")
	var events []Event
	off := int64(0)
	for i := range rederiveReadRows*2 + 7 {
		raw := rawUser(fmt.Sprintf("record %d of the long source", i))
		events = append(events, mkEvent(off, raw))
		off += int64(len(raw)) + 1
	}
	mustIngest(t, hub, Batch{SourceID: "s1", Events: events})

	next := claudecode.OutputVersion + 1
	res, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != len(events) {
		t.Fatalf("re-derived %d events, want %d", res.Events, len(events))
	}
	row := sessionRowFor(t, hub, SessionID(deviceHex, "claude-code", "sess-1"))
	if row.EventCount != len(events) {
		t.Fatalf("event_count = %d, want %d", row.EventCount, len(events))
	}
	if n := countEvents(t, hub, fmt.Sprintf(`SELECT count(*) FROM events WHERE parser_version = %d`, next)); n != len(events) {
		t.Fatalf("version-%d rows = %d, want %d", next, n, len(events))
	}
}

func stripVersions(dump string) string {
	return parserVersionRE.ReplaceAllString(dump, "pv=*")
}

var parserVersionRE = regexp.MustCompile(`pv=\d+`)

func diffSnip(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range wl {
		if i >= len(gl) || wl[i] != gl[i] {
			return fmt.Sprintf("line %d:\n  want: %s\n  got:  %s", i, wl[i], gl[i])
		}
	}
	return fmt.Sprintf("got %d extra lines from %q", len(gl)-len(wl), strings.Join(gl[len(wl):], " | "))
}

func TestIngestRejectsMissingParserVersion(t *testing.T) {
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/m.jsonl")
	anon := mkEvent(0, rawUser("no version"))
	anon.ParserVersion = 0
	_, err := hub.Ingest(context.Background(), Batch{SourceID: "s1", DeviceID: deviceHex, Events: []Event{anon}})
	if !errors.Is(err, ErrBatchRejected) {
		t.Fatalf("missing version error = %v", err)
	}
}

func TestReDeriveMatchesIngestionAcrossSources(t *testing.T) {
	hub := ingestHub(t)
	for _, source := range []string{"z", "a"} {
		mustRegister(t, hub, source, "/"+source+".jsonl")
		records, err := parseFixture(t, "main-session.jsonl", source)
		if err != nil {
			t.Fatal(err)
		}
		split := len(records) / 2
		mustIngest(t, hub, Batch{SourceID: source, Events: records[:split]})
		mustIngest(t, hub, Batch{SourceID: source, Events: records[split:]})
	}
	before := dumpHub(t, hub)
	if _, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)}); err != nil {
		t.Fatal(err)
	}
	after := dumpHub(t, hub)
	if stripVersions(before) != stripVersions(after) {
		t.Fatalf("rebuild changed state:\n%s", diffSnip(before, after))
	}
}

func TestReDeriveDropsRequestBlobText(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")

	const previous = claudecode.OutputVersion - 1
	message := mkEvent(0, rawUser("alpha bravo"))
	message.Text = "alpha bravo"
	message.ParserVersion = previous

	toolRaw := `{"type":"assistant","sessionId":"sess-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/catalog.txt"}}]}}`
	toolMsg := Event{
		Offset: message.End, End: message.End + int64(len(toolRaw)) + 1, NativeID: "sess-1",
		Kind: "assistant", Role: "assistant", ToolName: "Read",
		Text:          `Read {"file_path":"/catalog.txt"}`,
		RawJSON:       toolRaw,
		Metadata:      `{"blocks":[{"id":"t1","input":{"file_path":"/catalog.txt"},"name":"Read","type":"tool_use"}],"contentForm":"array"}`,
		ParserVersion: previous,
	}

	userBlobRaw := `{"type":"api-request-blob","sessionId":"sess-1","hash":"` + strings.Repeat("a", 64) +
		`","message":{"role":"user","content":[{"type":"text","text":"alpha bravo"}]}}`
	userBlob := Event{
		Offset: toolMsg.End, End: toolMsg.End + int64(len(userBlobRaw)) + 1, NativeID: "sess-1",
		Kind: "unknown", Role: "user", Text: "alpha bravo", RawJSON: userBlobRaw,
		Metadata:      `{"blocks":[{"type":"text"}],"contentForm":"array","observedType":"api-request-blob"}`,
		ParserVersion: previous,
	}

	toolBlobRaw := `{"type":"api-request-blob","sessionId":"sess-1","hash":"` + strings.Repeat("b", 64) +
		`","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/catalog.txt"}}]}}`
	toolBlob := Event{
		Offset: userBlob.End, End: userBlob.End + int64(len(toolBlobRaw)) + 1, NativeID: "sess-1",
		Kind: "unknown", Role: "assistant", ToolName: "Read",
		Text:          `Read {"file_path":"/catalog.txt"}`,
		RawJSON:       toolBlobRaw,
		Metadata:      `{"blocks":[{"id":"t1","input":{"file_path":"/catalog.txt"},"name":"Read","type":"tool_use"}],"contentForm":"array","observedType":"api-request-blob"}`,
		ParserVersion: previous,
	}

	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{message, toolMsg, userBlob, toolBlob}})
	if n := matchCount(t, hub, "bravo"); n != 2 {
		t.Fatalf("precondition: MATCH bravo = %d, want 2 (the message and its blob copy)", n)
	}
	if n := matchCount(t, hub, "catalog"); n != 2 {
		t.Fatalf("precondition: MATCH catalog = %d, want 2 (the tool_use and its blob copy)", n)
	}

	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 4 {
		t.Fatalf("re-derive walked %d events, want 4", res.Events)
	}

	for _, offset := range []int64{userBlob.Offset, toolBlob.Offset} {
		var kind, metadata string
		var role, toolName, text sql.NullString
		var version int
		if err := hub.Writer().QueryRow(
			`SELECT kind, role, tool_name, text, metadata, parser_version FROM events WHERE source_offset = ?`, offset).
			Scan(&kind, &role, &toolName, &text, &metadata, &version); err != nil {
			t.Fatal(err)
		}
		if kind != "api-request-blob" || role.Valid || toolName.Valid || text.Valid || metadata != "{}" || version != claudecode.OutputVersion {
			t.Fatalf("blob at offset %d after re-derive = (kind=%s role=%v tool=%v text=%v md=%s pv=%d); want api-request-blob with NULL role/tool/text, md={}, pv=%d",
				offset, kind, role, toolName, text, metadata, version, claudecode.OutputVersion)
		}
	}
	if n := matchCount(t, hub, "bravo"); n != 1 {
		t.Fatalf("MATCH bravo = %d after re-derive, want 1 (the message only)", n)
	}
	if n := matchCount(t, hub, "catalog"); n != 1 {
		t.Fatalf("MATCH catalog = %d after re-derive, want 1 (the tool_use only)", n)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after re-derive: %v", err)
	}
}

func TestReDeriveSkipsTextlessRowsInFTSAndSurvivesDeleteReuse(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")
	mustRegister(t, hub, "s2", "/s2.jsonl")

	e1 := mkEvent(0, rawUser("alpha token"))
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{e1}})

	textless := mkEvent(0, `{"type":"cost-state","sessionId":"sess-2"}`)
	textless.NativeID = "sess-2"
	textless.Kind = "cost-state"
	textless.Role = ""
	textless.Text = ""
	textless.Prompt = ""
	mustIngest(t, hub, Batch{SourceID: "s2", Events: []Event{textless}})

	if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)}); err != nil {
		t.Fatal(err)
	}

	var docsizeCount int
	if err := hub.writer.QueryRowContext(ctx, `SELECT count(*) FROM events_fts_docsize`).Scan(&docsizeCount); err != nil {
		t.Fatal(err)
	}
	if docsizeCount != 1 {
		t.Fatalf("events_fts_docsize count = %d, want 1 (textless row must not be indexed)", docsizeCount)
	}

	if _, err := hub.writer.ExecContext(ctx, `DELETE FROM events WHERE source_id = 's2'`); err != nil {
		t.Fatal(err)
	}
	e3 := mkEvent(e1.End, rawUser("beta token reusing rowid"))
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{e3}})

	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after rederive + delete + insert: %v", err)
	}
}

func TestWriterJournalSizeLimitAndReDeriveTruncatesWAL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	var limit int64
	if err := hub.Writer().QueryRowContext(ctx, `PRAGMA journal_size_limit`).Scan(&limit); err != nil {
		t.Fatal(err)
	}
	if limit != walJournalSizeLimit {
		t.Fatalf("journal_size_limit = %d, want %d", limit, walJournalSizeLimit)
	}

	mustRegister(t, hub, "s1", "/s1.jsonl")
	records, err := parseFixture(t, "main-session.jsonl", "s1")
	if err != nil {
		t.Fatal(err)
	}
	mustIngest(t, hub, Batch{SourceID: "s1", Events: records})

	if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dbPath + "-wal")
	if err == nil && info.Size() != 0 {
		t.Fatalf("WAL size after ReDerive = %d, want 0", info.Size())
	}
}

func codexEvent(r codex.Record, version int) Event {
	return Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		Cwd: r.Cwd, GitBranch: r.GitBranch, Repo: r.Repo, Model: r.Model,
		MessageID: r.ResponseID, Prompt: r.Prompt,
		HasOrdinal: r.HasOrdinal, Ordinal: r.Ordinal,
		ParserVersion: version,
	}
}

var cjkIndexTriggers = []string{"event_cjk_fts_delete", "event_cjk_fts_insert"}

func cjkIndexTriggerDefinitions(t *testing.T, hub *DB) map[string]string {
	t.Helper()
	rows, err := hub.Writer().Query(`SELECT name, sql FROM sqlite_master WHERE type = 'trigger' AND name IN (?, ?)`,
		cjkIndexTriggers[0], cjkIndexTriggers[1])
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	definitions := map[string]string{}
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatal(err)
		}
		definitions[name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return definitions
}

func TestReDeriveKeepsTheCJKIndexInStepAndItsTriggersInPlace(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")
	old := mkEvent(0, rawUser("認証処理"))
	old.Text = "認証処理"
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{old}})
	if got := cjkMatch(t, hub, "認証"); !slices.Equal(got, []int64{1}) {
		t.Fatalf("precondition: CJK match = %v, want [1]", got)
	}
	before := cjkIndexTriggerDefinitions(t, hub)
	if len(before) != 2 {
		t.Fatalf("the schema holds %d CJK index triggers; want 2", len(before))
	}

	if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		ev.Text = "更新処理"
	})}); err != nil {
		t.Fatal(err)
	}
	if after := cjkIndexTriggerDefinitions(t, hub); !maps.Equal(after, before) {
		t.Fatalf("the CJK index triggers changed:\nbefore %v\nafter  %v", before, after)
	}
	if got := cjkMatch(t, hub, "認証"); len(got) != 0 {
		t.Fatalf("the removed text still matches: %v", got)
	}
	if got := cjkMatch(t, hub, "更新"); !slices.Equal(got, []int64{1}) {
		t.Fatalf("the rewritten text matches %v, want [1]", got)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after re-derive: %v", err)
	}

	fresh := mkEvent(old.End, rawUser("令牌"))
	fresh.Text = "令牌"
	fresh.NativeID = "sess-2"
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{fresh}})
	if got := cjkMatch(t, hub, "令牌"); !slices.Equal(got, []int64{2}) {
		t.Fatalf("an event that arrives after the pass matches %v, want [2] through the untouched triggers", got)
	}
	if _, err := hub.Writer().Exec(`DELETE FROM events WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if got := cjkMatch(t, hub, "令牌"); len(got) != 0 {
		t.Fatalf("a deleted event stays in the CJK index: %v", got)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM event_cjk`); n != 1 {
		t.Fatalf("event_cjk holds %d rows, want 1", n)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after insert and delete through the untouched triggers: %v", err)
	}
}

type authorizerEvent struct {
	action int
	target string
}

var authorizerActionNames = map[int]string{
	sqlite3.SQLITE_INSERT:         "INSERT",
	sqlite3.SQLITE_DELETE:         "DELETE",
	sqlite3.SQLITE_READ:           "READ",
	sqlite3.SQLITE_CREATE_TRIGGER: "CREATE_TRIGGER",
	sqlite3.SQLITE_DROP_TRIGGER:   "DROP_TRIGGER",
}

func (e authorizerEvent) String() string {
	name, known := authorizerActionNames[e.action]
	if !known {
		name = strconv.Itoa(e.action)
	}
	return name + " " + e.target
}

func authorizerEvents(t *testing.T, hub *DB, run func()) []authorizerEvent {
	t.Helper()
	var events []authorizerEvent
	conn, err := hub.Writer().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, arg1, _, _ string) int {
			events = append(events, authorizerEvent{action: action, target: arg1})
			return sqlite3.SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	run()
	return events
}

func cjkAuthorizerTrace(events []authorizerEvent) string {
	var lines []string
	for _, e := range events {
		if strings.Contains(e.target, "cjk") {
			lines = append(lines, e.String())
		}
	}
	return strings.Join(lines, "\n")
}

func TestReDeriveTouchesTheCJKIndexOnlyForChangedText(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "cjk", "/cjk.jsonl")
	kept := userEvent("sess-cjk", 0, "認証処理", claudecode.OutputVersion)
	changed := userEvent("sess-cjk", kept.End, "古い処理", claudecode.OutputVersion)
	plain := userEvent("sess-cjk", changed.End, "plain text", claudecode.OutputVersion)
	mustIngest(t, hub, Batch{SourceID: "cjk", Events: []Event{kept, changed, plain}})
	definitions := cjkIndexTriggerDefinitions(t, hub)

	var indexWrites []string
	conn, err := hub.Writer().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterUpdateHook(func(action int, _, table string, _ int64) {
			if table == "event_cjk" {
				indexWrites = append(indexWrites, fmt.Sprint(action))
			}
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	events := authorizerEvents(t, hub, func() {
		if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
			if ev.Text == "古い処理" {
				ev.Text = "更新処理"
			}
		})}); err != nil {
			t.Fatal(err)
		}
	})
	trace := cjkAuthorizerTrace(events)
	for _, trigger := range cjkIndexTriggers {
		if slices.Contains(events, authorizerEvent{sqlite3.SQLITE_DROP_TRIGGER, trigger}) ||
			slices.Contains(events, authorizerEvent{sqlite3.SQLITE_CREATE_TRIGGER, trigger}) {
			t.Fatalf("the pass dropped or recreated %s; it must leave the CJK index triggers in place. It saw:\n%s", trigger, trace)
		}
	}
	if after := cjkIndexTriggerDefinitions(t, hub); !maps.Equal(after, definitions) {
		t.Fatalf("the CJK index triggers changed:\nbefore %v\nafter  %v", definitions, after)
	}
	writes := map[authorizerEvent]int{}
	for _, e := range events {
		if e.action == sqlite3.SQLITE_INSERT || e.action == sqlite3.SQLITE_DELETE {
			writes[e]++
		}
	}
	prepared := func(e authorizerEvent, times int) {
		t.Helper()
		if writes[e] != times {
			t.Fatalf("the pass prepared a write on %s %d times, want %d. It saw:\n%s", e, writes[e], times, trace)
		}
	}
	prepared(authorizerEvent{sqlite3.SQLITE_DELETE, "event_cjk"}, 1)
	prepared(authorizerEvent{sqlite3.SQLITE_INSERT, "event_cjk"}, 1)
	prepared(authorizerEvent{sqlite3.SQLITE_INSERT, "events_cjk_fts"}, 2)
	prepared(authorizerEvent{sqlite3.SQLITE_INSERT, "events_fts"}, 2)
	if want := []string{fmt.Sprint(sqlite3.SQLITE_DELETE), fmt.Sprint(sqlite3.SQLITE_INSERT)}; !slices.Equal(indexWrites, want) {
		t.Fatalf("writes to event_cjk = %v, want %v: one delete and one insert for the record whose text changed. The authorizer counts the statements that the pass prepares, so it cannot tell that the pass indexed the unchanged record again", indexWrites, want)
	}

	keptID, changedID := eventIDAt(t, hub, "cjk", 0), eventIDAt(t, hub, "cjk", kept.End)
	if got := cjkMatch(t, hub, "古い"); len(got) != 0 {
		t.Fatalf("the removed text still matches: %v", got)
	}
	if got := cjkMatch(t, hub, "更新"); !slices.Equal(got, []int64{changedID}) {
		t.Fatalf("the rewritten text matches %v, want [%d]", got, changedID)
	}
	if got := cjkMatch(t, hub, "認証"); !slices.Equal(got, []int64{keptID}) {
		t.Fatalf("the unchanged text matches %v, want [%d]", got, keptID)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after re-derive: %v", err)
	}
}

func TestReDeriveRollsBackLeavesTheIndexesConsistent(t *testing.T) {
	ctx := context.Background()
	hub, _ := ingestFixtureHub(t)
	mustRegister(t, hub, "cjk", "/cjk.jsonl")
	old := userEvent("sess-cjk", 0, "認証処理", claudecode.OutputVersion)
	mustIngest(t, hub, Batch{SourceID: "cjk", Events: []Event{old}})
	before := dumpHub(t, hub)
	definitions := cjkIndexTriggerDefinitions(t, hub)

	_, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		ev.Text = "更新処理"
		if ev.Offset > 0 {
			ev.NativeID = ""
		}
	})})
	wantError(t, err, "names no native session ID")
	if after := dumpHub(t, hub); after != before {
		t.Fatalf("a failed pass changed the hub:\n%s", diffSnip(before, after))
	}
	if after := cjkIndexTriggerDefinitions(t, hub); !maps.Equal(after, definitions) {
		t.Fatalf("a failed pass left the CJK index triggers changed:\nbefore %v\nafter  %v", definitions, after)
	}
	if got := cjkMatch(t, hub, "認証"); !slices.Equal(got, []int64{eventIDAt(t, hub, "cjk", 0)}) {
		t.Fatalf("CJK match after the failed pass = %v; want the untouched row", got)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after a failed pass: %v", err)
	}
}

func TestReDeriveSucceedsWhenTheWALCheckpointIsBusy(t *testing.T) {
	ctx := context.Background()
	hub, obs := observedHub(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{mkEvent(0, rawUser("one"))}})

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
	var read int
	if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&read); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = reader.ExecContext(context.Background(), `ROLLBACK`)
	}()

	next := claudecode.OutputVersion + 1
	const checkpointWait = 250 * time.Millisecond
	hub.chunking.pause = 0
	began := time.Now()
	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil || res.Events != 1 {
		t.Fatalf("re-derive with a reader on the WAL = %+v, %v; want one rewritten event and no error", res, err)
	}
	if elapsed := time.Since(began); elapsed >= busyTimeout/2 || elapsed < checkpointWait/2 {
		t.Fatalf("one chunk with one blocked checkpoint took %s; want the checkpoint to wait up to %s for the reader, not the %s busy timeout and not less than half of that wait",
			elapsed, checkpointWait, busyTimeout)
	}
	if got := obs.Counter("sqlite_outcomes", "busy"); got != 1 {
		t.Fatalf("busy SQLite outcomes = %d, want 1 for the checkpoint that a reader blocked", got)
	}
	var timeout int
	if err := hub.Writer().QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != busyTimeoutMs {
		t.Fatalf("writer busy_timeout after the pass = %d ms, want %d", timeout, busyTimeoutMs)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 1 {
		t.Fatalf("version-%d rows = %d, want 1: the pass is committed although the WAL stayed", next, n)
	}
}

func TestReDeriveNamesACheckpointThatAWriterBlocks(t *testing.T) {
	ctx := context.Background()
	hub, events := ingestFixtureHub(t)
	next := claudecode.OutputVersion + 1
	hub.chunking.pause = 300 * time.Millisecond

	other, err := sql.Open("sqlite3", hub.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var hold sync.Once
	holder := make(chan error, 1)
	var notes []string
	res, err := hub.ReDeriveWithProgress(ctx, []ParserDeriver{claudeDeriver(next, nil)}, func(stage string, done, total int) {
		if !strings.HasPrefix(stage, "re-deriving") {
			notes = append(notes, stage)
			return
		}
		if done == 0 {
			return
		}
		hold.Do(func() {
			go func() {
				conn, err := other.Conn(ctx)
				if err != nil {
					holder <- err
					return
				}
				defer conn.Close()
				for {
					if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err == nil {
						break
					}
					time.Sleep(2 * time.Millisecond)
				}
				time.Sleep(900 * time.Millisecond)
				_, err = conn.ExecContext(ctx, `ROLLBACK`)
				holder <- err
			}()
		})
	})
	if err != nil || res.Events != len(events) {
		t.Fatalf("re-derive with a writer on the lock = %+v, %v; want the fixture re-derived and no error", res, err)
	}
	if err := <-holder; err != nil {
		t.Fatalf("the writer that holds the lock: %v", err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "another connection still holds the database, which keeps") ||
		!strings.Contains(notes[0], " of the write-ahead log until a later checkpoint") {
		t.Fatalf("notes = %q; want one note that names the other connection and the size of the log: no reader was open, so the writer blocked the checkpoint", notes)
	}
}

func TestReDeriveReportsAFailedWALCheckpointAfterTheChunkCommits(t *testing.T) {
	ctx := context.Background()
	hub, _ := ingestFixtureHub(t)
	denyOnWriter(t, hub, func(action int, arg1 string) bool {
		return action == sqlite3.SQLITE_PRAGMA && arg1 == "wal_checkpoint"
	})
	next := claudecode.OutputVersion + 1
	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	wantError(t, err, "is committed, but the WAL checkpoint failed")
	if !errors.Is(err, ErrReDeriveStopped) {
		t.Fatalf("error = %v, want ErrReDeriveStopped: the chunk stays committed", err)
	}
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) || errors.Is(err, ErrReDeriveSpace) {
		t.Fatalf("error = %v, %v; want the SQLite error of the refused checkpoint in the chain, and no full disk", err, sqliteErr)
	}
	if res.Events == 0 || res.Chunks != 1 {
		t.Fatalf("result = %+v; want the counts of the committed chunk", res)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != res.Events {
		t.Fatalf("version-%d rows = %d, want %d", next, n, res.Events)
	}
}

func TestReDeriveKeepsTheSQLiteErrorOfAFailedCommit(t *testing.T) {
	ctx := context.Background()
	hub, events := ingestFixtureHub(t)
	chunkPerSource(hub)
	refusals := 1
	conn, err := hub.Writer().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterCommitHook(func() int {
			if refusals == 0 {
				return 0
			}
			refusals--
			return 1
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	next := claudecode.OutputVersion + 1

	res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != sqlite3.ErrConstraint ||
		!strings.Contains(err.Error(), "commit chunk: constraint failed") {
		t.Fatalf("re-derive with a refused commit = %v, %v; want the SQLite error of the commit in the chain", err, sqliteErr)
	}
	if errors.Is(err, ErrReDeriveSpace) || errors.Is(err, ErrReDeriveStopped) || res.Chunks != 0 {
		t.Fatalf("re-derive with a refused commit = %+v, %v; want no committed chunk, so neither ErrReDeriveSpace nor ErrReDeriveStopped", res, err)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version < ?`, next); n != len(events) {
		t.Fatalf("stale rows after the refused commit = %d, want the %d of the fixture", n, len(events))
	}

	again, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(next, nil)})
	if err != nil || again.Events != len(events) || again.StaleSources != 0 {
		t.Fatalf("rerun after the refused commit = %+v, %v; want the fixture re-derived and nothing left stale", again, err)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version < ?`, next); n != 0 {
		t.Fatalf("stale rows after the rerun = %d, want 0", n)
	}
}

func TestReDeriveKeepsOnlyThePromptTextOfEachSession(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")

	const (
		sessions          = 500
		recordBytes       = 32 << 10
		retainedAllowance = 8 << 20
		staleVersion      = 1
	)
	type record struct {
		native string
		prompt bool
	}
	records := map[int64]record{}
	tx, err := hub.Writer().Begin()
	if err != nil {
		t.Fatal(err)
	}
	var offset int64
	for i := range sessions {
		native := fmt.Sprintf("sess-%04d", i)
		if _, err := tx.Exec(`INSERT INTO sessions (id, agent, device_id, native_id) VALUES (?, ?, ?, ?)`,
			SessionID(deviceHex, "claude-code", native), "claude-code", deviceHex, native); err != nil {
			t.Fatal(err)
		}
		for _, prompt := range []bool{false, true} {
			raw := fmt.Sprintf(`{"type":"user","sessionId":%q,"prompt":%t,"pad":"%s"}`,
				native, prompt, strings.Repeat("x", recordBytes))
			records[offset] = record{native: native, prompt: prompt}
			if _, err := tx.Exec(`INSERT INTO events (session_id, source_id, source_offset, kind, raw_json, parser_version)
				VALUES (?, 's1', ?, 'user', ?, ?)`, SessionID(deviceHex, "claude-code", native), offset, raw, staleVersion); err != nil {
				t.Fatal(err)
			}
			offset += int64(len(raw)) + 1
		}
	}
	if _, err := tx.Exec(`UPDATE sources SET cursor_bytes = ? WHERE id = 's1'`, offset); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var first, last runtime.MemStats
	calls := 0
	deriver := ParserDeriver{
		Agent:         "claude-code",
		OutputVersion: claudecode.OutputVersion,
		Derive: func(in DeriveInput) (Event, error) {
			calls++
			if calls == 1 {
				runtime.GC()
				runtime.ReadMemStats(&first)
			}
			if calls == len(records) {
				runtime.GC()
				runtime.ReadMemStats(&last)
			}
			stored := records[in.SourceOffset]
			ev := Event{
				Offset: in.SourceOffset, End: in.SourceOffset + int64(len(in.RawJSON)) + 1,
				NativeID: stored.native, Kind: "user", RawJSON: in.RawJSON,
				ParserVersion: claudecode.OutputVersion,
			}
			if stored.prompt {
				ev.Prompt = "first prompt of " + stored.native
			}
			return ev, nil
		},
	}
	res, err := hub.ReDerive(ctx, []ParserDeriver{deriver})
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != len(records) || res.Sessions != sessions {
		t.Fatalf("re-derive = %+v; want %d events and %d sessions", res, len(records), sessions)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM sessions WHERE first_prompt IS NULL OR first_prompt = ''`); n != 0 {
		t.Fatalf("%d sessions lost their first prompt", n)
	}
	retained := int64(last.HeapAlloc) - int64(first.HeapAlloc)
	t.Logf("live heap at the last record minus at the first: %d bytes; the limit is %d", retained, retainedAllowance)
	if retained >= retainedAllowance {
		t.Fatalf("the pass held %d more bytes at its last record than at its first; want less than %d: a session must keep its prompt text, not its prompt record",
			retained, retainedAllowance)
	}
}

func codexDeriver(version int) ParserDeriver {
	return ParserDeriver{
		Agent:         "codex",
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			res, err := codex.Parse([]byte(in.RawJSON+"\n"), in.SourceOffset,
				codex.Options{SourceScope: in.SourceID, Native: in.FirstNativeID, MaxRecordBytes: int64(len(in.RawJSON))})
			if err != nil {
				return Event{}, err
			}
			if len(res.Records) != 1 {
				return Event{}, fmt.Errorf("record at offset %d re-parsed into %d records", in.SourceOffset, len(res.Records))
			}
			return codexEvent(res.Records[0], version), nil
		},
	}
}

func TestReDeriveFillsCodexPromptFromUserMessageItem(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	const source, thread = "src-codex-item", "00000000-0000-7000-8000-0000000000f1"
	mustRegisterAs(t, hub, source, deviceHex, "codex", "/user-message-item.jsonl")

	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "codex", "user-message-item.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := codex.Parse(data, 0, codex.Options{SourceScope: source})
	if err != nil {
		t.Fatal(err)
	}
	var stored []Event
	for _, r := range res.Records {
		ev := codexEvent(r, codex.OutputVersion-1)
		ev.Prompt = ""
		stored = append(stored, ev)
	}
	mustIngest(t, hub, Batch{SourceID: source, Events: stored})

	storedPrompt := func() sql.NullString {
		t.Helper()
		var p sql.NullString
		if err := hub.Writer().QueryRowContext(ctx,
			`SELECT first_prompt FROM sessions WHERE native_id = ?`, thread).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := storedPrompt(); p.Valid {
		t.Fatalf("stored prompt before the re-derive = %q; the earlier parser output has none", p.String)
	}

	derived, err := hub.ReDerive(ctx, []ParserDeriver{codexDeriver(codex.OutputVersion)})
	if err != nil {
		t.Fatal(err)
	}
	if derived.Events != len(stored) || derived.Sessions != 1 {
		t.Fatalf("ReDerive result = %+v, want %d events and 1 session", derived, len(stored))
	}
	if p := storedPrompt(); !p.Valid || p.String != "Add a Codex section to the README." {
		t.Fatalf("stored prompt after the re-derive = %+v, want the text of the first UserMessage item", p)
	}

	again, err := hub.ReDerive(ctx, []ParserDeriver{codexDeriver(codex.OutputVersion)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Events != 0 || again.Sessions != 0 {
		t.Fatalf("second ReDerive = %+v, want zero counts", again)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
}

func TestReDerivePassesTheFirstNativeIDOnlyPastOffsetZero(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	inner := claudeDeriver(claudecode.OutputVersion+1, nil)
	var fed []string
	var walked []int64
	recording := ParserDeriver{
		Agent:         inner.Agent,
		OutputVersion: inner.OutputVersion,
		Derive: func(in DeriveInput) (Event, error) {
			walked = append(walked, in.SourceOffset)
			fed = append(fed, in.FirstNativeID)
			return inner.Derive(in)
		},
	}
	if _, err := hub.ReDerive(context.Background(), []ParserDeriver{recording}); err != nil {
		t.Fatal(err)
	}

	rows, err := hub.Writer().Query(
		`SELECT e.source_offset, s.native_id FROM events e JOIN sessions s ON s.id = e.session_id
		 WHERE e.source_id = 's1' ORDER BY e.source_offset`)
	if err != nil {
		t.Fatal(err)
	}
	var offsets []int64
	var natives []string
	for rows.Next() {
		var offset int64
		var native string
		if err := rows.Scan(&offset, &native); err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, offset)
		natives = append(natives, native)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(natives) < 2 || !slices.Equal(walked, offsets) {
		t.Fatalf("the deriver saw offsets %v; the source holds %d records at %v", walked, len(natives), offsets)
	}
	want := append([]string{""}, natives[:len(natives)-1]...)
	if !slices.Equal(fed, want) {
		t.Fatalf("FirstNativeID fed to the deriver = %q; want none for the record at offset 0 and the native ID of the record before it for every later record: %q",
			fed, want)
	}
}

func antigravityDeriver(version int) ParserDeriver {
	return ParserDeriver{
		Agent:         antigravity.AgentName,
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			res, err := antigravity.Parse([]byte(in.RawJSON+"\n"), in.SourceOffset,
				antigravity.Options{SourceScope: in.SourceID, SourcePath: in.SourcePath, Native: in.FirstNativeID, MaxRecordBytes: int64(len(in.RawJSON))})
			if err != nil {
				return Event{}, err
			}
			if len(res.Records) != 1 {
				return Event{}, fmt.Errorf("record at offset %d re-parsed into %d records", in.SourceOffset, len(res.Records))
			}
			r := res.Records[0]
			return Event{
				Offset: r.Offset, End: r.End, NativeID: r.Native,
				Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
				RawJSON: r.Raw, Metadata: r.Metadata,
				HasTime: r.HasTime, TimeMS: r.TimeMS,
				Cwd: r.Cwd, Model: r.Model,
				MessageID: r.MessageID, Prompt: r.Prompt,
				ParserVersion: version,
			}, nil
		},
	}
}

const agyConversationID = "11111111-2222-4333-8444-555555555555"

func TestReDeriveRenamesAnAntigravitySyntheticSessionFromTheSourcePath(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	const sourceID = "src-agy"
	const pathWithoutConversation = "/home/dev/exports/conversation.jsonl"
	mustRegisterAs(t, hub, sourceID, deviceHex, antigravity.AgentName, pathWithoutConversation)

	derive := antigravityDeriver(antigravity.OutputVersion).Derive
	var events []Event
	var offset int64
	for _, raw := range []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"fix the auth bug"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-high","content":"Fixed the nil pointer in auth.go."}`,
	} {
		ev, err := derive(DeriveInput{SourceID: sourceID, SourcePath: pathWithoutConversation, SourceOffset: offset, RawJSON: raw})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
		offset = ev.End
	}
	mustIngest(t, hub, Batch{SourceID: sourceID, Events: events})

	synthetic := SessionID(deviceHex, antigravity.AgentName, record.SyntheticNativeIDPrefix+sourceID)
	renamed := SessionID(deviceHex, antigravity.AgentName, agyConversationID)
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, synthetic); n != 2 {
		t.Fatalf("precondition: %d events sit in the synthetic session, want 2", n)
	}

	conversationPath := "/home/dev/.gemini/antigravity-cli/brain/" + agyConversationID + "/.system_generated/logs/transcript_full.jsonl"
	if err := hub.RegisterSource(ctx, sourceID, deviceHex, antigravity.AgentName, conversationPath); err != nil {
		t.Fatalf("follow the move of the source to its conversation path: %v", err)
	}

	res, err := hub.ReDerive(ctx, []ParserDeriver{antigravityDeriver(antigravity.OutputVersion + 1)})
	if err != nil {
		t.Fatalf("ReDerive after the source path gained a conversation ID: %v", err)
	}
	if res.Events != 2 {
		t.Fatalf("ReDerive walked %d events, want 2", res.Events)
	}

	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, synthetic); n != 0 {
		t.Fatalf("%d events still sit in the synthetic session %s", n, synthetic)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM sessions WHERE id = ?`, synthetic); n != 0 {
		t.Fatal("the synthetic session survives without events")
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, renamed); n != 2 {
		t.Fatalf("%d events sit in the conversation session %s, want 2", n, renamed)
	}
	if row := sessionRowFor(t, hub, renamed); row.EventCount != 2 || row.FirstPrompt.String != "fix the auth bug" {
		t.Fatalf("renamed session = %+v, want 2 events and the first prompt", row)
	}
	var firstNative sql.NullString
	if err := hub.Writer().QueryRow(`SELECT first_native_id FROM sources WHERE id = ?`, sourceID).Scan(&firstNative); err != nil ||
		!firstNative.Valid || firstNative.String != agyConversationID {
		t.Fatalf("first_native_id after ReDerive = %+v, %v; want %s", firstNative, err, agyConversationID)
	}
	rows, err := hub.Writer().Query(`SELECT text FROM events WHERE source_id = ? ORDER BY source_offset`, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(texts, "|") != "fix the auth bug|Fixed the nil pointer in auth.go." {
		t.Fatalf("event text after the rename = %q", texts)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after the rename: %v", err)
	}
}

func TestReDerivePurgedReallowedHeaderFirstSourceWithoutFirstNativeID(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegisterAs(t, hub, "src-codex-reallow", deviceHex, "codex", "/c/rollout.jsonl")

	raw0 := `{"type":"session_meta","payload":{"id":"codex-reallow-1"}}`
	e0 := Event{
		Offset: 0, End: int64(len(raw0)) + 1, NativeID: "codex-reallow-1",
		Kind: "session_meta", RawJSON: raw0, Metadata: "{}", HasTime: true, TimeMS: 1000, ParserVersion: 1,
	}
	mustIngest(t, hub, Batch{SourceID: "src-codex-reallow", DeviceID: deviceHex, Events: []Event{e0}})

	if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "codex-reallow-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().ExecContext(ctx,
		`UPDATE purged_sources SET first_native_id = NULL, native_id = NULL WHERE source_id = 'src-codex-reallow'`); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.ReallowSource(ctx, "src-codex-reallow"); err != nil {
		t.Fatal(err)
	}
	var firstBefore sql.NullString
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT first_native_id FROM sources WHERE id = 'src-codex-reallow'`).Scan(&firstBefore); err != nil {
		t.Fatal(err)
	}
	if firstBefore.Valid {
		t.Fatalf("precondition: first_native_id = %q, want NULL", firstBefore.String)
	}

	raw1 := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"resumed codex prompt"}]}}`
	e1 := Event{
		Offset: e0.End, End: e0.End + int64(len(raw1)) + 1, NativeID: "codex-reallow-1",
		Kind: "response_item", Role: "user", Text: "resumed codex prompt", RawJSON: raw1, Metadata: "{}",
		HasTime: true, TimeMS: 2000, ParserVersion: 1,
	}
	mustIngest(t, hub, Batch{SourceID: "src-codex-reallow", DeviceID: deviceHex, Events: []Event{e1}})

	res, err := hub.ReDerive(ctx, []ParserDeriver{codexDeriver(codex.OutputVersion)})
	if err != nil {
		t.Fatalf("ReDerive failed on purged+reallowed source with empty first_native_id: %v", err)
	}
	if res.Events != 1 || res.Sessions != 1 {
		t.Fatalf("ReDerive result = %+v, want 1 event and 1 session", res)
	}

	var firstAfter sql.NullString
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT first_native_id FROM sources WHERE id = 'src-codex-reallow'`).Scan(&firstAfter); err != nil {
		t.Fatal(err)
	}
	if !firstAfter.Valid || firstAfter.String != "codex-reallow-1" {
		t.Fatalf("backfilled first_native_id = %+v, want codex-reallow-1", firstAfter)
	}
	var text string
	var pv int
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT text, parser_version FROM events WHERE source_id = 'src-codex-reallow' AND source_offset = ?`,
		e0.End).Scan(&text, &pv); err != nil {
		t.Fatal(err)
	}
	if text != "resumed codex prompt" || pv != codex.OutputVersion {
		t.Fatalf("re-derived event = (%q, pv=%d), want (%q, pv=%d)", text, pv, "resumed codex prompt", codex.OutputVersion)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
}
