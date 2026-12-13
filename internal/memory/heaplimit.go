package memory

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"

	sqlite3 "github.com/mattn/go-sqlite3"
)

var sqliteHeapLimit = 1 << 30

var (
	ErrHeapLimitUnavailable = errors.New("the SQLite heap limit of this process is not in effect: ohya needs the bundled SQLite with memory statistics")
	ErrSQLiteHeapLimit      = errors.New("query stopped: SQLite reached the 1 GiB heap limit of this process; a value, a JSON document, a full-text match, or a statement that runs at the same time grew past it. Narrow the query, for example with substr() or a shorter full-text pattern")
	ErrHighlightTooLarge    = errors.New("query stopped: highlight() did not finish on an event of more than 64 KiB; use snippet() or substr(text, 1, 4000) for long events")
)

func (e *Engine) confirmHeapLimit(ctx context.Context, sqliteConn *sqlite3.SQLiteConn, authorize func(int, string, string, string) int) error {
	if e.heapLimit.Load() {
		return nil
	}
	if err := confirmSQLiteHeapLimit(ctx, sqliteConn, authorize); err != nil {
		return err
	}
	e.heapLimit.Store(true)
	return nil
}

func confirmSQLiteHeapLimit(ctx context.Context, sqliteConn *sqlite3.SQLiteConn, authorize func(int, string, string, string) int) error {
	sqliteConn.RegisterAuthorizer(nil)
	rows, err := sqliteConn.QueryContext(ctx, fmt.Sprintf("PRAGMA hard_heap_limit = %d", sqliteHeapLimit), nil)
	sqliteConn.RegisterAuthorizer(authorize)
	if err != nil {
		return heapLimitFailure(ctx, err)
	}
	defer rows.Close()
	column := []driver.Value{nil}
	if err := rows.Next(column); err != nil {
		return heapLimitFailure(ctx, err)
	}
	limit, _ := column[0].(int64)
	if limit != int64(sqliteHeapLimit) {
		return fmt.Errorf("%w: SQLite reports %v bytes, want %d", ErrHeapLimitUnavailable, column[0], sqliteHeapLimit)
	}
	return nil
}

func heapLimitFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrHeapLimitUnavailable, err)
}
