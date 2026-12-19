package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

type ArchivePackOptions struct {
	TargetBlockBytes   int
	MaxRecordsPerBlock int
	MaxBlocks          int
	KeepTailEvents     int
}

func (o ArchivePackOptions) withDefaults() ArchivePackOptions {
	if o.TargetBlockBytes <= 0 {
		o.TargetBlockBytes = ArchiveDefaultTargetBlockBytes
	}
	if o.TargetBlockBytes > ArchiveMaxBlockBytes {
		o.TargetBlockBytes = ArchiveMaxBlockBytes
	}
	if o.MaxRecordsPerBlock <= 0 || o.MaxRecordsPerBlock > ArchiveMaxRecordsPerBlock {
		o.MaxRecordsPerBlock = ArchiveMaxRecordsPerBlock
	}
	if o.MaxBlocks <= 0 {
		o.MaxBlocks = 64
	}
	if o.KeepTailEvents < 0 {
		o.KeepTailEvents = 0
	}
	return o
}

type ArchivePackResult struct {
	BlocksPublished   int
	EventsPacked      int
	UncompressedBytes int64
	CompressedBytes   int64
	Discarded         int
	BlocksReclaimed   int
}

type packMember struct {
	id            int64
	sessionID     string
	sourceID      string
	sourceOffset  int64
	parserVersion int
	slot          ArchiveSlot
}

type packCandidate struct {
	sourceID  string
	sessionID string
	members   []packMember
	block     ArchiveBlock
}

func (d *DB) PackArchive(ctx context.Context, opts ArchivePackOptions) (ArchivePackResult, error) {
	res, err := d.packThrough(ctx, opts, math.MaxInt64)
	if err == nil && d.ArchiveEnabled() && d.PackingEnabled() {
		res.BlocksReclaimed, err = d.GCArchiveBlocks(ctx)
	}
	return res, err
}

func (d *DB) packThrough(ctx context.Context, opts ArchivePackOptions, through int64) (ArchivePackResult, error) {
	if d.writer == nil {
		return ArchivePackResult{}, fmt.Errorf("store: pack archive: database is read-only")
	}
	if !d.ArchiveEnabled() || !d.PackingEnabled() {
		return ArchivePackResult{}, nil
	}
	opts = opts.withDefaults()
	var res ArchivePackResult
	afterSource, afterSession, afterID := "", "", int64(0)
	maxAttempts := opts.MaxBlocks * 4
	for attempt := 0; attempt < maxAttempts && res.BlocksPublished < opts.MaxBlocks; attempt++ {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if !d.PackingEnabled() {
			break
		}
		cand, ok, err := d.selectPackCandidate(ctx, opts, through, afterSource, afterSession, afterID)
		if err != nil {
			return res, err
		}
		if !ok {
			break
		}
		last := cand.members[len(cand.members)-1]
		afterSource, afterSession, afterID = cand.sourceID, cand.sessionID, last.id
		if d.beforePackCommit != nil {
			d.beforePackCommit(cand)
		}
		published, err := d.commitPackCandidate(ctx, cand)
		if err != nil {
			return res, err
		}
		if published {
			res.BlocksPublished++
			res.EventsPacked += len(cand.members)
			res.UncompressedBytes += int64(cand.block.UncompressedBytes)
			res.CompressedBytes += int64(len(cand.block.Payload))
		} else {
			res.Discarded++
		}
	}
	return res, nil
}

func (d *DB) selectPackCandidate(ctx context.Context, opts ArchivePackOptions, through int64, afterSource, afterSession string, afterID int64) (packCandidate, bool, error) {
	reader := d.readerPool()
	for {
		var src, sess string
		err := reader.QueryRowContext(ctx,
			`SELECT source_id, session_id FROM event_records INDEXED BY event_records_live
			 WHERE block_id IS NULL
			   AND (source_id, session_id, id) > (?, ?, ?) AND id <= ?
			 ORDER BY source_id, session_id, id
			 LIMIT 1`,
			afterSource, afterSession, afterID, through,
		).Scan(&src, &sess)
		if errors.Is(err, sql.ErrNoRows) {
			return packCandidate{}, false, nil
		}
		if err != nil {
			return packCandidate{}, false, fmt.Errorf("store: select archive candidate group: %w", err)
		}
		minID := int64(0)
		if src == afterSource && sess == afterSession {
			minID = afterID
		}
		cutoffID := through
		if opts.KeepTailEvents > 0 {
			err := reader.QueryRowContext(ctx,
				`SELECT id FROM event_records INDEXED BY event_records_live
				 WHERE source_id = ? AND session_id = ? AND block_id IS NULL
				 ORDER BY id DESC LIMIT 1 OFFSET ?`,
				src, sess, opts.KeepTailEvents,
			).Scan(&cutoffID)
			if errors.Is(err, sql.ErrNoRows) {
				afterSource, afterSession, afterID = src, sess, math.MaxInt64
				continue
			}
			if err != nil {
				return packCandidate{}, false, fmt.Errorf("store: select archive tail cutoff: %w", err)
			}
		}
		if minID >= cutoffID {
			afterSource, afterSession, afterID = src, sess, math.MaxInt64
			continue
		}
		rows, err := reader.QueryContext(ctx,
			`SELECT id, session_id, source_id, source_offset, parser_version, text, raw_json, metadata
			 FROM event_records INDEXED BY event_records_live
			 WHERE source_id = ? AND session_id = ? AND block_id IS NULL
			   AND id > ? AND id <= ?
			 ORDER BY id
			 LIMIT ?`,
			src, sess, minID, cutoffID, opts.MaxRecordsPerBlock)
		if err != nil {
			return packCandidate{}, false, fmt.Errorf("store: read archive candidate rows: %w", err)
		}
		var members []packMember
		var slots []ArchiveSlot
		approxBytes := 0
		rowCount := 0
		var skippedID int64
		for rows.Next() {
			rowCount++
			var m packMember
			if err := rows.Scan(&m.id, &m.sessionID, &m.sourceID, &m.sourceOffset, &m.parserVersion, &m.slot.Text, &m.slot.RawJSON, &m.slot.Metadata); err != nil {
				rows.Close()
				return packCandidate{}, false, fmt.Errorf("store: scan archive candidate row: %w", err)
			}
			rowBytes := archiveSlotEncodedBytes(m.slot)
			if rowBytes > ArchiveMaxBlockBytes {
				skippedID = m.id
				continue
			}
			if len(members) > 0 && approxBytes+rowBytes > opts.TargetBlockBytes {
				break
			}
			members = append(members, m)
			slots = append(slots, m.slot)
			approxBytes += rowBytes
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return packCandidate{}, false, fmt.Errorf("store: read archive candidate rows: %w", err)
		}
		if len(members) == 0 {
			if rowCount == opts.MaxRecordsPerBlock && skippedID > 0 {
				afterSource, afterSession, afterID = src, sess, skippedID
			} else {
				afterSource, afterSession, afterID = src, sess, math.MaxInt64
			}
			continue
		}
		blk, err := EncodeArchiveBlock(slots)
		if err != nil {
			return packCandidate{}, false, err
		}
		return packCandidate{
			sourceID:  src,
			sessionID: sess,
			members:   members,
			block:     blk,
		}, true, nil
	}
}

func (d *DB) commitPackCandidate(ctx context.Context, cand packCandidate) (bool, error) {
	var committed bool
	err := d.retryWriteLock(ctx, func() error {
		committed = false
		if !d.PackingEnabled() {
			return nil
		}
		tx, err := d.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: commit archive block: begin: %w", err)
		}
		defer tx.Rollback()

		purged, err := readPurged(ctx, tx, cand.sourceID)
		if err != nil {
			return err
		}
		if purged.SourceID != "" {
			return nil
		}
		var sourceExists bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM sources WHERE id = ?)`, cand.sourceID).Scan(&sourceExists); err != nil {
			return fmt.Errorf("store: commit archive block: check source: %w", err)
		}
		if !sourceExists {
			return nil
		}

		checkStmt, err := tx.PrepareContext(ctx,
			`SELECT session_id, source_id, source_offset, parser_version, text, raw_json, metadata
			 FROM event_records WHERE id = ? AND block_id IS NULL`)
		if err != nil {
			return fmt.Errorf("store: commit archive block: prepare check: %w", err)
		}
		defer checkStmt.Close()

		for _, m := range cand.members {
			var sessID, srcID, rawJSON, metadata string
			var offset int64
			var parserVer int

			var text sql.NullString
			err := checkStmt.QueryRowContext(ctx, m.id).Scan(&sessID, &srcID, &offset, &parserVer, &text, &rawJSON, &metadata)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("store: commit archive block: recheck event %d: %w", m.id, err)
			}
			if sessID != m.sessionID ||
				srcID != m.sourceID ||
				offset != m.sourceOffset ||
				parserVer != m.parserVersion ||
				text != m.slot.Text ||
				rawJSON != m.slot.RawJSON ||
				metadata != m.slot.Metadata {
				return nil
			}
		}

		res, err := tx.ExecContext(ctx,
			`INSERT INTO event_blocks (format_version, source_id, record_count, uncompressed_bytes, sha256, payload)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			cand.block.FormatVersion, cand.sourceID, cand.block.RecordCount, cand.block.UncompressedBytes,
			cand.block.SHA256, cand.block.Payload)
		if err != nil {
			return fmt.Errorf("store: commit archive block: insert block: %w", err)
		}
		blockID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: commit archive block: block id: %w", err)
		}

		updateStmt, err := tx.PrepareContext(ctx,
			`UPDATE event_records
			 SET block_id = ?, block_slot = ?, text = NULL, raw_json = NULL, metadata = NULL
			 WHERE id = ?`)
		if err != nil {
			return fmt.Errorf("store: commit archive block: prepare update: %w", err)
		}
		defer updateStmt.Close()

		for slotIdx, m := range cand.members {
			if _, err := updateStmt.ExecContext(ctx, blockID, slotIdx, m.id); err != nil {
				return fmt.Errorf("store: commit archive block: update event %d: %w", m.id, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit archive block: commit: %w", err)
		}
		committed = true
		return nil
	})
	return committed, err
}

func (d *DB) GCArchiveBlocks(ctx context.Context) (int, error) {
	if d.writer == nil || !d.ArchiveEnabled() {
		return 0, nil
	}
	var deleted int64
	err := d.retryWriteLock(ctx, func() error {
		deleted = 0
		tx, err := d.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: gc archive blocks: begin: %w", err)
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx,
			`DELETE FROM event_blocks
			 WHERE NOT EXISTS (SELECT 1 FROM event_records r WHERE r.block_id = event_blocks.id)`)
		if err != nil {
			return fmt.Errorf("store: gc archive blocks: delete: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: gc archive blocks: rows affected: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: gc archive blocks: commit: %w", err)
		}
		deleted = n
		return nil
	})
	if err != nil {
		return 0, err
	}
	if deleted > 0 {
		invalidateArchiveCache()
	}
	return int(deleted), nil
}

func (d *DB) UnpackArchiveToLive(ctx context.Context) (unpacked int, blocksReclaimed int, err error) {
	if d.writer == nil {
		return 0, 0, fmt.Errorf("store: unpack archive: database is read-only")
	}
	d.SetPackingEnabled(false)
	if !d.ArchiveEnabled() {
		return 0, 0, nil
	}
	type unpackedRow struct {
		id       int64
		text     sql.NullString
		rawJSON  string
		metadata string
	}
	for {
		batchCount := 0
		err := d.retryWriteLock(ctx, func() error {
			batchCount = 0
			tx, err := d.writer.BeginTx(ctx, nil)
			if err != nil {
				return fmt.Errorf("store: unpack archive: begin: %w", err)
			}
			defer tx.Rollback()

			rows, err := tx.QueryContext(ctx,
				`SELECT id, text, raw_json, metadata
				 FROM events
				 WHERE id IN (SELECT id FROM event_records WHERE block_id IS NOT NULL ORDER BY id LIMIT ?)
				 ORDER BY id`,
				RawEventPageSize)
			if err != nil {
				return fmt.Errorf("store: unpack archive: read packed rows: %w", err)
			}
			var batch []unpackedRow
			for rows.Next() {
				var r unpackedRow
				if err := rows.Scan(&r.id, &r.text, &r.rawJSON, &r.metadata); err != nil {
					rows.Close()
					return fmt.Errorf("store: unpack archive: scan packed row: %w", err)
				}
				batch = append(batch, r)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return fmt.Errorf("store: unpack archive: read packed rows: %w", err)
			}
			if len(batch) == 0 {
				return nil
			}
			stmt, err := tx.PrepareContext(ctx,
				`UPDATE event_records
				 SET text = ?, raw_json = ?, metadata = ?, block_id = NULL, block_slot = NULL
				 WHERE id = ? AND block_id IS NOT NULL`)
			if err != nil {
				return fmt.Errorf("store: unpack archive: prepare update: %w", err)
			}
			defer stmt.Close()
			for _, r := range batch {
				if _, err := stmt.ExecContext(ctx, r.text, r.rawJSON, r.metadata, r.id); err != nil {
					return fmt.Errorf("store: unpack archive: update event %d: %w", r.id, err)
				}
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("store: unpack archive: commit: %w", err)
			}
			batchCount = len(batch)
			return nil
		})
		if err != nil {
			return unpacked, 0, err
		}
		if batchCount == 0 {
			break
		}
		unpacked += batchCount
	}
	reclaimed, err := d.GCArchiveBlocks(ctx)
	if err != nil {
		return unpacked, 0, err
	}
	invalidateArchiveCache()
	return unpacked, reclaimed, nil
}
