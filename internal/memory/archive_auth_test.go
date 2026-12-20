package memory

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func TestArchiveDefaultAuthorizationAndDecodeBudget(t *testing.T) {
	ctx := context.Background()
	const dev = "0123456789abcdef0123456789abcdef"

	hub, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	if err := hub.RegisterSource(ctx, "src-1", dev, "claude-code", "/tmp/mem.jsonl"); err != nil {
		t.Fatal(err)
	}

	const secret = "AKIAIOSFODNN7EXAMPLE"
	raw1 := fmt.Sprintf(`{"type":"user","sessionId":"sess-mem","message":{"role":"user","content":"token %s"}}`, secret)
	raw2 := `{"type":"user","sessionId":"sess-mem","message":{"role":"user","content":"認証処理テスト"}}`
	e1 := store.Event{
		Offset: 0, End: int64(len(raw1)) + 1, NativeID: "sess-mem",
		TimeMS: 1000, HasTime: true, Kind: "user", Role: "user",
		Text: "token " + secret, RawJSON: raw1, Metadata: `{"k":"v"}`, ParserVersion: 1,
	}
	e2 := store.Event{
		Offset: e1.End, End: e1.End + int64(len(raw2)) + 1, NativeID: "sess-mem",
		TimeMS: 2000, HasTime: true, Kind: "user", Role: "user",
		Text: "認証処理テスト", RawJSON: raw2, Metadata: `{}`, ParserVersion: 1,
	}
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "src-1", DeviceID: dev, Events: []store.Event{e1, e2}}); err != nil {
		t.Fatal(err)
	}

	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}

	blk, err := store.EncodeArchiveBlock([]store.ArchiveSlot{
		{RawJSON: e1.RawJSON, Text: sql.NullString{String: e1.Text, Valid: true}, Metadata: e1.Metadata},
		{RawJSON: e2.RawJSON, Text: sql.NullString{String: e2.Text, Valid: true}, Metadata: e2.Metadata},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := hub.Writer().ExecContext(ctx,
		`INSERT INTO event_blocks (format_version, source_id, record_count, uncompressed_bytes, sha256, payload)
		 VALUES (?, 'src-1', ?, ?, ?, ?)`,
		blk.FormatVersion, blk.RecordCount, blk.UncompressedBytes, blk.SHA256, blk.Payload)
	if err != nil {
		t.Fatal(err)
	}
	blockID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().ExecContext(ctx,
		`UPDATE event_records SET block_id = ?, block_slot = id - 1, text = NULL, raw_json = NULL, metadata = NULL`,
		blockID); err != nil {
		t.Fatal(err)
	}

	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()

	eng := New(readers, hub, Options{})
	for _, q := range []string{
		`SELECT * FROM event_blocks`,
		`SELECT * FROM event_records`,
		`SELECT archive_field(1, 0, 0)`,
		`PRAGMA table_info(event_blocks)`,
		`PRAGMA table_info(event_records)`,
	} {
		if _, err := eng.Query(ctx, q); !errors.Is(err, ErrDenied) {
			t.Fatalf("%q err = %v, want ErrDenied", q, err)
		}
	}

	settledRes, err := eng.Query(ctx, `SELECT id, kind, text, metadata FROM events_settled ORDER BY id`)
	if err != nil {
		t.Fatalf("events_settled query failed: %v", err)
	}
	if settledRes.RowCount != 2 || settledRes.Redactions == 0 {
		t.Fatalf("events_settled unexpected result: %+v", settledRes)
	}
	if text0, ok := settledRes.Rows[0][2].(string); !ok || text0 == e1.Text {
		t.Fatalf("expected secret redaction in packed row, got %#v", settledRes.Rows[0][2])
	}

	ftsRes, err := eng.Query(ctx, `SELECT e.id, snippet(events_fts, 0, '[', ']', '...', 8) FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'token'`)
	if err != nil || ftsRes.RowCount != 1 {
		t.Fatalf("events_fts query = (%+v, %v), want 1 hit", ftsRes, err)
	}

	cjkRes, err := eng.Query(ctx, `SELECT e.id, e.text FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_cjk_fts MATCH '"' || cjk_bigrams('認証処理') || '"'`)
	if err != nil || cjkRes.RowCount != 1 {
		t.Fatalf("events_cjk_fts query = (%+v, %v), want 1 hit", cjkRes, err)
	}

	tight := New(readers, hub, Options{MaxDecodeBytes: 16})
	if dirRes, err := tight.Query(ctx, `SELECT id, session_id, kind FROM events ORDER BY id`); err != nil || dirRes.RowCount != 2 {
		t.Fatalf("directory query under tight decode budget = (%+v, %v), want 2 rows", dirRes, err)
	}
	if _, err := tight.Query(ctx, `SELECT raw_json FROM events ORDER BY id`); !errors.Is(err, store.ErrArchiveDecodeBudget) || !IsStatementRefusal(err) {
		t.Fatalf("packed read under tight decode budget err = %v, want ErrArchiveDecodeBudget statement refusal", err)
	}
}

type archiveUsageSink struct {
	records []observe.UsageRecord
}

func (s *archiveUsageSink) Record(r observe.UsageRecord) bool {
	s.records = append(s.records, r)
	return true
}

func TestArchiveTelemetryAndHintsStayClean(t *testing.T) {
	ctx := context.Background()
	const dev = "0123456789abcdef0123456789abcdef"

	hub, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if err := hub.RegisterSource(ctx, "src-1", dev, "claude-code", "/tmp/tele.jsonl"); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"user","sessionId":"sess-tele","message":{"role":"user","content":"telemetry check"}}`
	ev := store.Event{
		Offset: 0, End: int64(len(raw)) + 1, NativeID: "sess-tele",
		TimeMS: 1000, HasTime: true, Kind: "user", Role: "user",
		Text: "telemetry check", RawJSON: raw, Metadata: `{}`, ParserVersion: 1,
	}
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "src-1", DeviceID: dev, Events: []store.Event{ev}}); err != nil {
		t.Fatal(err)
	}
	if err := hub.EnableArchiveStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.PackArchive(ctx, store.ArchivePackOptions{KeepTailEvents: 0}); err != nil {
		t.Fatal(err)
	}

	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()

	sink := &archiveUsageSink{}
	eng := New(readers, hub, Options{Usage: sink})

	res, err := eng.Query(ctx, `SELECT id, text FROM events_settled ORDER BY id`)
	if err != nil || res.RowCount != 1 {
		t.Fatalf("events_settled text query = (%+v, %v)", res, err)
	}
	if res.Hint != "" {
		t.Fatalf("unexpected hint on text-only settled query: %q", res.Hint)
	}
	rec := sink.records[len(sink.records)-1]
	for _, r := range rec.Reads {
		if strings.Contains(r, "event_records") || strings.Contains(r, "event_blocks") {
			t.Fatalf("usage reads leaked internal archive table %q in %v", r, rec.Reads)
		}
	}
	if slices.Contains(rec.Functions, "archive_field") {
		t.Fatalf("usage functions leaked archive_field in %v", rec.Functions)
	}

	if _, err := eng.Query(ctx, `SELECT id, raw_json FROM events_settled ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	rawRec := sink.records[len(sink.records)-1]
	if !slices.Contains(rawRec.Reads, "events_settled.raw_json") {
		t.Fatalf("expected events_settled.raw_json in usage reads, got %v", rawRec.Reads)
	}

	if _, err := eng.Query(ctx, `SELECT nonexistent_col FROM events`); err == nil ||
		strings.Contains(err.Error(), "event_records") ||
		strings.Contains(err.Error(), "event_blocks") {
		t.Fatalf("missing column error leaked archive internals: %v", err)
	}

	tightSink := &archiveUsageSink{}
	tight := New(readers, hub, Options{MaxDecodeBytes: 8, Usage: tightSink})
	if _, err := tight.Query(ctx, `SELECT raw_json FROM events`); !errors.Is(err, store.ErrArchiveDecodeBudget) {
		t.Fatalf("expected decode budget error, got %v", err)
	}
	if gotOutcome := tightSink.records[len(tightSink.records)-1].Outcome; gotOutcome != observe.UsageOutcomeRejected {
		t.Fatalf("decode budget usage outcome = %q, want %q", gotOutcome, observe.UsageOutcomeRejected)
	}
}

func TestEventSizesUnderStatementLimit(t *testing.T) {
	ctx := t.Context()
	const dev = "0123456789abcdef0123456789abcdef"
	hub, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if err := hub.RegisterSource(ctx, "src", dev, "claude-code", "/tmp/sizes.jsonl"); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, maxSQLiteLimitLength+65536)
	_, _ = rand.New(rand.NewSource(42)).Read(data)
	raw := `{"message":"` + base64.StdEncoding.EncodeToString(data) + `"}`
	ev := store.Event{End: int64(len(raw) + 1), NativeID: "large", Kind: "user", Role: "user", Text: "日本", RawJSON: raw, Metadata: "{}", ParserVersion: 1}
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "src", DeviceID: dev, Events: []store.Event{ev}}); err != nil {
		t.Fatal(err)
	}
	for _, layout := range []string{"plain", "live", "packed"} {
		t.Run(layout, func(t *testing.T) {
			switch layout {
			case "live":
				if err := hub.EnableArchiveStorage(ctx); err != nil {
					t.Fatal(err)
				}
			case "packed":
				if res, err := hub.PackArchive(ctx, store.ArchivePackOptions{}); err != nil || res.EventsPacked != 1 {
					t.Fatalf("%+v %v", res, err)
				}
			}
			readers, err := hub.Reader()
			if err != nil {
				t.Fatal(err)
			}
			defer readers.Close()
			eng := New(readers, hub, Options{})
			q := "SELECT text_bytes,raw_json_bytes,metadata_bytes FROM event_sizes WHERE id=1"
			res, err := eng.Query(ctx, q)
			if err != nil || res.RowCount != 1 || fmt.Sprint(res.Rows[0]) != fmt.Sprintf("[6 %d 2]", len(raw)) {
				t.Fatalf("sizes: %+v %v", res, err)
			}
			if layout == "packed" {
				tight := New(readers, hub, Options{MaxDecodeBytes: 64})
				if _, err := tight.Query(ctx, q); !errors.Is(err, store.ErrArchiveDecodeBudget) {
					t.Fatalf("budget: %v", err)
				}
				if _, err := eng.Query(ctx, "SELECT raw_json FROM events"); err == nil {
					t.Fatal("unbounded read")
				}
			}
		})
	}
}
