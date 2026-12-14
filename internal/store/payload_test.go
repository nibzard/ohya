package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func explainPlanDetails(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %s: %v", query, err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return details
}

func TestPayloadReaderDuplicateDetectionUsesOrdinalIndex(t *testing.T) {
	hub := ingestHub(t)
	cases := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "arrival",
			query: arrivalOriginalCandidatesQuery,
			args:  []any{"claude-code:" + deviceHex + ":sess-1", int64(1)},
		},
		{
			name:  "rederive",
			query: rederiveOriginalCandidatesQuery,
			args:  []any{"claude-code:" + deviceHex + ":sess-1", int64(1), "src-2", int64(100), int64(42)},
		},
	}
	for _, tc := range cases {
		details := explainPlanDetails(t, hub.Writer(), tc.query, tc.args...)
		joined := strings.Join(details, " | ")
		if !strings.Contains(joined, "events_session_ordinal") {
			t.Fatalf("%s plan %q does not use events_session_ordinal", tc.name, joined)
		}
		if strings.Contains(joined, "SCAN ") {
			t.Fatalf("%s plan %q performs a table or index scan", tc.name, joined)
		}
		if strings.Contains(joined, "USE TEMP B-TREE") {
			t.Fatalf("%s plan %q uses a temporary B-tree sort", tc.name, joined)
		}
	}
}

func TestPayloadReaderParityWithDirectSQL(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)

	mustRegister(t, hub, "src-1", "/tmp/src-1.jsonl")
	mustRegister(t, hub, "src-2", "/tmp/src-2.jsonl")
	mustRegister(t, hub, "src-purge", "/tmp/src-purge.jsonl")

	e1Raw := rawUser("hello from src-1")
	e2Raw := `{"type":"system","sessionId":"sess-1","subtype":"empty"}`
	e3Raw := rawUser("日本語の記録")

	e1 := Event{
		Offset: 0, End: int64(len(e1Raw)) + 1, NativeID: "sess-1",
		Kind: "user", Role: "user", Text: "hello from src-1",
		RawJSON: e1Raw, HasOrdinal: true, Ordinal: 1, ParserVersion: 1,
	}
	e2 := Event{
		Offset: e1.End, End: e1.End + int64(len(e2Raw)) + 1, NativeID: "sess-1",
		Kind: "system", Text: "",
		RawJSON: e2Raw, HasOrdinal: true, Ordinal: 2, ParserVersion: 1,
	}
	e3 := Event{
		Offset: e2.End, End: e2.End + int64(len(e3Raw)) + 1, NativeID: "sess-1",
		Kind: "user", Role: "user", Text: "日本語の記録",
		RawJSON: e3Raw, HasOrdinal: false, ParserVersion: 1,
	}
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: []Event{e1, e2, e3}})

	e2ConflictRaw := `{"type":"user","sessionId":"sess-1","message":{"role":"user","content":"rollback divergence"}}`
	eWideRaw := rawUser(strings.Repeat("w", 256))
	s2e1 := Event{
		Offset: 0, End: int64(len(e1Raw)) + 1, NativeID: "sess-1",
		Kind: "user", Role: "user", Text: "hello from src-1",
		RawJSON: e1Raw, HasOrdinal: true, Ordinal: 1, ParserVersion: 1,
	}
	s2e2 := Event{
		Offset: s2e1.End, End: s2e1.End + int64(len(e2ConflictRaw)) + 1, NativeID: "sess-1",
		Kind: "user", Role: "user", Text: "rollback divergence",
		RawJSON: e2ConflictRaw, HasOrdinal: true, Ordinal: 2, ParserVersion: 1,
	}
	s2e3 := Event{
		Offset: s2e2.End, End: s2e2.End + int64(len(eWideRaw)) + 1, NativeID: "sess-1",
		Kind: "user", Role: "user", Text: strings.Repeat("w", 256),
		RawJSON: eWideRaw, HasOrdinal: false, ParserVersion: 1,
	}
	mustIngest(t, hub, Batch{SourceID: "src-2", Events: []Event{s2e1, s2e2, s2e3}})

	purgeRaw := `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"to purge"}}`
	mustIngest(t, hub, Batch{
		SourceID: "src-purge",
		Events: []Event{{
			Offset: 0, End: int64(len(purgeRaw)) + 1, NativeID: "sess-purge",
			Kind: "user", Role: "user", Text: "to purge",
			RawJSON: purgeRaw, ParserVersion: 1,
		}},
	})
	if plan, _, err := hub.ApplyPurge(ctx, PurgeSelector{
		Session: "sess-purge",
	}); err != nil || plan.Events != 1 {
		t.Fatalf("ApplyPurge = (%+v, %v), want 1 deleted", plan, err)
	}

	var direct []EventPayload
	drows, err := hub.readerPool().QueryContext(ctx,
		`SELECT id, session_id, source_id, source_offset, text, raw_json FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for drows.Next() {
		var p EventPayload
		if err := drows.Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON); err != nil {
			drows.Close()
			t.Fatal(err)
		}
		direct = append(direct, p)
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(direct) != 6 {
		t.Fatalf("direct row count = %d, want 6", len(direct))
	}

	var scannedPayloads []EventPayload
	if err := hub.ScanEventPayloads(ctx, func(p EventPayload) error {
		scannedPayloads = append(scannedPayloads, p)
		return nil
	}); err != nil {
		t.Fatalf("ScanEventPayloads: %v", err)
	}
	if !reflect.DeepEqual(scannedPayloads, direct) {
		t.Fatalf("ScanEventPayloads mismatch:\n got %+v\nwant %+v", scannedPayloads, direct)
	}

	for _, want := range direct {
		got, found, err := hub.ReadEventPayload(ctx, want.ID)
		if err != nil {
			t.Fatalf("ReadEventPayload(%d): %v", want.ID, err)
		}
		if !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadEventPayload(%d) = (%+v, %t), want (%+v, true)", want.ID, got, found, want)
		}
	}
	if direct[1].Text.Valid {
		t.Fatalf("expected NULL text on empty-text row, got %+v", direct[1].Text)
	}
	if got, found, err := hub.ReadEventPayload(ctx, 999999); err != nil || found || got != (EventPayload{}) {
		t.Fatalf("missing ReadEventPayload = (%+v, %t, %v), want zero, false, nil", got, found, err)
	}

	var scannedRaw []RawEvent
	if err := hub.ScanRawEvents(ctx, func(e RawEvent) {
		scannedRaw = append(scannedRaw, e)
	}, nil); err != nil {
		t.Fatalf("ScanRawEvents: %v", err)
	}
	if len(scannedRaw) != len(direct) {
		t.Fatalf("ScanRawEvents len = %d, want %d", len(scannedRaw), len(direct))
	}
	for i := range direct {
		if scannedRaw[i].ID != direct[i].ID || scannedRaw[i].SessionID != direct[i].SessionID || scannedRaw[i].RawJSON != direct[i].RawJSON {
			t.Fatalf("ScanRawEvents[%d] = %+v, want %+v", i, scannedRaw[i], direct[i])
		}
	}

	stopErr := errors.New("stop scan")
	earlyCount := 0
	err = hub.ScanEventPayloads(ctx, func(EventPayload) error {
		earlyCount++
		if earlyCount == 2 {
			return stopErr
		}
		return nil
	})
	if !errors.Is(err, stopErr) || earlyCount != 2 {
		t.Fatalf("early stop = (%d, %v), want (2, stop scan)", earlyCount, err)
	}

	pr := newPayloadReader(hub.readerPool())
	var rangeRows []struct {
		offset int64
		raw    string
	}
	if err := pr.scanSourceRawRange(ctx, "src-1", 0, e3.Offset, func(offset int64, raw string) (bool, error) {
		rangeRows = append(rangeRows, struct {
			offset int64
			raw    string
		}{offset: offset, raw: raw})
		return true, nil
	}); err != nil {
		t.Fatalf("scanSourceRawRange: %v", err)
	}
	if len(rangeRows) != 2 || rangeRows[0].offset != e1.Offset || rangeRows[0].raw != e1Raw ||
		rangeRows[1].offset != e2.Offset || rangeRows[1].raw != e2Raw {
		t.Fatalf("scanSourceRawRange = %+v", rangeRows)
	}
	stopRangeCount := 0
	if err := pr.scanSourceRawRange(ctx, "src-1", 0, e3.End, func(int64, string) (bool, error) {
		stopRangeCount++
		return false, nil
	}); err != nil || stopRangeCount != 1 {
		t.Fatalf("scanSourceRawRange early break = (%d, %v), want (1, nil)", stopRangeCount, err)
	}

	sid := SessionID(deviceHex, "claude-code", "sess-1")
	origID, err := pr.findOriginal(ctx, sid, 1, e1Raw)
	if err != nil || !origID.Valid || origID.Int64 != direct[0].ID {
		t.Fatalf("findOriginal(ord=1, match) = (%+v, %v), want (%d, nil)", origID, err, direct[0].ID)
	}
	noOrig, err := pr.findOriginal(ctx, sid, 2, rawUser("unseen rollback collision"))
	if err != nil || noOrig.Valid {
		t.Fatalf("findOriginal(ord=2, rollback collision) = (%+v, %v), want invalid/nil", noOrig, err)
	}
	origConflict, err := pr.findOriginalBefore(ctx, sid, 2, e2ConflictRaw, "src-2", s2e2.Offset, direct[4].ID)
	if err != nil || origConflict.Valid {
		t.Fatalf("findOriginalBefore(ord=2, distinct content) = (%+v, %v), want invalid/nil", origConflict, err)
	}
	absentOrig, err := pr.findOriginal(ctx, sid, 99, e1Raw)
	if err != nil || absentOrig.Valid {
		t.Fatalf("findOriginal(ord=99) = (%+v, %v), want invalid/nil", absentOrig, err)
	}

	beforeID, err := pr.findOriginalBefore(ctx, sid, 1, e1Raw, "src-2", s2e1.Offset, direct[3].ID)
	if err != nil || !beforeID.Valid || beforeID.Int64 != direct[0].ID {
		t.Fatalf("findOriginalBefore(from src-2) = (%+v, %v), want (%d, nil)", beforeID, err, direct[0].ID)
	}
	selfExcluded, err := pr.findOriginalBefore(ctx, sid, 1, e1Raw, "src-1", e1.Offset, direct[0].ID)
	if err != nil || selfExcluded.Valid {
		t.Fatalf("findOriginalBefore(from self) = (%+v, %v), want invalid/nil", selfExcluded, err)
	}

	page1, exhausted, err := pr.readRederivePage(ctx, "src-2", -1, 10, len(e1Raw)+len(e2ConflictRaw))
	if err != nil || exhausted || len(page1) != 2 || page1[0].raw != e1Raw || page1[1].raw != e2ConflictRaw {
		t.Fatalf("readRederivePage byte cap = (len=%d, exhausted=%t, err=%v)", len(page1), exhausted, err)
	}
	page2, exhausted, err := pr.readRederivePage(ctx, "src-2", page1[1].offset, 10, 1<<20)
	if err != nil || !exhausted || len(page2) != 1 || page2[0].raw != eWideRaw {
		t.Fatalf("readRederivePage tail = (len=%d, exhausted=%t, err=%v)", len(page2), exhausted, err)
	}

	emptyHub, err := Open(ctx, filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer emptyHub.Close()
	emptyCount := 0
	if err := emptyHub.ScanEventPayloads(ctx, func(EventPayload) error {
		emptyCount++
		return nil
	}); err != nil || emptyCount != 0 {
		t.Fatalf("empty ScanEventPayloads = (%d, %v), want (0, nil)", emptyCount, err)
	}
}

func TestPayloadReaderContextCanceled(t *testing.T) {
	hub := ingestHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := hub.ReadEventPayload(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadEventPayload canceled err = %v, want context.Canceled", err)
	}
	if err := hub.ScanEventPayloads(ctx, func(EventPayload) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("ScanEventPayloads canceled err = %v, want context.Canceled", err)
	}
	if err := hub.ScanRawEvents(ctx, func(RawEvent) {}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("ScanRawEvents canceled err = %v, want context.Canceled", err)
	}
}
