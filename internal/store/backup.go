package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mattn/go-sqlite3"
)

const backupStepPages = 128

const backupStepYield = time.Millisecond

const backupMinBytesPerSecond = 256 << 10

const backupMinBudget = 2 * time.Minute

type BackupOptions struct {
	StepPages      int
	Yield          time.Duration
	MaxBytesPerSec int64
	Progress       func(done, total int64)
}

func Backup(ctx context.Context, source, destination string, progress func(done, total int64)) (err error) {
	return BackupWithOptions(ctx, source, destination, BackupOptions{Progress: progress})
}

func BackupWithOptions(ctx context.Context, source, destination string, opts BackupOptions) (err error) {
	destination, err = filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("store: backup: resolve destination %s: %w", destination, err)
	}
	original, err := OpenReadOnly(source)
	if err != nil {
		return err
	}
	defer original.Close()
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	target, err := sql.Open("sqlite3", dsn(destination, nil))
	if err != nil {
		return err
	}
	defer target.Close()
	dst, err := target.Conn(ctx)
	if err != nil {
		return err
	}
	defer dst.Close()
	src, err := original.readers.Conn(ctx)
	if err != nil {
		return err
	}
	defer src.Close()
	pageSize, pageCount, err := sourcePageMetrics(ctx, src)
	if err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	err = dst.Raw(func(dstRaw any) error {
		return src.Raw(func(srcRaw any) error {
			destinationConn, ok := dstRaw.(*sqlite3.SQLiteConn)
			if !ok {
				return errors.New("backup destination is not a SQLite connection")
			}
			sourceConn, ok := srcRaw.(*sqlite3.SQLiteConn)
			if !ok {
				return errors.New("backup source is not a SQLite connection")
			}
			copyCtx, cancel := context.WithTimeout(ctx, backupBudget(pageCount*pageSize))
			defer cancel()
			var report func(copied, total int64)
			if opts.Progress != nil && pageSize > 0 {
				report = func(copied, total int64) {
					opts.Progress(copied*pageSize, total*pageSize)
				}
			}
			return copySnapshotWithOptions(copyCtx, destinationConn, sourceConn, pageSize, opts, report)
		})
	})
	if err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	if err = requireDeleteJournal(ctx, dst); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func requireDeleteJournal(ctx context.Context, conn *sql.Conn) error {
	var mode string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil {
		return fmt.Errorf("store: backup: set the journal mode of the destination: %w", err)
	}
	if mode != "delete" {
		return fmt.Errorf("store: backup: destination journal mode is %q, want delete", mode)
	}
	return nil
}

func copySnapshot(ctx context.Context, destination, source *sqlite3.SQLiteConn, progress func(copied, total int64)) (err error) {
	return copySnapshotWithOptions(ctx, destination, source, 0, BackupOptions{}, progress)
}

func copySnapshotWithOptions(ctx context.Context, destination, source *sqlite3.SQLiteConn, pageSize int64, opts BackupOptions, progress func(copied, total int64)) (err error) {
	read, err := source.Begin()
	if err != nil {
		return fmt.Errorf("begin the source read: %w", err)
	}
	if _, err := source.Exec(`SELECT count(*) FROM sqlite_schema`, nil); err != nil {
		_ = read.Rollback()
		return fmt.Errorf("take the source snapshot: %w", err)
	}
	defer func() {
		if read.Rollback() != nil {
			err = errors.Join(err, driver.ErrBadConn)
		}
	}()
	backup, err := destination.Backup("main", source, "main")
	if err != nil {
		return fmt.Errorf("start the copy: %w", err)
	}
	return copyPagesWithOptions(ctx, backup, pageSize, opts, progress)
}

type backupCopy interface {
	Step(pages int) (done bool, err error)
	PageCount() int
	Remaining() int
	Close() error
}

func copyPages(ctx context.Context, copy backupCopy, progress func(copied, total int64)) error {
	return copyPagesWithOptions(ctx, copy, 0, BackupOptions{}, progress)
}

func copyPagesWithOptions(ctx context.Context, copy backupCopy, pageSize int64, opts BackupOptions, progress func(copied, total int64)) error {
	stepPages := opts.StepPages
	if stepPages <= 0 {
		stepPages = backupStepPages
	}
	yield := opts.Yield
	if yield <= 0 {
		yield = backupStepYield
	}
	started := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			_ = copy.Close()
			return err
		}
		done, err := copy.Step(stepPages)
		copied := int64(copy.PageCount() - copy.Remaining())
		if progress != nil {
			progress(copied, int64(copy.PageCount()))
		}
		if err != nil && !lockContended(err) {
			_ = copy.Close()
			return err
		}
		if err == nil && done {
			return copy.Close()
		}
		wait := yield
		if opts.MaxBytesPerSec > 0 && pageSize > 0 && copied > 0 {
			wantElapsed := time.Duration(float64(copied*pageSize) / float64(opts.MaxBytesPerSec) * float64(time.Second))
			if delta := wantElapsed - time.Since(started); delta > wait {
				wait = delta
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = copy.Close()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func sourcePageMetrics(ctx context.Context, conn *sql.Conn) (pageSize, pageCount int64, err error) {
	if err := conn.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil {
		return 0, 0, err
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pageCount); err != nil {
		return 0, 0, err
	}
	return pageSize, pageCount, nil
}

func backupBudget(totalBytes int64) time.Duration {
	budget := time.Duration(totalBytes/backupMinBytesPerSecond) * time.Second
	if budget < backupMinBudget {
		return backupMinBudget
	}
	return budget
}
