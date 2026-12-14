package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type EventPayload struct {
	ID           int64
	SessionID    string
	SourceID     string
	SourceOffset int64
	Text         sql.NullString
	RawJSON      string
}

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
	eventPayloadByIDQuery  = `SELECT id, session_id, source_id, source_offset, text, raw_json FROM events WHERE id = ?`
	rawEventsPageQuery     = `SELECT id, session_id, raw_json FROM events WHERE id > ? AND id <= ? ORDER BY id LIMIT ?`
	eventPayloadsPageQuery = `SELECT id, session_id, source_id, source_offset, text, raw_json FROM events WHERE id > ? AND id <= ? ORDER BY id LIMIT ?`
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

func (r *payloadReader) findOriginal(ctx context.Context, sessionID string, ordinal int64, rawJSON string) (sql.NullInt64, error) {
	var rows *sql.Rows
	var err error
	if r.findOriginalStmt != nil {
		rows, err = r.findOriginalStmt.QueryContext(ctx, sessionID, ordinal)
	} else {
		rows, err = r.q.QueryContext(ctx, arrivalOriginalCandidatesQuery, sessionID, ordinal)
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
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

func (r *payloadReader) findOriginalBefore(ctx context.Context, sessionID string, ordinal int64, rawJSON, sourceID string, offset, eventID int64) (sql.NullInt64, error) {
	var rows *sql.Rows
	var err error
	if r.findOriginalBeforeStmt != nil {
		rows, err = r.findOriginalBeforeStmt.QueryContext(ctx, sessionID, ordinal, sourceID, offset, eventID)
	} else {
		rows, err = r.q.QueryContext(ctx, rederiveOriginalCandidatesQuery, sessionID, ordinal, sourceID, offset, eventID)
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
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
	var rows *sql.Rows
	var err error
	if r.rederivePageStmt != nil {
		rows, err = r.rederivePageStmt.QueryContext(ctx, sourceID, after, maxRows)
	} else {
		rows, err = r.q.QueryContext(ctx, rederivePageQuery, sourceID, after, maxRows)
	}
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

func (r *payloadReader) readEventPayload(ctx context.Context, id int64) (EventPayload, bool, error) {
	var p EventPayload
	err := r.q.QueryRowContext(ctx, eventPayloadByIDQuery, id).
		Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return EventPayload{}, false, nil
	}
	if err != nil {
		return EventPayload{}, false, fmt.Errorf("store: read event payload %d: %w", id, err)
	}
	return p, true, nil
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

func (r *payloadReader) scanEventPayloads(ctx context.Context, pageSize int, visit func(EventPayload) error) error {
	if pageSize <= 0 {
		pageSize = RawEventPageSize
	}
	var maxID int64
	if err := r.q.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM events`).Scan(&maxID); err != nil {
		return fmt.Errorf("store: scan event payloads: %w", err)
	}
	lastID := int64(0)
	for {
		rows, err := r.q.QueryContext(ctx, eventPayloadsPageQuery, lastID, maxID, pageSize)
		if err != nil {
			return fmt.Errorf("store: scan event payloads: %w", err)
		}
		read := 0
		for rows.Next() {
			var p EventPayload
			if err := rows.Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON); err != nil {
				rows.Close()
				return fmt.Errorf("store: read event payload row: %w", err)
			}
			read++
			lastID = p.ID
			if err := visit(p); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan event payloads: %w", err)
		}
		rows.Close()
		if read < pageSize {
			return nil
		}
	}
}

func (d *DB) ReadEventPayload(ctx context.Context, id int64) (EventPayload, bool, error) {
	return newPayloadReader(d.readerPool()).readEventPayload(ctx, id)
}

func (d *DB) ScanEventPayloads(ctx context.Context, visit func(EventPayload) error) error {
	return newPayloadReader(d.readerPool()).scanEventPayloads(ctx, RawEventPageSize, visit)
}
