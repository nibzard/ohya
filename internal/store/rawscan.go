package store

import (
	"context"
	"fmt"
)

const RawEventPageSize = 500

type RawEvent struct {
	ID        int64
	SessionID string
	RawJSON   string
}

func (d *DB) ScanRawEvents(ctx context.Context, visit func(RawEvent), progress func(lastID, maxID int64)) error {
	reader := d.readerPool()
	var maxID int64
	if err := reader.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM events`).Scan(&maxID); err != nil {
		return fmt.Errorf("store: scan raw events: %w", err)
	}
	lastID := int64(0)
	for {
		rows, err := reader.QueryContext(ctx,
			`SELECT id, session_id, raw_json FROM events WHERE id > ? AND id <= ? ORDER BY id LIMIT ?`,
			lastID, maxID, RawEventPageSize)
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
		if read < RawEventPageSize {
			return nil
		}
		progress(lastID, maxID)
	}
}
