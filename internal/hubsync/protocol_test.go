package hubsync

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/workspace"
)

const (
	testDevice = "0123456789abcdef0123456789abcdef"
	testSource = "fedcba0987654321fedcba0987654321"
)

func testRecords() []Record {
	return []Record{
		{Offset: 0, JSON: []byte(`{"type":"user","sessionId":"s","message":{"role":"user","content":"one"}}`)},
		{Offset: 0, JSON: []byte(`{"type":"assistant","sessionId":"s"}`)},
	}
}

func withEnds(rs []Record) []Record {
	out := make([]Record, len(rs))
	copy(out, rs)
	for i := range out {
		if i > 0 {
			out[i].Offset = out[i-1].End()
		}
	}
	return out
}

func TestProtocolRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	reg := Registration{DeviceID: testDevice, SourceID: testSource,
		Agent: "claude-code", Path: "/home/dev/.claude/projects/p/s.jsonl"}
	if err := WriteRegistration(&buf, reg); err != nil {
		t.Fatal(err)
	}
	frame, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Registration == nil || *frame.Registration != reg {
		t.Fatalf("registration round trip = %+v, %v", frame.Registration, err)
	}

	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[len(records)-1].End(), Records: records}
	if err := WriteBatch(&buf, batch); err != nil {
		t.Fatal(err)
	}
	frame, err = ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	got := frame.Batch
	if got == nil {
		t.Fatal("batch frame did not decode")
	}
	if got.DeviceID != batch.DeviceID || got.SourceID != batch.SourceID ||
		got.Start != batch.Start || got.End != batch.End || len(got.Records) != len(batch.Records) {
		t.Fatalf("batch round trip = %+v", got)
	}
	for i := range got.Records {
		if got.Records[i].Offset != batch.Records[i].Offset ||
			!bytes.Equal(got.Records[i].JSON, batch.Records[i].JSON) {
			t.Fatalf("record %d round trip = %+v", i, got.Records[i])
		}
		if end := got.Records[i].End(); end != got.Records[i].Offset+int64(len(got.Records[i].JSON))+1 {
			t.Fatalf("record %d End = %d", i, end)
		}
	}

	for _, ack := range []Ack{
		{Cursor: 6528, Inserted: 16},
		{Stopped: true, Cursor: 1094, StopOffset: 1094, Stop: "claudecode: source stops at offset 1094: record is not valid JSON"},
	} {
		if err := WriteAck(&buf, ack); err != nil {
			t.Fatal(err)
		}
		gotAck, perr, err := ReadReply(&buf)
		if err != nil || perr != nil {
			t.Fatalf("ack round trip = %+v, %v, %v", gotAck, perr, err)
		}
		if gotAck != ack {
			t.Fatalf("ack round trip = %+v, want %+v", gotAck, ack)
		}
	}

	if err := WriteError(&buf, CodeRejected, "gap at 42"); err != nil {
		t.Fatal(err)
	}
	_, perr, err := ReadReply(&buf)
	if err != nil || perr == nil || perr.Code != CodeRejected || perr.Message != "gap at 42" {
		t.Fatalf("error round trip = %v, %+v", err, perr)
	}
}

func TestReadFrameRejectsBrokenFrames(t *testing.T) {
	oversizedRecord := make([]byte, 0, 64)
	oversizedRecord = append(oversizedRecord, 'B', ProtocolVersion)
	oversizedRecord = appendLen16(oversizedRecord, testDevice)
	oversizedRecord = append(oversizedRecord, testDevice...)
	oversizedRecord = appendLen16(oversizedRecord, testSource)
	oversizedRecord = append(oversizedRecord, testSource...)
	oversizedRecord = append(oversizedRecord, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 16, 0, 0, 0, 1)
	oversizedRecord = append(oversizedRecord, 0, 0, 0, 0, 0, 0, 0, 0)
	var badLen [4]byte
	binary.BigEndian.PutUint32(badLen[:], uint32(MaxRecordBytes+1))
	oversizedRecord = append(oversizedRecord, badLen[:]...)

	oversizedPath := []byte{'R', ProtocolVersion}
	oversizedPath = appendLen16(oversizedPath, testDevice)
	oversizedPath = append(oversizedPath, testDevice...)
	oversizedPath = appendLen16(oversizedPath, testSource)
	oversizedPath = append(oversizedPath, testSource...)
	oversizedPath = appendLen16(oversizedPath, "claude-code")
	oversizedPath = append(oversizedPath, "claude-code"...)
	oversizedPath = binary.BigEndian.AppendUint32(oversizedPath, uint32(maxPathLen+1))

	for _, tc := range []struct {
		name  string
		frame []byte
		want  error
		sub   string
	}{
		{"bad marker", []byte{'X', ProtocolVersion}, nil, "bad frame marker"},
		{"bad version", []byte{'B', ProtocolVersion + 1}, ErrVersion, "version"},
		{"truncated", []byte{'B', ProtocolVersion, 0}, nil, "read frame"},
		{"empty device", append([]byte{'R', ProtocolVersion, 0, 0}, 2), nil, "empty device ID"},
		{"oversized record length", oversizedRecord, ErrTooLarge, "record"},
		{"oversized path length", oversizedPath, ErrTooLarge, "path length"},
	} {
		_, err := ReadFrame(bytes.NewReader(tc.frame))
		if err == nil {
			t.Fatalf("%s: decode succeeded, want failure", tc.name)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v; want %v", tc.name, err, tc.want)
		}
		if tc.sub != "" && !strings.Contains(err.Error(), tc.sub) {
			t.Fatalf("%s: err = %v; want text %q", tc.name, err, tc.sub)
		}
	}
}

func TestReadFrameRejectsOversizedBatch(t *testing.T) {
	head := func(start, end int64, count uint32) []byte {
		b := []byte{'B', ProtocolVersion}
		b = appendLen16(b, testDevice)
		b = append(b, testDevice...)
		b = appendLen16(b, testSource)
		b = append(b, testSource...)
		var wide [8]byte
		binary.BigEndian.PutUint64(wide[:], uint64(start))
		b = append(b, wide[:]...)
		binary.BigEndian.PutUint64(wide[:], uint64(end))
		b = append(b, wide[:]...)
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], count)
		b = append(b, n[:]...)
		return b
	}
	if _, err := ReadFrame(bytes.NewReader(head(0, MaxBatchBytes+1, 0))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("span error = %v; want ErrTooLarge", err)
	}
	if _, err := ReadFrame(bytes.NewReader(head(-1, 0, 0))); err == nil || !strings.Contains(err.Error(), "negative") {
		t.Fatalf("negative start error = %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader(head(5, 1, 0))); err == nil || !strings.Contains(err.Error(), "precedes") {
		t.Fatalf("inverted range error = %v", err)
	}
	count := MaxRecords + 1
	if _, err := ReadFrame(bytes.NewReader(head(0, 0, uint32(count)))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("count error = %v; want ErrTooLarge", err)
	}

	record := bytes.Repeat([]byte{'x'}, MaxRecordBytes)
	var recordHead [batchRecordFrameBytes]byte
	binary.BigEndian.PutUint32(recordHead[8:], uint32(MaxRecordBytes))
	stream := []io.Reader{bytes.NewReader(head(0, 0, 3))}
	for range 3 {
		stream = append(stream, bytes.NewReader(recordHead[:]), bytes.NewReader(record))
	}
	if _, err := ReadFrame(io.MultiReader(stream...)); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "records total") {
		t.Fatalf("three records of the record bound: err = %v; want ErrTooLarge for the total", err)
	}
}

func TestWritersRefuseOversizedFrames(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteRegistration(&buf, Registration{
		DeviceID: testDevice, SourceID: testSource, Agent: "claude-code",
		Path: strings.Repeat("p", maxPathLen+1),
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized path err = %v; want ErrTooLarge", err)
	}
	big := strings.Repeat("x", int(MaxRecordBytes)+1)
	batch := Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: MaxBatchBytes, Records: []Record{
		{Offset: 0, JSON: []byte(big)},
	}}
	if err := WriteBatch(&buf, batch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized record err = %v; want ErrTooLarge", err)
	}
	batch = Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: MaxBatchBytes + 1}
	if err := WriteBatch(&buf, batch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized span err = %v; want ErrTooLarge", err)
	}
	batch = Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: 0, Records: make([]Record, MaxRecords+1)}
	if err := WriteBatch(&buf, batch); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized count err = %v; want ErrTooLarge", err)
	}
	bounded := bytes.Repeat([]byte{'x'}, MaxRecordBytes)
	batch = Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: MaxBatchBytes,
		Records: []Record{{JSON: bounded}, {JSON: bounded}, {JSON: bounded}}}
	if err := WriteBatch(&buf, batch); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "records total") {
		t.Fatalf("three records of the record bound: err = %v; want ErrTooLarge for the total", err)
	}
	if err := WriteBatch(&buf, Batch{DeviceID: "", SourceID: testSource}); err == nil {
		t.Fatal("empty device ID was framed")
	}
}

func pseudoRandom(n int, seed uint64) []byte {
	out := make([]byte, n)
	x := seed | 1
	for i := range out {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		out[i] = byte(x)
	}
	return out
}

func compressedPayload(t *testing.T, b Batch) ([]byte, []byte) {
	t.Helper()
	section := appendRecordSection(nil, b)
	return section, batchEncoder().EncodeAll(section, nil)
}

func streamedZstd(t *testing.T, size int) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	block := bytes.Repeat(pseudoRandom(4096, 3), (128<<10)/4096)
	for left := size; left > 0; {
		n := min(left, len(block))
		if _, err := enc.Write(block[:n]); err != nil {
			t.Fatal(err)
		}
		left -= n
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rawZBatch(b Batch, rawLen int64, payload []byte) []byte {
	out := []byte{markerZBatch, ProtocolVersion}
	out = appendLen16(out, b.DeviceID)
	out = append(out, b.DeviceID...)
	out = appendLen16(out, b.SourceID)
	out = append(out, b.SourceID...)
	out = binary.BigEndian.AppendUint64(out, uint64(b.Start))
	out = binary.BigEndian.AppendUint64(out, uint64(b.End))
	out = binary.BigEndian.AppendUint32(out, uint32(len(b.Records)))
	out = binary.BigEndian.AppendUint64(out, uint64(rawLen))
	out = binary.BigEndian.AppendUint32(out, uint32(len(payload)))
	return append(out, payload...)
}

func TestCompressedBatchRoundTrip(t *testing.T) {
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[len(records)-1].End(), Records: records}
	var buf bytes.Buffer
	if err := WriteBatchCompressed(&buf, batch); err != nil {
		t.Fatal(err)
	}
	if buf.Len() == 0 || buf.Bytes()[0] != markerZBatch {
		t.Fatalf("frame marker = %q; want the compressed marker %q", buf.Bytes()[0], markerZBatch)
	}
	frame, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Batch == nil {
		t.Fatal("compressed batch frame did not decode")
	}
	got := frame.Batch
	if got.DeviceID != batch.DeviceID || got.SourceID != batch.SourceID ||
		got.Start != batch.Start || got.End != batch.End || len(got.Records) != len(batch.Records) {
		t.Fatalf("compressed batch round trip = %+v", got)
	}
	for i := range got.Records {
		if got.Records[i].Offset != batch.Records[i].Offset ||
			!bytes.Equal(got.Records[i].JSON, batch.Records[i].JSON) {
			t.Fatalf("record %d round trip = %+v", i, got.Records[i])
		}
	}

	buf.Reset()
	incompressible := []Record{
		{Offset: 0, JSON: pseudoRandom(4096, 1)},
		{Offset: 0, JSON: pseudoRandom(4096, 2)},
	}
	incompressible = withEnds(incompressible)
	plain := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: incompressible[len(incompressible)-1].End(), Records: incompressible}
	if err := WriteBatchCompressed(&buf, plain); err != nil {
		t.Fatal(err)
	}
	if buf.Bytes()[0] != markerBatch {
		t.Fatalf("incompressible batch marker = %q; want the plain marker %q", buf.Bytes()[0], markerBatch)
	}
	frame, err = ReadFrame(&buf)
	if err != nil || frame.Batch == nil {
		t.Fatalf("plain fallback decode = %+v, %v", frame.Batch, err)
	}

	buf.Reset()
	probe := Batch{DeviceID: testDevice, SourceID: testSource, Start: 6528, End: 6528}
	if err := WriteBatchCompressed(&buf, probe); err != nil {
		t.Fatal(err)
	}
	if buf.Bytes()[0] != markerBatch {
		t.Fatalf("empty batch marker = %q; want the plain marker %q", buf.Bytes()[0], markerBatch)
	}
}

func TestReadFrameRejectsBrokenCompressedBatches(t *testing.T) {
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[len(records)-1].End(), Records: records}
	section, payload := compressedPayload(t, batch)

	for _, tc := range []struct {
		name string
		why  error
		sub  string
	}{
		{"declared length too small", ErrTooLarge, "expands past"},
		{"declared length too large", nil, "decodes to"},
		{"declared length past the bound", ErrTooLarge, "payload bytes"},
		{"truncated compressed stream", nil, "decompress"},
		{"corrupt compressed stream", nil, "decompress"},
		{"expansion past the declared length", ErrTooLarge, "expands past"},
		{"stream with no content size past the declared length", ErrTooLarge, "expands past"},
		{"oversized compressed payload", ErrTooLarge, "compressed batch payload"},
		{"trailing record-section bytes", nil, "trailing bytes"},
	} {
		var frame []byte
		switch tc.name {
		case "declared length too small":
			frame = rawZBatch(batch, int64(len(section))-1, payload)
		case "declared length too large":
			frame = rawZBatch(batch, int64(len(section))+1, payload)
		case "declared length past the bound":
			bound := int64(MaxBatchBytes) + int64(len(batch.Records))*batchRecordFrameBytes
			frame = rawZBatch(batch, bound+1, payload)
		case "truncated compressed stream":
			frame = rawZBatch(batch, int64(len(section)), payload[:len(payload)/2])
		case "corrupt compressed stream":
			bad := bytes.Clone(payload)
			bad[len(bad)/2] ^= 0xff
			frame = rawZBatch(batch, int64(len(section)), bad)
		case "expansion past the declared length":
			bomb := batchEncoder().EncodeAll(bytes.Repeat([]byte{0}, 1<<20), nil)
			frame = rawZBatch(batch, 1<<19, bomb)
		case "stream with no content size past the declared length":
			frame = rawZBatch(batch, int64(len(batch.Records))*batchRecordFrameBytes, streamedZstd(t, 1<<20))
		case "oversized compressed payload":
			head := rawZBatch(batch, int64(len(section)), nil)
			head = head[:len(head)-4]
			head = binary.BigEndian.AppendUint32(head, uint32(MaxBatchBytes+1))
			frame = head
		case "trailing record-section bytes":
			withTail := appendRecordSection(nil, batch)
			withTail = append(withTail, "trailing"...)
			frame = rawZBatch(batch, int64(len(withTail)), batchEncoder().EncodeAll(withTail, nil))
		}
		_, err := ReadFrame(bytes.NewReader(frame))
		if err == nil {
			t.Fatalf("%s: decode succeeded, want failure", tc.name)
		}
		if tc.why != nil && !errors.Is(err, tc.why) {
			t.Fatalf("%s: err = %v; want %v", tc.name, err, tc.why)
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Fatalf("%s: err = %v; want text %q", tc.name, err, tc.sub)
		}
	}

	var valid bytes.Buffer
	if err := WriteBatchCompressed(&valid, batch); err != nil {
		t.Fatal(err)
	}
	frame := valid.Bytes()
	for cut := 1; cut < len(frame); cut++ {
		if _, err := ReadFrame(bytes.NewReader(frame[:cut])); err == nil {
			t.Fatalf("prefix of %d bytes decoded, want failure", cut)
		}
	}
}

func badHuffmanWeightsFrame(t testing.TB) []byte {
	t.Helper()
	payload, err := os.ReadFile("testdata/zstd-bad-weights-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[1].End(), Records: records}
	return rawZBatch(batch, 1<<20, payload)
}

func TestReadFrameRejectsBadHuffmanWeights(t *testing.T) {
	_, err := ReadFrame(bytes.NewReader(badHuffmanWeightsFrame(t)))
	if err == nil || !strings.Contains(err.Error(), "decompress batch payload: corrupt input: weights tableLog too big") {
		t.Fatalf("err = %v, want a decompression error for the bad Huffman weight table", err)
	}
}

func TestReadFrameRejectsInconsistentCompressedBatches(t *testing.T) {
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[len(records)-1].End(), Records: records}
	section, payload := compressedPayload(t, batch)
	framing := int64(len(batch.Records)) * batchRecordFrameBytes
	if int64(len(section)) <= framing {
		t.Fatalf("fixture section = %d bytes, want more than its %d framing bytes", len(section), framing)
	}
	lastAt := batchRecordFrameBytes + len(records[0].JSON)
	cutLastRecord := func(keep int) []byte {
		cut := section[:lastAt+keep]
		return rawZBatch(batch, int64(len(cut)), batchEncoder().EncodeAll(cut, nil))
	}
	edited := func(edit func(section []byte)) []byte {
		altered := appendRecordSection(nil, batch)
		edit(altered)
		return rawZBatch(batch, int64(len(altered)), batchEncoder().EncodeAll(altered, nil))
	}
	solo := batch
	solo.Records = records[:1]
	none := batch
	none.Records = nil

	for _, tc := range []struct {
		name  string
		frame []byte
		why   error
		sub   string
	}{
		{"payload shorter than the record headers",
			rawZBatch(batch, framing-1, payload), nil, "want at least"},
		{"payload for a batch without records",
			rawZBatch(none, 1, payload), ErrTooLarge, "payload bytes"},
		{"single record payload past the record limit",
			rawZBatch(solo, int64(MaxRecordBytes)+batchRecordFrameBytes+1, payload), ErrTooLarge, "payload bytes"},
		{"payload ending before the last record header",
			cutLastRecord(5), nil, "ends before record 1 of 2"},
		{"payload ending inside the last record",
			cutLastRecord(13), nil, "ends inside record 1 of 2"},
		{"payload ending inside the last record payload",
			cutLastRecord(20), nil, "ends inside record 1 of 2"},
		{"record with a negative offset",
			edited(func(section []byte) {
				binary.BigEndian.PutUint64(section[:8], 1<<63)
			}), nil, "negative offset"},
		{"record past the record limit",
			edited(func(section []byte) {
				binary.BigEndian.PutUint32(section[8:], uint32(MaxRecordBytes+1))
			}), ErrTooLarge, "batch record 0"},
	} {
		_, err := ReadFrame(bytes.NewReader(tc.frame))
		if err == nil {
			t.Fatalf("%s: decode succeeded, want failure", tc.name)
		}
		if tc.why != nil && !errors.Is(err, tc.why) {
			t.Fatalf("%s: err = %v; want %v", tc.name, err, tc.why)
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Fatalf("%s: err = %v; want text %q", tc.name, err, tc.sub)
		}
	}
}

func TestCompressedBatchRecordsSliceTheDecodedPayload(t *testing.T) {
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[len(records)-1].End(), Records: records}
	var buf bytes.Buffer
	if err := WriteBatchCompressed(&buf, batch); err != nil {
		t.Fatal(err)
	}
	frame, err := ReadFrame(&buf)
	if err != nil || frame.Batch == nil {
		t.Fatalf("compressed batch decode = %+v, %v", frame.Batch, err)
	}
	got := frame.Batch.Records
	if len(got) != len(records) {
		t.Fatalf("records = %d, want %d", len(got), len(records))
	}
	for i := range got {
		if got[i].Offset != records[i].Offset || !bytes.Equal(got[i].JSON, records[i].JSON) {
			t.Fatalf("record %d = %+v", i, got[i])
		}
		if cap(got[i].JSON) != len(got[i].JSON) {
			t.Fatalf("record %d JSON keeps %d bytes of capacity for %d bytes; want no reach past its own payload",
				i, cap(got[i].JSON), len(got[i].JSON))
		}
	}
}

type sizedReader struct {
	r     io.Reader
	max   int
	reads int
}

func (s *sizedReader) Read(p []byte) (int, error) {
	s.reads++
	s.max = max(s.max, len(p))
	return s.r.Read(p)
}

type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestFrameReaderGrowsLargePayloadsAsTheyArrive(t *testing.T) {
	big := pseudoRandom(1<<20, 7)
	batch := Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: int64(len(big) + 1),
		Records: []Record{{Offset: 0, JSON: big}}}
	var buf bytes.Buffer
	if err := WriteBatch(&buf, batch); err != nil {
		t.Fatal(err)
	}

	sized := &sizedReader{r: bytes.NewReader(buf.Bytes())}
	frame, err := ReadFrame(sized)
	if err != nil || frame.Batch == nil || !bytes.Equal(frame.Batch.Records[0].JSON, big) {
		t.Fatalf("large record decode = %+v, %v", frame.Batch, err)
	}
	if sized.max > chunkedPayloadBytes {
		t.Fatalf("largest read buffer = %d bytes, want at most %d per chunk", sized.max, chunkedPayloadBytes)
	}
	if want := (len(big) + chunkedPayloadBytes - 1) / chunkedPayloadBytes; sized.reads < want {
		t.Fatalf("payload arrived in %d reads, want at least %d chunks", sized.reads, want)
	}

	wire := errors.New("hubsync test: connection reset")
	cut := buf.Len() - 1
	if _, err := ReadFrame(&failingReader{data: buf.Bytes()[:cut], err: io.ErrUnexpectedEOF}); err == nil ||
		!strings.Contains(err.Error(), "read frame") {
		t.Fatalf("short payload err = %v; want a read frame error", err)
	}
	if _, err := ReadFrame(&failingReader{data: buf.Bytes()[:cut-300000], err: wire}); !errors.Is(err, wire) {
		t.Fatalf("failed payload err = %v; want the transport error", err)
	}
}

func rawAck(status byte, cursor, inserted, stopOffset int64, stop string) []byte {
	out := []byte{markerAck, ProtocolVersion, status}
	for _, v := range []int64{cursor, inserted, stopOffset} {
		out = binary.BigEndian.AppendUint64(out, uint64(v))
	}
	out = appendLen16(out, stop)
	return append(out, stop...)
}

func TestReadReplyRejectsOutOfRangeAcks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame []byte
		sub   string
	}{
		{"status 2", rawAck(2, 0, 0, 0, ""), "status 2"},
		{"negative cursor", rawAck(0, -1, 0, 0, ""), "must not be negative"},
		{"negative inserted count", rawAck(0, 0, -1, 0, ""), "must not be negative"},
		{"negative stop offset", rawAck(1, 0, 0, -1, "stopped"), "must not be negative"},
	} {
		ack, perr, err := ReadReply(bytes.NewReader(tc.frame))
		if err == nil || ack != (Ack{}) || perr != nil {
			t.Fatalf("%s: ack = %+v, err = %v, peer error = %+v; want a protocol error", tc.name, ack, err, perr)
		}
		if !strings.HasPrefix(err.Error(), "hubsync: ack") || !strings.Contains(err.Error(), tc.sub) {
			t.Fatalf("%s: err = %v; want an ack error with text %q", tc.name, err, tc.sub)
		}
	}
	for _, status := range []byte{0, 1} {
		ack, perr, err := ReadReply(bytes.NewReader(rawAck(status, 5, 2, 0, "")))
		if err != nil || perr != nil || ack.Cursor != 5 || ack.Inserted != 2 || ack.Stopped != (status == 1) {
			t.Fatalf("status %d: ack = %+v, err = %v, peer error = %+v", status, ack, err, perr)
		}
	}
}

func TestCompressedBatchFallsBackPastThePayloadLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 64 MiB incompressible batch")
	}
	const count = MaxRecords
	const size = (MaxBatchBytes - count) / count
	const plain = count * size
	random := make([]byte, plain)
	if _, err := cryptorand.Read(random); err != nil {
		t.Fatal(err)
	}
	clear(random[plain-(256<<10):])
	records := make([]Record, count)
	for i := range records {
		records[i] = Record{Offset: int64(i) * (size + 1), JSON: random[i*size : (i+1)*size : (i+1)*size]}
	}
	batch := Batch{DeviceID: testDevice, SourceID: testSource, Start: 0, End: int64(MaxBatchBytes),
		Records: records}
	section := make([]byte, 0, int64(count)*(size+batchRecordFrameBytes))
	section = appendRecordSection(section, batch)
	comp := batchEncoder().EncodeAll(section, nil)
	if len(comp) <= MaxBatchBytes || len(comp) >= len(section) {
		t.Fatalf("fixture compresses %d bytes to %d; want a size between %d and the section length",
			len(section), len(comp), MaxBatchBytes)
	}

	var buf bytes.Buffer
	if err := WriteBatchCompressed(&buf, batch); err != nil {
		t.Fatal(err)
	}
	if buf.Bytes()[0] != markerBatch {
		t.Fatalf("oversized compression marker = %q; want the plain marker %q", buf.Bytes()[0], markerBatch)
	}
	frame, err := ReadFrame(&buf)
	if err != nil || frame.Batch == nil || len(frame.Batch.Records) != count ||
		!bytes.Equal(frame.Batch.Records[count-1].JSON, records[count-1].JSON) {
		t.Fatalf("plain fallback decode = %d records, %v", len(frame.Batch.Records), err)
	}
}

func TestCapabilityFrames(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCapabilities(&buf, CapZstdBatches); err != nil {
		t.Fatal(err)
	}
	frame, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Capabilities == nil || *frame.Capabilities != CapZstdBatches {
		t.Fatalf("capability frame = %+v", frame.Capabilities)
	}

	buf.Reset()
	if err := WriteWelcome(&buf, CapZstdBatches); err != nil {
		t.Fatal(err)
	}
	caps, perr, err := ReadWelcome(&buf)
	if err != nil || perr != nil || caps != CapZstdBatches {
		t.Fatalf("welcome = %v, %+v, %v", caps, perr, err)
	}

	buf.Reset()
	if err := WriteError(&buf, CodeMalformed, "bad frame marker 'V'"); err != nil {
		t.Fatal(err)
	}
	caps, perr, err = ReadWelcome(&buf)
	if err != nil || perr == nil || perr.Code != CodeMalformed || caps != 0 {
		t.Fatalf("welcome over error = %v, %+v, %v", caps, perr, err)
	}

	buf.Reset()
	if err := WriteCapabilities(&buf, 0); err == nil {
		t.Fatal("zero capability mask was framed")
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{markerCaps, ProtocolVersion, 0, 0})); err == nil ||
		!strings.Contains(err.Error(), "no capabilities") {
		t.Fatalf("zero capability mask err = %v", err)
	}
	if _, _, err := ReadWelcome(bytes.NewReader([]byte{markerAck, ProtocolVersion})); err == nil ||
		!strings.Contains(err.Error(), "bad welcome marker") {
		t.Fatalf("bad welcome marker err = %v", err)
	}
}

func readFrameSeeds(t testing.TB) [][]byte {
	t.Helper()
	records := withEnds(testRecords())
	batch := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: records[1].End(), Records: records}
	repeated := []byte(`{"type":"user","sessionId":"s","message":{"role":"user","content":"a line that repeats, so the encoder finds matches"}}`)
	repetitive := make([]Record, 32)
	for i := range repetitive {
		repetitive[i].JSON = repeated
	}
	repetitive = withEnds(repetitive)
	repeatable := Batch{DeviceID: testDevice, SourceID: testSource,
		Start: 0, End: repetitive[len(repetitive)-1].End(), Records: repetitive}
	var seeds [][]byte
	add := func(frames ...func(io.Writer) error) {
		var buf bytes.Buffer
		for _, frame := range frames {
			if err := frame(&buf); err != nil {
				t.Fatal(err)
			}
		}
		seeds = append(seeds, buf.Bytes())
	}
	registration := func(w io.Writer) error {
		return WriteRegistration(w, Registration{DeviceID: testDevice, SourceID: testSource,
			Agent: "claude-code", Path: "/p/s.jsonl"})
	}
	plain := func(w io.Writer) error { return WriteBatch(w, batch) }
	compressed := func(w io.Writer) error { return WriteBatchCompressed(w, repeatable) }
	capabilities := func(w io.Writer) error { return WriteCapabilities(w, CapZstdBatches) }
	add(registration, plain, compressed, capabilities,
		func(w io.Writer) error { return WriteAck(w, Ack{Stopped: true, Cursor: 3, Stop: "stopped"}) },
		func(w io.Writer) error { return WriteError(w, CodeBusy, "full") })
	add(plain)
	add(compressed)
	add(capabilities)
	add(func(w io.Writer) error { return WriteQuery(w, "SELECT 1") })
	add(func(w io.Writer) error { return WriteAnnotate(w, []byte(`{"operations":[]}`)) })
	add(func(w io.Writer) error {
		return writeInvitationPayload(w, markerInvitation, maxInvitationRequest,
			InvitationRequest{Nonce: strings.Repeat("ab", invitationTokenBytes)})
	})
	add(func(w io.Writer) error {
		return WriteWorkspaces(w, Workspaces{DeviceID: testDevice, Agent: "claude-code",
			Observations: []workspace.Observation{{Path: "/p", Repo: "github.com/x/y"}, {Path: "/q"}}})
	})
	add(func(w io.Writer) error {
		return WriteSourceWorkspace(w, SourceWorkspace{DeviceID: testDevice, SourceID: testSource,
			Path: "/brain/conversations/c1/.system_generated/logs/transcript_full.jsonl"})
	})
	add(func(w io.Writer) error { return WriteDiagnosticsRequest(w, DiagnosticsFormatVersion) })
	add(func(w io.Writer) error {
		return WriteProbes(w, Probes{DeviceID: testDevice, SourceIDs: []string{testSource}})
	})
	return append(seeds, badHuffmanWeightsFrame(t))
}

func TestReadFrameSeedsLeadWithEachFrameType(t *testing.T) {
	want := map[byte]string{
		markerRegistration:    "registration",
		markerBatch:           "batch",
		markerZBatch:          "compressed batch",
		markerCaps:            "capabilities",
		markerQuery:           "query",
		markerAnnotate:        "annotate",
		markerWorkspaces:      "workspaces",
		markerSourceWorkspace: "source workspace",
		markerDiagnostics:     "diagnostics",
		markerProbes:          "probes",
		markerInvitation:      "invitation",
	}
	led := map[byte]bool{}
	for _, seed := range readFrameSeeds(t) {
		if _, err := ReadFrame(bytes.NewReader(seed)); err != nil {
			continue
		}
		led[seed[0]] = true
	}
	for marker, name := range want {
		if !led[marker] {
			t.Errorf("no seed of FuzzReadFrame starts with a decodable %s frame", name)
		}
	}
}

func FuzzReadFrame(f *testing.F) {
	for _, seed := range readFrameSeeds(f) {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		frame, err := ReadFrame(bytes.NewReader(data))
		if err != nil {
			return
		}
		var out bytes.Buffer
		switch {
		case frame.Registration != nil:
			err = WriteRegistration(&out, *frame.Registration)
		case frame.Batch != nil:
			err = WriteBatch(&out, *frame.Batch)
		case frame.Capabilities != nil:
			err = WriteCapabilities(&out, *frame.Capabilities)
		case frame.Query != nil:
			err = WriteQuery(&out, frame.Query.SQL)
		case frame.Annotate != nil:
			err = WriteAnnotate(&out, frame.Annotate.Request)
		case frame.Workspaces != nil:
			err = WriteWorkspaces(&out, *frame.Workspaces)
		case frame.Diagnostics != nil:
			err = WriteDiagnosticsRequest(&out, frame.Diagnostics.FormatVersion)
		case frame.SourceWorkspace != nil:
			err = WriteSourceWorkspace(&out, *frame.SourceWorkspace)
		case frame.Probes != nil:
			err = WriteProbes(&out, *frame.Probes)
		case frame.Invitation != nil:
			err = writeInvitationPayload(&out, markerInvitation, maxInvitationRequest, *frame.Invitation)
		}
		if err != nil {
			return
		}
		again, err := ReadFrame(&out)
		if err != nil {
			t.Fatalf("re-decoding a re-encoded frame failed: %v", err)
		}
		if (frame.Registration == nil) != (again.Registration == nil) ||
			(frame.Batch == nil) != (again.Batch == nil) ||
			(frame.Capabilities == nil) != (again.Capabilities == nil) ||
			(frame.Query == nil) != (again.Query == nil) ||
			(frame.Annotate == nil) != (again.Annotate == nil) ||
			(frame.Workspaces == nil) != (again.Workspaces == nil) ||
			(frame.Diagnostics == nil) != (again.Diagnostics == nil) ||
			(frame.SourceWorkspace == nil) != (again.SourceWorkspace == nil) ||
			(frame.Probes == nil) != (again.Probes == nil) ||
			(frame.Invitation == nil) != (again.Invitation == nil) {
			t.Fatal("frame kind changed across the round trip")
		}
	})
}

func TestAuthFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteHello(&buf, "cred-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteRegistration(&buf, Registration{DeviceID: testDevice, SourceID: testSource,
		Agent: "claude-code", Path: "/p/s.jsonl"}); err != nil {
		t.Fatal(err)
	}
	hello, pair, err := ReadAuthFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if pair != nil || hello == nil || hello.Credential != "cred-1" {
		t.Fatalf("hello = %+v, pair = %+v; want the credential hello", hello, pair)
	}
	frame, err := ReadFrame(&buf)
	if err != nil || frame.Registration == nil {
		t.Fatalf("next frame = %+v, %v; want the registration that followed", frame, err)
	}

	buf.Reset()
	if err := WritePairRequest(&buf, "inv-1", testDevice); err != nil {
		t.Fatal(err)
	}
	hello, pair, err = ReadAuthFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if hello != nil || pair == nil || pair.Invitation != "inv-1" || pair.DeviceID != testDevice {
		t.Fatalf("hello = %+v, pair = %+v; want the pairing request", hello, pair)
	}

	buf.Reset()
	if err := WriteCredentialReply(&buf, CredentialReply{DeviceID: testDevice, Credential: "cred-1"}); err != nil {
		t.Fatal(err)
	}
	reply, perr, err := ReadCredentialReply(&buf)
	if err != nil || perr != nil || reply.DeviceID != testDevice || reply.Credential != "cred-1" {
		t.Fatalf("credential reply = %+v, %+v, %v", reply, perr, err)
	}

	if err := WriteHello(&buf, ""); err == nil {
		t.Fatal("an empty credential was framed")
	}
	if err := WriteHello(&buf, strings.Repeat("c", maxSecretLen+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized credential err = %v; want ErrTooLarge", err)
	}
	if err := WritePairRequest(&buf, "", testDevice); err == nil {
		t.Fatal("an empty invitation was framed")
	}
}

func TestReadAuthFrameRejectsBrokenFrames(t *testing.T) {
	oversized := []byte{'H', ProtocolVersion}
	oversized = appendLen16(oversized, strings.Repeat("c", maxSecretLen+1))
	oversized = append(oversized, strings.Repeat("c", maxSecretLen+1)...)
	pairFrame := func(deviceID string) []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := WritePairRequest(&buf, "inv-1", deviceID); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	for _, tc := range []struct {
		name  string
		frame []byte
		want  error
		sub   string
	}{
		{"registration first", []byte{'R', ProtocolVersion}, nil, "bad auth frame marker"},
		{"batch first", []byte{'B', ProtocolVersion}, nil, "bad auth frame marker"},
		{"bad version", []byte{'H', ProtocolVersion + 1}, ErrVersion, "version"},
		{"truncated", []byte{'P', ProtocolVersion, 0}, nil, "read"},
		{"empty credential", []byte{'H', ProtocolVersion, 0, 0}, nil, "empty credential"},
		{"oversized credential", oversized, ErrTooLarge, "credential length"},
		{"device ID with a session prefix", pairFrame(testDevice + ":ohya-synthetic"), nil, "device ID"},
		{"uppercase device ID", pairFrame("0123456789ABCDEF0123456789ABCDEF"), nil, "device ID"},
		{"short device ID", pairFrame(testDevice[:31]), nil, "device ID"},
		{"long device ID", pairFrame(testDevice + "0"), nil, "device ID"},
		{"word as device ID", pairFrame("laptop"), nil, "device ID"},
	} {
		_, _, err := ReadAuthFrame(bytes.NewReader(tc.frame))
		if err == nil {
			t.Fatalf("%s: decode succeeded, want failure", tc.name)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v; want %v", tc.name, err, tc.want)
		}
		if tc.sub != "" && !strings.Contains(err.Error(), tc.sub) {
			t.Fatalf("%s: err = %v; want text %q", tc.name, err, tc.sub)
		}
	}
}

func FuzzReadAuthFrame(f *testing.F) {
	var buf bytes.Buffer
	if err := WriteHello(&buf, "cred-1"); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	buf.Reset()
	if err := WritePairRequest(&buf, "inv-1", testDevice); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	buf.Reset()
	if err := WritePairRequest(&buf, "inv-1", testDevice+":ohya-synthetic"); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	f.Add([]byte{'H', ProtocolVersion, 0})
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, data []byte) {
		hello, pair, err := ReadAuthFrame(bytes.NewReader(data))
		if err != nil {
			return
		}
		if hello == nil && pair == nil {
			t.Fatal("a decoded frame carries neither hello nor pairing request")
		}
		if (hello == nil) == (pair == nil) {
			t.Fatal("a decoded frame carries both a hello and a pairing request")
		}
		if pair != nil && !device.ValidID(pair.DeviceID) {
			t.Fatalf("a decoded pairing request carries the device ID %q", pair.DeviceID)
		}
	})
}

func stalledPairHub(t *testing.T) (net.Conn, <-chan struct{}) {
	t.Helper()
	client, hub := net.Pipe()
	release := make(chan struct{})
	requested := make(chan struct{})
	t.Cleanup(func() {
		client.Close()
		hub.Close()
		close(release)
	})
	go func() {
		_, _, err := ReadAuthFrame(hub)
		close(requested)
		if err == nil {
			<-release
		}
	}()
	return client, requested
}

func awaitPairRequest(t *testing.T, requested <-chan struct{}) {
	t.Helper()
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("Pair never sent its pairing request")
	}
}

func awaitPairEnd(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Pair is still blocked on the stalled hub")
		return nil
	}
}

func wantBoundedDeadline(t *testing.T, tracked *deadlineTrackingConn) time.Time {
	t.Helper()
	deadlines := tracked.recordedDeadlines()
	if len(deadlines) == 0 || deadlines[0].IsZero() {
		t.Fatalf("recorded deadlines = %v; want a deadline that bounds the wait", deadlines)
	}
	return deadlines[0]
}

func wantClearedDeadline(t *testing.T, tracked *deadlineTrackingConn) {
	t.Helper()
	deadlines := tracked.recordedDeadlines()
	if len(deadlines) < 2 {
		t.Fatalf("recorded deadlines = %v; want a bound and a cleared deadline", deadlines)
	}
	if last := deadlines[len(deadlines)-1]; !last.IsZero() {
		t.Fatalf("last SetDeadline = %v; want it cleared", last)
	}
}

func TestPairStopsWhenItsContextEnds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(context.Context) (context.Context, context.CancelFunc)
		cancel  bool
		want    error
	}{
		{"canceled", context.WithCancel, true, context.Canceled},
		{"deadline passed", func(parent context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(parent, 50*time.Millisecond)
		}, false, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawClient, requested := stalledPairHub(t)
			tracked := &deadlineTrackingConn{Conn: rawClient}
			ctx, cancel := tc.arrange(context.Background())
			defer cancel()

			done := make(chan error, 1)
			go func() {
				_, err := Pair(ctx, tracked, "inv-1", testDevice)
				done <- err
			}()
			awaitPairRequest(t, requested)
			ended := time.Now()
			if tc.cancel {
				cancel()
			}

			select {
			case err := <-done:
				var ne net.Error
				timedOut := errors.As(err, &ne) && ne.Timeout()
				if !errors.Is(err, tc.want) && !(tc.want == context.DeadlineExceeded && timedOut) {
					t.Fatalf("Pair err = %v; want %v", err, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Pair is still blocked on the stalled hub after its context ended")
			}
			if waited := time.Since(ended); waited > 2*time.Second {
				t.Fatalf("Pair returned %s after its context ended; want it at once", waited)
			}
			wantClearedDeadline(t, tracked)
		})
	}
}

func TestPairBoundsItsWait(t *testing.T) {
	t.Run("by the remote timeout", func(t *testing.T) {
		rawClient, requested := stalledPairHub(t)
		tracked := &deadlineTrackingConn{Conn: rawClient}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		started := time.Now()
		go func() {
			_, err := Pair(ctx, tracked, "inv-1", testDevice)
			done <- err
		}()
		awaitPairRequest(t, requested)
		deadline := wantBoundedDeadline(t, tracked)
		cancel()
		if err := awaitPairEnd(t, done); !errors.Is(err, context.Canceled) {
			t.Fatalf("Pair err = %v; want context.Canceled", err)
		}
		if wait := deadline.Sub(started); wait < DefaultRemoteTimeout || wait > DefaultRemoteTimeout+5*time.Second {
			t.Fatalf("Pair bounds its wait to %s from its start; want %s", wait, DefaultRemoteTimeout)
		}
	})

	t.Run("by the context deadline", func(t *testing.T) {
		rawClient, requested := stalledPairHub(t)
		tracked := &deadlineTrackingConn{Conn: rawClient}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		wantDeadline, _ := ctx.Deadline()
		done := make(chan error, 1)
		go func() {
			_, err := Pair(ctx, tracked, "inv-1", testDevice)
			done <- err
		}()
		awaitPairRequest(t, requested)
		deadline := wantBoundedDeadline(t, tracked)
		cancel()
		if err := awaitPairEnd(t, done); !errors.Is(err, context.Canceled) {
			t.Fatalf("Pair err = %v; want context.Canceled", err)
		}
		if !deadline.Equal(wantDeadline) {
			t.Fatalf("Pair waits until %v; want the context deadline %v", deadline, wantDeadline)
		}
	})
}

func TestPairRefusesAnEndedContextBeforeItWrites(t *testing.T) {
	client, hub := net.Pipe()
	defer hub.Close()
	defer client.Close()
	tracked := &deadlineTrackingConn{Conn: client}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Pair(ctx, tracked, "inv-1", testDevice)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Pair err = %v; want context.Canceled", err)
	}
	if deadlines := tracked.recordedDeadlines(); len(deadlines) != 0 {
		t.Fatalf("Pair touched the connection's deadlines %v after its context had ended", deadlines)
	}
}

func TestPairClearsItsDeadline(t *testing.T) {
	client, hub := net.Pipe()
	defer hub.Close()
	defer client.Close()
	go func() {
		_, pair, err := ReadAuthFrame(hub)
		if err != nil {
			return
		}
		_ = WriteCredentialReply(hub, CredentialReply{DeviceID: pair.DeviceID, Credential: "cred-1"})
	}()
	tracked := &deadlineTrackingConn{Conn: client}

	secret, err := Pair(context.Background(), tracked, "inv-1", testDevice)
	if err != nil || secret != "cred-1" {
		t.Fatalf("Pair = %q, %v; want cred-1", secret, err)
	}
	deadlines := tracked.recordedDeadlines()
	if len(deadlines) != 2 || deadlines[0].IsZero() || !deadlines[1].IsZero() {
		t.Fatalf("deadlines = %v; want one bound deadline and then a cleared one", deadlines)
	}
}

func TestQueryAnnotateFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteQuery(&buf, "SELECT count(*) FROM events"); err != nil {
		t.Fatal(err)
	}
	frame, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Query == nil || frame.Query.SQL != "SELECT count(*) FROM events" {
		t.Fatalf("query round trip = %+v", frame.Query)
	}

	request := []byte(`{"operations":[{"op":"delete","event_id":1,"namespace":"t","key":"k"}]}`)
	if err := WriteAnnotate(&buf, request); err != nil {
		t.Fatal(err)
	}
	frame, err = ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Annotate == nil || !bytes.Equal(frame.Annotate.Request, request) {
		t.Fatalf("annotate round trip = %+v", frame.Annotate)
	}

	if err := WriteAck(&buf, Ack{}); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadQueryReply(&buf); err == nil ||
		!strings.Contains(err.Error(), "bad query reply marker") || perr != nil {
		t.Fatalf("ack as query reply = %+v, %v", perr, err)
	}
	buf.Reset()
	if err := WriteError(&buf, CodeRejected, "no"); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadAnnotateReply(&buf); err != nil || perr == nil || perr.Code != CodeRejected {
		t.Fatalf("error as annotate reply = %+v, %+v, %v", store.AnnotateResult{}, perr, err)
	}

	if err := WriteQuery(&buf, ""); !errors.Is(err, memory.ErrEmptyQuery) {
		t.Fatalf("empty query error = %v; want ErrEmptyQuery", err)
	}
	for _, sql := range []string{
		strings.Repeat("a", MaxQueryBytes+1),
		strings.Repeat(" ", MaxQueryBytes+1),
		strings.Repeat("a", MaxQueryBytes) + "\x00",
		strings.Repeat("a", MaxQueryBytes) + "; SELECT 2",
	} {
		if err := WriteQuery(&buf, sql); !errors.Is(err, ErrTooLarge) || !errors.Is(err, memory.ErrQueryTooLarge) {
			t.Fatalf("query of %d bytes = %v; want ErrTooLarge and ErrQueryTooLarge above the bound, also when the statement check would refuse it", len(sql), err)
		}
	}
	if err := WriteAnnotate(&buf, nil); err == nil {
		t.Fatal("empty annotate request was written")
	}
	if err := WriteAnnotate(&buf, make([]byte, MaxAnnotateRequestBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized annotate error = %v", err)
	}

	declared := func(marker byte, n uint32) *bytes.Buffer {
		var b bytes.Buffer
		b.Write([]byte{marker, ProtocolVersion})
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], n)
		b.Write(l[:])
		return &b
	}
	if _, err := ReadFrame(declared('Q', MaxQueryBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized query frame error = %v", err)
	}
	if _, err := ReadFrame(declared('N', MaxAnnotateRequestBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized annotate frame error = %v", err)
	}
	if _, err := ReadFrame(declared('Q', 0)); err == nil || !strings.Contains(err.Error(), "no SQL text") {
		t.Fatalf("empty query frame error = %v", err)
	}
	if _, err := ReadFrame(declared('N', 0)); err == nil || !strings.Contains(err.Error(), "no request JSON") {
		t.Fatalf("empty annotate frame error = %v", err)
	}

	big := bytes.NewBuffer([]byte{markerQueryResult, ProtocolVersion})
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(MaxQueryResultBytes+1))
	big.Write(l[:])
	if _, _, err := ReadQueryReply(big); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized result error = %v", err)
	}

	hostile := bytes.NewBuffer([]byte{markerAnnotateRes, ProtocolVersion})
	var wide [8]byte
	binary.BigEndian.PutUint64(wide[:], 1<<40)
	hostile.Write(wide[:])
	binary.BigEndian.PutUint64(wide[:], 0)
	hostile.Write(wide[:])
	if _, _, err := ReadAnnotateReply(hostile); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("hostile annotate counts error = %v", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestPayloadFramesWireFormatAndWriteErrors(t *testing.T) {
	cases := []struct {
		name      string
		write     func(io.Writer) error
		marker    byte
		payload   string
		transport bool
	}{
		{"query", func(w io.Writer) error { return WriteQuery(w, "SELECT 1") }, 'Q', "SELECT 1", true},
		{"annotate", func(w io.Writer) error { return WriteAnnotate(w, []byte("{}")) }, 'N', "{}", true},
		{"result", func(w io.Writer) error { return WriteQueryResult(w, memory.Result{}) }, 'S', `{"columns":null,"rows":null,"row_count":0,"truncated":false,"elapsed_ms":0,"output_bytes":0}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			if err := tc.write(&b); err != nil {
				t.Fatal(err)
			}
			want := []byte{tc.marker, ProtocolVersion, 0, 0, 0, byte(len(tc.payload))}
			want = append(want, tc.payload...)
			if !bytes.Equal(b.Bytes(), want) {
				t.Fatalf("frame = %x, want %x", b.Bytes(), want)
			}
			err := tc.write(failingWriter{})
			if !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, ErrTransport) != tc.transport {
				t.Fatalf("write error = %v; want the closed pipe, a transport failure only for a device request (want %t)", err, tc.transport)
			}
		})
	}
	oversized := map[string]error{
		"query":    WriteQuery(failingWriter{}, strings.Repeat("x", MaxQueryBytes+1)),
		"annotate": WriteAnnotate(failingWriter{}, make([]byte, MaxAnnotateRequestBytes+1)),
	}
	for name, err := range oversized {
		if !errors.Is(err, ErrTooLarge) || errors.Is(err, ErrTransport) {
			t.Fatalf("oversized %s = %v; want ErrTooLarge alone: the request never reached the transport", name, err)
		}
	}
	refused := map[string]error{
		"query":    WriteQuery(failingWriter{}, ""),
		"annotate": WriteAnnotate(failingWriter{}, nil),
	}
	for name, err := range refused {
		if errors.Is(err, ErrTransport) || errors.Is(err, ErrTooLarge) {
			t.Fatalf("empty %s = %v; want the refusal of the device and not a transport failure", name, err)
		}
	}
	if !errors.Is(refused["query"], memory.ErrEmptyQuery) || !errors.Is(refused["annotate"], memory.ErrAnnotateRejected) {
		t.Fatalf("an empty request = %v, %v; want the errors of the engine for the same request", refused["query"], refused["annotate"])
	}
}

func TestProbesRoundTripAndBounds(t *testing.T) {
	var buf bytes.Buffer
	req := Probes{DeviceID: testDevice, SourceIDs: []string{testSource, "11111111111111111111111111111111"}}
	if err := WriteProbes(&buf, req); err != nil {
		t.Fatal(err)
	}
	frame, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Probes == nil || frame.Probes.DeviceID != req.DeviceID || len(frame.Probes.SourceIDs) != 2 {
		t.Fatalf("probes round trip = %+v", frame.Probes)
	}

	reply := ProbesReply{
		Entries: []store.SourceProbe{
			{Status: store.SourceProbeKnown, Cursor: 4096},
			{Status: store.SourceProbeUnknown},
			{Status: store.SourceProbeOwnership, Message: "held by another device"},
			{Status: store.SourceProbePurged, Message: "purged by owner"},
		},
	}
	buf.Reset()
	if err := WriteProbesReply(&buf, reply); err != nil {
		t.Fatal(err)
	}
	gotReply, perr, err := ReadProbesReply(&buf)
	if err != nil || perr != nil || len(gotReply.Entries) != 4 {
		t.Fatalf("probes reply round trip = %+v, %v, %v", gotReply, perr, err)
	}
	for i := range reply.Entries {
		if gotReply.Entries[i] != reply.Entries[i] {
			t.Fatalf("entry[%d] = %+v, want %+v", i, gotReply.Entries[i], reply.Entries[i])
		}
	}

	buf.Reset()
	if err := WriteError(&buf, CodeAuth, "revoked"); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := ReadProbesReply(&buf); err != nil || perr == nil || perr.Code != CodeAuth {
		t.Fatalf("error over probes reply = %+v, %v", perr, err)
	}

	if err := WriteProbes(&buf, Probes{DeviceID: testDevice}); err == nil {
		t.Fatal("empty probes source list was written")
	}
	if err := WriteProbes(&buf, Probes{DeviceID: testDevice, SourceIDs: make([]string, MaxProbes+1)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized probes write err = %v, want ErrTooLarge", err)
	}
	rawTooMany := []byte{markerProbes, ProtocolVersion}
	rawTooMany = appendLen16(rawTooMany, testDevice)
	rawTooMany = append(rawTooMany, testDevice...)
	rawTooMany = binary.BigEndian.AppendUint16(rawTooMany, MaxProbes+1)
	if _, err := ReadFrame(bytes.NewReader(rawTooMany)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized probes read err = %v, want ErrTooLarge", err)
	}
}

func FuzzReadProbesReply(f *testing.F) {
	var buf bytes.Buffer
	if err := WriteProbesReply(&buf, ProbesReply{
		Entries: []store.SourceProbe{
			{Status: store.SourceProbeKnown, Cursor: 128},
			{Status: store.SourceProbeUnknown},
			{Status: store.SourceProbePurged, Message: "purged"},
		},
	}); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	buf.Reset()
	if err := WriteError(&buf, CodeRejected, "bad"); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())

	f.Fuzz(func(t *testing.T, data []byte) {
		reply, perr, err := ReadProbesReply(bytes.NewReader(data))
		if err != nil {
			return
		}
		var out bytes.Buffer
		if perr != nil {
			err = WriteError(&out, perr.Code, perr.Message)
		} else {
			err = WriteProbesReply(&out, reply)
		}
		if err != nil {
			t.Fatalf("re-encoding decoded probes reply failed: %v", err)
		}
		again, perr2, err := ReadProbesReply(&out)
		if err != nil {
			t.Fatalf("re-decoding re-encoded probes reply failed: %v", err)
		}
		if (perr == nil) != (perr2 == nil) || len(reply.Entries) != len(again.Entries) {
			t.Fatal("probes reply shape changed across round trip")
		}
	})
}
