package store

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

const archivePackReserve = 4*ArchiveMaxBlockBytes + archiveSpaceMarginBytes

func checkPackSpace(free uint64) error {
	if free < archivePackReserve {
		return fmt.Errorf("store: automatic packing needs %s free, only %s available", FormatBytes(int64(archivePackReserve)), FormatBytes(int64(free)))
	}
	return nil
}

func (d *DB) packBatch(ctx context.Context, through int64, batch int) (ArchivePackResult, error) {
	free, err := FreeBytes(filepath.Dir(d.path))
	if err != nil {
		return ArchivePackResult{}, err
	}
	if err := checkPackSpace(free); err != nil {
		return ArchivePackResult{}, err
	}
	return d.packThrough(ctx, ArchivePackOptions{MaxBlocks: batch}, through)
}

func (d *DB) MaintainArchive(ctx context.Context, report func(int, error)) {
	d.maintainArchive(ctx, report, 5*time.Minute, time.Second)
}

func (d *DB) maintainArchive(ctx context.Context, report func(int, error), interval, pause time.Duration) {
	if d.writer == nil || !d.ArchiveEnabled() {
		return
	}
	const batch = 16
	for ctx.Err() == nil {
		var live int64
		if err := d.readerPool().QueryRowContext(ctx, "SELECT count(*) FROM event_records INDEXED BY event_records_live WHERE block_id IS NULL").Scan(&live); err == nil {
			d.observer.Set("archive_live_events", float64(live))
		}
		var through int64
		err := d.readerPool().QueryRowContext(ctx, "SELECT next_id - 1 FROM event_ids").Scan(&through)
		if err != nil && ctx.Err() == nil {
			d.observer.Set("archive_paused", 1)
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
			res, packErr := d.packBatch(work, through, batch)
			cancel()
			total += res.EventsPacked
			if res.EventsPacked > 0 {
				d.observer.Add("archive_events_packed", uint64(res.EventsPacked))
				d.observer.Add("archive_input_bytes", uint64(res.UncompressedBytes))
				d.observer.Add("archive_output_bytes", uint64(res.CompressedBytes))
			}
			if ctx.Err() != nil {
				return
			}
			if packErr != nil {
				d.observer.Set("archive_paused", 1)
			} else {
				d.observer.Set("archive_paused", 0)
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
