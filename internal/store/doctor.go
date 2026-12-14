package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mattn/go-sqlite3"
)

var ErrNoSchemaMigrations = errors.New("store: no schema_migrations table; the database is not an ohya hub database")

var ErrFTSIndexInconsistent = errors.New("store: events_fts differs from the events table")

func (d *DB) AppliedSchemaVersion(ctx context.Context) (version int, found bool, err error) {
	var name string
	err = d.readers.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).
		Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, ErrNoSchemaMigrations
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read schema_migrations presence: %w", err)
	}
	var max sql.NullInt64
	if err := d.readers.QueryRowContext(ctx,
		`SELECT max(version) FROM schema_migrations`).Scan(&max); err != nil {
		return 0, false, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	if !max.Valid {
		return 0, false, nil
	}
	return int(max.Int64), true, nil
}

const parserVersionsQuery = `SELECT s.agent,
 min((SELECT min(e.parser_version) FROM events e WHERE e.source_id = s.id)) AS oldest,
 max((SELECT max(e.parser_version) FROM events e WHERE e.source_id = s.id)) AS newest
 FROM sources s
 GROUP BY s.agent
 HAVING newest IS NOT NULL`

type ParserVersionRange struct {
	Oldest int
	Newest int
}

func (d *DB) ParserVersionRanges(ctx context.Context) (map[string]ParserVersionRange, error) {
	rows, err := d.readers.QueryContext(ctx, parserVersionsQuery)
	if err != nil {
		return nil, fmt.Errorf("store: read parser versions: %w", err)
	}
	defer rows.Close()
	out := map[string]ParserVersionRange{}
	for rows.Next() {
		var agent string
		var versions ParserVersionRange
		if err := rows.Scan(&agent, &versions.Oldest, &versions.Newest); err != nil {
			return nil, fmt.Errorf("store: read parser versions: %w", err)
		}
		out[agent] = versions
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read parser versions: %w", err)
	}
	return out, nil
}

func (d *DB) ReadOnlySourceState(ctx context.Context, id string) (SourceState, error) {
	return sourceState(ctx, d.readers, id, "")
}

func (d *DB) FTSIndexConsistent(ctx context.Context) error {
	tmpDir, err := os.MkdirTemp("", "ohya-fts-check-*")
	if err != nil {
		return fmt.Errorf("store: create integrity snapshot dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	snapPath := filepath.Join(tmpDir, "check.db")
	snap, err := sql.Open(ReaderDriverName, dsn(snapPath, nil))
	if err != nil {
		return fmt.Errorf("store: open integrity snapshot: %w", err)
	}
	defer snap.Close()
	snap.SetMaxOpenConns(1)
	snap.SetMaxIdleConns(1)
	dst, err := snap.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: open integrity snapshot connection: %w", err)
	}
	defer dst.Close()
	readers := d.readers
	if readers == nil {
		readers, err = d.Reader()
		if err != nil {
			return err
		}
		defer readers.Close()
	}
	src, err := readers.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: open reader connection: %w", err)
	}
	defer src.Close()
	if err := dst.Raw(func(dstRaw any) error {
		return src.Raw(func(srcRaw any) error {
			dstConn, ok := dstRaw.(*sqlite3.SQLiteConn)
			if !ok {
				return fmt.Errorf("store: integrity snapshot destination is %T, want the bundled SQLite driver", dstRaw)
			}
			srcConn, ok := srcRaw.(*sqlite3.SQLiteConn)
			if !ok {
				return fmt.Errorf("store: integrity snapshot source is %T, want the bundled SQLite driver", srcRaw)
			}
			if err := copySnapshot(ctx, dstConn, srcConn, nil); err != nil {
				return fmt.Errorf("store: snapshot database: %w", err)
			}
			return nil
		})
	}); err != nil {
		return err
	}
	hasArchive, err := detectArchiveSchema(ctx, dst)
	if err != nil {
		return err
	}
	prepStmts := []string{
		`PRAGMA journal_mode = OFF`,
		`PRAGMA synchronous = OFF`,
		`DROP TRIGGER events_fts_delete`,
		`DROP TRIGGER IF EXISTS events_cjk_delete`,
		`DELETE FROM events WHERE text IS NULL OR length(text) = 0`,
	}
	if hasArchive {
		prepStmts = []string{
			`PRAGMA journal_mode = OFF`,
			`PRAGMA synchronous = OFF`,
			`DROP TRIGGER event_records_fts_delete`,
			`DROP TRIGGER IF EXISTS event_records_cjk_delete`,
			`DELETE FROM event_records WHERE (block_id IS NULL AND (text IS NULL OR length(text) = 0)) OR (block_id IS NOT NULL AND (archive_field(block_id, block_slot, 0) IS NULL OR length(archive_field(block_id, block_slot, 0)) = 0))`,
		}
	}
	for _, stmt := range prepStmts {
		if _, err := dst.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: prepare integrity snapshot: %q: %w", stmt, err)
		}
	}
	if err := ftsIntegrityCheck(ctx, dst, "events_fts"); err != nil {
		return err
	}
	var cjkIndex bool
	if err := dst.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'events_cjk_fts')`).
		Scan(&cjkIndex); err != nil {
		return fmt.Errorf("store: read integrity snapshot schema: %w", err)
	}
	if !cjkIndex {
		return nil
	}
	if err := ftsIntegrityCheck(ctx, dst, "events_cjk_fts"); err != nil {
		return err
	}
	return cjkRowsMatchEvents(ctx, dst)
}

func ftsIntegrityCheck(ctx context.Context, conn *sql.Conn, table string) error {
	if _, err := conn.ExecContext(ctx,
		fmt.Sprintf(`INSERT INTO %s(%s, rank) VALUES ('integrity-check', 1)`, table, table)); err != nil {
		var sqliteErr sqlite3.Error
		if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrCorrupt {
			return fmt.Errorf("%w: %w", ErrFTSIndexInconsistent, err)
		}
		return fmt.Errorf("store: %s integrity-check: %w", table, err)
	}
	return nil
}

func cjkRowsMatchEvents(ctx context.Context, conn *sql.Conn) error {
	const compareFailed = "store: compare event_cjk with events"
	var eventID int64
	err := conn.QueryRowContext(ctx,
		`SELECT e.id FROM events e
		  LEFT JOIN event_cjk c ON c.event_id = e.id
		 WHERE e.text IS NOT NULL AND length(e.text) > 0
		   AND COALESCE(c.bigrams, '') <> cjk_bigrams(e.text)
		 ORDER BY e.id LIMIT 1`).
		Scan(&eventID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("%s: %w", compareFailed, err)
	default:
		return fmt.Errorf("%w: event_cjk differs from the text of event %d", ErrFTSIndexInconsistent, eventID)
	}

	err = conn.QueryRowContext(ctx,
		`SELECT c.event_id FROM event_cjk c
		 WHERE NOT EXISTS (
		   SELECT 1 FROM events e
		    WHERE e.id = c.event_id AND e.text IS NOT NULL AND length(e.text) > 0
		      AND cjk_bigrams(e.text) <> '')
		 ORDER BY c.event_id LIMIT 1`).
		Scan(&eventID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", compareFailed, err)
	default:
		return fmt.Errorf("%w: event_cjk holds a row for event %d, which is absent or has no CJK run",
			ErrFTSIndexInconsistent, eventID)
	}
}
