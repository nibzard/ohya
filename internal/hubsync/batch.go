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
	if err := checkBatchRange(b.Start, b.End, int64(count)); err != nil {
		return nil, 0, err
	}
	return &b, count, nil
}

func checkBatchRange(start, end, count int64) error {
	switch {
	case start < 0:
		return fmt.Errorf("hubsync: batch start %d is negative", start)
	case end < start:
		return fmt.Errorf("hubsync: batch end %d precedes its start %d", end, start)
	case end-start > MaxBatchBytes:
		return fmt.Errorf("%w: batch spans %d bytes, want at most %d", ErrTooLarge, end-start, MaxBatchBytes)
	case count > MaxRecords:
		return fmt.Errorf("%w: batch carries %d records, want at most %d", ErrTooLarge, count, MaxRecords)
	}
	return nil
}

func readBatchRecords(fr *frameReader, b *Batch, count uint32) error {
	b.Records = make([]Record, 0, min(int(count), 1024))
	total := int64(0)
	for i := range int(count) {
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

func checkBatchRecord(i int, offset, size, total int64) error {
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
	for i := range int(count) {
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
	payload, err := fr.bytes32(MaxBatchBytes, "compressed batch payload")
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
	return readReply(r, markerAck, "reply", readAck)
}

func readAck(fr *frameReader) (Ack, error) {
	status, err := fr.u8()
	if err != nil {
		return Ack{}, err
	}
	var a Ack
	if a.Cursor, err = fr.i64(); err != nil {
		return Ack{}, err
	}
	if a.Inserted, err = fr.i64(); err != nil {
		return Ack{}, err
	}
	if a.StopOffset, err = fr.i64(); err != nil {
		return Ack{}, err
	}
	if status > 1 {
		return Ack{}, fmt.Errorf("hubsync: ack carries status %d, want 0 or 1", status)
	}
	if a.Cursor < 0 || a.Inserted < 0 || a.StopOffset < 0 {
		return Ack{}, fmt.Errorf("hubsync: ack cursor %d, inserted %d and stop offset %d must not be negative",
			a.Cursor, a.Inserted, a.StopOffset)
	}
	stop, err := fr.bytes16(maxMessageLen, "stop reason")
	if err != nil {
		return Ack{}, err
	}
	a.Stopped = status == 1
	a.Stop = string(stop)
	return a, nil
}

func validateBatch(b Batch) error {
	if err := checkFields("batch", []boundedField{
		{b.DeviceID, maxDeviceIDLen, "device ID"},
		{b.SourceID, maxSourceIDLen, "source ID"},
	}); err != nil {
		return err
	}
	if err := checkBatchRange(b.Start, b.End, int64(len(b.Records))); err != nil {
		return err
	}
	total := int64(0)
	for i, r := range b.Records {
		size := int64(len(r.JSON))
		if err := checkBatchRecord(i, r.Offset, size, total); err != nil {
			return err
		}
		total += size
	}
	return nil
}

func appendBatchHead(head []byte, b Batch) []byte {
	head = appendStr16(head, b.DeviceID)
	head = appendStr16(head, b.SourceID)
	head = binary.BigEndian.AppendUint64(head, uint64(b.Start))
	head = binary.BigEndian.AppendUint64(head, uint64(b.End))
	return binary.BigEndian.AppendUint32(head, uint32(len(b.Records)))
}

func appendRecordHead(buf []byte, r Record) []byte {
	buf = binary.BigEndian.AppendUint64(buf, uint64(r.Offset))
	return binary.BigEndian.AppendUint32(buf, uint32(len(r.JSON)))
}

func appendRecordSection(section []byte, b Batch) []byte {
	for _, r := range b.Records {
		section = append(appendRecordHead(section, r), r.JSON...)
	}
	return section
}

func WriteBatch(w io.Writer, b Batch) error {
	if err := validateBatch(b); err != nil {
		return err
	}
	head := appendBatchHead([]byte{markerBatch, ProtocolVersion}, b)
	if err := writeFrame(w, "batch", head); err != nil {
		return err
	}
	for _, r := range b.Records {
		if err := writeFrame(w, "batch", appendRecordHead(nil, r)); err != nil {
			return err
		}
		if len(r.JSON) > 0 {
			if err := writeFrame(w, "batch", r.JSON); err != nil {
				return err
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
	head = appendStr32(head, comp)
	return writeFrame(w, "batch", head)
}

func WriteAck(w io.Writer, a Ack) error {
	status := byte(0)
	if a.Stopped {
		status = 1
	}
	head := []byte{markerAck, ProtocolVersion, status}
	for _, v := range []int64{a.Cursor, a.Inserted, a.StopOffset} {
		head = binary.BigEndian.AppendUint64(head, uint64(v))
	}
	head = appendStr16(head, truncate(a.Stop, maxMessageLen))
	return writeFrame(w, "ack", head)
}
