package store

import (
	"context"
	"database/sql"
	"errors"
)

const eventPayloadsQuery = `SELECT id, session_id, source_id, source_offset, text, raw_json FROM events`

type EventPayload struct {
	ID           int64
	SessionID    string
	SourceID     string
	SourceOffset int64
	Text         sql.NullString
	RawJSON      string
}

func (d *DB) ReadEventPayload(ctx context.Context, id int64) (EventPayload, bool, error) {
	var p EventPayload
	err := d.readerPool().QueryRowContext(ctx, eventPayloadsQuery+` WHERE id = ?`, id).
		Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return EventPayload{}, false, nil
	}
	return p, err == nil, err
}

func (d *DB) ScanEventPayloads(ctx context.Context, visit func(EventPayload) error) error {
	rows, err := d.readerPool().QueryContext(ctx, eventPayloadsQuery+` ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p EventPayload
		if err := rows.Scan(&p.ID, &p.SessionID, &p.SourceID, &p.SourceOffset, &p.Text, &p.RawJSON); err != nil {
			return err
		}
		if err := visit(p); err != nil {
			return err
		}
	}
	return rows.Err()
}
