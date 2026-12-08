package replica

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
)

const deltaMagic = "OHYAD1"

type DeltaHeader struct {
	Generation uint64
	BaseSeq    uint64
	Seq        uint64
	PageSize   int
	PageCount  int64
	DiffCount  int64
}

type DeltaChunk struct {
	BasePosition  uint64
	Position      uint64
	CommittedAtMS int64
	PayloadSHA256 string
	DBSHA256      string
	Compressed    []byte
}

func ApplyPageDelta(targetDBPath string, compressed []byte, wantGeneration, wantBaseSeq uint64) (DeltaHeader, error) {
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return DeltaHeader{}, err
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(compressed, nil)
	if err != nil {
		return DeltaHeader{}, fmt.Errorf("replica: decompress delta: %w", err)
	}
	headerLen := len(deltaMagic) + 8 + 8 + 8 + 4 + 8 + 8
	if len(raw) < headerLen || string(raw[:len(deltaMagic)]) != deltaMagic {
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
	off = headerLen
	if hdr.Generation != wantGeneration {
		return DeltaHeader{}, fmt.Errorf("replica: delta generation %d != %d", hdr.Generation, wantGeneration)
	}
	if hdr.BaseSeq != wantBaseSeq {
		return DeltaHeader{}, fmt.Errorf("replica: delta base %d != %d", hdr.BaseSeq, wantBaseSeq)
	}
	if hdr.PageSize <= 0 || hdr.PageCount < 0 || hdr.DiffCount < 0 {
		return DeltaHeader{}, errors.New("replica: malformed delta dimensions")
	}
	expectedLen := int64(off) + hdr.DiffCount*(8+int64(hdr.PageSize))
	if int64(len(raw)) != expectedLen {
		return DeltaHeader{}, fmt.Errorf("replica: delta length %d != %d", len(raw), expectedLen)
	}

	f, err := os.OpenFile(targetDBPath, os.O_RDWR, 0o600)
	if err != nil {
		return DeltaHeader{}, err
	}
	defer f.Close()
	if err := f.Truncate(hdr.PageCount * int64(hdr.PageSize)); err != nil {
		return DeltaHeader{}, err
	}
	for i := int64(0); i < hdr.DiffCount; i++ {
		pageNo := int64(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
		if pageNo < 0 || pageNo >= hdr.PageCount {
			return DeltaHeader{}, fmt.Errorf("replica: page %d out of range [0, %d)", pageNo, hdr.PageCount)
		}
		if _, err := f.WriteAt(raw[off:off+hdr.PageSize], pageNo*int64(hdr.PageSize)); err != nil {
			return DeltaHeader{}, err
		}
		off += hdr.PageSize
	}
	if err := f.Sync(); err != nil {
		return DeltaHeader{}, err
	}
	return hdr, nil
}

func VerifySQLiteAndFTS(ctx context.Context, dbPath string) error {
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(dbPath)+"?_busy_timeout=5000")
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

func AtomicApplySeed(ctx context.Context, dir string, rawDB []byte, st State, hookBeforeStatePublish func() error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sum := sha256.Sum256(rawDB)
	gotSHA := hex.EncodeToString(sum[:])
	if st.DBSHA256 != "" && gotSHA != st.DBSHA256 {
		return fmt.Errorf("replica: seed sha256 %s != %s", gotSHA, st.DBSHA256)
	}
	st.DBSHA256 = gotSHA

	staging := DBPath(dir) + ".staging"
	_ = os.Remove(staging)
	defer os.Remove(staging)
	if err := writeAndSyncFile(staging, rawDB); err != nil {
		return err
	}
	if err := VerifySQLiteAndFTS(ctx, staging); err != nil {
		return err
	}
	if err := publishDBFile(staging, DBPath(dir)); err != nil {
		return err
	}
	if hookBeforeStatePublish != nil {
		if err := hookBeforeStatePublish(); err != nil {
			return err
		}
	}
	return SaveState(dir, st)
}

func AtomicApplyDeltas(ctx context.Context, dir string, cur State, deltas []DeltaChunk, next State, hookBeforeStatePublish func() error) error {
	if len(deltas) == 0 {
		return nil
	}
	staging := DBPath(dir) + ".staging"
	_ = os.Remove(staging)
	defer os.Remove(staging)
	if err := copyFile(DBPath(dir), staging); err != nil {
		return err
	}

	pos := cur.AppliedPosition
	for _, d := range deltas {
		sum := sha256.Sum256(d.Compressed)
		if d.PayloadSHA256 != "" && hex.EncodeToString(sum[:]) != d.PayloadSHA256 {
			return fmt.Errorf("replica: delta pos=%d sha256 mismatch", d.Position)
		}
		if d.BasePosition != pos {
			return fmt.Errorf("replica: delta base_position %d != expected %d", d.BasePosition, pos)
		}
		hdr, err := ApplyPageDelta(staging, d.Compressed, cur.Generation, pos)
		if err != nil {
			return err
		}
		if hdr.Seq != d.Position {
			return fmt.Errorf("replica: delta header seq %d != %d", hdr.Seq, d.Position)
		}
		if d.DBSHA256 != "" {
			gotSHA, err := FileSHA256(staging)
			if err != nil {
				return err
			}
			if gotSHA != d.DBSHA256 {
				return fmt.Errorf("replica: staged db sha256 after delta %d = %s != %s", d.Position, gotSHA, d.DBSHA256)
			}
			next.DBSHA256 = gotSHA
		}
		pos = d.Position
	}

	if next.DBSHA256 == "" {
		gotSHA, err := FileSHA256(staging)
		if err != nil {
			return err
		}
		next.DBSHA256 = gotSHA
	}
	if err := VerifySQLiteAndFTS(ctx, staging); err != nil {
		return err
	}
	if err := publishDBFile(staging, DBPath(dir)); err != nil {
		return err
	}
	if hookBeforeStatePublish != nil {
		if err := hookBeforeStatePublish(); err != nil {
			return err
		}
	}
	return SaveState(dir, next)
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
		RawQuery: "mode=ro&_foreign_keys=on&_query_only=on&_busy_timeout=5000",
	}
	db, err := sql.Open("sqlite3", u.String())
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

func writeAndSyncFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func publishDBFile(staging, dst string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dst + suffix)
	}
	if err := os.Rename(staging, dst); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(dst))
	if err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
