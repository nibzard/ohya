package store

import (
	"context"
	"database/sql"
	"fmt"
)

var archiveSchemaPrepStatements = []string{
	`PRAGMA defer_foreign_keys = ON`,
	`CREATE TABLE event_blocks (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  format_version     INTEGER NOT NULL CHECK (format_version = 1),
  source_id          TEXT NOT NULL REFERENCES sources(id),
  record_count       INTEGER NOT NULL CHECK (record_count > 0),
  uncompressed_bytes INTEGER NOT NULL CHECK (uncompressed_bytes > 0),
  sha256             BLOB NOT NULL CHECK (length(sha256) = 32),
  payload            BLOB NOT NULL
) STRICT`,
	`CREATE INDEX event_blocks_source ON event_blocks(source_id)`,
	`CREATE TABLE event_records (
  id               INTEGER PRIMARY KEY,
  session_id       TEXT NOT NULL REFERENCES sessions(id),
  source_id        TEXT NOT NULL REFERENCES sources(id),
  source_offset    INTEGER NOT NULL CHECK (source_offset >= 0),
  time_ms          INTEGER,
  kind             TEXT NOT NULL,
  role             TEXT,
  tool_name        TEXT,
  text             TEXT,
  raw_json         TEXT,
  metadata         TEXT,
  ordinal          INTEGER,
  duplicate_of     INTEGER REFERENCES event_records(id),
  parser_version   INTEGER NOT NULL CHECK (parser_version >= 1),
  block_id         INTEGER REFERENCES event_blocks(id),
  block_slot       INTEGER CHECK (block_slot IS NULL OR block_slot >= 0),
  UNIQUE (source_id, source_offset),
  CHECK (
    (block_id IS NULL AND block_slot IS NULL AND raw_json IS NOT NULL AND metadata IS NOT NULL AND json_valid(metadata))
    OR
    (block_id IS NOT NULL AND block_slot IS NOT NULL AND text IS NULL AND raw_json IS NULL AND metadata IS NULL)
  )
) STRICT`,
}

var archiveSchemaFinishStatements = []string{
	`CREATE TABLE _archive_annotations (
  event_id      INTEGER NOT NULL,
  namespace     TEXT NOT NULL,
  key           TEXT NOT NULL,
  value         TEXT NOT NULL,
  writer_id     TEXT NOT NULL,
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL
) STRICT`,
	`INSERT INTO _archive_annotations (event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms)
SELECT event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms FROM event_annotations`,
	`DROP TABLE event_annotations`,
	`DROP VIEW IF EXISTS events_settled`,
	`DROP TRIGGER IF EXISTS events_fts_insert`,
	`DROP TRIGGER IF EXISTS events_fts_delete`,
	`DROP TRIGGER IF EXISTS events_cjk_insert`,
	`DROP TRIGGER IF EXISTS events_cjk_delete`,
	`DROP TRIGGER IF EXISTS events_id_insert`,
	`DROP TABLE events`,
	`CREATE INDEX events_session_time ON event_records(session_id, time_ms, id)`,
	`CREATE INDEX events_session_ordinal ON event_records(session_id, ordinal)
  WHERE ordinal IS NOT NULL AND duplicate_of IS NULL`,
	`CREATE INDEX events_source_parser_version ON event_records(source_id, parser_version)`,
	`CREATE INDEX events_duplicate_of ON event_records(duplicate_of)
  WHERE duplicate_of IS NOT NULL`,
	`CREATE INDEX event_records_block_id ON event_records(block_id)
  WHERE block_id IS NOT NULL`,
	`CREATE INDEX event_records_live ON event_records(source_id, session_id, id)
  WHERE block_id IS NULL`,
	`CREATE VIEW events AS
SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
       CASE WHEN block_id IS NULL THEN text ELSE archive_field(block_id, block_slot, 0) END AS text,
       CASE WHEN block_id IS NULL THEN raw_json ELSE archive_field(block_id, block_slot, 1) END AS raw_json,
       CASE WHEN block_id IS NULL THEN metadata ELSE archive_field(block_id, block_slot, 2) END AS metadata,
       ordinal, duplicate_of, parser_version
FROM event_records`,
	`CREATE VIEW events_settled AS
SELECT e.id, e.session_id, e.source_id, e.source_offset, e.time_ms, e.kind,
       e.role, e.tool_name, e.text, e.raw_json, e.metadata, e.ordinal,
       e.duplicate_of
FROM events e
JOIN sessions s ON s.id = e.session_id
WHERE (s.last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1`,
	`CREATE TABLE event_annotations (
  event_id      INTEGER NOT NULL REFERENCES event_records(id),
  namespace     TEXT NOT NULL CHECK (length(namespace) BETWEEN 1 AND 128),
  key           TEXT NOT NULL CHECK (length(key) BETWEEN 1 AND 128),
  value         TEXT NOT NULL CHECK (json_valid(value)),
  writer_id     TEXT NOT NULL CHECK (length(writer_id) > 0),
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL CHECK (updated_at_ms >= created_at_ms),
  PRIMARY KEY (event_id, namespace, key, writer_id)
) STRICT`,
	`CREATE INDEX event_annotations_namespace_key ON event_annotations(namespace, key)`,
	`CREATE INDEX event_annotations_writer ON event_annotations(writer_id)`,
	`INSERT INTO event_annotations (event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms)
SELECT event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms FROM _archive_annotations`,
	`DROP TABLE _archive_annotations`,
	`CREATE TRIGGER event_records_fts_insert AFTER INSERT ON event_records
WHEN NEW.block_id IS NULL AND NEW.text IS NOT NULL AND length(NEW.text) > 0
BEGIN
  INSERT INTO events_fts(rowid, text) VALUES (NEW.id, NEW.text);
END`,
	`CREATE TRIGGER event_records_fts_delete AFTER DELETE ON event_records
WHEN (CASE WHEN OLD.block_id IS NULL THEN OLD.text ELSE archive_field(OLD.block_id, OLD.block_slot, 0) END) IS NOT NULL
 AND length(CASE WHEN OLD.block_id IS NULL THEN OLD.text ELSE archive_field(OLD.block_id, OLD.block_slot, 0) END) > 0
BEGIN
  INSERT INTO events_fts(events_fts, rowid, text)
  VALUES ('delete', OLD.id, CASE WHEN OLD.block_id IS NULL THEN OLD.text ELSE archive_field(OLD.block_id, OLD.block_slot, 0) END);
END`,
	`CREATE TRIGGER event_records_cjk_insert AFTER INSERT ON event_records
WHEN NEW.block_id IS NULL AND NEW.text IS NOT NULL AND length(NEW.text) > 0
BEGIN
  INSERT INTO event_cjk(event_id, bigrams)
  SELECT NEW.id, b FROM (SELECT cjk_bigrams(NEW.text) AS b) WHERE b <> '';
END`,
	`CREATE TRIGGER event_records_cjk_delete AFTER DELETE ON event_records
BEGIN
  DELETE FROM event_cjk WHERE event_id = OLD.id;
END`,
	`CREATE TRIGGER event_records_id_insert AFTER INSERT ON event_records BEGIN
  UPDATE event_ids SET next_id = max(next_id, NEW.id + 1);
END`,
}

func convertToArchiveSchemaTx(ctx context.Context, tx *sql.Tx, copyRows bool) error {
	for _, stmt := range archiveSchemaPrepStatements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: enable archive schema: %w", err)
		}
	}
	if copyRows {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO event_records (id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, raw_json, metadata, ordinal, duplicate_of, parser_version)
			 SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, raw_json, metadata, ordinal, duplicate_of, parser_version
			 FROM events
			 ORDER BY id`); err != nil {
			return fmt.Errorf("store: copy events into event_records: %w", err)
		}
	}
	for _, stmt := range archiveSchemaFinishStatements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: finish archive schema: %w", err)
		}
	}
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("store: check foreign keys after archive schema conversion: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var tbl, parent string
		var rowid, fkid any
		_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
		return fmt.Errorf("store: archive schema foreign_key_check failed on table %s row %v -> %s", tbl, rowid, parent)
	}
	return rows.Err()
}

func convertEmptyDBToArchiveSchema(ctx context.Context, tx *sql.Tx) error {
	return convertToArchiveSchemaTx(ctx, tx, false)
}

func (d *DB) EnableArchiveStorage(ctx context.Context) error {
	if d.writer == nil {
		return fmt.Errorf("store: enable archive storage: database is read-only")
	}
	err := d.retryWriteLock(ctx, func() error {
		hasArchive, err := detectArchiveSchema(ctx, d.writer)
		if err != nil {
			return err
		}
		if hasArchive {
			d.archive.Store(true)
			invalidateArchiveCache()
			return nil
		}
		tx, err := d.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: enable archive storage: begin: %w", err)
		}
		defer tx.Rollback()
		hasArchive, err = detectArchiveSchema(ctx, tx)
		if err != nil {
			return err
		}
		if hasArchive {
			d.archive.Store(true)
			invalidateArchiveCache()
			return nil
		}
		if err := convertToArchiveSchemaTx(ctx, tx, true); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: enable archive storage: commit: %w", err)
		}
		d.archive.Store(true)
		invalidateArchiveCache()
		return nil
	})
	return err
}
