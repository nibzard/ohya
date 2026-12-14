package storeanalysis

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"

	"github.com/klauspost/compress/zstd"
	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/store"
)

var errBlock = errors.New("invalid benchmark block")
var errDerive = errors.New("cannot reproduce original parser output")
var ErrDecodeBudget = errors.New("statement exceeded decoded block budget")

type payload struct {
	raw      string
	restored bool
	text     sql.NullString
	meta     string
}

func (p payload) appendTo(dst []byte, joint bool) []byte {
	dst = field(dst, []byte(p.raw))
	if joint {
		if p.text.Valid {
			dst = append(dst, 1)
			dst = field(dst, []byte(p.text.String))
		} else {
			dst = append(dst, 0)
		}
		dst = field(dst, []byte(p.meta))
	}
	return dst
}

func unpack(data []byte, joint bool) ([]payload, error) {
	read := func() (string, error) {
		n, k := binary.Uvarint(data)
		if k <= 0 || n > uint64(len(data)-k) {
			return "", errBlock
		}
		value := string(data[k : k+int(n)])
		data = data[k+int(n):]
		return value, nil
	}
	var rows []payload
	for len(data) > 0 {
		if len(rows) >= 500 {
			return nil, errBlock
		}
		raw, err := read()
		if err != nil || raw == "" {
			return nil, errBlock
		}
		p := payload{raw: raw}
		if joint {
			if len(data) == 0 || data[0] > 1 {
				return nil, errBlock
			}
			p.text.Valid = data[0] == 1
			data = data[1:]
			if p.text.Valid {
				p.text.String, err = read()
				if err != nil {
					return nil, err
				}
			}
			p.meta, err = read()
			if err != nil || p.meta == "" {
				return nil, errBlock
			}
		}
		rows = append(rows, p)
	}
	if len(rows) == 0 {
		return nil, errBlock
	}
	return rows, nil
}

type reads struct {
	TextFrames   int
	Blocks       int
	DecodedBytes int64
	Parsed       int
}

type blockReader struct {
	factored     bool
	deriveFailed bool
	joint        bool
	decoder      *zstd.Decoder
	parsers      map[string]store.ParserDeriver
	block        int64
	slots        []payload
	textID       int64
	textVal      string
	decodeBudget int64
	reads        reads
}

func (r *blockReader) resetCache() {
	r.block = 0
	r.slots = nil
	r.textID = 0
	r.textVal = ""
}

func newReader(joint bool, dict []byte) (*blockReader, error) {
	opts := []zstd.DOption{zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64 << 20)}
	if len(dict) > 0 {
		opts = append(opts, zstd.WithDecoderDictRaw(1, dict))
	}
	d, err := zstd.NewReader(nil, opts...)
	if err != nil {
		return nil, err
	}
	r := &blockReader{joint: joint, decoder: d, parsers: map[string]store.ParserDeriver{}}
	for _, p := range events.Derivers() {
		r.parsers[p.Agent] = p
	}
	return r, nil
}

func (r *blockReader) load(conn *sqlite3.SQLiteConn, block int64) error {
	rows, err := conn.Query("SELECT frame,checksum FROM blocks WHERE id=?", []driver.Value{block})
	if err != nil {
		return err
	}
	defer rows.Close()
	v := make([]driver.Value, 2)
	if rows.Next(v) != nil {
		return errBlock
	}
	frame, ok := v[0].([]byte)
	if !ok {
		return errBlock
	}
	checksum, ok := v[1].([]byte)
	if !ok {
		return errBlock
	}
	data, err := r.decoder.DecodeAll(frame, nil)
	if err != nil {
		return errBlock
	}
	if r.decodeBudget > 0 && r.reads.DecodedBytes+int64(len(data)) > r.decodeBudget {
		return ErrDecodeBudget
	}
	h := sha256.Sum256(data)
	if !bytes.Equal(h[:], checksum) {
		return errBlock
	}
	slots, err := unpack(data, r.joint)
	if err != nil {
		return err
	}
	r.slots = slots
	r.block = block
	r.reads.Blocks++
	r.reads.DecodedBytes += int64(len(data))
	return nil
}

func (r *blockReader) decodeText(frame []byte) (string, error) {
	data, err := r.decoder.DecodeAll(frame, nil)
	if err != nil {
		return "", errBlock
	}
	if r.decodeBudget > 0 && r.reads.DecodedBytes+int64(len(data)) > r.decodeBudget {
		return "", ErrDecodeBudget
	}
	r.reads.Blocks++
	r.reads.TextFrames++
	r.reads.DecodedBytes += int64(len(data))
	return string(data), nil
}

func (r *blockReader) decodeEventText(id int64, frame []byte) (string, error) {
	if id != 0 && id == r.textID {
		return r.textVal, nil
	}
	text, err := r.decodeText(frame)
	if err != nil {
		return "", err
	}
	r.textID = id
	r.textVal = text
	return text, nil
}

func (r *blockReader) register(c *sqlite3.SQLiteConn) error {
	if err := c.RegisterFunc("bench_text", r.decodeEventText, false); err != nil {
		return err
	}
	return c.RegisterFunc("bench_field", func(block, slot, column, offset, duplicate, version int64, agent, native, source, path string, packed []byte) (any, error) {
		if block != r.block {
			if err := r.load(c, block); err != nil {
				return nil, err
			}
		}
		if slot < 0 || slot >= int64(len(r.slots)) {
			return nil, errBlock
		}
		p := &r.slots[slot]
		if r.factored && !p.restored {
			raw, err := r.restore(p.raw, packed)
			if err != nil {
				return nil, err
			}
			p.raw = raw
			p.restored = true
		}
		if column == 0 {
			return p.raw, nil
		}
		if p.meta == "" {
			parser, ok := r.parsers[agent]
			if !ok || int64(parser.OutputVersion) != version {
				r.deriveFailed = true
				return nil, errDerive
			}
			if offset == 0 {
				native = ""
			}
			ev, err := parser.Derive(store.DeriveInput{Agent: agent, SourceID: source, SourcePath: path, SourceOffset: offset, RawJSON: p.raw, FirstNativeID: native})
			if err != nil || ev.RawJSON != p.raw {
				r.deriveFailed = true
				return nil, errDerive
			}
			r.reads.Parsed++
			if duplicate == 0 && ev.Text != "" {
				p.text = sql.NullString{String: ev.Text, Valid: true}
			}
			p.meta = ev.Metadata
			if p.meta == "" {
				p.meta = "{}"
			}
		}
		if column == 1 {
			if !p.text.Valid {
				return nil, nil
			}
			return p.text.String, nil
		}
		return p.meta, nil
	}, false)
}
