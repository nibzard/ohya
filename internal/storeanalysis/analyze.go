package storeanalysis

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/klauspost/compress/zstd"
)

type comparison struct {
	Records, RawBytes, WithBase, ComparedBytes, IdenticalOutputBytes, CopiedRawBytes, Deltas, GitMatches, GitBytes int
}
type Report struct {
	DatabaseBytes, MaxID                                                                      int64
	Events, Blocks, RawBytes, MetadataBytes, GitBlobs                                         int
	Files, Commands                                                                           comparison
	Search                                                                                    search
	DirectoryBytes, RawZstd, JointZstd, TemplateZstd, DeltaZstd, BestRawZstd, BestRawPages    int
	TemplateWins, DeltaWins, EncryptedBytes, EncryptedZstd, HighEntropyBytes, HighEntropyZstd int
	SimulatedBytes, PlainBytes, JointBytes                                                    int
	RawDecodeNs, TemplateCheckNs, DeltaCheckNs                                                int64
	OpaqueZstdByGroup                                                                         map[string]int
}
type base struct {
	id    int64
	raw   []byte
	text  digest
	depth int
}
type analysis struct {
	decoder                                *zstd.Decoder
	sizes                                  [][3]int
	report                                 Report
	index                                  *index
	encoder                                *zstd.Encoder
	git                                    blobs
	calls                                  calls
	bases                                  map[digest]base
	baseBytes                              int
	ids                                    map[digest]int
	shapes                                 templates
	raw, joint, pattern, deltas, encrypted []byte
	slot                                   int
}

func (a *analysis) intern(s string) int {
	if s == "" {
		return 0
	}
	h := hash(s)
	if a.ids[h] == 0 {
		a.ids[h] = len(a.ids) + 1
	}
	return a.ids[h]
}

func (a *analysis) compare(id int64, t target, content string, raw, text []byte) error {
	var d []byte
	var ref int64
	if t.kind != "" {
		s := &a.report.Commands
		if t.kind == "file" {
			s = &a.report.Files
		}
		s.Records++
		s.RawBytes += len(raw)
		if content == "" {
			content = string(text)
		}
		if a.git.matches(content) {
			s.GitMatches++
			s.GitBytes += len(content)
		}
		key := hash(string(text))
		depth := 0
		if b, ok := a.bases[t.key]; ok {
			s.WithBase++
			s.ComparedBytes += len(raw)
			if key == b.text {
				s.IdenticalOutputBytes += len(text)
			}
			encoded, copied := delta(b.raw, raw)
			before := time.Now()
			if !checkDelta(b.raw, raw, encoded) {
				return errors.New("delta did not round-trip")
			}
			a.report.DeltaCheckNs += time.Since(before).Nanoseconds()
			s.CopiedRawBytes += copied
			if len(encoded)+10 < len(raw) && b.depth < 4 {
				d = encoded
				ref = b.id
				depth = b.depth + 1
				s.Deltas++
			}
		}
		if len(raw) <= 1<<20 {
			if a.baseBytes+len(raw) > 64<<20 {
				clear(a.bases)
				a.baseBytes = 0
			}
			a.baseBytes += len(raw) - len(a.bases[t.key].raw)
			a.bases[t.key] = base{id, raw, key, depth}
		}
	}
	a.deltas = binary.AppendUvarint(a.deltas, uint64(ref))
	if ref == 0 {
		d = raw
	}
	a.deltas = field(a.deltas, d)
	return nil
}

func (a *analysis) flush() error {
	if a.slot == 0 {
		return nil
	}
	s := &a.report
	before := time.Now()
	if !checkTemplates(a.pattern, a.raw) {
		return errors.New("template did not round-trip")
	}
	s.TemplateCheckNs += time.Since(before).Nanoseconds()
	size := func(v []byte) int { return len(a.encoder.EncodeAll(v, nil)) }
	frame := a.encoder.EncodeAll(a.raw, nil)
	before = time.Now()
	decoded, err := a.decoder.DecodeAll(frame, nil)
	s.RawDecodeNs += time.Since(before).Nanoseconds()
	if err != nil || !bytes.Equal(decoded, a.raw) {
		return errors.New("raw block did not round-trip")
	}
	raw, pattern, d, joint := len(frame), size(a.pattern), size(a.deltas), size(a.joint)
	s.RawZstd += raw
	s.TemplateZstd += pattern
	s.DeltaZstd += d
	s.JointZstd += joint
	s.EncryptedZstd += size(a.encrypted)
	best := min(raw, pattern, d)
	if best < raw {
		if best == pattern {
			s.TemplateWins++
		} else {
			s.DeltaWins++
		}
	}
	s.BestRawZstd += best
	s.Blocks++
	a.sizes = append(a.sizes, [3]int{best, raw, joint})
	a.raw = nil
	a.joint = nil
	a.pattern = nil
	a.deltas = nil
	a.encrypted = nil
	a.shapes = templates{}
	a.slot = 0
	return nil
}

func highEntropy(raw []byte) bool {
	if len(raw) < 4096 {
		return false
	}
	var freq [256]int
	for _, b := range raw {
		freq[b]++
	}
	h := 0.0
	for _, n := range freq {
		if n != 0 {
			p := float64(n) / float64(len(raw))
			h -= p * math.Log2(p)
		}
	}
	return h >= 5.9
}

func (a *analysis) consume(r *sql.Rows) error {
	var id, offset, version int64
	var stamp, ordinal, dup sql.NullInt64
	var raw, text, meta []byte
	var session, source, kind, role, tool, repo, agent, device string
	if err := r.Scan(&id, &session, &source, &offset, &stamp, &kind, &role, &tool, &ordinal, &dup, &version, &raw, &text, &meta, &repo, &agent, &device); err != nil {
		return err
	}
	s := &a.report
	if len(raw) == 0 || bytes.IndexByte(raw, 0) >= 0 {
		return errors.New("empty, oversized or invalid record")
	}
	loc := location{a.intern(session), a.intern(agent), a.intern(device)}
	_, err := a.index.db.Exec("INSERT INTO directory VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)", id, loc.Session, a.intern(source), offset, stamp, a.intern(kind), a.intern(role), a.intern(tool), ordinal, dup, s.Blocks+1, a.slot, version)
	if err != nil {
		return err
	}
	if err = a.index.addText(id, loc, text); err != nil {
		return err
	}
	a.slot++
	s.Events++
	s.RawBytes += len(raw)
	s.MetadataBytes += len(meta)
	if highEntropy(raw) {
		s.HighEntropyBytes += len(raw)
		compressed := len(a.encoder.EncodeAll(raw, nil))
		s.HighEntropyZstd += compressed
		switch kind {
		case "assistant", "user", "response_item", "event_msg", "attachment", "api-request-blob", "compacted":
			s.OpaqueZstdByGroup[kind] += compressed
		default:
			s.OpaqueZstdByGroup["other"] += compressed
		}
	}
	if repo == "" {
		repo = session
	}
	t, content, encrypted := a.calls.identify(session, repo, raw)
	s.EncryptedBytes += len(encrypted)
	a.encrypted = append(a.encrypted, encrypted...)
	if err = a.compare(id, t, content, raw, text); err != nil {
		return err
	}
	a.raw = field(a.raw, raw)
	a.joint = field(a.joint, raw)
	if text == nil {
		a.joint = append(a.joint, 0)
	} else {
		a.joint = append(a.joint, 1)
		a.joint = field(a.joint, text)
	}
	a.joint = field(a.joint, meta)
	a.pattern, err = a.shapes.encode(a.pattern, raw)
	if err != nil {
		return err
	}
	if len(a.raw) >= 2<<20 {
		return a.flush()
	}
	return nil
}

const sample = `SELECT e.id,e.session_id,e.source_id,e.source_offset,e.time_ms,e.kind,coalesce(e.role,''),coalesce(e.tool_name,''),e.ordinal,e.duplicate_of,e.parser_version,
 CASE WHEN length(CAST(e.raw_json AS BLOB))<=16777216 THEN e.raw_json END,e.text,e.metadata,coalesce(s.repo,s.cwd,''),s.agent,s.device_id
 FROM events e JOIN sessions s ON s.id=e.session_id WHERE e.id>=? AND e.id<? ORDER BY e.id`

func Analyze(ctx context.Context, db *sql.DB, repo string, ranges int) (Report, error) {
	if ranges < 1 || ranges > 400 {
		return Report{}, errors.New("ranges must be 1 through 400")
	}
	ix, err := newIndex()
	if err != nil {
		return Report{}, err
	}
	defer ix.db.Close()
	if _, err = ix.db.Exec("CREATE TABLE blocks(id INTEGER PRIMARY KEY,data BLOB)"); err != nil {
		return Report{}, err
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithWindowSize(8<<20))
	if err != nil {
		return Report{}, err
	}
	defer enc.Close()
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
	if err != nil {
		return Report{}, err
	}
	defer dec.Close()
	a := analysis{decoder: dec, index: ix, encoder: enc, bases: map[digest]base{}, ids: map[digest]int{}, shapes: templates{}}
	a.git, err = gitBlobs(ctx, repo)
	if err != nil {
		return Report{}, err
	}
	s := &a.report
	s.OpaqueZstdByGroup = map[string]int{}
	s.GitBlobs = len(a.git)
	if err = db.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM events").Scan(&s.MaxID); err != nil {
		return Report{}, err
	}
	if err = db.QueryRowContext(ctx, "SELECT page_count*page_size FROM pragma_page_count,pragma_page_size").Scan(&s.DatabaseBytes); err != nil {
		return Report{}, err
	}
	for i := range ranges {
		start, end := sampleBounds(s.MaxID, i, ranges)
		rows, err := db.QueryContext(ctx, sample, start, end)
		if err != nil {
			return Report{}, err
		}
		a.calls = calls{}
		for rows.Next() {
			if err = a.consume(rows); err != nil {
				rows.Close()
				return Report{}, fmt.Errorf("sample range %d: %w", i, err)
			}
		}
		if err = rows.Err(); err != nil {
			return Report{}, err
		}
		if err = a.flush(); err != nil {
			return Report{}, err
		}
	}
	if err = ix.finish(); err != nil {
		return Report{}, err
	}
	s.Search = ix.Search
	s.DirectoryBytes = ix.DirectoryBytes
	var pages [3]int
	for j := range pages {
		if _, err = ix.db.Exec("DELETE FROM blocks"); err != nil {
			return Report{}, err
		}
		for id, sizes := range a.sizes {
			if _, err = ix.db.Exec("INSERT INTO blocks VALUES(?,zeroblob(?))", id+1, sizes[j]+33); err != nil {
				return Report{}, err
			}
		}
		if err = ix.db.QueryRow("SELECT (page_count-freelist_count-1)*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size").Scan(&pages[j]); err != nil {
			return Report{}, err
		}
	}
	s.BestRawPages = pages[0]
	s.SimulatedBytes = pages[0] + s.DirectoryBytes + min(s.Search.AllIndexBytes, s.Search.UniqueIndexBytes+s.Search.ReferenceBytes)
	s.PlainBytes = pages[1] + s.DirectoryBytes + s.Search.AllIndexBytes
	s.JointBytes = pages[2] + s.DirectoryBytes + s.Search.AllIndexBytes
	return *s, nil
}

func sampleBounds(maxID int64, i, ranges int) (int64, int64) {
	lo := maxID*int64(i)/int64(ranges) + 1
	hi := maxID*int64(i+1)/int64(ranges) + 1
	start := lo + max(int64(0), (hi-lo-500)/2)
	return start, min(start+500, hi)
}
