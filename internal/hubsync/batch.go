package hubsync

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const batchRecordFrameBytes = 12

const compressionLevel = 3

var batchEncoder = sync.OnceValue(func() *zstd.Encoder {
	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(compressionLevel)),
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderCRC(true))
	if err != nil {
		panic(fmt.Sprintf("hubsync: batch encoder options rejected: %v", err))
	}
	return enc
})

var batchDecoder = sync.OnceValue(func() *zstd.Decoder {
	dec, err := zstd.NewReader(nil, zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		panic(fmt.Sprintf("hubsync: batch decoder options rejected: %v", err))
	}
	return dec
})

type Record struct {
	Offset int64
	JSON   []byte
}

func (r Record) End() int64 { return r.Offset + int64(len(r.JSON)) + 1 }

type Batch struct {
	DeviceID string
	SourceID string
	Start    int64
	End      int64
	Records  []Record
}

type Ack struct {
	Stopped    bool
	Cursor     int64
	Inserted   int64
	StopOffset int64
	Stop       string
}

func readBatchHead(fr *frameReader) (*Batch, uint32, error) {
	var b Batch
	var err error
	if b.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return nil, 0, err
	}
	if b.SourceID, err = fr.str16(maxSourceIDLen, "source ID"); err != nil {
		return nil, 0, err
	}
	if b.Start, err = fr.i64(); err != nil {
		return nil, 0, err
	}
	if b.End, err = fr.i64(); err != nil {
		return nil, 0, err
	}
	count, err := fr.u32()
	if err != nil {
		return nil, 0, err
	}
	switch {
	case b.Start < 0:
		return nil, 0, fmt.Errorf("hubsync: batch start %d is negative", b.Start)
	case b.End < b.Start:
		return nil, 0, fmt.Errorf("hubsync: batch end %d precedes its start %d", b.End, b.Start)
	case b.End-b.Start > MaxBatchBytes:
		return nil, 0, fmt.Errorf("%w: batch spans %d bytes, want at most %d", ErrTooLarge, b.End-b.Start, MaxBatchBytes)
	case count > MaxRecords:
		return nil, 0, fmt.Errorf("%w: batch carries %d records, want at most %d", ErrTooLarge, count, MaxRecords)
	}
	return &b, count, nil
}

func readBatchRecords(fr *frameReader, b *Batch, count uint32) error {
	b.Records = make([]Record, 0, min(int(count), 1024))
	total := int64(0)
	for i := uint32(0); i < count; i++ {
		offset, err := fr.i64()
		if err != nil {
			return err
		}
		n, err := fr.u32()
		if err != nil {
			return err
		}
		if err := checkBatchRecord(i, offset, int64(n), total); err != nil {
			return err
		}
		total += int64(n)
		json, err := fr.bytes(n, MaxRecordBytes, "record")
		if err != nil {
			return err
		}
		b.Records = append(b.Records, Record{Offset: offset, JSON: json})
	}
	return nil
}

func checkBatchRecord(i uint32, offset, size, total int64) error {
	switch {
	case offset < 0:
		return fmt.Errorf("hubsync: batch record %d has negative offset %d", i, offset)
	case size > MaxRecordBytes:
		return fmt.Errorf("%w: batch record %d at offset %d is %d bytes, want at most %d",
			ErrTooLarge, i, offset, size, MaxRecordBytes)
	case total+size > MaxBatchBytes:
		return fmt.Errorf("%w: batch records total %d bytes, want at most %d", ErrTooLarge, total+size, MaxBatchBytes)
	}
	return nil
}

func readSectionRecords(section []byte, b *Batch, count uint32) error {
	b.Records = make([]Record, 0, min(int(count), 1024))
	total := int64(0)
	pos := 0
	for i := uint32(0); i < count; i++ {
		if len(section)-pos < batchRecordFrameBytes {
			return fmt.Errorf("hubsync: compressed batch ends before record %d of %d", i, count)
		}
		offset := int64(binary.BigEndian.Uint64(section[pos:]))
		size := int64(binary.BigEndian.Uint32(section[pos+8:]))
		pos += batchRecordFrameBytes
		if err := checkBatchRecord(i, offset, size, total); err != nil {
			return err
		}
		total += size
		if int64(len(section)-pos) < size {
			return fmt.Errorf("hubsync: compressed batch ends inside record %d of %d", i, count)
		}
		end := pos + int(size)
		b.Records = append(b.Records, Record{Offset: offset, JSON: section[pos:end:end]})
		pos = end
	}
	if pos != len(section) {
		return fmt.Errorf("hubsync: compressed batch holds %d trailing bytes after %d records", len(section)-pos, count)
	}
	return nil
}

func readBatch(fr *frameReader) (*Batch, error) {
	b, count, err := readBatchHead(fr)
	if err != nil {
		return nil, err
	}
	if err := readBatchRecords(fr, b, count); err != nil {
		return nil, err
	}
	return b, nil
}

func readZBatch(fr *frameReader) (*Batch, error) {
	b, count, err := readBatchHead(fr)
	if err != nil {
		return nil, err
	}
	rawLen, err := fr.i64()
	if err != nil {
		return nil, err
	}
	framing := int64(count) * batchRecordFrameBytes
	bound := min(int64(MaxBatchBytes), int64(count)*MaxRecordBytes) + framing
	switch {
	case rawLen < framing:
		return nil, fmt.Errorf("hubsync: compressed batch declares %d payload bytes for %d records, want at least %d",
			rawLen, count, framing)
	case rawLen > bound:
		return nil, fmt.Errorf("%w: compressed batch declares %d payload bytes for %d records, want at most %d",
			ErrTooLarge, rawLen, count, bound)
	}
	compLen, err := fr.u32()
	if err != nil {
		return nil, err
	}
	payload, err := fr.bytes(compLen, MaxBatchBytes, "compressed batch payload")
	if err != nil {
		return nil, err
	}
	section, err := decompressBatch(payload, rawLen)
	payload = nil
	if err != nil {
		return nil, err
	}
	if err := readSectionRecords(section, b, count); err != nil {
		return nil, err
	}
	return b, nil
}

func decompressBatch(payload []byte, rawLen int64) ([]byte, error) {
	section, err := batchDecoder().DecodeAll(payload, make([]byte, 0, rawLen))
	if err != nil {
		if outputTooLarge(err) {
			return nil, fmt.Errorf("%w: compressed batch expands past its declared %d payload bytes", ErrTooLarge, rawLen)
		}
		return nil, fmt.Errorf("hubsync: decompress batch payload: %w", err)
	}
	if int64(len(section)) != rawLen {
		return nil, fmt.Errorf("hubsync: compressed batch decodes to %d bytes, but declares %d", len(section), rawLen)
	}
	return section, nil
}

func outputTooLarge(err error) bool {
	return errors.Is(err, zstd.ErrDecoderSizeExceeded) ||
		strings.Contains(err.Error(), "output bigger than max block size")
}

func ReadReply(r io.Reader) (Ack, *Error, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return Ack{}, nil, err
	}
	switch marker {
	case markerAck:
		status, err := fr.u8()
		if err != nil {
			return Ack{}, nil, err
		}
		var a Ack
		if a.Cursor, err = fr.i64(); err != nil {
			return Ack{}, nil, err
		}
		if a.Inserted, err = fr.i64(); err != nil {
			return Ack{}, nil, err
		}
		if a.StopOffset, err = fr.i64(); err != nil {
			return Ack{}, nil, err
		}
		if status > 1 {
			return Ack{}, nil, fmt.Errorf("hubsync: ack carries status %d, want 0 or 1", status)
		}
		if a.Cursor < 0 || a.Inserted < 0 || a.StopOffset < 0 {
			return Ack{}, nil, fmt.Errorf("hubsync: ack cursor %d, inserted %d and stop offset %d must not be negative",
				a.Cursor, a.Inserted, a.StopOffset)
		}
		stopLen, err := fr.u16()
		if err != nil {
			return Ack{}, nil, err
		}
		stop, err := fr.bytes(uint32(stopLen), maxMessageLen, "stop reason")
		if err != nil {
			return Ack{}, nil, err
		}
		a.Stopped = status == 1
		a.Stop = string(stop)
		return a, nil, nil
	case markerError:
		perr, err := readErrorFrame(fr)
		if err != nil {
			return Ack{}, nil, err
		}
		return Ack{}, perr, nil
	default:
		return Ack{}, nil, fmt.Errorf("hubsync: bad reply marker %q", marker)
	}
}

func validateBatch(b Batch) error {
	if b.DeviceID == "" || b.SourceID == "" {
		return fmt.Errorf("hubsync: batch has an empty device or source ID")
	}
	if len(b.DeviceID) > maxDeviceIDLen || len(b.SourceID) > maxSourceIDLen {
		return fmt.Errorf("%w: batch identity exceeds its bound", ErrTooLarge)
	}
	if b.Start < 0 || b.End < b.Start {
		return fmt.Errorf("hubsync: batch range [%d, %d) is invalid", b.Start, b.End)
	}
	if b.End-b.Start > MaxBatchBytes {
		return fmt.Errorf("%w: batch spans %d bytes, want at most %d", ErrTooLarge, b.End-b.Start, MaxBatchBytes)
	}
	if len(b.Records) > MaxRecords {
		return fmt.Errorf("%w: batch carries %d records, want at most %d", ErrTooLarge, len(b.Records), MaxRecords)
	}
	total := int64(0)
	for i, r := range b.Records {
		if int64(len(r.JSON)) > MaxRecordBytes {
			return fmt.Errorf("%w: batch record %d is %d bytes, want at most %d",
				ErrTooLarge, i, len(r.JSON), MaxRecordBytes)
		}
		total += int64(len(r.JSON))
		if total > MaxBatchBytes {
			return fmt.Errorf("%w: batch records total %d bytes, want at most %d", ErrTooLarge, total, MaxBatchBytes)
		}
	}
	return nil
}

func appendBatchHead(head []byte, b Batch) []byte {
	head = appendLen16(head, b.DeviceID)
	head = append(head, b.DeviceID...)
	head = appendLen16(head, b.SourceID)
	head = append(head, b.SourceID...)
	var wide [8]byte
	binary.BigEndian.PutUint64(wide[:], uint64(b.Start))
	head = append(head, wide[:]...)
	binary.BigEndian.PutUint64(wide[:], uint64(b.End))
	head = append(head, wide[:]...)
	return binary.BigEndian.AppendUint32(head, uint32(len(b.Records)))
}

func appendRecordSection(section []byte, b Batch) []byte {
	for _, r := range b.Records {
		var rh [batchRecordFrameBytes]byte
		binary.BigEndian.PutUint64(rh[:8], uint64(r.Offset))
		binary.BigEndian.PutUint32(rh[8:], uint32(len(r.JSON)))
		section = append(section, rh[:]...)
		section = append(section, r.JSON...)
	}
	return section
}

func WriteBatch(w io.Writer, b Batch) error {
	if err := validateBatch(b); err != nil {
		return err
	}
	head := appendBatchHead([]byte{markerBatch, ProtocolVersion}, b)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write batch: %w", err)
	}
	for _, r := range b.Records {
		var rh [batchRecordFrameBytes]byte
		binary.BigEndian.PutUint64(rh[:8], uint64(r.Offset))
		binary.BigEndian.PutUint32(rh[8:], uint32(len(r.JSON)))
		if _, err := w.Write(rh[:]); err != nil {
			return fmt.Errorf("hubsync: write batch: %w", err)
		}
		if len(r.JSON) > 0 {
			if _, err := w.Write(r.JSON); err != nil {
				return fmt.Errorf("hubsync: write batch: %w", err)
			}
		}
	}
	return nil
}

func WriteBatchCompressed(w io.Writer, b Batch) error {
	if err := validateBatch(b); err != nil {
		return err
	}
	if len(b.Records) == 0 {
		return WriteBatch(w, b)
	}
	section := make([]byte, 0, int64(len(b.Records))*batchRecordFrameBytes+b.End-b.Start)
	section = appendRecordSection(section, b)
	comp := batchEncoder().EncodeAll(section, nil)
	if len(comp) >= len(section) || len(comp) > MaxBatchBytes {
		return WriteBatch(w, b)
	}
	head := appendBatchHead([]byte{markerZBatch, ProtocolVersion}, b)
	head = binary.BigEndian.AppendUint64(head, uint64(len(section)))
	head = binary.BigEndian.AppendUint32(head, uint32(len(comp)))
	head = append(head, comp...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write batch: %w", err)
	}
	return nil
}

func WriteAck(w io.Writer, a Ack) error {
	status := byte(0)
	if a.Stopped {
		status = 1
	}
	head := []byte{markerAck, ProtocolVersion, status}
	var wide [8]byte
	for _, v := range []int64{a.Cursor, a.Inserted, a.StopOffset} {
		binary.BigEndian.PutUint64(wide[:], uint64(v))
		head = append(head, wide[:]...)
	}
	stop := truncate(a.Stop, maxMessageLen)
	head = appendLen16(head, stop)
	head = append(head, stop...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write ack: %w", err)
	}
	return nil
}
