package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

func createBackupSource(t *testing.T, dir, name string, filler bool) (*DB, string) {
	t.Helper()
	source := filepath.Join(dir, name)
	db, err := Open(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.writer.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.writer.Exec("CREATE TABLE backup_probe (value TEXT); INSERT INTO backup_probe VALUES ('durable')"); err != nil {
		t.Fatal(err)
	}
	if filler {
		if _, err := db.writer.Exec("CREATE TABLE backup_progress_probe (padding TEXT); INSERT INTO backup_progress_probe VALUES (hex(zeroblob(720896)))"); err != nil {
			t.Fatal(err)
		}
	}
	return db, source
}

func TestBackupIncludesWALAndPreservesDestination(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", false)
	defer db.Close()
	wal, err := os.Stat(source + "-wal")
	if err != nil || wal.Size() == 0 {
		t.Fatalf("no WAL: %v", err)
	}
	destination := filepath.Join(dir, "backup.db")
	if err := Backup(ctx, source, destination, nil); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(ctx, destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var value string
	if err := restored.writer.QueryRow("SELECT value FROM backup_probe").Scan(&value); err != nil || value != "durable" {
		t.Fatalf("restored %q: %v", value, err)
	}
	if err := Backup(ctx, source, destination, nil); err == nil {
		t.Fatal("overwrote recovery point")
	}
	info, err := os.Stat(destination)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v: %v", info, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Backup(cancelled, source, filepath.Join(dir, "cancelled.db"), nil); err == nil {
		t.Fatal("ignored cancellation")
	}
	if _, err := os.Stat(filepath.Join(dir, "cancelled.db")); !os.IsNotExist(err) {
		t.Fatal("kept an interrupted destination")
	}
}

func TestBackupReportsProgress(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", true)
	defer db.Close()
	var done []int64
	var totals []int64
	if err := Backup(ctx, source, filepath.Join(dir, "backup.db"), func(copied, total int64) {
		done = append(done, copied)
		totals = append(totals, total)
	}); err != nil {
		t.Fatal(err)
	}
	if len(done) < 2 || done[0] >= totals[0] {
		t.Fatalf("no copy progress reported: %v of %v", done, totals)
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if totals[0] < info.Size()/2 {
		t.Fatalf("progress total %d does not track the source size %d", totals[0], info.Size())
	}
	if !slices.Equal(totals, slices.Repeat([]int64{totals[0]}, len(totals))) {
		t.Fatalf("totals changed during the copy: %v", totals)
	}
	if done[len(done)-1] != totals[0] {
		t.Fatalf("final progress %d of %d", done[len(done)-1], totals[0])
	}
	if !slices.IsSorted(done) {
		t.Fatalf("progress not monotonic: %v", done)
	}
}

func TestBackupCopiesOneSnapshotWhileAnotherConnectionCommits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", true)
	defer db.Close()
	writer := db.Writer()
	if _, err := writer.Exec(`INSERT INTO backup_progress_probe VALUES (hex(zeroblob(4194304)))`); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "backup.db")
	var steps int
	err := Backup(ctx, source, destination, func(done, total int64) {
		steps++
		if _, err := writer.Exec(`UPDATE backup_probe SET value = value || 'x'`); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatalf("copy with a commit after each of %d steps: %v", steps, err)
	}
	if steps < 3 {
		t.Fatalf("%d steps; the source must take more than two steps to copy", steps)
	}
	restored, err := Open(ctx, destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var value string
	var padding int
	probe := `SELECT (SELECT value FROM backup_probe), (SELECT max(length(padding)) FROM backup_progress_probe)`
	if err := restored.writer.QueryRow(probe).Scan(&value, &padding); err != nil {
		t.Fatal(err)
	}
	if value != "durable" || padding != 8388608 {
		t.Fatalf("the copy is not one snapshot: probe %q, longest padding %d; want durable and 8388608", value, padding)
	}
}

func TestBackupBudget(t *testing.T) {
	for _, tc := range []struct {
		total int64
		want  time.Duration
	}{
		{0, 2 * time.Minute},
		{30 << 20, 2 * time.Minute},
		{1 << 30, (1 << 30 / (256 << 10)) * time.Second},
	} {
		if got := backupBudget(tc.total); got != tc.want {
			t.Fatalf("backupBudget(%d) = %v, want %v", tc.total, got, tc.want)
		}
	}
}

func TestSourcePageMetricsReflectsDatabaseSize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", true)
	defer db.Close()

	ro, err := OpenReadOnly(source)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	conn, err := ro.readers.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	pageSize, pageCount, err := sourcePageMetrics(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	total := pageSize * pageCount
	if pageSize <= 0 || pageCount <= 0 || total < 1<<20 {
		t.Fatalf("sourcePageMetrics = (%d, %d) (%d bytes), want > 1 MiB", pageSize, pageCount, total)
	}
}

func TestBackupResolvesARelativeDestination(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, source := createBackupSource(t, dir, "hub.db", false)
	defer db.Close()
	t.Chdir(dir)

	for _, name := range []string{"backup.db", ":memory:"} {
		if err := Backup(ctx, source, name, nil); err != nil {
			t.Fatalf("Backup to the relative destination %q: %v", name, err)
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			t.Fatalf("destination %q: %v, size %v; want a database file", name, err, info)
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
				t.Fatalf("destination %q keeps a %s file: %v", name, suffix, err)
			}
		}
		plain, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		var mode, value string
		err = plain.QueryRow(`SELECT (SELECT journal_mode FROM pragma_journal_mode), (SELECT value FROM backup_probe)`).
			Scan(&mode, &value)
		plain.Close()
		if err != nil || mode != "delete" || value != "durable" {
			t.Fatalf("destination %q: journal mode %q, probe %q, %v; want delete and durable", name, mode, value, err)
		}
	}
}

func TestRequireDeleteJournalAcceptsAFileAndRefusesAMemoryDatabase(t *testing.T) {
	ctx := context.Background()
	writer, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "wal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(ctx, `PRAGMA journal_mode = WAL; CREATE TABLE probe (value TEXT)`); err != nil {
		t.Fatal(err)
	}
	dst, err := writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := requireDeleteJournal(ctx, dst); err != nil {
		t.Fatalf("switch a WAL file destination: %v", err)
	}
	var mode string
	if err := dst.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("journal mode after the switch = %q, %v; want delete", mode, err)
	}

	memory, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer memory.Close()
	conn, err := memory.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = requireDeleteJournal(ctx, conn)
	if err == nil || !strings.Contains(err.Error(), `destination journal mode is "memory", want delete`) {
		t.Fatalf("switch a memory destination: %v; want a refusal that names the memory mode", err)
	}
}

type fakeBackup struct {
	outcomes []error
	atStep   func(step int)
	copied   int
	steps    int
	closes   int
}

func (f *fakeBackup) Step(int) (bool, error) {
	err := f.outcomes[f.steps]
	f.steps++
	if f.atStep != nil {
		f.atStep(f.steps)
	}
	if err != nil {
		return false, err
	}
	f.copied++
	return f.steps == len(f.outcomes), nil
}

func (f *fakeBackup) PageCount() int { return len(f.outcomes) }

func (f *fakeBackup) Remaining() int { return len(f.outcomes) - f.copied }

func (f *fakeBackup) Close() error {
	f.closes++
	return nil
}

func copyPages(ctx context.Context, copy backupCopy, progress func(copied, total int64)) error {
	return copyPagesWithOptions(ctx, copy, 0, BackupOptions{}, progress)
}

func TestCopyPagesWaitsOutABusyOrLockedStep(t *testing.T) {
	backup := &fakeBackup{outcomes: []error{
		busyError(), sqlite3.Error{Code: sqlite3.ErrLocked}, nil, nil, nil,
	}}
	var copied []int64
	err := copyPages(context.Background(), backup, func(done, total int64) {
		copied = append(copied, done)
	})
	if err != nil || backup.steps != 5 || backup.closes != 1 {
		t.Fatalf("copy = %v after %d steps and %d closes; want nil after 5 steps and 1 close", err, backup.steps, backup.closes)
	}
	if !slices.Equal(copied, []int64{0, 0, 1, 2, 3}) {
		t.Fatalf("copied pages after each step = %v, want [0 0 1 2 3]", copied)
	}
}

func TestCopyPagesEndsWhenTheContextEndsDuringABusyStep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backup := &fakeBackup{
		outcomes: []error{busyError(), busyError(), busyError(), busyError()},
		atStep: func(step int) {
			if step == 4 {
				cancel()
			}
		},
	}
	err := copyPages(ctx, backup, nil)
	if !errors.Is(err, context.Canceled) || backup.steps != 4 || backup.closes != 1 {
		t.Fatalf("copy = %v after %d steps and %d closes; want context.Canceled after 4 busy steps and 1 close",
			err, backup.steps, backup.closes)
	}
}

func TestCopyPagesReturnsOtherStepErrorsAtOnce(t *testing.T) {
	want := errors.New("disk I/O error")
	backup := &fakeBackup{outcomes: []error{nil, want, nil}}
	if err := copyPages(context.Background(), backup, nil); !errors.Is(err, want) || backup.steps != 2 || backup.closes != 1 {
		t.Fatalf("copy = %v after %d steps and %d closes; want the step error after 2 steps and 1 close",
			err, backup.steps, backup.closes)
	}
}
