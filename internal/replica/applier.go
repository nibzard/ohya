package replica

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/durablefile"
	"github.com/nibzard/ohya/internal/store"
)

var (
	ErrDiskSpace      = errors.New("replica: not enough free space on the disk of the replica directory")
	ErrStalled        = errors.New("replica: the server sent no byte")
	ErrSeedPending    = errors.New("replica: the server did not prepare the seed")
	ErrServer         = errors.New("replica: the server ended the sync with an error")
	errDigestMismatch = errors.New("replica: the staged database has another digest than the server")

	errMalformedDimensions = errors.New("replica: malformed delta dimensions")
)

const (
	deltaMagic        = "OHYAD1"
	deltaHeaderLen    = len(deltaMagic) + 8 + 8 + 8 + 4 + 8 + 8
	maxSQLitePageSize = 65536
	sqliteHeaderLen   = 100
	sqliteMagic       = "SQLite format 3\x00"
	streamBufBytes    = 1 << 20
	zstdMaxWindow     = 64 << 20
	stagingSuffix     = ".staging"
	answerFile        = "replica.answer.staging"
)

var (
	spaceReserve = int64(64 << 20)
	guardStep    = int64(64 << 20)
)

type DeltaHeader struct {
	Generation uint64
	BaseSeq    uint64
	Seq        uint64
	PageSize   int
	PageCount  int64
	DiffCount  int64
}

func newDecoder() (*zstd.Decoder, error) {
	return zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(zstdMaxWindow))
}

type hashReader struct {
	r io.Reader
	h hash.Hash
}

func (r *hashReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.h.Write(p[:n])
	return n, err
}

type spaceGuard struct {
	dir  string
	next int64
}

func (g *spaceGuard) require(need int64) error {
	free, err := store.FreeBytes(g.dir)
	if err != nil {
		return err
	}
	want := needWithReserve(need)
	if free < uint64(want) {
		return fmt.Errorf("%w: need %s, have %s", ErrDiskSpace,
			store.FormatBytes(want), store.FormatBytes(int64(free)))
	}
	return nil
}

func needWithReserve(need int64) int64 {
	if need > math.MaxInt64-spaceReserve {
		return math.MaxInt64
	}
	return need + spaceReserve
}

func (g *spaceGuard) wrote(n int64) error {
	g.next -= n
	if g.next > 0 {
		return nil
	}
	g.next = guardStep
	return g.require(0)
}

func readDeltaHeader(br *bufio.Reader) (DeltaHeader, error) {
	raw := make([]byte, deltaHeaderLen)
	if _, err := io.ReadFull(br, raw); err != nil {
		return DeltaHeader{}, fmt.Errorf("replica: invalid delta header: %w", err)
	}
	if string(raw[:len(deltaMagic)]) != deltaMagic {
		return DeltaHeader{}, errors.New("replica: invalid delta header")
	}
	off := len(deltaMagic)
	hdr := DeltaHeader{
		Generation: binary.BigEndian.Uint64(raw[off : off+8]),
		BaseSeq:    binary.BigEndian.Uint64(raw[off+8 : off+16]),
		Seq:        binary.BigEndian.Uint64(raw[off+16 : off+24]),
		PageSize:   int(binary.BigEndian.Uint32(raw[off+24 : off+28])),
		PageCount:  int64(binary.BigEndian.Uint64(raw[off+28 : off+36])),
		DiffCount:  int64(binary.BigEndian.Uint64(raw[off+36 : off+44])),
	}
	if hdr.PageSize <= 0 || hdr.PageSize > maxSQLitePageSize || hdr.PageCount < 0 ||
		hdr.DiffCount < 0 || hdr.DiffCount > hdr.PageCount {
		return DeltaHeader{}, errMalformedDimensions
	}
	if _, err := pageBytes(hdr.PageCount, hdr.PageSize); err != nil {
		return DeltaHeader{}, errMalformedDimensions
	}
	return hdr, nil
}

func pageBytes(pages int64, pageSize int) (int64, error) {
	if pages > math.MaxInt64/int64(pageSize) {
		return 0, fmt.Errorf("replica: %d pages of %d bytes do not fit in a file size", pages, pageSize)
	}
	return pages * int64(pageSize), nil
}

func applyPageDelta(f *os.File, dec *zstd.Decoder, r io.Reader, wantGeneration, wantBaseSeq uint64, guard *spaceGuard) (DeltaHeader, error) {
	if err := dec.Reset(r); err != nil {
		return DeltaHeader{}, fmt.Errorf("replica: decompress delta: %w", err)
	}
	br := bufio.NewReaderSize(dec, streamBufBytes)
	hdr, err := readDeltaHeader(br)
	if err != nil {
		return DeltaHeader{}, err
	}
	if hdr.Generation != wantGeneration {
		return DeltaHeader{}, fmt.Errorf("replica: delta generation %d != %d", hdr.Generation, wantGeneration)
	}
	if hdr.BaseSeq != wantBaseSeq {
		return DeltaHeader{}, fmt.Errorf("replica: delta base %d != %d", hdr.BaseSeq, wantBaseSeq)
	}
	size, err := pageBytes(hdr.PageCount, hdr.PageSize)
	if err != nil {
		return DeltaHeader{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return DeltaHeader{}, err
	}
	if size > info.Size() {
		if err := guard.require(size - info.Size()); err != nil {
			return DeltaHeader{}, err
		}
	}
	if err := f.Truncate(size); err != nil {
		return DeltaHeader{}, err
	}
	page := make([]byte, 8+hdr.PageSize)
	for i := int64(0); i < hdr.DiffCount; i++ {
		if _, err := io.ReadFull(br, page); err != nil {
			return DeltaHeader{}, fmt.Errorf("replica: delta ended at page %d of %d: %w", i, hdr.DiffCount, err)
		}
		pageNo := int64(binary.BigEndian.Uint64(page[:8]))
		if pageNo < 0 || pageNo >= hdr.PageCount {
			return DeltaHeader{}, fmt.Errorf("replica: page %d out of range [0, %d)", pageNo, hdr.PageCount)
		}
		offset, err := pageBytes(pageNo, hdr.PageSize)
		if err != nil {
			return DeltaHeader{}, err
		}
		if _, err := f.WriteAt(page[8:], offset); err != nil {
			return DeltaHeader{}, err
		}
		if err := guard.wrote(int64(hdr.PageSize)); err != nil {
			return DeltaHeader{}, err
		}
	}
	if _, err := br.ReadByte(); err != io.EOF {
		if err == nil {
			err = errors.New("extra bytes")
		}
		return DeltaHeader{}, fmt.Errorf("replica: delta has data after its last page: %w", err)
	}
	return hdr, nil
}

func sqliteDBBytes(head []byte) (int64, error) {
	if string(head[:16]) != sqliteMagic {
		return 0, errors.New("replica: the seed is not an SQLite database")
	}
	size := int64(binary.BigEndian.Uint16(head[16:18]))
	if size == 1 {
		size = maxSQLitePageSize
	}
	pages := int64(binary.BigEndian.Uint32(head[28:32]))
	if size < 512 || size > maxSQLitePageSize || size&(size-1) != 0 || pages == 0 || !bytes.Equal(head[24:28], head[92:96]) {
		return 0, nil
	}
	return size * pages, nil
}

type seedWriter struct {
	file  *os.File
	sum   hash.Hash
	head  []byte
	guard *spaceGuard
}

func (w *seedWriter) Write(p []byte) (int, error) {
	if len(w.head) < sqliteHeaderLen {
		n := min(len(p), sqliteHeaderLen-len(w.head))
		w.head = append(w.head, p[:n]...)
		if len(w.head) == sqliteHeaderLen {
			need, err := sqliteDBBytes(w.head)
			if err != nil {
				return 0, err
			}
			if err := w.guard.require(need); err != nil {
				return 0, err
			}
		}
	}
	n, err := w.file.Write(p)
	w.sum.Write(p[:n])
	if err != nil {
		return n, err
	}
	return n, w.guard.wrote(int64(n))
}

type stagedFile struct {
	dir   string
	path  string
	file  *os.File
	guard *spaceGuard
}

func createStaging(path string, need int64) (*stagedFile, error) {
	dir := filepath.Dir(path)
	guard := &spaceGuard{dir: dir, next: guardStep}
	if err := guard.require(need); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &stagedFile{dir: dir, path: path, file: f, guard: guard}, nil
}

func (s *stagedFile) copyFrom(ctx context.Context, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	buf := make([]byte, streamBufBytes)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := in.Read(buf)
		if _, werr := s.file.Write(buf[:n]); werr != nil {
			return werr
		}
		if errors.Is(err, io.EOF) {
			return s.file.Sync()
		}
		if err != nil {
			return err
		}
	}
}

func (s *stagedFile) reset() error {
	if err := s.file.Truncate(0); err != nil {
		return err
	}
	_, err := s.file.Seek(0, io.SeekStart)
	return err
}

type guardWriter struct {
	w     io.Writer
	guard *spaceGuard
}

func (g guardWriter) Write(p []byte) (int, error) {
	n, err := g.w.Write(p)
	if err != nil {
		return n, err
	}
	return n, g.guard.wrote(int64(n))
}

func (s *stagedFile) absorb(r io.Reader) error {
	if err := s.reset(); err != nil {
		return err
	}
	if _, err := io.CopyBuffer(guardWriter{w: s.file, guard: s.guard}, r, make([]byte, streamBufBytes)); err != nil {
		return err
	}
	_, err := s.file.Seek(0, io.SeekStart)
	return err
}

func (s *stagedFile) discard() {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	for _, name := range []string{s.path, s.path + "-wal", s.path + "-shm"} {
		_ = os.Remove(name)
	}
}

func (s *stagedFile) verify(ctx context.Context) (sum string, err error) {
	if err := VerifySQLiteAndFTS(ctx, s.path); err != nil {
		return "", err
	}
	if err := removeSidecars(s.path); err != nil {
		return "", err
	}
	return FileSHA256(s.path)
}

func removeSidecars(dbPath string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *stagedFile) publish(st State, hook func() error) error {
	if err := s.file.Sync(); err != nil {
		return err
	}
	info, err := s.file.Stat()
	if err != nil {
		return err
	}
	if err := s.file.Close(); err != nil {
		return err
	}
	s.file = nil
	id, ok := identityOf(info)
	if !ok {
		return errors.New("replica: the file system gives no identity for the staged database")
	}
	st.DBBytes, st.DBMTimeNS = info.Size(), info.ModTime().UnixNano()
	if err := writePendingState(s.dir, st, id); err != nil {
		return err
	}
	if err := publishDBFile(s.path, DBPath(s.dir)); err != nil {
		_ = os.Remove(nextStatePath(s.dir))
		return err
	}
	if hook != nil {
		if err := hook(); err != nil {
			return err
		}
	}
	return commitPendingState(s.dir)
}

func VerifySQLiteAndFTS(ctx context.Context, dbPath string) error {
	path, err := filepath.Abs(dbPath)
	if err != nil {
		return err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: "_busy_timeout=5000",
	}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return fmt.Errorf("replica: integrity_check: %w", err)
	}
	if res != "ok" {
		return fmt.Errorf("replica: integrity_check returned %q", res)
	}
	var ftsExists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'events_fts'`).Scan(&ftsExists); err == nil && ftsExists == 1 {
		if _, err := db.ExecContext(ctx, `INSERT INTO events_fts(events_fts) VALUES('integrity-check')`); err != nil {
			return fmt.Errorf("replica: events_fts integrity-check: %w", err)
		}
	}
	return nil
}

func OpenReader(dir string) (*sql.DB, error) {
	path, err := filepath.Abs(DBPath(dir))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: "mode=ro&_foreign_keys=on&_busy_timeout=5000",
	}
	db, err := sql.Open(store.ReplicaReaderDriverName, u.String())
	if err != nil {
		return nil, err
	}
	var one int
	if err := db.QueryRow(`SELECT 1`).Scan(&one); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func StatDBFile(dir string) (DBFileID, error) {
	info, err := os.Stat(DBPath(dir))
	if err != nil {
		return DBFileID{}, err
	}
	id, ok := identityOf(info)
	if !ok {
		return DBFileID{}, errors.New("replica: the file system gives no identity for the database")
	}
	return id, nil
}

func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func publishDBFile(staging, dst string) error {
	if err := removeSidecars(dst); err != nil {
		return err
	}
	return durablefile.Replace(staging, dst)
}
