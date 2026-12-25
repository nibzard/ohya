package store

import (
	"context"
	"database/sql"
	"fmt"
)

type queryRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const (
	sourceRawRangeQuery = `SELECT source_offset, raw_json FROM events
 WHERE source_id = ? AND source_offset >= ? AND source_offset < ?
 ORDER BY source_offset`
	arrivalOriginalCandidatesQuery = `SELECT id, raw_json FROM events
 WHERE session_id = ? AND ordinal = ? AND duplicate_of IS NULL
 ORDER BY id`
	rederiveOriginalCandidatesQuery = `SELECT id, raw_json FROM events
 WHERE session_id = ? AND ordinal = ? AND duplicate_of IS NULL
   AND (source_id, source_offset) <= (?, ?) AND id <> ?
 ORDER BY id`
	rederivePageQuery = `SELECT id, source_offset, session_id, text, duplicate_of, parser_version, raw_json FROM events
 WHERE source_id = ? AND source_offset > ? ORDER BY source_offset LIMIT ?`
	rawEventsPageQuery = `SELECT id, session_id, raw_json FROM events WHERE id > ? AND id <= ? ORDER BY id LIMIT ?`
)

type payloadReader struct {
	q                      queryRunner
	findOriginalStmt       *sql.Stmt
	findOriginalBeforeStmt *sql.Stmt
	rederivePageStmt       *sql.Stmt
}

func newPayloadReader(q queryRunner) *payloadReader {
	return &payloadReader{q: q}
}

func prepareArrivalPayloadReader(ctx context.Context, tx *sql.Tx) (*payloadReader, error) {
	stmt, err := tx.PrepareContext(ctx, arrivalOriginalCandidatesQuery)
	if err != nil {
		return nil, fmt.Errorf("prepare statement: %w", err)
	}
	return &payloadReader{q: tx, findOriginalStmt: stmt}, nil
}

func prepareRederivePayloadReader(ctx context.Context, tx *sql.Tx) (*payloadReader, error) {
	r := &payloadReader{q: tx}
	beforeStmt, err := tx.PrepareContext(ctx, rederiveOriginalCandidatesQuery)
	if err != nil {
		return nil, fmt.Errorf("prepare statement: %w", err)
	}
	r.findOriginalBeforeStmt = beforeStmt
	pageStmt, err := tx.PrepareContext(ctx, rederivePageQuery)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("prepare statement: %w", err)
	}
	r.rederivePageStmt = pageStmt
	return r, nil
}

func (r *payloadReader) Close() {
	for _, stmt := range []*sql.Stmt{r.findOriginalStmt, r.findOriginalBeforeStmt, r.rederivePageStmt} {
		if stmt != nil {
			stmt.Close()
		}
	}
}

func (r *payloadReader) scanSourceRawRange(ctx context.Context, sourceID string, startOffset, endOffset int64, visit func(offset int64, raw string) (bool, error)) error {
	rows, err := r.q.QueryContext(ctx, sourceRawRangeQuery, sourceID, startOffset, endOffset)
	if err != nil {
		return fmt.Errorf("store: ingest source %s: read stored records: %w", sourceID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var offset int64
		var raw string
		if err := rows.Scan(&offset, &raw); err != nil {
			return fmt.Errorf("store: ingest source %s: read stored record: %w", sourceID, err)
		}
		keep, err := visit(offset, raw)
		if err != nil {
			return err
		}
		if !keep {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: ingest source %s: read stored records: %w", sourceID, err)
	}
	return nil
}

func (r *payloadReader) query(ctx context.Context, stmt *sql.Stmt, query string, args ...any) (*sql.Rows, error) {
	if stmt != nil {
		return stmt.QueryContext(ctx, args...)
	}
	return r.q.QueryContext(ctx, query, args...)
}

func (r *payloadReader) findOriginal(ctx context.Context, sessionID string, ordinal int64, rawJSON string) (sql.NullInt64, error) {
	rows, err := r.query(ctx, r.findOriginalStmt, arrivalOriginalCandidatesQuery, sessionID, ordinal)
	if err != nil {
		return sql.NullInt64{}, err
	}
	return firstWithRaw(rows, rawJSON)
}

func (r *payloadReader) findOriginalBefore(ctx context.Context, sessionID string, ordinal int64, rawJSON, sourceID string, offset, eventID int64) (sql.NullInt64, error) {
	rows, err := r.query(ctx, r.findOriginalBeforeStmt, rederiveOriginalCandidatesQuery, sessionID, ordinal, sourceID, offset, eventID)
	if err != nil {
		return sql.NullInt64{}, err
	}
	return firstWithRaw(rows, rawJSON)
}

func firstWithRaw(rows *sql.Rows, rawJSON string) (sql.NullInt64, error) {
	defer rows.Close()
	for rows.Next() {
		var candidateID int64
		var candidateRaw string
		if err := rows.Scan(&candidateID, &candidateRaw); err != nil {
			return sql.NullInt64{}, err
		}
		if candidateRaw == rawJSON {
			return sql.NullInt64{Int64: candidateID, Valid: true}, nil
		}
	}
	return sql.NullInt64{}, rows.Err()
}

func (r *payloadReader) readRederivePage(ctx context.Context, sourceID string, after int64, maxRows, maxBytes int) ([]storedEvent, bool, error) {
	rows, err := r.query(ctx, r.rederivePageStmt, rederivePageQuery, sourceID, after, maxRows)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var page []storedEvent
	size := 0
	complete := true
	for rows.Next() {
		var e storedEvent
		if err := rows.Scan(&e.id, &e.offset, &e.session, &e.text, &e.duplicate, &e.version, &e.raw); err != nil {
			return nil, false, err
		}
		page = append(page, e)
		size += len(e.raw)
		if size >= maxBytes {
			complete = false
			break
		}
	}
	exhausted := complete && len(page) < maxRows
	return page, exhausted, rows.Err()
}

func (r *payloadReader) scanRawEvents(ctx context.Context, pageSize int, visit func(RawEvent), progress func(lastID, maxID int64)) error {
	if pageSize <= 0 {
		pageSize = RawEventPageSize
	}
	var maxID int64
	if err := r.q.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM events`).Scan(&maxID); err != nil {
		return fmt.Errorf("store: scan raw events: %w", err)
	}
	lastID := int64(0)
	for {
		rows, err := r.q.QueryContext(ctx, rawEventsPageQuery, lastID, maxID, pageSize)
		if err != nil {
			return fmt.Errorf("store: scan raw events: %w", err)
		}
		read := 0
		for rows.Next() {
			var e RawEvent
			if err := rows.Scan(&e.ID, &e.SessionID, &e.RawJSON); err != nil {
				rows.Close()
				return fmt.Errorf("store: read raw event row: %w", err)
			}
			read++
			lastID = e.ID
			visit(e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan raw events: %w", err)
		}
		rows.Close()
		if read < pageSize {
			return nil
		}
		if progress != nil {
			progress(lastID, maxID)
		}
	}
}
