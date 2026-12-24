package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/observe"
)

const synchronousFull = 2

const busyTimeoutMs = 5000

const busyTimeout = time.Duration(busyTimeoutMs) * time.Millisecond

const openBusyPause = 20 * time.Millisecond

const writerDriverName = "sqlite3_ohya_writer"

const readerMaxOpenConns = 8

const readerMaxIdleConns = 4

func init() {
	sql.Register(writerDriverName, &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if err := registerCJKBigrams(conn); err != nil {
				return err
			}
			if err := registerArchiveDecoder(conn); err != nil {
				return err
			}
			_, err := conn.Exec(fmt.Sprintf(`PRAGMA journal_size_limit = %d`, walJournalSizeLimit), nil)
			if err != nil {
				return fmt.Errorf("store: set journal_size_limit: %w", err)
			}
			return nil
		},
	})
}

type DB struct {
	path             string
	writer           *sql.DB
	readers          *sql.DB
	observer         observe.Observer
	waitForLock      bool
	lockReport       func(error)
	chunking         rederiveChunking
	archive          atomic.Bool
	packingDisabled  atomic.Bool
	beforePackCommit func(packCandidate)
}

func (d *DB) ArchiveEnabled() bool {
	return d.archive.Load()
}

func (d *DB) PackingEnabled() bool {
	return !d.packingDisabled.Load()
}

func (d *DB) SetPackingEnabled(enabled bool) {
	d.packingDisabled.Store(!enabled)
}

func (d *DB) eventTable() string {
	if d.archive.Load() {
		return "event_records"
	}
	return "events"
}

func detectArchiveSchema(ctx context.Context, q queryRunner) (bool, error) {
	var exists bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'event_records')`).
		Scan(&exists); err != nil {
		return false, fmt.Errorf("store: check archive schema: %w", err)
	}
	return exists, nil
}

type OpenOption func(*DB)

func WithObserver(o observe.Observer) OpenOption {
	return func(d *DB) {
		if o != nil {
			d.observer = o
		}
	}
}

func WaitForLock(report func(error)) OpenOption {
	return func(d *DB) {
		d.waitForLock = true
		d.lockReport = report
	}
}

func Open(ctx context.Context, path string, opts ...OpenOption) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve %s: %w", path, err)
	}
	if _, err := SQLiteTempDir(); err != nil {
		return nil, err
	}
	writer, err := sql.Open(writerDriverName, writerDSN(abs))
	if err != nil {
		return nil, fmt.Errorf("store: open writer %s: %w", abs, err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	d := &DB{path: abs, writer: writer, observer: observe.Disabled, chunking: defaultReDeriveChunking}
	for _, opt := range opts {
		opt(d)
	}
	if err := prepareWriter(ctx, d); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

func prepareWriter(ctx context.Context, d *DB) error {
	return d.retryWriteLock(ctx, func() error {
		if err := verifyWriter(ctx, d.writer); err != nil {
			return err
		}
		if err := migrate(ctx, d.writer, migrationsFS); err != nil {
			return err
		}
		hasArchive, err := detectArchiveSchema(ctx, d.writer)
		if err != nil {
			return err
		}
		d.archive.Store(hasArchive)
		readers, err := openReaderPool(d.path)
		if err != nil {
			return err
		}
		d.readers = readers
		return nil
	})
}

func (d *DB) retryWriteLock(ctx context.Context, attempt func() error) error {
	wait := busyTimeout
	var report func(error)
	if d.waitForLock {
		wait = 0
		if d.lockReport != nil {
			report = atMostEvery(busyTimeout, d.lockReport)
		}
	}
	return retryBusy(ctx, wait, func() error {
		err := attempt()
		if busyDatabase(err) && report != nil {
			report(err)
		}
		return err
	})
}

func atMostEvery(interval time.Duration, report func(error)) func(error) {
	var last time.Time
	return func(err error) {
		if time.Since(last) < interval {
			return
		}
		last = time.Now()
		report(err)
	}
}

func retryBusy(ctx context.Context, wait time.Duration, attempt func() error) error {
	deadline := time.Time{}
	for {
		started := time.Now()
		err := attempt()
		if err == nil || !busyDatabase(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if deadline.IsZero() {
			deadline = started.Add(wait)
		}
		if wait > 0 && !time.Now().Before(deadline) {
			return fmt.Errorf("%w; the database stayed locked for %s, so another process may be migrating the database or may hold a long write", err, wait)
		}
		timer := time.NewTimer(openBusyPause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func busyDatabase(err error) bool {
	outcome, retryable := sqliteOutcome(err)
	return retryable && outcome == "busy"
}

func lockContended(err error) bool {
	outcome, _ := sqliteOutcome(err)
	return outcome == "busy" || outcome == "locked"
}

func (d *DB) observeTransaction(started time.Time, err *error) {
	d.observer.Observe("sqlite_transaction_duration", time.Since(started))
	if outcome, count := sqliteOutcome(*err); count {
		d.observer.Add("sqlite_outcomes", 1, outcome)
	}
}

func sqliteOutcome(err error) (string, bool) {
	if err == nil {
		return "ok", true
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code & 0xff {
		case sqlite3.ErrBusy:
			return "busy", true
		case sqlite3.ErrLocked:
			return "locked", true
		}
		return "error", true
	}
	if errors.Is(err, ErrBatchRejected) || errors.Is(err, ErrSourceOwnership) ||
		errors.Is(err, ErrSourceNotRegistered) || errors.Is(err, ErrSourcePurged) {
		return "", false
	}
	return "error", true
}

func OpenReadOnly(path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve %s: %w", path, err)
	}
	d := &DB{path: abs}
	if err := prepareReader(d); err != nil {
		return nil, err
	}
	return d, nil
}

func prepareReader(d *DB) error {
	return retryBusy(context.Background(), busyTimeout, func() error {
		readers, err := openReaderPool(d.path)
		if err != nil {
			return err
		}
		hasArchive, err := detectArchiveSchema(context.Background(), readers)
		if err != nil {
			_ = readers.Close()
			return err
		}
		d.readers = readers
		d.archive.Store(hasArchive)
		return nil
	})
}

func openReaderPool(path string) (*sql.DB, error) {
	if _, err := SQLiteTempDir(); err != nil {
		return nil, err
	}
	readers, err := sql.Open(ReaderDriverName, readerDSN(path))
	if err != nil {
		return nil, fmt.Errorf("store: open reader %s: %w", path, err)
	}
	readers.SetMaxOpenConns(readerMaxOpenConns)
	readers.SetMaxIdleConns(readerMaxIdleConns)
	if err := verifyReader(readers); err != nil {
		_ = readers.Close()
		return nil, err
	}
	return readers, nil
}

func (d *DB) Writer() *sql.DB { return d.writer }

func (d *DB) Reader() (*sql.DB, error) {
	return openReaderPool(d.path)
}

func (d *DB) readerPool() *sql.DB {
	if d.readers != nil {
		return d.readers
	}
	return d.writer
}

func (d *DB) Close() error {
	var errs []error
	if d.readers != nil {
		errs = append(errs, d.readers.Close())
	}
	if d.writer != nil {
		errs = append(errs, d.writer.Close())
	}
	return errors.Join(errs...)
}

func dsn(path string, params url.Values) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	u.RawQuery = params.Encode()
	return u.String()
}

func writerDSN(path string) string {
	return dsn(path, url.Values{
		"_journal_mode": []string{"WAL"},
		"_synchronous":  []string{"FULL"},
		"_foreign_keys": []string{"on"},
		"_busy_timeout": []string{strconv.Itoa(busyTimeoutMs)},
		"_txlock":       []string{"immediate"},
	})
}

func readerDSN(path string) string {
	return dsn(path, url.Values{
		"mode":          []string{"ro"},
		"_foreign_keys": []string{"on"},
		"_busy_timeout": []string{strconv.Itoa(busyTimeoutMs)},
	})
}

func verifyWriter(ctx context.Context, db *sql.DB) error {
	var journal string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
		return fmt.Errorf("store: read writer journal_mode: %w", err)
	}
	if journal != "wal" {
		return fmt.Errorf("store: writer journal_mode is %q, want WAL", journal)
	}
	var synchronous int
	if err := db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		return fmt.Errorf("store: read writer synchronous: %w", err)
	}
	if synchronous != synchronousFull {
		return fmt.Errorf("store: writer synchronous is %d, want FULL (%d)", synchronous, synchronousFull)
	}
	if err := verifyForeignKeys(ctx, db); err != nil {
		return err
	}
	var journalLimit int64
	if err := db.QueryRowContext(ctx, `PRAGMA journal_size_limit`).Scan(&journalLimit); err != nil {
		return fmt.Errorf("store: read writer journal_size_limit: %w", err)
	}
	if journalLimit != walJournalSizeLimit {
		return fmt.Errorf("store: writer journal_size_limit is %d, want %d", journalLimit, walJournalSizeLimit)
	}
	return nil
}

const walJournalSizeLimit = 64 << 20

func verifyReader(db *sql.DB) error {
	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		return fmt.Errorf("store: open reader: %w", err)
	}
	if journal != "wal" {
		return fmt.Errorf("store: reader journal_mode is %q, want WAL", journal)
	}
	if err := verifyForeignKeys(context.Background(), db); err != nil {
		return err
	}
	return nil
}

func verifyForeignKeys(ctx context.Context, db *sql.DB) error {
	var foreignKeys int
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		return fmt.Errorf("store: read foreign_keys: %w", err)
	}
	if foreignKeys != 1 {
		return fmt.Errorf("store: foreign_keys is %d, want 1", foreignKeys)
	}
	return nil
}
