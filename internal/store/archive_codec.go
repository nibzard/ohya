package store

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
	"github.com/mattn/go-sqlite3"
)

const (
	ArchiveBlockFormatVersion      = 1
	ArchiveMaxRecordsPerBlock      = 500
	ArchiveDefaultTargetBlockBytes = 64 << 10
	ArchiveMaxBlockBytes           = 64 << 20
	archiveDecoderMaxMemory        = ArchiveMaxBlockBytes
	archiveFieldFunc               = "archive_field"
)

var ArchiveDeniedIdentifiers = []string{"event_blocks", "event_records", "archive_field"}

var (
	ErrArchiveBlockCorrupt = errors.New("store: corrupt archive block")
	ErrArchiveDecodeBudget = errors.New("store: statement exceeded decoded archive block budget")
)

type ArchiveSlot struct {
	RawJSON  string
	Text     sql.NullString
	Metadata string
}

type ArchiveBlock struct {
	FormatVersion     int
	RecordCount       int
	UncompressedBytes int
	SHA256            []byte
	Payload           []byte
}

var archiveCacheGeneration atomic.Uint64

var archiveDecoders sync.Map

func init() {
	archiveCacheGeneration.Store(1)
}

func invalidateArchiveCache() {
	archiveCacheGeneration.Add(1)
}

func uvarintLen(n int) int {
	x := uint64(n)
	l := 1
	for x >= 0x80 {
		x >>= 7
		l++
	}
	return l
}

func archiveSlotEncodedBytes(s ArchiveSlot) int {
	n := uvarintLen(len(s.RawJSON)) + len(s.RawJSON) + 1 + uvarintLen(len(s.Metadata)) + len(s.Metadata)
	if s.Text.Valid {
		n += uvarintLen(len(s.Text.String)) + len(s.Text.String)
	}
	return n
}

func appendArchiveField(dst, v []byte) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(v))), v...)
}

func EncodeArchiveBlock(slots []ArchiveSlot) (ArchiveBlock, error) {
	if len(slots) == 0 || len(slots) > ArchiveMaxRecordsPerBlock {
		return ArchiveBlock{}, fmt.Errorf("store: archive block record count %d out of 1..%d", len(slots), ArchiveMaxRecordsPerBlock)
	}
	totalBytes := 0
	for i, s := range slots {
		if s.RawJSON == "" {
			return ArchiveBlock{}, fmt.Errorf("store: archive slot %d has empty raw_json", i)
		}
		if s.Metadata == "" {
			return ArchiveBlock{}, fmt.Errorf("store: archive slot %d has empty metadata", i)
		}
		slotBytes := archiveSlotEncodedBytes(s)
		if slotBytes > ArchiveMaxBlockBytes-totalBytes {
			return ArchiveBlock{}, fmt.Errorf("store: archive block uncompressed size exceeds %d", ArchiveMaxBlockBytes)
		}
		totalBytes += slotBytes
	}
	plain := make([]byte, 0, totalBytes)
	for _, s := range slots {
		plain = appendArchiveField(plain, []byte(s.RawJSON))
		if s.Text.Valid {
			plain = append(plain, 1)
			plain = appendArchiveField(plain, []byte(s.Text.String))
		} else {
			plain = append(plain, 0)
		}
		plain = appendArchiveField(plain, []byte(s.Metadata))
	}
	sum := sha256.Sum256(plain)
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return ArchiveBlock{}, fmt.Errorf("store: create archive encoder: %w", err)
	}
	payload := enc.EncodeAll(plain, nil)
	_ = enc.Close()

	decoded, err := DecodeArchiveBlock(ArchiveBlockFormatVersion, payload, sum[:], nil)
	if err != nil {
		return ArchiveBlock{}, fmt.Errorf("store: verify archive candidate decode: %w", err)
	}
	if len(decoded) != len(slots) {
		return ArchiveBlock{}, fmt.Errorf("store: verify archive candidate decoded %d slots, want %d", len(decoded), len(slots))
	}
	for i := range slots {
		if decoded[i].RawJSON != slots[i].RawJSON ||
			decoded[i].Text.Valid != slots[i].Text.Valid ||
			(slots[i].Text.Valid && decoded[i].Text.String != slots[i].Text.String) ||
			decoded[i].Metadata != slots[i].Metadata {
			return ArchiveBlock{}, fmt.Errorf("store: verify archive candidate slot %d mismatch", i)
		}
	}
	return ArchiveBlock{
		FormatVersion:     ArchiveBlockFormatVersion,
		RecordCount:       len(slots),
		UncompressedBytes: len(plain),
		SHA256:            append([]byte(nil), sum[:]...),
		Payload:           payload,
	}, nil
}

func unpackArchivePlain(plain []byte) ([]ArchiveSlot, error) {
	if len(plain) == 0 {
		return nil, ErrArchiveBlockCorrupt
	}
	readField := func() (string, error) {
		n, k := binary.Uvarint(plain)
		if k <= 0 || n > uint64(len(plain)-k) {
			return "", ErrArchiveBlockCorrupt
		}
		val := string(plain[k : k+int(n)])
		plain = plain[k+int(n):]
		return val, nil
	}
	var slots []ArchiveSlot
	for len(plain) > 0 {
		if len(slots) >= ArchiveMaxRecordsPerBlock {
			return nil, ErrArchiveBlockCorrupt
		}
		raw, err := readField()
		if err != nil || raw == "" {
			return nil, ErrArchiveBlockCorrupt
		}
		if len(plain) == 0 || plain[0] > 1 {
			return nil, ErrArchiveBlockCorrupt
		}
		hasText := plain[0] == 1
		plain = plain[1:]
		var text sql.NullString
		if hasText {
			s, err := readField()
			if err != nil {
				return nil, err
			}
			text = sql.NullString{String: s, Valid: true}
		}
		meta, err := readField()
		if err != nil || meta == "" {
			return nil, ErrArchiveBlockCorrupt
		}
		slots = append(slots, ArchiveSlot{RawJSON: raw, Text: text, Metadata: meta})
	}
	if len(slots) == 0 {
		return nil, ErrArchiveBlockCorrupt
	}
	return slots, nil
}

func DecodeArchiveBlock(formatVersion int, payload, checksum []byte, dec *zstd.Decoder) ([]ArchiveSlot, error) {
	if formatVersion != ArchiveBlockFormatVersion || len(checksum) != sha256.Size || len(payload) == 0 {
		return nil, ErrArchiveBlockCorrupt
	}
	if dec == nil {
		var err error
		dec, err = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(archiveDecoderMaxMemory))
		if err != nil {
			return nil, fmt.Errorf("store: create archive decoder: %w", err)
		}
		defer dec.Close()
	}
	plain, err := dec.DecodeAll(payload, nil)
	if err != nil {
		return nil, ErrArchiveBlockCorrupt
	}
	sum := sha256.Sum256(plain)
	if !bytes.Equal(sum[:], checksum) {
		return nil, ErrArchiveBlockCorrupt
	}
	return unpackArchivePlain(plain)
}

type archiveConnDecoder struct {
	decoder      *zstd.Decoder
	cacheGen     uint64
	blockID      int64
	slots        []ArchiveSlot
	decodeBudget int64
	decodedBytes int64
}

type archiveDecoderCleanup struct {
	key     uintptr
	decoder *archiveConnDecoder
}

func cleanupArchiveDecoder(arg archiveDecoderCleanup) {
	archiveDecoders.CompareAndDelete(arg.key, arg.decoder)
	if arg.decoder.decoder != nil {
		arg.decoder.decoder.Close()
	}
}

func registerArchiveDecoder(conn *sqlite3.SQLiteConn) error {
	d := &archiveConnDecoder{}
	key := reflect.ValueOf(conn).Pointer()
	archiveDecoders.Store(key, d)
	runtime.AddCleanup(conn, cleanupArchiveDecoder, archiveDecoderCleanup{key: key, decoder: d})
	if err := conn.RegisterFunc(archiveFieldFunc, func(blockID, slot, col int64) (any, error) {
		return d.field(conn, blockID, slot, col)
	}, false); err != nil {
		archiveDecoders.CompareAndDelete(key, d)
		return err
	}
	return nil
}

func ResetArchiveDecodeBudget(conn *sqlite3.SQLiteConn, limitBytes int64) {
	v, ok := archiveDecoders.Load(reflect.ValueOf(conn).Pointer())
	if !ok {
		return
	}
	d := v.(*archiveConnDecoder)
	d.decodeBudget = limitBytes
	d.decodedBytes = 0
	if limitBytes > 0 {
		d.blockID = 0
		d.slots = nil
	}
}

func (d *archiveConnDecoder) field(conn *sqlite3.SQLiteConn, blockID, slot, col int64) (any, error) {
	gen := archiveCacheGeneration.Load()
	if d.blockID != blockID || d.cacheGen != gen {
		if err := d.load(conn, blockID, gen); err != nil {
			return nil, err
		}
	}
	if slot < 0 || slot >= int64(len(d.slots)) {
		return nil, ErrArchiveBlockCorrupt
	}
	s := d.slots[slot]
	switch col {
	case 0:
		if !s.Text.Valid {
			return nil, nil
		}
		return s.Text.String, nil
	case 1:
		return s.RawJSON, nil
	case 2:
		return s.Metadata, nil
	default:
		return nil, ErrArchiveBlockCorrupt
	}
}

func (d *archiveConnDecoder) load(conn *sqlite3.SQLiteConn, blockID int64, gen uint64) error {
	rows, err := conn.Query("SELECT format_version, payload, sha256 FROM event_blocks WHERE id = ?", []driver.Value{blockID})
	if err != nil {
		return err
	}
	defer rows.Close()
	vals := make([]driver.Value, 3)
	if err := rows.Next(vals); err != nil {
		return ErrArchiveBlockCorrupt
	}
	formatVer, ok := vals[0].(int64)
	if !ok || formatVer != ArchiveBlockFormatVersion {
		return ErrArchiveBlockCorrupt
	}
	payload, ok := vals[1].([]byte)
	if !ok || len(payload) == 0 {
		return ErrArchiveBlockCorrupt
	}
	checksum, ok := vals[2].([]byte)
	if !ok || len(checksum) != sha256.Size {
		return ErrArchiveBlockCorrupt
	}
	if d.decoder == nil {
		dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(archiveDecoderMaxMemory))
		if err != nil {
			return fmt.Errorf("store: create archive decoder: %w", err)
		}
		d.decoder = dec
	}
	plain, err := d.decoder.DecodeAll(payload, nil)
	if err != nil {
		return ErrArchiveBlockCorrupt
	}
	if d.decodeBudget > 0 && d.decodedBytes+int64(len(plain)) > d.decodeBudget {
		return ErrArchiveDecodeBudget
	}
	sum := sha256.Sum256(plain)
	if !bytes.Equal(sum[:], checksum) {
		return ErrArchiveBlockCorrupt
	}
	slots, err := unpackArchivePlain(plain)
	if err != nil {
		return err
	}
	d.decodedBytes += int64(len(plain))
	d.blockID = blockID
	d.cacheGen = gen
	d.slots = slots
	return nil
}
