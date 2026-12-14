package migrate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/store"
)

const blobBytes = 32 << 10

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func blobDatabase(t *testing.T, path string, rows int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE blobs (id INTEGER PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	setWAL(t, db)
	insertBlobs(t, db, rows)
	return db
}

func setWAL(t *testing.T, db *sql.DB) {
	t.Helper()
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("the fixture database is in the %q journal mode; the backup API of the store needs WAL", mode)
	}
}

func insertBlobs(t *testing.T, db *sql.DB, rows int) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := tx.Exec(`INSERT INTO blobs (data) VALUES (?)`, randomBytes(blobBytes)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func snapshot(t *testing.T, dbPath, dst string) {
	t.Helper()
	err := store.BackupWithOptions(context.Background(), dbPath, dst, store.BackupOptions{StepPages: 1 << 20, Yield: time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func sameContent(r io.Reader, path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	one, other := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		n, errOne := io.ReadFull(r, one)
		m, errOther := io.ReadFull(f, other)
		if !bytes.Equal(one[:n], other[:m]) {
			return false
		}
		if errOne != nil {
			return errOne == io.EOF || errOne == io.ErrUnexpectedEOF
		}
		if errOther != nil {
			return false
		}
	}
}

func referenceDelta(basePath string, baseCount int64, pageSize int, baseSeq, seq uint64, newPath string) ([]byte, error) {
	base, err := os.ReadFile(basePath)
	if err != nil {
		return nil, err
	}
	next, err := os.ReadFile(newPath)
	if err != nil {
		return nil, err
	}
	size := int64(pageSize)
	var pages bytes.Buffer
	var changed int64
	for page := int64(0); (page+1)*size <= int64(len(next)); page++ {
		data := next[page*size : (page+1)*size]
		if page >= baseCount || !bytes.Equal(data, base[page*size:(page+1)*size]) {
			changed++
			pages.Write(binary.BigEndian.AppendUint64(nil, uint64(page)))
			pages.Write(data)
		}
	}
	var raw bytes.Buffer
	raw.WriteString(deltaMagic)
	raw.Write(binary.BigEndian.AppendUint64(nil, deltaGeneration))
	raw.Write(binary.BigEndian.AppendUint64(nil, baseSeq))
	raw.Write(binary.BigEndian.AppendUint64(nil, seq))
	raw.Write(binary.BigEndian.AppendUint32(nil, uint32(pageSize)))
	raw.Write(binary.BigEndian.AppendUint64(nil, uint64(int64(len(next))/size)))
	raw.Write(binary.BigEndian.AppendUint64(nil, uint64(changed)))
	raw.Write(pages.Bytes())
	return raw.Bytes(), nil
}

func checkDelta(t *testing.T, d stagedDelta, basePath, baseSnap string, baseSeq uint64, newPath string) {
	t.Helper()
	pageSize, baseCount, err := readIndexHeader(basePath)
	if err != nil {
		t.Fatal(err)
	}
	comp, err := os.ReadFile(d.path)
	if err != nil {
		t.Fatal(err)
	}
	if d.size != int64(len(comp)) || d.sum != fileSum(t, d.path) {
		t.Fatalf("delta %d reports %d bytes and %x; the file has %d bytes and %x", d.seq, d.size, d.sum, len(comp), fileSum(t, d.path))
	}
	seq, base, err := deltaHeaderOf(d.path)
	if err != nil || seq != d.seq || base != baseSeq {
		t.Fatalf("the header of delta %d is seq=%d base=%d (%v)", d.seq, seq, base, err)
	}
	want, err := referenceDelta(baseSnap, baseCount, pageSize, baseSeq, d.seq, newPath)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(bytes.NewReader(comp))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	got, err := io.ReadAll(dec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("delta %d differs from the delta of the released device: %d bytes against %d bytes", d.seq, len(got), len(want))
	}
	applied := filepath.Join(t.TempDir(), "applied.db")
	if err := copyFile(baseSnap, applied); err != nil {
		t.Fatal(err)
	}
	applyTestDelta(t, applied, comp)
	if fileSum(t, applied) != fileSum(t, newPath) {
		t.Fatalf("the base snapshot with delta %d differs from the next snapshot", d.seq)
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func checkSeedFiles(t *testing.T, snapPath, compPath, indexPath string, seed compressedSeed) {
	t.Helper()
	comp, err := os.ReadFile(compPath)
	if err != nil {
		t.Fatal(err)
	}
	if seed.size != int64(len(comp)) || seed.sum != sha256.Sum256(comp) {
		t.Fatalf("the seed reports %d bytes and %x; the file has %d bytes and %x", seed.size, seed.sum, len(comp), sha256.Sum256(comp))
	}
	info, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if seed.dbBytes != info.Size() {
		t.Fatalf("the seed reports a database of %d bytes; the snapshot has %d bytes", seed.dbBytes, info.Size())
	}
	dec, err := zstd.NewReader(bytes.NewReader(comp))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	if !sameContent(dec, snapPath) {
		t.Fatal("the compressed seed does not hold the snapshot")
	}
	pageSize, pageCount, err := readIndexHeader(indexPath)
	if err != nil || pageSize != seed.pageSize {
		t.Fatalf("readIndexHeader returned %d, %d, %v; the seed reports a page size of %d", pageSize, pageCount, err, seed.pageSize)
	}
	if pageCount != info.Size()/int64(pageSize) {
		t.Fatalf("the page index has %d pages; the snapshot has %d", pageCount, info.Size()/int64(pageSize))
	}
	snap, err := os.Open(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	idx, err := os.Open(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if _, err := idx.Seek(int64(indexHeaderLen), 0); err != nil {
		t.Fatal(err)
	}
	page, want := make([]byte, pageSize), make([]byte, sha256.Size)
	for i := int64(0); i < pageCount; i++ {
		if _, err := io.ReadFull(snap, page); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(idx, want); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(page)
		if !bytes.Equal(want, sum[:]) {
			t.Fatalf("the hash of page %d differs from the hash in the index", i)
		}
	}
}

func TestSeedFilesStreamThePages(t *testing.T) {
	ctx := context.Background()
	var allocs []uint64
	for _, mib := range []int{8, 32} {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "hub.db")
		blobDatabase(t, dbPath, mib*(1<<20)/blobBytes)
		snap := filepath.Join(dir, "s0.db")
		snapshot(t, dbPath, snap)
		compPath, indexPath := filepath.Join(dir, seedCompName), filepath.Join(dir, seedIndexName)
		var (
			seed compressedSeed
			err  error
		)
		allocs = append(allocs, measureBy(func() {
			seed, err = writeSeedFiles(ctx, snap, compPath, indexPath)
		}).allocated)
		if err != nil {
			t.Fatalf("snapshot of %d MiB: %v", mib, err)
		}
		t.Logf("the seed of a snapshot of %d MiB allocates %d MiB", mib, allocs[len(allocs)-1]>>20)
		checkSeedFiles(t, snap, compPath, indexPath, seed)
		var staged []string
		for _, name := range dirNames(t, dir) {
			if !strings.HasPrefix(name, "hub.db") && name != "s0.db" {
				staged = append(staged, name)
			}
		}
		if !slices.Equal(staged, []string{seedCompName, seedIndexName}) {
			t.Fatalf("the staging directory holds %v; it must hold no temporary file", staged)
		}
	}
	if growth := int64(allocs[1]) - int64(allocs[0]); growth >= 8<<20 {
		t.Fatalf("the allocation grows with the size of the snapshot: %d MiB for 8 MiB and %d MiB for 32 MiB", allocs[0]>>20, allocs[1]>>20)
	}
	if allocs[1] >= 64<<20 {
		t.Fatalf("the seed of a snapshot of 32 MiB allocates %d MiB", allocs[1]>>20)
	}
}

func TestPageDeltaRebuildsTheNextSnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	db := blobDatabase(t, dbPath, 40)
	s0 := filepath.Join(dir, "s0.db")
	snapshot(t, dbPath, s0)
	idx0 := filepath.Join(dir, "idx-0.idx")
	pageSize, count0, err := indexSnapshot(ctx, s0, idx0, nil)
	if err != nil {
		t.Fatal(err)
	}
	deltas := t.TempDir()

	for _, id := range []int{3, 4} {
		if _, err := db.Exec(`UPDATE blobs SET data = ? WHERE id = ?`, randomBytes(blobBytes), id); err != nil {
			t.Fatal(err)
		}
	}
	insertBlobs(t, db, 10)
	s1 := filepath.Join(dir, "s1.db")
	snapshot(t, dbPath, s1)
	d1, err := writeDelta(ctx, deltas, s1, idx0, 1)
	if err != nil {
		t.Fatal(err)
	}
	checkDelta(t, d1, idx0, s0, 0, s1)

	if _, err := db.Exec(`DELETE FROM blobs WHERE id BETWEEN 20 AND 32`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`VACUUM`); err != nil {
		t.Fatal(err)
	}
	s2 := filepath.Join(dir, "s2.db")
	snapshot(t, dbPath, s2)
	if newInfo, _ := os.Stat(s2); newInfo.Size() >= count0*int64(pageSize) {
		t.Fatalf("the compacted snapshot has %d bytes; it must be smaller than %d", newInfo.Size(), count0*int64(pageSize))
	}
	idx1 := filepath.Join(deltas, indexName(1))
	d2, err := writeDelta(ctx, deltas, s2, idx1, 2)
	if err != nil {
		t.Fatal(err)
	}
	checkDelta(t, d2, idx1, s1, 1, s2)
	if names := dirNames(t, deltas); !slices.Equal(names, []string{deltaName(1), deltaName(2), indexName(1), indexName(2)}) {
		t.Fatalf("the staging directory holds %v; it must hold two deltas and two indexes", names)
	}
}

func TestPageDeltaStreamsItsPages(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	snaps := make([]string, 3)
	for i, mib := range []int{8, 8, 32} {
		dbPath := filepath.Join(dir, fmt.Sprintf("hub%d.db", i))
		blobDatabase(t, dbPath, mib*(1<<20)/blobBytes)
		snaps[i] = filepath.Join(dir, fmt.Sprintf("s%d.db", i))
		snapshot(t, dbPath, snaps[i])
	}
	deltas := t.TempDir()
	idx0 := filepath.Join(deltas, seedIndexName)
	if _, _, err := indexSnapshot(ctx, snaps[0], idx0, nil); err != nil {
		t.Fatal(err)
	}
	var (
		d1, d2 stagedDelta
		err    error
		allocs [2]uint64
	)
	allocs[0] = measureBy(func() { d1, err = writeDelta(ctx, deltas, snaps[1], idx0, 1) }).allocated
	if err != nil {
		t.Fatal(err)
	}
	idx1 := filepath.Join(deltas, indexName(1))
	allocs[1] = measureBy(func() { d2, err = writeDelta(ctx, deltas, snaps[2], idx1, 2) }).allocated
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a delta of %d MiB of pages allocates %d MiB; a delta of %d MiB allocates %d MiB",
		d1.size>>20, allocs[0]>>20, d2.size>>20, allocs[1]>>20)
	if d1.size < 7<<20 || d2.size < 31<<20 {
		t.Fatalf("the deltas have %d and %d bytes; the blobs must stay incompressible", d1.size, d2.size)
	}
	checkDelta(t, d1, idx0, snaps[0], 0, snaps[1])
	checkDelta(t, d2, idx1, snaps[1], 1, snaps[2])
	if growth := int64(allocs[1]) - int64(allocs[0]); growth >= 8<<20 {
		t.Fatalf("the allocation grows with the size of the delta: %d MiB and %d MiB", allocs[0]>>20, allocs[1]>>20)
	}
	if allocs[1] >= 64<<20 {
		t.Fatalf("a delta of 32 MiB allocates %d MiB", allocs[1]>>20)
	}
}

func pageSizeDatabase(t *testing.T, path string, pageSize int) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA page_size = %d`, pageSize)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE blobs (id INTEGER PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	setWAL(t, db)
	insertBlobs(t, db, 1)
}

func TestPageDeltaRefusesAnotherPageSize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pageSizeDatabase(t, filepath.Join(dir, "wide.db"), 8192)
	blobDatabase(t, filepath.Join(dir, "next.db"), 8)
	s0, s1 := filepath.Join(dir, "s0.db"), filepath.Join(dir, "s1.db")
	snapshot(t, filepath.Join(dir, "wide.db"), s0)
	snapshot(t, filepath.Join(dir, "next.db"), s1)
	idx := filepath.Join(dir, seedIndexName)
	pageSize, _, err := indexSnapshot(ctx, s0, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pageSize != 8192 {
		t.Fatalf("the base snapshot has pages of %d bytes; the test needs 8192", pageSize)
	}
	if _, err := writeDelta(ctx, t.TempDir(), s1, idx, 1); err == nil || !strings.Contains(err.Error(), "page size of the hub changed from 8192 to 4096") {
		t.Fatalf("a snapshot with another page size returned %v", err)
	}
}

func TestReadPageSizeOpensTheNamedFile(t *testing.T) {
	base := t.TempDir()
	names := []string{"hash#dir", "percent%41dir", "plain", "question?dir"}
	build := filepath.Join(base, "build.db")
	pageSizeDatabase(t, build, 8192)
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(base, name), 0o700); err != nil {
			t.Fatal(err)
		}
		snap := filepath.Join(base, name, seedSnapName)
		snapshot(t, build, snap)
		if got, err := readPageSize(snap); err != nil || got != 8192 {
			t.Fatalf("readPageSize in %q = %d, %v; want 8192", name, got, err)
		}
	}
	var got []string
	for _, name := range dirNames(t, base) {
		if !strings.HasPrefix(name, "build.db") {
			got = append(got, name)
		}
	}
	if !slices.Equal(got, names) {
		t.Fatalf("the parent of the staging directories holds %v; the page size check must create no file", got)
	}
	t.Chdir(filepath.Join(base, "plain"))
	if ps, err := readPageSize(seedSnapName); err != nil || ps != 8192 {
		t.Fatalf("readPageSize of a relative path = %d, %v; want 8192", ps, err)
	}
}

func writeStagedFiles(t *testing.T, dir string, names []string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStagedNameAcceptsTheSQLiteFilesOfASnapshot(t *testing.T) {
	for _, name := range []string{
		"seed.db", "seed.db-journal", "seed.db-wal", "seed.db-shm",
		"catchup.db", "catchup.db-journal", "catchup.db-wal", "catchup.db-shm",
		"final.db", "final.db-journal", "final.db-wal", "final.db-shm",
		"registry.snap", "registry.snap-journal", "registry.snap-wal", "registry.snap-shm",
		seedCompName, seedIndexName, deltaName(1), indexName(1), listName(1), deltaName(1) + tmpSuffix,
	} {
		if !stagedName(name) {
			t.Fatalf("%q is not a staged name; a killed snapshot can leave it in the staging directory", name)
		}
	}
	for _, name := range []string{"registry.db-journal", "hub.db-wal", "device.json-shm", "seed.db.bak", "my-seed.db", "notes.txt"} {
		if stagedName(name) {
			t.Fatalf("%q is a staged name; it belongs to a file of another use", name)
		}
	}
}

func TestRemoveStagedFilesKeepsOtherFiles(t *testing.T) {
	dir := t.TempDir()
	names := []string{"seed.db", "seed.db-journal", "catchup.db-wal", "final.db-shm", registrySnapName, registrySnapName + "-journal",
		seedCompName, seedIndexName,
		deltaName(1), indexName(1), listName(1), deltaName(2) + tmpSuffix, seedCompName + tmpSuffix}
	writeStagedFiles(t, dir, names)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := append(slices.Clone(names), "notes.txt")
	slices.Sort(kept)
	err := removeStagedFiles(dir)
	if !errors.Is(err, ErrStagingShared) || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("a directory with another file returned %v; want ErrStagingShared with the name of that file", err)
	}
	if got := dirNames(t, dir); !slices.Equal(got, kept) {
		t.Fatalf("the staging directory holds %v; a refused removal must keep every file", got)
	}
	if err := removeStagingDir(dir); !errors.Is(err, ErrStagingShared) {
		t.Fatalf("removeStagingDir returned %v; want ErrStagingShared", err)
	}
	if got := dirNames(t, dir); !slices.Equal(got, kept) {
		t.Fatalf("the staging directory holds %v after the refused removal; want every file", got)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || string(raw) != "keep" {
		t.Fatalf("the other file changed: %q, %v", raw, err)
	}
	if err := removeStagedFiles(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("a missing staging directory returned %v", err)
	}
	clean := t.TempDir()
	writeStagedFiles(t, clean, names)
	if err := removeStagingDir(clean); err != nil {
		t.Fatalf("a directory with staged files only returned %v", err)
	}
	if _, err := os.Stat(clean); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the removal: %v", err)
	}
}

func TestRemoveStagedFilesReadsTheNamedDirectory(t *testing.T) {
	base := t.TempDir()
	names := []string{deltaName(1), seedCompName, seedIndexName}
	literal := filepath.Join(base, "bracket[1]")
	sibling := filepath.Join(base, "bracket1")
	writeStagedFiles(t, literal, names)
	writeStagedFiles(t, sibling, names)
	if err := removeStagedFiles(literal); err != nil {
		t.Fatalf("removeStagedFiles returned %v for a directory with glob characters in its name", err)
	}
	if got := dirNames(t, literal); len(got) != 0 {
		t.Fatalf("the staging directory holds %v; it must be empty", got)
	}
	if got := dirNames(t, sibling); !slices.Equal(got, names) {
		t.Fatalf("the sibling directory holds %v; the removal must not touch it", got)
	}
	unbalanced := filepath.Join(base, "un[balanced")
	writeStagedFiles(t, unbalanced, names)
	if err := removeStagingDir(unbalanced); err != nil {
		t.Fatalf("removeStagingDir returned %v for a directory with an unbalanced bracket in its name", err)
	}
	if got := dirNames(t, base); !slices.Equal(got, []string{"bracket1", "bracket[1]"}) {
		t.Fatalf("the parent directory holds %v", got)
	}
}

func TestStagingNeed(t *testing.T) {
	for _, tc := range []struct {
		dbBytes int64
		want    uint64
	}{
		{dbBytes: 0, want: 64 << 20},
		{dbBytes: 1 << 30, want: 2<<30 + 16<<20 + 64<<20},
		{dbBytes: 30_000_000_000, want: 2*30_000_000_000 + 30_000_000_000/64 + 64<<20},
	} {
		if got := stagingNeed(tc.dbBytes); got != tc.want {
			t.Fatalf("stagingNeed(%d) = %d; want %d", tc.dbBytes, got, tc.want)
		}
	}
}

func TestReadIndexHeaderRefusesADamagedIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, seedIndexName)
	if err := os.WriteFile(path, append(indexHeader(4096, 5), make([]byte, 4*sha256.Size)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readIndexHeader(path); !errors.Is(err, ErrStagingIncomplete) {
		t.Fatalf("a short index returned %v; want ErrStagingIncomplete", err)
	}
	if err := os.WriteFile(path, append([]byte("OHYAX1"), make([]byte, 12)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readIndexHeader(path); err == nil || errors.Is(err, ErrStagingIncomplete) {
		t.Fatalf("an index with another magic returned %v", err)
	}
	if _, _, err := readIndexHeader(filepath.Join(dir, "missing.idx")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing index returned %v", err)
	}
}
