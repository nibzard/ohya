package store

import (
	"context"
	"time"
)

func (d *DB) MaintainArchive(ctx context.Context, report func(int, error)) {
	d.maintainArchive(ctx, report, 5*time.Minute, time.Second)
}

func (d *DB) maintainArchive(ctx context.Context, report func(int, error), interval, pause time.Duration) {
	if d.writer == nil || !d.ArchiveEnabled() {
		return
	}
	const batch = 16
	for ctx.Err() == nil {
		var through int64
		err := d.readerPool().QueryRowContext(ctx, "SELECT next_id - 1 FROM event_ids").Scan(&through)
		if err != nil && ctx.Err() == nil {
			report(0, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		if err != nil || !d.PackingEnabled() {
			continue
		}
		total := 0
		for {
			work, cancel := context.WithTimeout(ctx, 15*time.Second)
			res, packErr := d.packThrough(work, ArchivePackOptions{MaxBlocks: batch}, through)
			cancel()
			total += res.EventsPacked
			if ctx.Err() != nil {
				return
			}
			if packErr != nil || res.BlocksPublished < batch {
				report(total, packErr)
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
	}
}
