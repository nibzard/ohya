package store

import (
	"context"
	"fmt"
)

func (d *DB) RecordLocalIngestDevice(ctx context.Context, deviceID string) error {
	err := d.retryWriteLock(ctx, func() error {
		_, err := d.writer.ExecContext(ctx, `INSERT INTO local_ingest_devices (device_id) VALUES (?)
			ON CONFLICT(device_id) DO NOTHING`, deviceID)
		return err
	})
	if err != nil {
		return fmt.Errorf("store: record local ingest device: %w", err)
	}
	return nil
}

const deviceKnownQuery = `SELECT EXISTS (SELECT 1 FROM local_ingest_devices WHERE device_id = ?)
	    OR EXISTS (SELECT 1 FROM sources WHERE device_id = ?)
	    OR EXISTS (SELECT 1 FROM sessions WHERE device_id = ?)
	    OR EXISTS (SELECT 1 FROM purged_sources WHERE device_id = ?)
	    OR EXISTS (SELECT 1 FROM event_annotations WHERE writer_id = ?)`

func (d *DB) DeviceIDKnown(ctx context.Context, deviceID string) (bool, error) {
	var known bool
	err := d.readerPool().QueryRowContext(ctx, deviceKnownQuery,
		deviceID, deviceID, deviceID, deviceID, deviceID).Scan(&known)
	if err != nil {
		return false, fmt.Errorf("store: look up device ID: %w", err)
	}
	return known, nil
}

func (d *DB) LocalIngestDevices(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		return []string{}, nil
	}
	ids, err := queryStrings(ctx, d.readerPool(), `SELECT device_id FROM local_ingest_devices ORDER BY device_id LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list local ingest devices: %w", err)
	}
	return ids, nil
}
