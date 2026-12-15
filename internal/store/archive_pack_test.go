package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
)

func testArchiveDeriver(version int) ParserDeriver {
	inner := claudeDeriver(version, nil)
	return ParserDeriver{
		Agent:         "claude-code",
		OutputVersion: version,
		Derive: func(in DeriveInput) (Event, error) {
			ev, err := inner.Derive(in)
			if err != nil {
				return Event{}, err
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal([]byte(in.RawJSON), &obj); err != nil {
				return Event{}, err
			}
			if rawOrd, ok := obj["ordinal"]; ok {
				var ord int64
				if err := json.Unmarshal(rawOrd, &ord); err != nil {
					return Event{}, err
				}
				ev.HasOrdinal, ev.Ordinal = true, ord
			}
			return ev, nil
		},
	}
}

func mustDeriveTestEvent(t *testing.T, p ParserDeriver, sourceID string, offset int64, raw string) Event {
	t.Helper()
	ev, err := p.Derive(DeriveInput{
		Agent:        p.Agent,
		SourceID:     sourceID,
		SourceOffset: offset,
		RawJSON:      raw,
	})
	if err != nil {
		t.Fatalf("derive %s@%d: %v", sourceID, offset, err)
	}
	return ev
}

func collectAllPayloads(t *testing.T, ctx context.Context, db *DB) []EventPayload {
	t.Helper()
	var out []EventPayload
	if err := db.ScanEventPayloads(ctx, func(p EventPayload) error {
		out = append(out, p)
		return nil
	}); err != nil {
		t.Fatalf("ScanEventPayloads: %v", err)
	}
	return out
}

func TestPackArchiveEndToEndAndTailRetention(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/pack-1.jsonl")
	mustRegister(t, hub, "src-2", "/tmp/pack-2.jsonl")

	s1e1Raw := rawOrdinal(strings.Repeat("alpha ", 80), 1)
	s1e2Raw := `{"type":"system","sessionId":"sess-1","ordinal":2,"subtype":"empty"}`
	s1e3Raw := rawUser("日本語テスト検索")
	s1e4Raw := rawUser(strings.Repeat("wide ", 400))
	s1e5Raw := rawUser("active tail event")

	var s1Events []Event
	offset := int64(0)
	for _, raw := range []string{s1e1Raw, s1e2Raw, s1e3Raw, s1e4Raw, s1e5Raw} {
		ev := mustDeriveTestEvent(t, d, "src-1", offset, raw)
		offset = ev.End
		s1Events = append(s1Events, ev)
	}
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: s1Events})

	s2e1Raw := s1e1Raw
	s2e2Raw := rawUser("second session second event")
	s2e3Raw := rawUser("second session tail")
	var s2Events []Event
	offset = 0
	for _, raw := range []string{s2e1Raw, s2e2Raw, s2e3Raw} {
		ev := mustDeriveTestEvent(t, d, "src-2", offset, raw)
		offset = ev.End
		s2Events = append(s2Events, ev)
	}
	mustIngest(t, hub, Batch{SourceID: "src-2", Events: s2Events})

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	before := collectAllPayloads(t, ctx, hub)

	res, err := hub.PackArchive(ctx, ArchivePackOptions{TargetBlockBytes: 1024, KeepTailEvents: 1})
	if err != nil {
		t.Fatalf("PackArchive: %v", err)
	}
	if res.BlocksPublished < 3 || res.EventsPacked != 6 || res.CompressedBytes >= res.UncompressedBytes {
		t.Fatalf("unexpected PackArchive result: %+v", res)
	}

	var liveCount, packedCount int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NULL`).Scan(&liveCount); err != nil {
		t.Fatal(err)
	}
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NOT NULL`).Scan(&packedCount); err != nil {
		t.Fatal(err)
	}
	if liveCount != 2 || packedCount != 6 {
		t.Fatalf("live=%d packed=%d, want 2 live tails and 6 packed", liveCount, packedCount)
	}

	after := collectAllPayloads(t, ctx, hub)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("ScanEventPayloads mismatch after PackArchive")
	}
	for _, want := range before {
		got, found, err := hub.ReadEventPayload(ctx, want.ID)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadEventPayload(%d) = (%+v, %t, %v), want %+v", want.ID, got, found, err, want)
		}
	}

	var rawEvents []RawEvent
	if err := hub.ScanRawEvents(ctx, func(e RawEvent) { rawEvents = append(rawEvents, e) }, nil); err != nil {
		t.Fatal(err)
	}
	if len(rawEvents) != len(before) {
		t.Fatalf("ScanRawEvents count = %d, want %d", len(rawEvents), len(before))
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after PackArchive: %v", err)
	}

	res2, err := hub.PackArchive(ctx, ArchivePackOptions{TargetBlockBytes: 4096, KeepTailEvents: 0})
	if err != nil {
		t.Fatalf("second PackArchive: %v", err)
	}
	if res2.EventsPacked != 2 {
		t.Fatalf("second PackArchive packed %d, want 2 tails", res2.EventsPacked)
	}
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NULL`).Scan(&liveCount); err != nil {
		t.Fatal(err)
	}
	if liveCount != 0 {
		t.Fatalf("remaining live events = %d, want 0", liveCount)
	}
	if !reflect.DeepEqual(collectAllPayloads(t, ctx, hub), before) {
		t.Fatal("ScanEventPayloads mismatch after packing tails")
	}
}

func TestPackArchiveDiscardsStaleCandidateOnConcurrentPurge(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-purge", "/tmp/pack-purge.jsonl")
	raw := `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"to be purged concurrently"}}`
	ev := mustDeriveTestEvent(t, d, "src-purge", 0, raw)
	mustIngest(t, hub, Batch{SourceID: "src-purge", Events: []Event{ev}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	triggered := false
	hub.beforePackCommit = func(packCandidate) {
		if triggered {
			return
		}
		triggered = true
		if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "sess-purge"}); err != nil {
			t.Fatalf("concurrent ApplyPurge: %v", err)
		}
	}

	res, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil {
		t.Fatalf("PackArchive: %v", err)
	}
	if !triggered || res.BlocksPublished != 0 || res.Discarded != 1 {
		t.Fatalf("res = %+v (triggered=%t), want 0 published and 1 discarded", res, triggered)
	}
	var recCount, blkCount int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE source_id = 'src-purge'`).Scan(&recCount); err != nil {
		t.Fatal(err)
	}
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_blocks`).Scan(&blkCount); err != nil {
		t.Fatal(err)
	}
	if recCount != 0 || blkCount != 0 {
		t.Fatalf("rec=%d blk=%d after purge, want 0/0", recCount, blkCount)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPackArchiveDiscardsStaleCandidateOnConcurrentRederive(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d1 := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/pack-rederive.jsonl")
	ev := mustDeriveTestEvent(t, d1, "src-1", 0, rawUser("version 1 text"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{ev}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	d2 := testArchiveDeriver(claudecode.OutputVersion + 1)
	triggered := false
	hub.beforePackCommit = func(packCandidate) {
		if triggered {
			return
		}
		triggered = true
		if _, err := hub.ReDerive(ctx, []ParserDeriver{d2}); err != nil {
			t.Fatalf("concurrent ReDerive: %v", err)
		}
	}

	res, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil {
		t.Fatalf("PackArchive: %v", err)
	}
	if !triggered || res.BlocksPublished != 0 || res.Discarded != 1 {
		t.Fatalf("res = %+v (triggered=%t), want 0 published and 1 discarded", res, triggered)
	}
	var liveCount, parserVer int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*), min(parser_version) FROM event_records WHERE block_id IS NULL`).Scan(&liveCount, &parserVer); err != nil {
		t.Fatal(err)
	}
	if liveCount != 1 || parserVer != d2.OutputVersion {
		t.Fatalf("live=%d parserVer=%d, want 1 and %d", liveCount, parserVer, d2.OutputVersion)
	}

	hub.beforePackCommit = nil
	res2, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || res2.BlocksPublished != 1 || res2.EventsPacked != 1 {
		t.Fatalf("follow-up PackArchive = (%+v, %v), want 1 block", res2, err)
	}
}

func TestPackArchiveDisableAndResumeLeavesBlocksReadable(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/toggle.jsonl")
	e1 := mustDeriveTestEvent(t, d, "src-1", 0, rawUser("first packed phrase"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	res1, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || res1.BlocksPublished != 1 {
		t.Fatalf("initial PackArchive = (%+v, %v)", res1, err)
	}

	hub.SetPackingEnabled(false)
	if hub.PackingEnabled() {
		t.Fatal("PackingEnabled() should be false")
	}

	e2 := mustDeriveTestEvent(t, d, "src-1", e1.End, rawUser("second live phrase"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e2}})

	resDisabled, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || resDisabled != (ArchivePackResult{}) {
		t.Fatalf("disabled PackArchive = (%+v, %v), want zero result", resDisabled, err)
	}

	got := collectAllPayloads(t, ctx, hub)
	if len(got) != 2 {
		t.Fatalf("payload count = %d, want 2", len(got))
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatal(err)
	}

	hub.SetPackingEnabled(true)
	resResume, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || resResume.BlocksPublished != 1 || resResume.EventsPacked != 1 {
		t.Fatalf("resumed PackArchive = (%+v, %v)", resResume, err)
	}
}

func TestArchiveWALSnapshotSurvivesRederiveAndGC(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d1 := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/wal-snap.jsonl")
	e1 := mustDeriveTestEvent(t, d1, "src-1", 0, rawUser("snapshot alpha"))
	e2 := mustDeriveTestEvent(t, d1, "src-1", e1.End, rawUser("snapshot beta"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1, e2}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	if res, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0}); err != nil || res.BlocksPublished != 1 {
		t.Fatalf("PackArchive = (%+v, %v)", res, err)
	}

	snapTx, err := hub.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer snapTx.Rollback()
	var snapCount int
	if err := snapTx.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&snapCount); err != nil || snapCount != 2 {
		t.Fatalf("snapshot pin = (%d, %v)", snapCount, err)
	}

	d2 := testArchiveDeriver(claudecode.OutputVersion + 1)
	if _, err := hub.ReDerive(ctx, []ParserDeriver{d2}); err != nil {
		t.Fatalf("ReDerive while snapshot open: %v", err)
	}
	if _, err := hub.GCArchiveBlocks(ctx); err != nil {
		t.Fatalf("GCArchiveBlocks while snapshot open: %v", err)
	}
	var writerBlocks int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_blocks`).Scan(&writerBlocks); err != nil || writerBlocks != 0 {
		t.Fatalf("writer event_blocks = (%d, %v), want 0", writerBlocks, err)
	}

	var snapBlocks int
	if err := snapTx.QueryRowContext(ctx, `SELECT count(*) FROM event_blocks`).Scan(&snapBlocks); err != nil || snapBlocks != 1 {
		t.Fatalf("snapshot event_blocks = (%d, %v), want 1", snapBlocks, err)
	}
	rows, err := snapTx.QueryContext(ctx, `SELECT id, text, raw_json FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seen int
	for rows.Next() {
		var id int64
		var text, raw string
		if err := rows.Scan(&id, &text, &raw); err != nil {
			t.Fatalf("reading packed snapshot row after GC failed: %v", err)
		}
		seen++
	}
	if err := rows.Err(); err != nil || seen != 2 {
		t.Fatalf("snapshot rows = (%d, %v), want 2", seen, err)
	}
}

func TestArchiveCorruptBlockFailsClosed(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/corrupt-1.jsonl")
	mustRegister(t, hub, "src-2", "/tmp/corrupt-2.jsonl")

	e1 := mustDeriveTestEvent(t, d, "src-1", 0, rawUser("block one payload"))
	e2 := mustDeriveTestEvent(t, d, "src-2", 0, rawUser("block two payload"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1}})
	mustIngest(t, hub, Batch{SourceID: "src-2", Events: []Event{e2}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	res, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || res.BlocksPublished != 2 {
		t.Fatalf("PackArchive = (%+v, %v)", res, err)
	}

	if _, err := hub.Writer().ExecContext(ctx, `UPDATE event_blocks SET payload = X'deadbeef' WHERE source_id = 'src-1'`); err != nil {
		t.Fatal(err)
	}
	invalidateArchiveCache()

	if _, _, err := hub.ReadEventPayload(ctx, 1); err == nil || !strings.Contains(err.Error(), ErrArchiveBlockCorrupt.Error()) {
		t.Fatalf("ReadEventPayload corrupt payload err = %v, want ErrArchiveBlockCorrupt", err)
	}
	if p2, found, err := hub.ReadEventPayload(ctx, 2); err != nil || !found || p2.RawJSON != e2.RawJSON {
		t.Fatalf("healthy block 2 read = (%+v, %t, %v)", p2, found, err)
	}

	if _, err := hub.Writer().ExecContext(ctx, `UPDATE event_blocks SET sha256 = zeroblob(32) WHERE source_id = 'src-2'`); err != nil {
		t.Fatal(err)
	}
	invalidateArchiveCache()
	if _, _, err := hub.ReadEventPayload(ctx, 2); err == nil || !strings.Contains(err.Error(), ErrArchiveBlockCorrupt.Error()) {
		t.Fatalf("ReadEventPayload corrupt sha256 err = %v, want ErrArchiveBlockCorrupt", err)
	}
	if err := hub.ScanEventPayloads(ctx, func(EventPayload) error { return nil }); err == nil || !strings.Contains(err.Error(), ErrArchiveBlockCorrupt.Error()) {
		t.Fatalf("ScanEventPayloads corrupt block err = %v, want ErrArchiveBlockCorrupt", err)
	}
}

func TestUnpackArchiveToLivePreservesCommitsAndPurges(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-1", "/tmp/unpack-1.jsonl")
	mustRegister(t, hub, "src-purge", "/tmp/unpack-purge.jsonl")

	e1 := mustDeriveTestEvent(t, d, "src-1", 0, rawUser("packed keep one"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1}})

	pRaw := `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"purged while packed"}}`
	mustIngest(t, hub, Batch{
		SourceID: "src-purge",
		Events:   []Event{mustDeriveTestEvent(t, d, "src-purge", 0, pRaw)},
	})

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0}); err != nil {
		t.Fatal(err)
	}

	e2 := mustDeriveTestEvent(t, d, "src-1", e1.End, rawUser("newer live commit"))
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e2}})
	if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "sess-purge"}); err != nil {
		t.Fatal(err)
	}

	want := collectAllPayloads(t, ctx, hub)
	unpacked, reclaimed, err := hub.UnpackArchiveToLive(ctx)
	if err != nil {
		t.Fatalf("UnpackArchiveToLive: %v", err)
	}
	if unpacked != 1 || reclaimed != 1 || hub.PackingEnabled() {
		t.Fatalf("UnpackArchiveToLive = (%d, %d, enabled=%t), want (1, 1, false)", unpacked, reclaimed, hub.PackingEnabled())
	}
	var packedLeft, blkLeft int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NOT NULL`).Scan(&packedLeft); err != nil {
		t.Fatal(err)
	}
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_blocks`).Scan(&blkLeft); err != nil {
		t.Fatal(err)
	}
	if packedLeft != 0 || blkLeft != 0 {
		t.Fatalf("after unpack: packedLeft=%d blkLeft=%d", packedLeft, blkLeft)
	}
	if got := collectAllPayloads(t, ctx, hub); !reflect.DeepEqual(got, want) {
		t.Fatal("payloads changed after UnpackArchiveToLive")
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPackArchiveConcurrentIngestAndReads(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	d := testArchiveDeriver(claudecode.OutputVersion)

	mustRegister(t, hub, "src-a", "/tmp/conc-a.jsonl")
	mustRegister(t, hub, "src-b", "/tmp/conc-b.jsonl")

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	ingestSource := func(srcID, sessID string, batches int) error {
		offset := int64(0)
		for b := range batches {
			var evs []Event
			for j := range 5 {
				raw := fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"role":"user","content":"msg %d-%d"}}`, sessID, b, j)
				ev := mustDeriveTestEvent(t, d, srcID, offset, raw)
				offset = ev.End
				evs = append(evs, ev)
			}
			if _, err := hub.Ingest(ctx, Batch{SourceID: srcID, DeviceID: deviceHex, Events: evs}); err != nil {
				return err
			}
		}
		return nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, 4)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := ingestSource("src-a", "sess-a", 12); err != nil {
			errs <- fmt.Errorf("ingest src-a: %w", err)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := ingestSource("src-b", "sess-b", 12); err != nil {
			errs <- fmt.Errorf("ingest src-b: %w", err)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 8 {
			if _, err := hub.PackArchive(ctx, ArchivePackOptions{TargetBlockBytes: 512, KeepTailEvents: 1}); err != nil {
				errs <- fmt.Errorf("pack: %w", err)
				return
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 8 {
			if err := hub.ScanEventPayloads(ctx, func(EventPayload) error { return nil }); err != nil {
				errs <- fmt.Errorf("scan: %w", err)
				return
			}
		}
	}()

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	got := collectAllPayloads(t, ctx, hub)
	if len(got) != 120 {
		t.Fatalf("total events = %d, want 120", len(got))
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPackArchiveDiscardsAlreadyPackedCandidate(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "src", "/tmp/pack.jsonl")
	mustIngest(t, hub, Batch{SourceID: "src", Events: []Event{mkEvent(0, rawUser("one"))}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	opts := ArchivePackOptions{MaxBlocks: 1}
	hub.beforePackCommit = func(packCandidate) {
		hub.beforePackCommit = nil
		result, err := hub.PackArchive(ctx, opts)
		if err != nil || result.BlocksPublished != 1 {
			t.Fatalf("first pack: %+v, %v", result, err)
		}
	}
	result, err := hub.PackArchive(ctx, opts)
	if err != nil || result.Discarded != 1 || result.BlocksPublished != 0 {
		t.Fatalf("stale pack: %+v, %v", result, err)
	}
}

func TestArchivePackAndRebuildKeepOversizedSingleRecordLive(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "src.db")
	dstPath := filepath.Join(tmp, "rebuild.db")

	hub, err := Open(ctx, srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	mustRegister(t, hub, "src-1", "/tmp/oversized.jsonl")

	d := testArchiveDeriver(claudecode.OutputVersion)
	bigText := strings.Repeat("x", 33<<20)
	r1 := rawUser("before oversized record")
	r2 := fmt.Sprintf(`{"type":"user","sessionId":"sess-1","message":{"role":"user","content":%q}}`, bigText)
	r3 := rawUser("after oversized record")

	var events []Event
	offset := int64(0)
	for _, raw := range []string{r1, r2, r3} {
		ev := mustDeriveTestEvent(t, d, "src-1", offset, raw)
		offset = ev.End
		events = append(events, ev)
	}
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: events})

	report, err := CompactRebuildArchive(ctx, srcPath, dstPath, ArchiveRebuildOptions{
		TargetBlockBytes: ArchiveMaxBlockBytes * 2,
		KeepTailEvents:   0,
		FreeBytesFn:      func(string) (uint64, error) { return 1 << 40, nil },
	})
	if err != nil {
		t.Fatalf("CompactRebuildArchive: %v", err)
	}
	if report.EventsCopied != 3 || report.EventsPacked != 2 || report.BlocksCreated != 1 {
		t.Fatalf("unexpected rebuild report: %+v", report)
	}

	rebuilt, err := OpenReadOnly(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rebuilt.Close()
	if _, err := VerifyArchiveEquivalence(ctx, hub, rebuilt); err != nil {
		t.Fatalf("VerifyArchiveEquivalence: %v", err)
	}

	var rebuiltLive int
	if err := rebuilt.readerPool().QueryRowContext(ctx,
		`SELECT count(*) FROM event_records WHERE block_id IS NULL`).Scan(&rebuiltLive); err != nil {
		t.Fatal(err)
	}
	if rebuiltLive != 1 {
		t.Fatalf("rebuilt live count = %d, want 1", rebuiltLive)
	}

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	before := collectAllPayloads(t, ctx, hub)
	res, err := hub.PackArchive(ctx, ArchivePackOptions{
		TargetBlockBytes: ArchiveMaxBlockBytes * 2,
		KeepTailEvents:   0,
	})
	if err != nil {
		t.Fatalf("PackArchive: %v", err)
	}
	if res.EventsPacked != 2 || res.BlocksPublished != 1 {
		t.Fatalf("unexpected PackArchive result: %+v", res)
	}

	var liveCount, packedCount int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NULL`).Scan(&liveCount); err != nil {
		t.Fatal(err)
	}
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_records WHERE block_id IS NOT NULL`).Scan(&packedCount); err != nil {
		t.Fatal(err)
	}
	if liveCount != 1 || packedCount != 2 {
		t.Fatalf("live=%d packed=%d, want 1 live and 2 packed", liveCount, packedCount)
	}

	after := collectAllPayloads(t, ctx, hub)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("ScanEventPayloads mismatch after PackArchive with oversized record")
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent: %v", err)
	}
}
