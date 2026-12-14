package store

import (
	"context"
)

const RawEventPageSize = 500

type RawEvent struct {
	ID        int64
	SessionID string
	RawJSON   string
}

func (d *DB) ScanRawEvents(ctx context.Context, visit func(RawEvent), progress func(lastID, maxID int64)) error {
	return newPayloadReader(d.readerPool()).scanRawEvents(ctx, RawEventPageSize, visit, progress)
}
