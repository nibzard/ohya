package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type eventWriter struct {
	ensureSession *sql.Stmt
	findOriginal  *sql.Stmt
	addUsage      *sql.Stmt
	write         *sql.Stmt
	ensured       map[string]bool
}

const arrivalOriginalQuery = `SELECT id FROM events
 WHERE session_id = ? AND ordinal = ? AND raw_json = ? AND duplicate_of IS NULL`

func prepareEventWriter(ctx context.Context, tx *sql.Tx, findOriginal, writeEvent string) (*eventWriter, error) {
	w := &eventWriter{ensured: map[string]bool{}}
	stmts := []struct {
		dst   **sql.Stmt
		query string
	}{
		{&w.ensureSession, `INSERT INTO sessions (id, agent, device_id, native_id) VALUES (?, ?, ?, ?)
			 ON CONFLICT (id) DO NOTHING`},
		{&w.findOriginal, findOriginal},
		{&w.addUsage, `INSERT INTO session_token_usage
			   (session_id, message_id, input_tokens, cache_creation_input_tokens, cache_read_input_tokens, output_tokens)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT (session_id, message_id) DO NOTHING`},
		{&w.write, writeEvent},
	}
	for _, s := range stmts {
		stmt, err := tx.PrepareContext(ctx, s.query)
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("prepare statement: %w", err)
		}
		*s.dst = stmt
	}
	return w, nil
}

func (w *eventWriter) Close() {
	for _, stmt := range []*sql.Stmt{w.ensureSession, w.findOriginal, w.addUsage, w.write} {
		if stmt != nil {
			stmt.Close()
		}
	}
}

func (w *eventWriter) ensureSessionRow(ctx context.Context, sid, agent, deviceID, nativeID string) error {
	if w.ensured[sid] {
		return nil
	}
	if _, err := w.ensureSession.ExecContext(ctx, sid, agent, deviceID, nativeID); err != nil {
		return err
	}
	w.ensured[sid] = true
	return nil
}

func (w *eventWriter) originalOf(ctx context.Context, sid string, e *Event) (sql.NullInt64, error) {
	var id sql.NullInt64
	if !e.HasOrdinal {
		return id, nil
	}
	err := w.findOriginal.QueryRowContext(ctx, sid, e.Ordinal, e.RawJSON).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return id, nil
	}
	return id, err
}

func (w *eventWriter) insertUsage(ctx context.Context, sid string, e *Event) error {
	if !e.HasUsage || e.MessageID == "" {
		return nil
	}
	_, err := w.addUsage.ExecContext(ctx,
		sid, e.MessageID, e.Usage.InputTokens, e.Usage.CacheCreationInputTokens,
		e.Usage.CacheReadInputTokens, e.Usage.OutputTokens)
	return err
}
