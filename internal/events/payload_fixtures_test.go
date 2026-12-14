package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/pi"
	"github.com/nibzard/ohya/internal/store"
)

type fixtureSourceSpec struct {
	id         string
	agent      string
	sourcePath string
	events     []store.Event
}

func buildOpenCodeFixtureMirror(t *testing.T, dir string) []byte {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range []string{
		`CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL, time_created integer NOT NULL)`,
		`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`,
		`CREATE UNIQUE INDEX session_message_session_seq_idx ON session_message (session_id, seq)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	const baseMS = int64(1763000000000)
	if _, err := db.Exec(
		`INSERT INTO session_v2(id, project_id, directory, time_created) VALUES('ses_oc_1', 'prj_1', '/repo/oc', ?)`,
		baseMS); err != nil {
		t.Fatal(err)
	}
	msgs := []struct {
		seq  int64
		typ  string
		data string
	}{
		{0, "user", `{"time":{"created":1763000001000},"text":"check fixture parity for opencode","files":[]}`},
		{1, "assistant", `{"time":{"created":1763000002000,"completed":1763000003000},"agent":"build","model":{"id":"m1","providerID":"p1"},"content":[{"type":"text","text":"日本語のテスト検索 completed cleanly"}],"finish":"stop"}`},
		{2, "idle", `{"time":{"created":1763000004000},"outcome":"completed"}`},
	}
	for _, m := range msgs {
		if _, err := db.Exec(
			`INSERT INTO session_message(id, session_id, type, seq, time_created, time_updated, data) VALUES(?, 'ses_oc_1', ?, ?, ?, ?, ?)`,
			fmt.Sprintf("msg_oc_%d", m.seq), m.typ, m.seq, baseMS+m.seq*1000+1000, baseMS+m.seq*1000+1000, m.data); err != nil {
			t.Fatal(err)
		}
	}

	mirrorDir := filepath.Join(dir, "mirrors")
	exporter := &opencode.Exporter{DBPath: dbPath, MirrorDir: mirrorDir}
	if _, err := exporter.Sync(context.Background()); err != nil {
		t.Fatalf("opencode export Sync: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(mirrorDir, "ses_oc_1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func loadAllAgentFixtureSources(t *testing.T, workDir string) []fixtureSourceSpec {
	t.Helper()
	const agyPath = "/home/dev/.gemini/antigravity-cli/brain/11111111-2222-4333-8444-555555555555/.system_generated/logs/transcript_full.jsonl"

	fileSpecs := []struct {
		id         string
		agent      string
		fixture    string
		sourcePath string
	}{
		{id: "src-cc-main", agent: claudecode.AgentName, fixture: "../../testdata/claude-code/main-session.jsonl", sourcePath: "/cc/main-session.jsonl"},
		{id: "src-cc-sub", agent: claudecode.AgentName, fixture: "../../testdata/claude-code/subagent-session.jsonl", sourcePath: "/cc/subagent-session.jsonl"},
		{id: "src-cc-req", agent: claudecode.AgentName, fixture: "../../testdata/claude-code/request-log.jsonl", sourcePath: "/cc/request-log.jsonl"},
		{id: "src-cx-main", agent: codex.AgentName, fixture: "../../testdata/codex/main-session.jsonl", sourcePath: "/cx/main-session.jsonl"},
		{id: "src-cx-resumed", agent: codex.AgentName, fixture: "../../testdata/codex/resumed-page.jsonl", sourcePath: "/cx/resumed-page.jsonl"},
		{id: "src-cx-reenum", agent: codex.AgentName, fixture: "../../testdata/codex/reenumerated-page.jsonl", sourcePath: "/cx/reenumerated-page.jsonl"},
		{id: "src-cx-sub", agent: codex.AgentName, fixture: "../../testdata/codex/subagent-session.jsonl", sourcePath: "/cx/subagent-session.jsonl"},
		{id: "src-cx-item", agent: codex.AgentName, fixture: "../../testdata/codex/user-message-item.jsonl", sourcePath: "/cx/user-message-item.jsonl"},
		{id: "src-cx-mcp", agent: codex.AgentName, fixture: "../../testdata/codex/mcp-tool-call.jsonl", sourcePath: "/cx/mcp-tool-call.jsonl"},
		{id: "src-pi-main", agent: pi.AgentName, fixture: "../../testdata/pi/main-session.jsonl", sourcePath: "/pi/main-session.jsonl"},
		{id: "src-pi-anth", agent: pi.AgentName, fixture: "../../testdata/pi/anthropic-session.jsonl", sourcePath: "/pi/anthropic-session.jsonl"},
		{id: "src-pi-err", agent: pi.AgentName, fixture: "../../testdata/pi/error-session.jsonl", sourcePath: "/pi/error-session.jsonl"},
		{id: "src-agy-main", agent: antigravity.AgentName, fixture: "../../testdata/antigravity/main-session.jsonl", sourcePath: agyPath},
	}

	var out []fixtureSourceSpec
	for _, fs := range fileSpecs {
		data, err := os.ReadFile(fs.fixture)
		if err != nil {
			t.Fatalf("read %s: %v", fs.fixture, err)
		}
		parsed, err := Parse(fs.agent, data, 0, Options{SourceScope: fs.id, SourcePath: fs.sourcePath})
		if err != nil {
			t.Fatalf("parse %s (%s): %v", fs.agent, fs.fixture, err)
		}
		if len(parsed.Events) == 0 {
			t.Fatalf("parse %s (%s): produced no events", fs.agent, fs.fixture)
		}
		out = append(out, fixtureSourceSpec{
			id:         fs.id,
			agent:      fs.agent,
			sourcePath: fs.sourcePath,
			events:     parsed.Events,
		})
	}

	ocMirror := buildOpenCodeFixtureMirror(t, workDir)
	ocParsed, err := Parse(opencode.AgentName, ocMirror, 0, Options{SourceScope: "src-oc-main", SourcePath: "/oc/ses_oc_1.jsonl"})
	if err != nil {
		t.Fatalf("parse opencode mirror: %v", err)
	}
	if len(ocParsed.Events) != 4 {
		t.Fatalf("opencode mirror events = %d, want 4", len(ocParsed.Events))
	}
	out = append(out, fixtureSourceSpec{
		id:         "src-oc-main",
		agent:      opencode.AgentName,
		sourcePath: "/oc/ses_oc_1.jsonl",
		events:     ocParsed.Events,
	})
	return out
}

func directEventPayloads(t *testing.T, ctx context.Context, db *sql.DB) []store.EventPayload {
	t.Helper()
	rows, err := db.QueryContext(ctx,
		`SELECT id, session_id, source_id, source_offset, text, raw_json FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []store.EventPayload
	for rows.Next() {
		var p store.EventPayload
		if err := rows.Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func collectRawEvents(t *testing.T, ctx context.Context, hub *store.DB) []store.RawEvent {
	t.Helper()
	var out []store.RawEvent
	if err := hub.ScanRawEvents(ctx, func(e store.RawEvent) {
		out = append(out, e)
	}, nil); err != nil {
		t.Fatalf("ScanRawEvents: %v", err)
	}
	return out
}

func collectPayloads(t *testing.T, ctx context.Context, hub *store.DB) []store.EventPayload {
	t.Helper()
	var out []store.EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p store.EventPayload) error {
		out = append(out, p)
		return nil
	}); err != nil {
		t.Fatalf("ScanEventPayloads: %v", err)
	}
	return out
}

func mutateLastJSONByte(raw string) string {
	b := []byte(raw)
	if len(b) >= 2 && b[len(b)-1] == '}' {
		return raw[:len(raw)-1] + `,"mutated":1}`
	}
	return raw + ` `
}

func copyDBFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPayloadReadersAllAgentFixtures(t *testing.T) {
	ctx := context.Background()
	const deviceID = "0123456789abcdef0123456789abcdef"

	tmp := t.TempDir()
	hubPath := filepath.Join(tmp, "hub.db")
	hub, err := store.Open(ctx, hubPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	specs := loadAllAgentFixtureSources(t, filepath.Join(tmp, "opencode-fixture"))
	firstByAgent := map[string]fixtureSourceSpec{}
	for _, spec := range specs {
		if err := hub.RegisterSource(ctx, spec.id, deviceID, spec.agent, spec.sourcePath); err != nil {
			t.Fatalf("RegisterSource %s: %v", spec.id, err)
		}
		res, err := hub.Ingest(ctx, store.Batch{SourceID: spec.id, DeviceID: deviceID, Events: spec.events})
		if err != nil {
			t.Fatalf("Ingest %s: %v", spec.id, err)
		}
		if res.Inserted != len(spec.events) {
			t.Fatalf("Ingest %s inserted = %d, want %d", spec.id, res.Inserted, len(spec.events))
		}
		if _, seen := firstByAgent[spec.agent]; !seen {
			firstByAgent[spec.agent] = spec
		}
	}
	if len(firstByAgent) != len(Agents) {
		t.Fatalf("loaded %d agents, want %d", len(firstByAgent), len(Agents))
	}

	for _, agent := range Agents {
		spec := firstByAgent[agent]
		retryCount := min(2, len(spec.events))
		retryRes, err := hub.Ingest(ctx, store.Batch{
			SourceID: spec.id,
			DeviceID: deviceID,
			Events:   spec.events[:retryCount],
		})
		if err != nil {
			t.Fatalf("retry %s: %v", agent, err)
		}
		wantCursor := spec.events[len(spec.events)-1].End
		if retryRes.Inserted != 0 || retryRes.Cursor != wantCursor {
			t.Fatalf("retry %s = %+v, want Inserted=0 Cursor=%d", agent, retryRes, wantCursor)
		}

		bad := spec.events[0]
		bad.RawJSON = mutateLastJSONByte(bad.RawJSON)
		bad.End = bad.Offset + int64(len(bad.RawJSON)) + 1
		_, err = hub.Ingest(ctx, store.Batch{
			SourceID: spec.id,
			DeviceID: deviceID,
			Events:   []store.Event{bad},
		})
		if !errors.Is(err, store.ErrBatchRejected) {
			t.Fatalf("conflicting retry %s err = %v, want ErrBatchRejected", agent, err)
		}
	}

	var dupCount int
	var nonNullDupText int
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT count(*), count(text) FROM events WHERE source_id = 'src-cx-resumed' AND duplicate_of IS NOT NULL`).
		Scan(&dupCount, &nonNullDupText); err != nil {
		t.Fatal(err)
	}
	if dupCount < 2 || nonNullDupText != 0 {
		t.Fatalf("resumed-page duplicates = %d (non-null text %d), want >=2 and 0", dupCount, nonNullDupText)
	}
	var reenumOrig int
	var reenumPrompt string
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT count(*), coalesce(max(text), '') FROM events WHERE source_id = 'src-cx-reenum' AND duplicate_of IS NULL`).
		Scan(&reenumOrig, &reenumPrompt); err != nil {
		t.Fatal(err)
	}
	if reenumOrig != len(specs[5].events) || reenumPrompt == "" {
		t.Fatalf("reenumerated originals = (%d, %q)", reenumOrig, reenumPrompt)
	}

	direct := directEventPayloads(t, ctx, hub.Writer())
	raws := collectRawEvents(t, ctx, hub)
	if len(raws) != len(direct) {
		t.Fatalf("ScanRawEvents count = %d, want %d", len(raws), len(direct))
	}
	for i := range direct {
		if raws[i].ID != direct[i].ID || raws[i].SessionID != direct[i].SessionID || raws[i].RawJSON != direct[i].RawJSON {
			t.Fatalf("ScanRawEvents[%d] mismatch", i)
		}
	}

	payloads := collectPayloads(t, ctx, hub)
	if !reflect.DeepEqual(payloads, direct) {
		t.Fatalf("ScanEventPayloads differs from direct SQL")
	}
	for _, want := range direct {
		got, found, err := hub.ReadEventPayload(ctx, want.ID)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadEventPayload(%d) = (%+v, %t, %v), want %+v", want.ID, got, found, err, want)
		}
	}
	if _, found, err := hub.ReadEventPayload(ctx, -1); err != nil || found {
		t.Fatalf("ReadEventPayload(-1) = (%t, %v), want (false, nil)", found, err)
	}

	preDups := map[int64]sql.NullInt64{}
	drows, err := hub.Writer().QueryContext(ctx, `SELECT id, duplicate_of FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for drows.Next() {
		var id int64
		var dup sql.NullInt64
		if err := drows.Scan(&id, &dup); err != nil {
			drows.Close()
			t.Fatal(err)
		}
		preDups[id] = dup
	}
	drows.Close()

	var nextDerivers []store.ParserDeriver
	for _, base := range Derivers() {
		nextVersion := base.OutputVersion + 1
		nextDerivers = append(nextDerivers, store.ParserDeriver{
			Agent:         base.Agent,
			OutputVersion: nextVersion,
			Derive: func(in store.DeriveInput) (store.Event, error) {
				ev, err := base.Derive(in)
				if err != nil {
					return store.Event{}, err
				}
				ev.ParserVersion = nextVersion
				return ev, nil
			},
		})
	}
	reRes, err := hub.ReDerive(ctx, nextDerivers)
	if err != nil {
		t.Fatalf("ReDerive: %v", err)
	}
	if reRes.Events != len(direct) {
		t.Fatalf("ReDerive events = %d, want %d", reRes.Events, len(direct))
	}
	afterRederive := collectPayloads(t, ctx, hub)
	if !reflect.DeepEqual(afterRederive, direct) {
		t.Fatalf("payloads changed after ReDerive")
	}
	for id, wantDup := range preDups {
		var gotDup sql.NullInt64
		if err := hub.Writer().QueryRowContext(ctx, `SELECT duplicate_of FROM events WHERE id = ?`, id).Scan(&gotDup); err != nil {
			t.Fatal(err)
		}
		if gotDup != wantDup {
			t.Fatalf("event %d duplicate_of after ReDerive = %+v, want %+v", id, gotDup, wantDup)
		}
	}

	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
	var ftsHits int
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_fts f JOIN events_settled e ON e.id = f.rowid
		 WHERE events_fts MATCH 'resumed' AND snippet(events_fts, 0, '[', ']', '...', 12) <> ''`).
		Scan(&ftsHits); err != nil {
		t.Fatal(err)
	}
	if ftsHits == 0 {
		t.Fatal("expected settled events_fts hits")
	}
	var cjkHits int
	if err := hub.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid
		 WHERE events_cjk_fts MATCH ?`, store.CJKBigrams("日本語")).
		Scan(&cjkHits); err != nil {
		t.Fatal(err)
	}
	if cjkHits != 1 {
		t.Fatalf("settled CJK hits = %d, want 1", cjkHits)
	}

	backupPath := filepath.Join(tmp, "backup.db")
	if err := store.Backup(ctx, hubPath, backupPath, nil); err != nil {
		t.Fatalf("store.Backup: %v", err)
	}
	backupRawDB, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(backupPath)+"?mode=ro")
	if err != nil {
		t.Fatalf("sql.Open(backup): %v", err)
	}
	defer backupRawDB.Close()
	if got := directEventPayloads(t, ctx, backupRawDB); !reflect.DeepEqual(got, direct) {
		t.Fatalf("backup direct SQL payloads mismatch")
	}

	restoredPath := filepath.Join(tmp, "restored.db")
	copyDBFile(t, backupPath, restoredPath)
	restored, err := store.Open(ctx, restoredPath)
	if err != nil {
		t.Fatalf("store.Open(restored): %v", err)
	}
	defer restored.Close()
	if got := collectPayloads(t, ctx, restored); !reflect.DeepEqual(got, direct) {
		t.Fatalf("restored payloads mismatch")
	}
	if got := collectRawEvents(t, ctx, restored); !reflect.DeepEqual(got, raws) {
		t.Fatalf("restored raw events mismatch")
	}
	if err := restored.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("restored FTSIndexConsistent: %v", err)
	}
	restoredRO, err := store.OpenReadOnly(restoredPath)
	if err != nil {
		t.Fatalf("OpenReadOnly(restored): %v", err)
	}
	defer restoredRO.Close()
	if got := collectPayloads(t, ctx, restoredRO); !reflect.DeepEqual(got, direct) {
		t.Fatalf("restoredRO payloads mismatch")
	}
	if got := collectRawEvents(t, ctx, restoredRO); !reflect.DeepEqual(got, raws) {
		t.Fatalf("restoredRO raw events mismatch")
	}
	if err := restoredRO.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("restoredRO FTSIndexConsistent: %v", err)
	}
	var restoredFTS int
	if err := restored.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_fts MATCH 'resumed'`).
		Scan(&restoredFTS); err != nil || restoredFTS != ftsHits {
		t.Fatalf("restored FTS hits = (%d, %v), want (%d, nil)", restoredFTS, err, ftsHits)
	}
	var restoredCJK int
	if err := restored.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_cjk_fts WHERE events_cjk_fts MATCH ?`, store.CJKBigrams("日本語")).
		Scan(&restoredCJK); err != nil || restoredCJK != 1 {
		t.Fatalf("restored CJK hits = (%d, %v), want (1, nil)", restoredCJK, err)
	}
	if !strings.Contains(specs[len(specs)-1].id, "src-oc") {
		t.Fatal("expected opencode spec")
	}
}
