package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func openTestDB(t *testing.T) (*DB, *sql.DB) {
	t.Helper()
	hub, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	return hub, hub.Writer()
}

func checkConnectionPragmas(t *testing.T, ctx context.Context, db queryer) {
	t.Helper()
	var journal string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal_mode = %q, %v; want wal", journal, err)
	}
	var foreignKeys int
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d, %v; want 1", foreignKeys, err)
	}
	var busyTimeout int
	if err := db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil || busyTimeout != busyTimeoutMs {
		t.Fatalf("busy_timeout = %d, %v; want %d", busyTimeout, err, busyTimeoutMs)
	}
}

func TestWriterIsSingleConnectionWithDurablePragmas(t *testing.T) {
	_, writer := openTestDB(t)
	if got := writer.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writer allows %d connections, want exactly 1", got)
	}
	var synchronous int
	if err := writer.QueryRow(`PRAGMA synchronous`).Scan(&synchronous); err != nil || synchronous != synchronousFull {
		t.Fatalf("writer synchronous = %d, %v; want FULL (%d)", synchronous, err, synchronousFull)
	}
	checkConnectionPragmas(t, context.Background(), writer)
}

func TestReaderConnectionsAreRestricted(t *testing.T) {
	hub, _ := openTestDB(t)
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()

	ctx := context.Background()
	var conns []*sql.Conn
	for range 3 {
		conn, err := readers.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conns = append(conns, conn)
		checkConnectionPragmas(t, ctx, conn)
	}
	for i, query := range []string{
		`CREATE TABLE x(a)`,
		`INSERT INTO sessions(id,agent,device_id,native_id) VALUES('s','a','d','n')`,
		`PRAGMA journal_mode = DELETE`,
	} {
		if _, err := conns[i].ExecContext(ctx, query); err == nil {
			t.Fatalf("reader connection accepted %q", query)
		}
	}
	wantVersions, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	var versions int
	if err := readers.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&versions); err != nil || versions != wantVersions {
		t.Fatalf("reader saw %d applied migrations, %v; want %d", versions, err, wantVersions)
	}
}

func TestReaderCannotCreateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.db")
	db, err := sql.Open("sqlite3", readerDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := verifyReader(db); err == nil {
		t.Fatal("read-only connection opened a nonexistent database")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("read-only open created the database file")
	}
}

func holdWriteLock(t *testing.T, path string) *sql.Conn {
	t.Helper()
	other, err := sql.Open("sqlite3", writerDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	conn, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func releaseWriteLock(conn *sql.Conn) *time.Timer {
	return time.AfterFunc(300*time.Millisecond, func() {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
	})
}

func TestWriteTransactionWaitsForTheWriteLock(t *testing.T) {
	hub, _ := openTestDB(t)
	conn := holdWriteLock(t, hub.path)
	release := releaseWriteLock(conn)
	defer release.Stop()

	started := time.Now()
	err := hub.RegisterSource(context.Background(), "s1", "dev1", "claude-code", "/transcripts/a.jsonl")
	if elapsed := time.Since(started); err != nil || elapsed < 250*time.Millisecond {
		t.Fatalf("RegisterSource returned %v after %v; want success after a wait for the lock", err, elapsed)
	}
}

func TestPlanPurgeNeedsNoWriteLock(t *testing.T) {
	hub, _ := openTestDB(t)
	holdWriteLock(t, hub.path)

	started := time.Now()
	plan, err := hub.PlanPurge(context.Background(), PurgeSelector{Session: "sess-a"})
	if elapsed := time.Since(started); err != nil || elapsed >= busyTimeout {
		t.Fatalf("PlanPurge returned %v after %v; want a plan while another connection holds the write lock", err, elapsed)
	}
	if len(plan.Sessions) != 0 {
		t.Fatalf("plan has %d sessions; want none", len(plan.Sessions))
	}
}

func TestReaderPoolsAreBoundedAndSeparate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if hub.readers == nil || hub.readerPool() != hub.readers {
		t.Fatal("Open left no reader pool on the hub for its read-only methods")
	}
	handle, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	pools := []struct {
		name string
		pool *sql.DB
	}{
		{"the pool of Open", hub.readers},
		{"the handle of Reader()", handle},
		{"the pool of OpenReadOnly", readOnly.readers},
	}
	for _, p := range pools {
		if got := p.pool.Stats().MaxOpenConnections; got != readerMaxOpenConns {
			t.Errorf("%s allows %d connections, want %d", p.name, got, readerMaxOpenConns)
		}
	}

	var held []*sql.Conn
	for range readerMaxOpenConns {
		conn, err := hub.readers.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	bounded, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := hub.readers.Conn(bounded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the ninth connection returned %v; want a wait that ends with its context", err)
	}
	for _, conn := range held {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if stats := hub.readers.Stats(); stats.Idle != readerMaxIdleConns || stats.MaxIdleClosed != readerMaxOpenConns-readerMaxIdleConns {
		t.Fatalf("after %d connections return: %d idle and %d closed for the idle limit; want %d and %d",
			len(held), stats.Idle, stats.MaxIdleClosed, readerMaxIdleConns, readerMaxOpenConns-readerMaxIdleConns)
	}

	conn, err := hub.readers.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	checkConnectionPragmas(t, ctx, conn)
	if _, err := conn.ExecContext(ctx, `CREATE TABLE x(a)`); err == nil {
		t.Fatal("a pooled reader connection accepted a write")
	}
	wantVersions, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	var versions int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&versions); err != nil || versions != wantVersions {
		t.Fatalf("the pooled reader saw %d applied migrations, %v; want %d", versions, err, wantVersions)
	}

	if err := handle.Close(); err != nil {
		t.Fatalf("close the handle of Reader(): %v", err)
	}
	if err := hub.readers.PingContext(ctx); err != nil {
		t.Fatalf("closing a handle of Reader() closed the pool of Open: %v", err)
	}
}

func TestCloseClosesTheWriterAndTheReaderPool(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatalf("Close = %v; want nil", err)
	}
	if err := hub.Close(); err != nil {
		t.Fatalf("a second Close = %v; want nil", err)
	}
	for name, pool := range map[string]*sql.DB{"the writer": hub.writer, "the reader pool": hub.readers} {
		if err := pool.PingContext(ctx); err == nil {
			t.Errorf("%s still answers after Close", name)
		}
	}

	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := readOnly.Close(); err != nil {
		t.Fatalf("Close of a read-only database = %v; want nil", err)
	}
	if err := readOnly.readers.PingContext(ctx); err == nil {
		t.Error("the reader pool of a read-only database still answers after Close")
	}

	writerOnly := &DB{writer: hub.writer}
	if writerOnly.readerPool() != hub.writer {
		t.Fatal("a hub without a reader pool must fall back to its writer")
	}
	writerOnly.readers = readOnly.readers
	if writerOnly.readerPool() != readOnly.readers {
		t.Fatal("a hub with a reader pool must read through it")
	}
}

func TestCloseCheckpointsTheWriteAheadLog(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	mustRegister(t, hub, "s1", "/s1.jsonl")
	mustIngest(t, hub, Batch{SourceID: "s1", Events: []Event{mkEvent(0, rawUser("kept in the main file"))}})
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if wal, err := os.Stat(path + "-wal"); err == nil && wal.Size() != 0 {
		t.Fatalf("a write-ahead log of %d bytes outlived Close; the writer must be the last connection to close", wal.Size())
	}

	alone := filepath.Join(t.TempDir(), "hub.db")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alone, data, 0600); err != nil {
		t.Fatal(err)
	}
	plain, err := sql.Open("sqlite3", alone)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	var events int
	if err := plain.QueryRow(`SELECT count(*) FROM events`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("the main file alone holds %d events, %v; want the committed batch after the checkpoint of Close", events, err)
	}
}

func TestReadsDoNotWaitForTheWriterConnection(t *testing.T) {
	hub, _ := openTestDB(t)
	mustRegister(t, hub, "s1", "/s1.jsonl")
	held, err := hub.Writer().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	for _, read := range []struct {
		name string
		call func(context.Context) error
	}{
		{"SourceState", func(ctx context.Context) error {
			_, err := hub.SourceState(ctx, "s1")
			return err
		}},
		{"SourceStateForDevice", func(ctx context.Context) error {
			_, err := hub.SourceStateForDevice(ctx, "s1", deviceHex)
			return err
		}},
		{"ProbeSourcesForDevice", func(ctx context.Context) error {
			_, err := hub.ProbeSourcesForDevice(ctx, deviceHex, []string{"s1"})
			return err
		}},
		{"PendingWorkspaces", func(ctx context.Context) error {
			_, err := hub.PendingWorkspaces(ctx, deviceHex, "claude-code", 16)
			return err
		}},
		{"SourcesWithoutWorkspace", func(ctx context.Context) error {
			_, err := hub.SourcesWithoutWorkspace(ctx, deviceHex, "claude-code")
			return err
		}},
		{"LocalIngestDevices", func(ctx context.Context) error {
			_, err := hub.LocalIngestDevices(ctx, 16)
			return err
		}},
		{"DeviceIDKnown", func(ctx context.Context) error {
			_, err := hub.DeviceIDKnown(ctx, deviceHex)
			return err
		}},
		{"PlanPurge", func(ctx context.Context) error {
			_, err := hub.PlanPurge(ctx, PurgeSelector{Session: "sess-1"})
			return err
		}},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := read.call(ctx)
		cancel()
		if err != nil {
			t.Errorf("%s did not answer while a caller holds the writer connection: %v", read.name, err)
		}
	}
}

func TestWriterConnectionsKeepTheJournalSizeLimitAfterReconnect(t *testing.T) {
	ctx := context.Background()
	_, writer := openTestDB(t)
	writer.SetMaxIdleConns(0)

	for range 3 {
		conn, err := writer.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var limit int64
		if err := conn.QueryRowContext(ctx, `PRAGMA journal_size_limit`).Scan(&limit); err != nil {
			t.Fatal(err)
		}
		if limit != walJournalSizeLimit {
			t.Fatalf("a new writer connection reports journal_size_limit = %d, want %d", limit, walJournalSizeLimit)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		if open := writer.Stats().OpenConnections; open != 0 {
			t.Fatalf("%d writer connections stay open without an idle slot; the next round needs a new connection", open)
		}
	}
}

func denyOnWriter(t *testing.T, hub *DB, denied func(action int, arg1 string) bool) {
	t.Helper()
	conn, err := hub.Writer().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, arg1, _, _ string) int {
			if denied(action, arg1) {
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func runBeforeReadOf(t *testing.T, hub *DB, table string, run func()) *bool {
	t.Helper()
	fired := false
	conn, err := hub.readers.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, arg1, _, _ string) int {
			if !fired && action == sqlite3.SQLITE_READ && arg1 == table {
				fired = true
				run()
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return &fired
}

func TestOpenAppliesRealMigrationsAndReopensCleanly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	writer := hub.Writer()
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id) VALUES('s','agent','d','n')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('f','d','agent','log')`,
	} {
		if _, err := writer.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}

	hub, err = Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	wantVersions, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	var sessions, versions int
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions after reopen = %d, %v; want 1", sessions, err)
	}
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&versions); err != nil || versions != wantVersions {
		t.Fatalf("applied migrations after reopen = %d, %v; want %d", versions, err, wantVersions)
	}
}

func TestConcurrentOpenAppliesEachMigrationOnce(t *testing.T) {
	want, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 6; round++ {
		path := filepath.Join(t.TempDir(), "hub.db")
		const openers = 6
		start := make(chan struct{})
		errs := make([]error, openers)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				db, err := Open(context.Background(), path)
				if err != nil {
					errs[i] = err
					return
				}
				errs[i] = db.Close()
			}(i)
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: opener %d: %v", round, i, err)
			}
		}
		hub, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("round %d: reopen: %v", round, err)
		}
		var versions, newest int
		err = hub.Writer().QueryRow(`SELECT count(*), coalesce(max(version), 0) FROM schema_migrations`).Scan(&versions, &newest)
		hub.Close()
		if err != nil || versions != want || newest != want {
			t.Fatalf("round %d: applied = %d through %d, %v; want %d through %d", round, versions, newest, err, want, want)
		}
	}
}

func busyError() error {
	return sqlite3.Error{Code: sqlite3.ErrBusy}
}

func TestRetryBusyRepeatsABusyAttempt(t *testing.T) {
	attempts := 0
	err := retryBusy(context.Background(), time.Second, func() error {
		attempts++
		if attempts < 3 {
			return busyError()
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("err = %v after %d attempts, want nil after 3", err, attempts)
	}
}

func TestRetryBusyReturnsOtherErrorsAtOnce(t *testing.T) {
	want := errors.New("store: migration 002_bad: no such table: missing")
	attempts := 0
	err := retryBusy(context.Background(), time.Second, func() error {
		attempts++
		return want
	})
	if !errors.Is(err, want) || attempts != 1 {
		t.Fatalf("err = %v after %d attempts, want the first error after 1", err, attempts)
	}
}

func TestRetryBusyGivesUpAfterTheWait(t *testing.T) {
	attempts := 0
	started := time.Now()
	err := retryBusy(context.Background(), 150*time.Millisecond, func() error {
		attempts++
		return busyError()
	})
	if !busyDatabase(err) || attempts < 2 || time.Since(started) < 150*time.Millisecond {
		t.Fatalf("err = %v after %d attempts in %s, want the busy error after a 150 ms wait", err, attempts, time.Since(started))
	}
	if !strings.Contains(err.Error(), "stayed locked for 150ms") {
		t.Fatalf("err = %v, want the error to name the lock and the wait", err)
	}
}

func TestRetryBusyWaitsUntilTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	err := retryBusy(ctx, 0, func() error {
		attempts++
		if attempts == 4 {
			cancel()
		}
		return busyError()
	})
	if !errors.Is(err, context.Canceled) || attempts != 4 {
		t.Fatalf("err = %v after %d attempts, want context.Canceled after 4", err, attempts)
	}
}

func TestAtMostEveryReportsOncePerInterval(t *testing.T) {
	calls := 0
	report := atMostEvery(20*time.Millisecond, func(error) { calls++ })
	report(busyError())
	report(busyError())
	if calls != 1 {
		t.Fatalf("report ran %d times in one interval, want 1", calls)
	}
	time.Sleep(30 * time.Millisecond)
	report(busyError())
	if calls != 2 {
		t.Fatalf("report ran %d times after the interval, want 2", calls)
	}
}

func TestRetryBusyStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	err := retryBusy(ctx, time.Second, func() error {
		attempts++
		cancel()
		return busyError()
	})
	if !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("err = %v after %d attempts, want context.Canceled after 1", err, attempts)
	}
}

func openAndClose(path string, opts ...OpenOption) error {
	hub, err := Open(context.Background(), path, opts...)
	if err != nil {
		return err
	}
	return hub.Close()
}

func outdatedDatabase(t *testing.T) string {
	t.Helper()
	current, err := SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open(ReaderDriverName, writerDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(context.Background(), db, releasedMigrations(t, current-1)); err != nil {
		t.Fatalf("build a database one migration behind: %v", err)
	}
	return path
}

func TestOpenWaitsForTheLockOnlyWhenAsked(t *testing.T) {
	path := outdatedDatabase(t)
	conn := holdWriteLock(t, path)

	var mu sync.Mutex
	reports := 0
	firstReport := make(chan struct{}, 2)
	waiting := make(chan error, 1)
	go func() {
		waiting <- openAndClose(path, WaitForLock(func(error) {
			mu.Lock()
			reports++
			mu.Unlock()
			firstReport <- struct{}{}
		}))
	}()
	bounded := make(chan error, 1)
	go func() {
		bounded <- openAndClose(path)
	}()
	var err error

	select {
	case err = <-bounded:
	case <-time.After(2 * busyTimeout):
		t.Fatal("a bounded open did not return while another connection held the write lock")
	}
	if !busyDatabase(err) || !strings.Contains(err.Error(), "stayed locked for 5s") {
		t.Fatalf("a bounded open returned %v; want the busy error with a hint after one busy timeout", err)
	}
	select {
	case <-firstReport:
	case <-time.After(2 * busyTimeout):
		t.Fatal("the waiting open did not report the held lock")
	}
	if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-waiting:
	case <-time.After(2 * busyTimeout):
		t.Fatal("the waiting open did not return after the lock was released")
	}
	if err != nil {
		t.Fatalf("waiting open returned %v; want the migration after the lock was released", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reports != 1 {
		t.Fatalf("waiting open reported the lock %d times, want 1", reports)
	}
}

func holdDatabaseExclusive(t *testing.T, path string) (release func()) {
	t.Helper()
	holder, err := sql.Open("sqlite3", dsn(path, url.Values{
		"_busy_timeout": []string{strconv.Itoa(busyTimeoutMs)},
		"_journal_mode": []string{"WAL"},
		"_locking_mode": []string{"EXCLUSIVE"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(context.Background())
	if err != nil {
		holder.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		holder.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
			conn.Close()
			holder.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func TestOpenReadOnlyNeedsNoWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	if err := openAndClose(path); err != nil {
		t.Fatal(err)
	}
	holdWriteLock(t, path)

	started := time.Now()
	readOnly, err := OpenReadOnly(path)
	if elapsed := time.Since(started); err != nil || elapsed >= busyTimeout {
		t.Fatalf("a read-only open returned %v after %v; want success while another connection holds the write lock", err, elapsed)
	}
	readOnly.Close()
}

func TestOpenReadOnlyNamesAHeldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	if err := openAndClose(path); err != nil {
		t.Fatal(err)
	}
	release := holdDatabaseExclusive(t, path)

	started := time.Now()
	_, err := OpenReadOnly(path)
	if elapsed := time.Since(started); elapsed > 2*busyTimeout {
		t.Fatalf("a read-only open waited %s under a held database; want at most two busy timeouts", elapsed)
	}
	if !busyDatabase(err) || !strings.Contains(err.Error(), "stayed locked for 5s") {
		t.Fatalf("a read-only open returned %v under a held database; want the busy error with a hint after one busy timeout", err)
	}

	release()
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("a read-only open after the release = %v", err)
	}
	readOnly.Close()
}

func TestFTSConsistencyThroughReader(t *testing.T) {
	hub, writer := openTestDB(t)
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id) VALUES('s','agent','d','n')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('f','d','agent','log')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text) VALUES(1,'s','f',0,'message','{}','hello world')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text) VALUES(2,'s','f',12,'message','{}',NULL)`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text) VALUES(3,'s','f',30,'message','{}','')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text) VALUES(4,'s','f',31,'message','{}','authentication refresh token')`,
	} {
		if _, err := writer.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()

	match := func(term string) int {
		var n int
		if err := readers.QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, term).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := match("hello"); n != 1 {
		t.Fatalf("MATCH hello = %d, want 1", n)
	}
	if n := match("authentication"); n != 1 {
		t.Fatalf("MATCH authentication = %d, want 1", n)
	}
	if n := match("token"); n != 1 {
		t.Fatalf("MATCH token = %d, want 1", n)
	}

	if _, err := writer.Exec(`DELETE FROM events WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if n := match("hello"); n != 0 {
		t.Fatalf("MATCH hello after delete = %d, want 0", n)
	}

	if _, err := writer.Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("FTS integrity-check failed: %v", err)
	}
	rows, err := readers.Query(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'hello OR world OR authentication OR refresh OR token' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var indexed []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		indexed = append(indexed, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(indexed, []int{4}) {
		t.Fatalf("indexed rowids = %v, want [4] (NULL and empty text are never indexed, id 1 deleted)", indexed)
	}
}

func TestOpenCreatesAUTF8Database(t *testing.T) {
	_, writer := openTestDB(t)
	var encoding string
	if err := writer.QueryRow(`PRAGMA encoding`).Scan(&encoding); err != nil || encoding != "UTF-8" {
		t.Fatalf("PRAGMA encoding = %q, %v; want UTF-8, the encoding that the memory budget of a statement assumes", encoding, err)
	}
}

func TestOpenAcceptsADatabaseInUTF16AndKeepsItsEncoding(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hub.db")
			db, err := sql.Open(writerDriverName, writerDSN(path))
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{`PRAGMA encoding = '` + encoding + `'`, `CREATE TABLE before_ohya(x TEXT)`} {
				if _, err := db.Exec(q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			hub, err := Open(context.Background(), path)
			if err != nil {
				t.Fatalf("Open on a database in %s: %v", encoding, err)
			}
			defer hub.Close()
			writer := hub.Writer()
			var got string
			if err := writer.QueryRow(`PRAGMA encoding`).Scan(&got); err != nil || got != encoding {
				t.Fatalf("PRAGMA encoding = %q, %v after Open; want %s", got, err, encoding)
			}
			want, err := SchemaVersion()
			if err != nil {
				t.Fatal(err)
			}
			var applied int
			if err := writer.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != want {
				t.Fatalf("Open applied %d migrations to the database in %s, %v; want all %d", applied, encoding, err, want)
			}
		})
	}
}
