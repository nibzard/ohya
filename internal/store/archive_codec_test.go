package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/claudecode"
)

func TestEncodeDecodeArchiveBlockRoundTrip(t *testing.T) {
	cases := []struct {
		name  string
		slots []ArchiveSlot
	}{
		{
			name: "single with text",
			slots: []ArchiveSlot{
				{RawJSON: `{"a":1}`, Text: sql.NullString{String: "hello", Valid: true}, Metadata: `{"ok":true}`},
			},
		},
		{
			name: "null and empty text and CJK",
			slots: []ArchiveSlot{
				{RawJSON: `{"t":0}`, Text: sql.NullString{}, Metadata: `{}`},
				{RawJSON: `{"t":1}`, Text: sql.NullString{String: "", Valid: true}, Metadata: `{"k":"v"}`},
				{RawJSON: `{"t":2}`, Text: sql.NullString{String: "日本語テスト", Valid: true}, Metadata: `{}`},
			},
		},
	}

	var fiveHundred []ArchiveSlot
	for i := range ArchiveMaxRecordsPerBlock {
		var text sql.NullString
		if i%2 == 0 {
			text = sql.NullString{String: fmt.Sprintf("msg %d", i), Valid: true}
		}
		fiveHundred = append(fiveHundred, ArchiveSlot{
			RawJSON:  fmt.Sprintf(`{"idx":%d}`, i),
			Text:     text,
			Metadata: `{}`,
		})
	}
	cases = append(cases, struct {
		name  string
		slots []ArchiveSlot
	}{name: "max records 500", slots: fiveHundred})

	for _, tc := range cases {
		blk, err := EncodeArchiveBlock(tc.slots)
		if err != nil {
			t.Fatalf("%s: EncodeArchiveBlock: %v", tc.name, err)
		}
		if blk.FormatVersion != ArchiveBlockFormatVersion || blk.RecordCount != len(tc.slots) || len(blk.SHA256) != sha256.Size || blk.UncompressedBytes <= 0 {
			t.Fatalf("%s: unexpected block header: %+v", tc.name, blk)
		}
		got, err := DecodeArchiveBlock(blk.FormatVersion, blk.Payload, blk.SHA256, nil)
		if err != nil {
			t.Fatalf("%s: DecodeArchiveBlock: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.slots) {
			t.Fatalf("%s: round-trip mismatch", tc.name)
		}
	}

	if _, err := EncodeArchiveBlock(nil); err == nil {
		t.Fatal("expected error for 0 slots")
	}
	tooMany := make([]ArchiveSlot, ArchiveMaxRecordsPerBlock+1)
	for i := range tooMany {
		tooMany[i] = ArchiveSlot{RawJSON: `{}`, Metadata: `{}`}
	}
	if _, err := EncodeArchiveBlock(tooMany); err == nil {
		t.Fatal("expected error for > ArchiveMaxRecordsPerBlock slots")
	}
	if _, err := EncodeArchiveBlock([]ArchiveSlot{{RawJSON: "", Metadata: `{}`}}); err == nil {
		t.Fatal("expected error for empty RawJSON")
	}
	if _, err := EncodeArchiveBlock([]ArchiveSlot{{RawJSON: `{}`, Metadata: ""}}); err == nil {
		t.Fatal("expected error for empty Metadata")
	}
}

func TestDecodeArchiveBlockRejectsCorruption(t *testing.T) {
	blk, err := EncodeArchiveBlock([]ArchiveSlot{
		{RawJSON: `{"a":1}`, Text: sql.NullString{String: "alpha", Valid: true}, Metadata: `{}`},
		{RawJSON: `{"b":2}`, Text: sql.NullString{}, Metadata: `{"k":1}`},
	})
	if err != nil {
		t.Fatal(err)
	}

	badPayload := append([]byte(nil), blk.Payload...)
	badPayload[len(badPayload)-1] ^= 0xff
	if _, err := DecodeArchiveBlock(blk.FormatVersion, badPayload, blk.SHA256, nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("flipped payload err = %v, want ErrArchiveBlockCorrupt", err)
	}

	badSum := append([]byte(nil), blk.SHA256...)
	badSum[0] ^= 0x01
	if _, err := DecodeArchiveBlock(blk.FormatVersion, blk.Payload, badSum, nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("bad checksum err = %v, want ErrArchiveBlockCorrupt", err)
	}

	for _, ver := range []int{0, 2} {
		if _, err := DecodeArchiveBlock(ver, blk.Payload, blk.SHA256, nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
			t.Fatalf("bad format version %d err = %v, want ErrArchiveBlockCorrupt", ver, err)
		}
	}

	if _, err := DecodeArchiveBlock(blk.FormatVersion, blk.Payload[:len(blk.Payload)/2], blk.SHA256, nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("truncated payload err = %v, want ErrArchiveBlockCorrupt", err)
	}

	if _, err := DecodeArchiveBlock(blk.FormatVersion, nil, blk.SHA256, nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("empty payload err = %v, want ErrArchiveBlockCorrupt", err)
	}

	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	corruptPlainCases := [][]byte{
		{1},
		func() []byte {
			var b []byte
			b = appendArchiveField(b, []byte(`{"a":1}`))
			b = append(b, 2)
			b = appendArchiveField(b, []byte(`{}`))
			return b
		}(),
		func() []byte {
			var b []byte
			b = appendArchiveField(b, []byte(`{"a":1}`))
			b = append(b, 0)
			return b
		}(),
	}
	for i, plain := range corruptPlainCases {
		sum := sha256.Sum256(plain)
		payload := enc.EncodeAll(plain, nil)
		if _, err := DecodeArchiveBlock(ArchiveBlockFormatVersion, payload, sum[:], nil); !errors.Is(err, ErrArchiveBlockCorrupt) {
			t.Fatalf("corrupt plain case %d err = %v, want ErrArchiveBlockCorrupt", i, err)
		}
	}
}

func FuzzDecodeArchiveBlock(f *testing.F) {
	blk, err := EncodeArchiveBlock([]ArchiveSlot{
		{RawJSON: `{"fuzz":1}`, Text: sql.NullString{String: "seed", Valid: true}, Metadata: `{}`},
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(blk.Payload, blk.SHA256)
	f.Add([]byte{}, []byte{})
	f.Add([]byte("not-zstd"), bytes.Repeat([]byte{0xaa}, sha256.Size))

	f.Fuzz(func(t *testing.T, payload, checksum []byte) {
		_, _ = DecodeArchiveBlock(ArchiveBlockFormatVersion, payload, checksum, nil)
	})
}

func TestEnableArchiveStorageDualLayout(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	if hub.ArchiveEnabled() {
		t.Fatal("fresh DB should not enable archive storage by default")
	}

	mustRegister(t, hub, "src-1", "/tmp/archive-1.jsonl")
	mustRegister(t, hub, "src-2", "/tmp/archive-2.jsonl")
	mustRegister(t, hub, "src-purge", "/tmp/archive-purge.jsonl")

	derive := func(version int) ParserDeriver {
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
	mustDerive := func(sourceID string, offset int64, raw string) Event {
		ev, err := derive(claudecode.OutputVersion).Derive(DeriveInput{
			Agent: "claude-code", SourceID: sourceID, SourceOffset: offset, RawJSON: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}

	raw1 := rawOrdinal("packed english record", 1)
	raw2 := `{"type":"system","sessionId":"sess-1","ordinal":2,"subtype":"empty"}`
	raw3 := rawUser("日本語テストの記録")
	e1 := mustDerive("src-1", 0, raw1)
	e2 := mustDerive("src-1", e1.End, raw2)
	e3 := mustDerive("src-1", e2.End, raw3)
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1, e2, e3}})

	e2ConflictRaw := rawOrdinal("rollback divergent", 2)
	s2e1 := mustDerive("src-2", 0, raw1)
	s2e2 := mustDerive("src-2", s2e1.End, e2ConflictRaw)
	mustIngest(t, hub, Batch{SourceID: "src-2", Events: []Event{s2e1, s2e2}})

	purgeRaw := `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"packed purge target"}}`
	mustIngest(t, hub, Batch{
		SourceID: "src-purge",
		Events:   []Event{mustDerive("src-purge", 0, purgeRaw)},
	})

	if _, err := hub.Annotate(ctx, "tester", []AnnotationOp{{
		Op:        AnnotationUpsert,
		EventID:   1,
		Namespace: "tags",
		Key:       "keep",
		Value:     `{"v":1}`,
	}}); err != nil {
		t.Fatalf("Annotate before conversion: %v", err)
	}

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatalf("EnableArchiveStorage: %v", err)
	}
	if !hub.ArchiveEnabled() {
		t.Fatal("ArchiveEnabled() = false after EnableArchiveStorage")
	}
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatalf("second EnableArchiveStorage not idempotent: %v", err)
	}

	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{"arrival", arrivalOriginalCandidatesQuery, []any{SessionID(deviceHex, "claude-code", "sess-1"), int64(1)}},
		{"rederive", rederiveOriginalCandidatesQuery, []any{SessionID(deviceHex, "claude-code", "sess-1"), int64(1), "src-2", int64(0), int64(4)}},
	} {
		details := explainPlanDetails(t, hub.Writer(), tc.query, tc.args...)
		joined := strings.Join(details, " | ")
		if !strings.Contains(joined, "events_session_ordinal") || strings.Contains(joined, "SCAN ") || strings.Contains(joined, "USE TEMP B-TREE") {
			t.Fatalf("archive %s plan unexpected: %q", tc.name, joined)
		}
	}

	var prePayloads []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		prePayloads = append(prePayloads, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	packSource := func(sourceID string) int64 {
		rows, err := hub.Writer().QueryContext(ctx,
			`SELECT id, text, raw_json, metadata FROM event_records WHERE source_id = ? ORDER BY id`, sourceID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		var slots []ArchiveSlot
		for rows.Next() {
			var id int64
			var text sql.NullString
			var raw, meta string
			if err := rows.Scan(&id, &text, &raw, &meta); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			ids = append(ids, id)
			slots = append(slots, ArchiveSlot{RawJSON: raw, Text: text, Metadata: meta})
		}
		rows.Close()
		blk, err := EncodeArchiveBlock(slots)
		if err != nil {
			t.Fatal(err)
		}
		res, err := hub.Writer().ExecContext(ctx,
			`INSERT INTO event_blocks (format_version, source_id, record_count, uncompressed_bytes, sha256, payload)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			blk.FormatVersion, sourceID, blk.RecordCount, blk.UncompressedBytes, blk.SHA256, blk.Payload)
		if err != nil {
			t.Fatal(err)
		}
		blockID, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		for slotIdx, id := range ids {
			if _, err := hub.Writer().ExecContext(ctx,
				`UPDATE event_records SET block_id = ?, block_slot = ?, text = NULL, raw_json = NULL, metadata = NULL WHERE id = ?`,
				blockID, slotIdx, id); err != nil {
				t.Fatal(err)
			}
		}
		invalidateArchiveCache()
		return blockID
	}

	packSource("src-1")
	packSource("src-purge")

	var packedPayloads []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		packedPayloads = append(packedPayloads, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(packedPayloads, prePayloads) {
		t.Fatalf("packed ScanEventPayloads mismatch")
	}
	for _, want := range prePayloads {
		got, found, err := hub.ReadEventPayload(ctx, want.ID)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("packed ReadEventPayload(%d) = (%+v, %t, %v), want %+v", want.ID, got, found, err, want)
		}
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent with packed rows: %v", err)
	}

	if _, err := hub.Ingest(ctx, Batch{SourceID: "src-1", DeviceID: deviceHex, Events: []Event{e1}}); err != nil {
		t.Fatalf("idempotent retry over packed src-1: %v", err)
	}
	badRetry := e1
	badRetry.RawJSON = rawUser("tampered english record")
	badRetry.End = badRetry.Offset + int64(len(badRetry.RawJSON)) + 1
	if _, err := hub.Ingest(ctx, Batch{SourceID: "src-1", DeviceID: deviceHex, Events: []Event{badRetry}}); !errors.Is(err, ErrBatchRejected) {
		t.Fatalf("conflicting retry over packed src-1 err = %v, want ErrBatchRejected", err)
	}

	raw4 := rawUser("appended live tail")
	e4 := mustDerive("src-1", e3.End, raw4)
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e4}})

	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent mixed packed+live: %v", err)
	}

	var preRederive []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		preRederive = append(preRederive, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	nextVer := claudecode.OutputVersion + 1
	reRes, err := hub.ReDerive(ctx, []ParserDeriver{derive(nextVer)})
	if err != nil {
		t.Fatalf("ReDerive over archive hub: %v", err)
	}
	if reRes.Events != len(preRederive) {
		t.Fatalf("ReDerive events = %d, want %d", reRes.Events, len(preRederive))
	}
	var remainingBlocksForSrc1 int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_blocks WHERE source_id = 'src-1'`).Scan(&remainingBlocksForSrc1); err != nil {
		t.Fatal(err)
	}
	if remainingBlocksForSrc1 != 0 {
		t.Fatalf("remaining event_blocks for src-1 after ReDerive = %d, want 0", remainingBlocksForSrc1)
	}
	var afterRederive []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		afterRederive = append(afterRederive, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterRederive, preRederive) {
		t.Fatal("payloads changed after ReDerive")
	}

	packSource("src-1")
	if _, pRes, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "sess-purge"}); err != nil || pRes.Plan.Events != 1 {
		t.Fatalf("ApplyPurge on packed source = (%+v, %v)", pRes, err)
	}
	var purgeBlocks int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_blocks WHERE source_id = 'src-purge'`).Scan(&purgeBlocks); err != nil || purgeBlocks != 0 {
		t.Fatalf("purgeBlocks = (%d, %v), want 0", purgeBlocks, err)
	}
	if err := hub.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("FTSIndexConsistent after packed purge: %v", err)
	}

	var annotCount int
	if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM event_annotations WHERE event_id = 1`).Scan(&annotCount); err != nil || annotCount != 1 {
		t.Fatalf("annotation survival = (%d, %v), want 1", annotCount, err)
	}

	var expectedAfter []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		expectedAfter = append(expectedAfter, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !reopened.ArchiveEnabled() {
		t.Fatal("reopened DB did not detect archive storage")
	}
	var reopenedPayloads []EventPayload
	if err := reopened.ScanEventPayloads(ctx, func(p EventPayload) error {
		reopenedPayloads = append(reopenedPayloads, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reopenedPayloads, expectedAfter) {
		t.Fatal("reopened payloads mismatch")
	}
	if err := reopened.FTSIndexConsistent(ctx); err != nil {
		t.Fatalf("reopened FTSIndexConsistent: %v", err)
	}

	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if !ro.ArchiveEnabled() {
		t.Fatal("OpenReadOnly did not detect archive storage")
	}
	var roPayloads []EventPayload
	if err := ro.ScanEventPayloads(ctx, func(p EventPayload) error {
		roPayloads = append(roPayloads, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roPayloads, expectedAfter) {
		t.Fatal("OpenReadOnly payloads mismatch")
	}
}

func TestEncodeArchiveBlockMaxSizeBoundary(t *testing.T) {
	meta := `{}`
	rawPrefix := `{"pad":"`
	rawSuffix := `"}`
	overhead := 1 + uvarintLen(len(meta)) + len(meta) + uvarintLen(ArchiveMaxBlockBytes)
	exactRawLen := ArchiveMaxBlockBytes - overhead
	exactRaw := rawPrefix + strings.Repeat("a", exactRawLen-len(rawPrefix)-len(rawSuffix)) + rawSuffix
	exactSlot := ArchiveSlot{RawJSON: exactRaw, Metadata: meta}
	if got := archiveSlotEncodedBytes(exactSlot); got != ArchiveMaxBlockBytes {
		t.Fatalf("archiveSlotEncodedBytes = %d, want %d", got, ArchiveMaxBlockBytes)
	}
	blk, err := EncodeArchiveBlock([]ArchiveSlot{exactSlot})
	if err != nil {
		t.Fatalf("EncodeArchiveBlock at exact limit: %v", err)
	}
	if blk.UncompressedBytes != ArchiveMaxBlockBytes {
		t.Fatalf("UncompressedBytes = %d, want %d", blk.UncompressedBytes, ArchiveMaxBlockBytes)
	}
	decoded, err := DecodeArchiveBlock(blk.FormatVersion, blk.Payload, blk.SHA256, nil)
	if err != nil || len(decoded) != 1 || len(decoded[0].RawJSON) != exactRawLen {
		t.Fatalf("DecodeArchiveBlock at exact limit = (%d, %v)", len(decoded), err)
	}

	overSlot := ArchiveSlot{RawJSON: exactRaw + "x", Metadata: meta}
	if _, err := EncodeArchiveBlock([]ArchiveSlot{overSlot}); err == nil || errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("EncodeArchiveBlock over limit err = %v, want non-corrupt size error", err)
	}

	halfRaw := strings.Repeat("b", (33<<20)-16)
	halfSlot := ArchiveSlot{RawJSON: `{"p":"` + halfRaw + `"}`, Metadata: meta}
	if _, err := EncodeArchiveBlock([]ArchiveSlot{halfSlot, halfSlot}); err == nil || errors.Is(err, ErrArchiveBlockCorrupt) {
		t.Fatalf("EncodeArchiveBlock multi-slot over limit err = %v, want non-corrupt size error", err)
	}
}

func TestCleanupArchiveDecoderPreservesReusedAddress(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	mustRegister(t, hub, "src-1", "/tmp/sa2.jsonl")
	d := claudeDeriver(claudecode.OutputVersion, nil)
	ev, err := d.Derive(DeriveInput{
		Agent:        "claude-code",
		SourceID:     "src-1",
		SourceOffset: 0,
		RawJSON:      rawUser(strings.Repeat("decoder reuse check ", 10)),
	})
	if err != nil {
		t.Fatal(err)
	}
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{ev}})
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := hub.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0})
	if err != nil || res.BlocksPublished != 1 {
		t.Fatalf("PackArchive = (%+v, %v)", res, err)
	}

	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()

	conn, err := readers.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var text string
	if err := conn.QueryRowContext(ctx, `SELECT text FROM events WHERE id = 1`).Scan(&text); err != nil {
		t.Fatalf("initial query: %v", err)
	}

	var sqliteConn *sqlite3.SQLiteConn
	if err := conn.Raw(func(driverConn any) error {
		var ok bool
		sqliteConn, ok = driverConn.(*sqlite3.SQLiteConn)
		if !ok {
			return fmt.Errorf("unexpected driver conn %T", driverConn)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	key := reflect.ValueOf(sqliteConn).Pointer()
	activeVal, ok := archiveDecoders.Load(key)
	if !ok {
		t.Fatal("missing active decoder in archiveDecoders")
	}
	activeDecoder := activeVal.(*archiveConnDecoder)

	staleZstd, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(archiveDecoderMaxMemory))
	if err != nil {
		t.Fatal(err)
	}
	staleDecoder := &archiveConnDecoder{decoder: staleZstd}
	cleanupArchiveDecoder(archiveDecoderCleanup{key: key, decoder: staleDecoder})

	gotVal, ok := archiveDecoders.Load(key)
	if !ok || gotVal.(*archiveConnDecoder) != activeDecoder {
		t.Fatalf("stale cleanup modified active decoder entry: ok=%t same=%t", ok, ok && gotVal.(*archiveConnDecoder) == activeDecoder)
	}

	ResetArchiveDecodeBudget(sqliteConn, 16)
	var ignored string
	if err := conn.QueryRowContext(ctx, `SELECT text FROM events WHERE id = 1`).Scan(&ignored); err == nil || !strings.Contains(err.Error(), ErrArchiveDecodeBudget.Error()) {
		t.Fatalf("expected ErrArchiveDecodeBudget after stale cleanup, got %v", err)
	}

	ResetArchiveDecodeBudget(sqliteConn, 64<<20)
	if err := conn.QueryRowContext(ctx, `SELECT text FROM events WHERE id = 1`).Scan(&ignored); err != nil {
		t.Fatalf("expected active decoder to remain usable after stale cleanup: %v", err)
	}

	const syntheticKey uintptr = 0xdeadbeef
	syntheticZstd, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(archiveDecoderMaxMemory))
	if err != nil {
		t.Fatal(err)
	}
	syntheticDecoder := &archiveConnDecoder{decoder: syntheticZstd}
	archiveDecoders.Store(syntheticKey, syntheticDecoder)
	cleanupArchiveDecoder(archiveDecoderCleanup{key: syntheticKey, decoder: syntheticDecoder})
	if _, exists := archiveDecoders.Load(syntheticKey); exists {
		t.Fatal("matching cleanup did not delete decoder entry")
	}
}

func TestEnableArchiveStorageConcurrentWriters(t *testing.T) {
	ctx := context.Background()
	d := claudeDeriver(claudecode.OutputVersion, nil)

	for iter := range 10 {
		hub, err := Open(ctx, filepath.Join(t.TempDir(), fmt.Sprintf("sa3-%d.db", iter)))
		if err != nil {
			t.Fatal(err)
		}
		const writers = 4
		for w := range writers {
			mustRegister(t, hub, fmt.Sprintf("src-%d", w), fmt.Sprintf("/tmp/sa3-%d-%d.jsonl", iter, w))
		}
		mustRegister(t, hub, "src-purge", fmt.Sprintf("/tmp/sa3-purge-%d.jsonl", iter))
		purgeEv, err := d.Derive(DeriveInput{
			Agent:        "claude-code",
			SourceID:     "src-purge",
			SourceOffset: 0,
			RawJSON:      `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"purge target"}}`,
		})
		if err != nil {
			t.Fatal(err)
		}
		mustIngest(t, hub, Batch{SourceID: "src-purge", Events: []Event{purgeEv}})

		start := make(chan struct{})
		errs := make(chan error, writers+3)
		var wg sync.WaitGroup

		for w := range writers {
			srcID := fmt.Sprintf("src-%d", w)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				var offset int64
				for j := range 12 {
					ev, err := d.Derive(DeriveInput{
						Agent:        "claude-code",
						SourceID:     srcID,
						SourceOffset: offset,
						RawJSON:      rawUser(fmt.Sprintf("iter %d writer %d msg %d", iter, w, j)),
					})
					if err != nil {
						errs <- err
						return
					}
					if _, err := hub.Ingest(ctx, Batch{SourceID: srcID, DeviceID: deviceHex, Events: []Event{ev}}); err != nil {
						errs <- fmt.Errorf("ingest %s #%d: %w", srcID, j, err)
						return
					}
					offset = ev.End
				}
			}()
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := hub.EnableArchiveStorage(ctx); err != nil {
				errs <- fmt.Errorf("enable archive: %w", err)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "sess-purge"}); err != nil {
				errs <- fmt.Errorf("apply purge: %w", err)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)}); err != nil {
				errs <- fmt.Errorf("rederive: %w", err)
			}
		}()

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			_ = hub.Close()
			t.Fatalf("iter %d: %v", iter, err)
		}
		if !hub.ArchiveEnabled() {
			_ = hub.Close()
			t.Fatalf("iter %d: ArchiveEnabled() = false", iter)
		}
		var count int
		if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&count); err != nil || count != writers*12 {
			_ = hub.Close()
			t.Fatalf("iter %d: event count = (%d, %v), want %d", iter, count, err, writers*12)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
