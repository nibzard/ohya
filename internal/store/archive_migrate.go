package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

var ErrArchiveSpace = errors.New("store: insufficient free space for archive rebuild")

const archiveSpaceMarginBytes uint64 = 64 << 20

type ArchiveRebuildOptions struct {
	TargetBlockBytes   int
	MaxRecordsPerBlock int
	KeepTailEvents     int
	SpaceMarginBytes   uint64
	FreeBytesFn        func(string) (uint64, error)
	KeepBackupPath     string
}

type ArchiveSpaceReport struct {
	SourceBytes          int64
	SourceWALBytes       int64
	BackupBytes          int64
	DestinationBytes     int64
	PeakDestinationBytes int64
	EventsCopied         int
	EventsPacked         int
	BlocksCreated        int
	CompressionRatio     float64
}

type ArchiveEquivalenceReport struct {
	Events        int
	Sessions      int
	Sources       int
	Annotations   int
	PurgedSources int
	TokenUsage    int
	Workspaces    int
	LocalDevices  int
	NextEventID   int64
	EventsDigest  string
}

func (o ArchiveRebuildOptions) packOptions() ArchivePackOptions {
	return ArchivePackOptions{
		TargetBlockBytes:   o.TargetBlockBytes,
		MaxRecordsPerBlock: o.MaxRecordsPerBlock,
		MaxBlocks:          math.MaxInt,
		KeepTailEvents:     o.KeepTailEvents,
	}.withDefaults()
}

var archiveSupportTables = []string{
	"sessions",
	"sources",
	"workspaces",
	"purged_sources",
	"local_ingest_devices",
	"session_token_usage",
	"event_ids",
	"event_annotations",
}

func verifyKnownUserTables(ctx context.Context, q queryRunner) error {
	rows, err := q.QueryContext(ctx,
		`SELECT name FROM sqlite_master
		 WHERE type = 'table'
		   AND name NOT LIKE 'sqlite_%'
		   AND name <> 'schema_migrations'
		   AND name NOT LIKE 'events_fts%'
		   AND name NOT LIKE 'events_cjk_fts%'
		   AND name <> 'event_cjk'
		   AND name NOT IN ('events', 'event_records', 'event_blocks')
		 ORDER BY name`)
	if err != nil {
		return fmt.Errorf("store: inspect user tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("store: scan user table name: %w", err)
		}
		if !slices.Contains(archiveSupportTables, name) {
			return fmt.Errorf("store: unsupported table %q for archive migration", name)
		}
	}
	return rows.Err()
}

func sourceFileSizes(path string) (mainBytes, walBytes int64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, fmt.Errorf("store: stat source %s: %w", path, err)
	}
	mainBytes = info.Size()
	for _, suffix := range []string{"-wal", "-shm"} {
		sinfo, serr := os.Stat(path + suffix)
		if serr != nil {
			if os.IsNotExist(serr) {
				continue
			}
			return 0, 0, fmt.Errorf("store: stat source %s%s: %w", path, suffix, serr)
		}
		walBytes += sinfo.Size()
	}
	return mainBytes, walBytes, nil
}

func checkDestinationSpace(dstPath string, need uint64, freeFn func(string) (uint64, error)) error {
	if freeFn == nil {
		freeFn = FreeBytes
	}
	dir := filepath.Dir(dstPath)
	free, err := freeFn(dir)
	if err != nil {
		return fmt.Errorf("store: measure free space in %s: %w", dir, err)
	}
	if free < need {
		return fmt.Errorf("%w: destination %s needs %s, only %s free",
			ErrArchiveSpace, dir, FormatBytes(int64(need)), FormatBytes(int64(free)))
	}
	return nil
}

func sameDevice(pathA, pathB string) bool {
	if pathA == pathB {
		return true
	}
	var stA, stB syscall.Stat_t
	if err := syscall.Stat(existingParent(pathA), &stA); err != nil {
		return false
	}
	if err := syscall.Stat(existingParent(pathB), &stB); err != nil {
		return false
	}
	return stA.Dev == stB.Dev
}

func existingParent(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

func copyQueryRows(ctx context.Context, srcTx, dstTx *sql.Tx, selectSQL, insertSQL string, cols int) error {
	rows, err := srcTx.QueryContext(ctx, selectSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	stmt, err := dstTx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	vals := make([]any, cols)
	ptrs := make([]any, cols)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return err
		}
	}
	return rows.Err()
}

func copySupportTablesTx(ctx context.Context, srcTx, dstTx *sql.Tx) error {
	steps := []struct {
		name      string
		selectSQL string
		insertSQL string
		cols      int
	}{
		{
			name: "sessions",
			selectSQL: `SELECT id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
			                   started_at_ms, last_event_at_ms, event_count, metadata
			            FROM sessions ORDER BY id`,
			insertSQL: `INSERT INTO sessions
			            (id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
			             started_at_ms, last_event_at_ms, event_count, metadata)
			            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			cols: 13,
		},
		{
			name: "sources",
			selectSQL: `SELECT id, device_id, agent, path, cursor_bytes, updated_at_ms, first_native_id, workspace_path
			            FROM sources ORDER BY id`,
			insertSQL: `INSERT INTO sources
			            (id, device_id, agent, path, cursor_bytes, updated_at_ms, first_native_id, workspace_path)
			            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			cols: 8,
		},
		{
			name:      "workspaces",
			selectSQL: `SELECT device_id, path, repo, observed_at_ms FROM workspaces ORDER BY device_id, path`,
			insertSQL: `INSERT INTO workspaces (device_id, path, repo, observed_at_ms) VALUES (?, ?, ?, ?)`,
			cols:      4,
		},
		{
			name: "purged_sources",
			selectSQL: `SELECT source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id,
			                   scope, purged_at_ms, workspace_path
			            FROM purged_sources ORDER BY source_id`,
			insertSQL: `INSERT INTO purged_sources
			            (source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id,
			             scope, purged_at_ms, workspace_path)
			            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			cols: 10,
		},
		{
			name:      "local_ingest_devices",
			selectSQL: `SELECT device_id FROM local_ingest_devices ORDER BY device_id`,
			insertSQL: `INSERT INTO local_ingest_devices (device_id) VALUES (?)`,
			cols:      1,
		},
		{
			name: "session_token_usage",
			selectSQL: `SELECT session_id, message_id, input_tokens, cache_creation_input_tokens,
			                   cache_read_input_tokens, output_tokens
			            FROM session_token_usage ORDER BY session_id, message_id`,
			insertSQL: `INSERT INTO session_token_usage
			            (session_id, message_id, input_tokens, cache_creation_input_tokens,
			             cache_read_input_tokens, output_tokens)
			            VALUES (?, ?, ?, ?, ?, ?)`,
			cols: 6,
		},
	}
	for _, s := range steps {
		if err := copyQueryRows(ctx, srcTx, dstTx, s.selectSQL, s.insertSQL, s.cols); err != nil {
			return fmt.Errorf("store: copy table %s: %w", s.name, err)
		}
	}
	return nil
}

func copyEventAnnotationsTx(ctx context.Context, srcTx, dstTx *sql.Tx) error {
	return copyQueryRows(ctx, srcTx, dstTx,
		`SELECT event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms
		 FROM event_annotations ORDER BY event_id, namespace, key, writer_id`,
		`INSERT INTO event_annotations
		 (event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		7)
}

func syncEventIDsTx(ctx context.Context, srcTx, dstTx *sql.Tx) error {
	var nextID int64
	if err := srcTx.QueryRowContext(ctx, `SELECT next_id FROM event_ids`).Scan(&nextID); err != nil {
		return fmt.Errorf("store: read source event_ids: %w", err)
	}
	if _, err := dstTx.ExecContext(ctx, `UPDATE event_ids SET next_id = ?`, nextID); err != nil {
		return fmt.Errorf("store: update destination event_ids: %w", err)
	}
	return nil
}

func checkForeignKeysTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("store: check foreign keys: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var tbl, parent string
		var rowid, fkid any
		_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
		return fmt.Errorf("store: foreign_key_check failed on table %s row %v -> %s", tbl, rowid, parent)
	}
	return rows.Err()
}

func checkIntegrityAndFK(ctx context.Context, db *sql.DB) error {
	var integrity string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return fmt.Errorf("store: integrity_check: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("store: integrity_check = %q, want ok", integrity)
	}
	rows, err := db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("store: foreign_key_check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var tbl, parent string
		var rowid, fkid any
		_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
		return fmt.Errorf("store: foreign_key_check failed on table %s row %v -> %s", tbl, rowid, parent)
	}
	return rows.Err()
}

func digestTable(ctx context.Context, q queryRunner, query string, cols int) (int, string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	h := sha256.New()
	vals := make([]any, cols)
	ptrs := make([]any, cols)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var lenBuf, valBuf [8]byte
	writeField := func(tag byte, data []byte) {
		_, _ = h.Write([]byte{tag})
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(data)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(data)
	}
	count := 0
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, "", err
		}
		count++
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				_, _ = h.Write([]byte{0})
			case int64:
				binary.LittleEndian.PutUint64(valBuf[:], uint64(x))
				writeField(1, valBuf[:])
			case float64:
				binary.LittleEndian.PutUint64(valBuf[:], math.Float64bits(x))
				writeField(2, valBuf[:])
			case bool:
				if x {
					writeField(3, []byte{1})
				} else {
					writeField(3, []byte{0})
				}
			case []byte:
				writeField(4, x)
			case string:
				writeField(5, []byte(x))
			default:
				writeField(6, []byte(fmt.Sprint(x)))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}

func VerifyArchiveEquivalence(ctx context.Context, a, b *DB) (ArchiveEquivalenceReport, error) {
	aTx, err := a.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ArchiveEquivalenceReport{}, fmt.Errorf("store: begin source equivalence read: %w", err)
	}
	defer aTx.Rollback()
	bTx, err := b.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ArchiveEquivalenceReport{}, fmt.Errorf("store: begin target equivalence read: %w", err)
	}
	defer bTx.Rollback()

	if err := verifyKnownUserTables(ctx, aTx); err != nil {
		return ArchiveEquivalenceReport{}, err
	}
	if err := verifyKnownUserTables(ctx, bTx); err != nil {
		return ArchiveEquivalenceReport{}, err
	}

	var report ArchiveEquivalenceReport
	tables := []struct {
		name  string
		query string
		cols  int
		dst   *int
		dig   *string
	}{
		{
			name: "events",
			query: `SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
			               text, raw_json, metadata, ordinal, duplicate_of, parser_version
			        FROM events ORDER BY id`,
			cols: 14,
			dst:  &report.Events,
			dig:  &report.EventsDigest,
		},
		{
			name: "sessions",
			query: `SELECT id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
			               started_at_ms, last_event_at_ms, event_count, metadata
			        FROM sessions ORDER BY id`,
			cols: 13,
			dst:  &report.Sessions,
		},
		{
			name: "sources",
			query: `SELECT id, device_id, agent, path, cursor_bytes, updated_at_ms, first_native_id, workspace_path
			        FROM sources ORDER BY id`,
			cols: 8,
			dst:  &report.Sources,
		},
		{
			name: "event_annotations",
			query: `SELECT event_id, namespace, key, value, writer_id, created_at_ms, updated_at_ms
			        FROM event_annotations ORDER BY event_id, namespace, key, writer_id`,
			cols: 7,
			dst:  &report.Annotations,
		},
		{
			name: "purged_sources",
			query: `SELECT source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id,
			               scope, purged_at_ms, workspace_path
			        FROM purged_sources ORDER BY source_id`,
			cols: 10,
			dst:  &report.PurgedSources,
		},
		{
			name: "session_token_usage",
			query: `SELECT session_id, message_id, input_tokens, cache_creation_input_tokens,
			               cache_read_input_tokens, output_tokens
			        FROM session_token_usage ORDER BY session_id, message_id`,
			cols: 6,
			dst:  &report.TokenUsage,
		},
		{
			name:  "workspaces",
			query: `SELECT device_id, path, repo, observed_at_ms FROM workspaces ORDER BY device_id, path`,
			cols:  4,
			dst:   &report.Workspaces,
		},
		{
			name:  "local_ingest_devices",
			query: `SELECT device_id FROM local_ingest_devices ORDER BY device_id`,
			cols:  1,
			dst:   &report.LocalDevices,
		},
	}

	for _, tbl := range tables {
		cntA, digA, err := digestTable(ctx, aTx, tbl.query, tbl.cols)
		if err != nil {
			return ArchiveEquivalenceReport{}, fmt.Errorf("store: digest source %s: %w", tbl.name, err)
		}
		cntB, digB, err := digestTable(ctx, bTx, tbl.query, tbl.cols)
		if err != nil {
			return ArchiveEquivalenceReport{}, fmt.Errorf("store: digest target %s: %w", tbl.name, err)
		}
		if cntA != cntB {
			return ArchiveEquivalenceReport{}, fmt.Errorf("store: equivalence mismatch on %s: count %d vs %d", tbl.name, cntA, cntB)
		}
		if digA != digB {
			return ArchiveEquivalenceReport{}, fmt.Errorf("store: equivalence mismatch on %s: digest %s vs %s", tbl.name, digA, digB)
		}
		*tbl.dst = cntA
		if tbl.dig != nil {
			*tbl.dig = digA
		}
	}

	var nextA, nextB int64
	if err := aTx.QueryRowContext(ctx, `SELECT next_id FROM event_ids`).Scan(&nextA); err != nil {
		return ArchiveEquivalenceReport{}, fmt.Errorf("store: read source event_ids: %w", err)
	}
	if err := bTx.QueryRowContext(ctx, `SELECT next_id FROM event_ids`).Scan(&nextB); err != nil {
		return ArchiveEquivalenceReport{}, fmt.Errorf("store: read target event_ids: %w", err)
	}
	if nextA != nextB {
		return ArchiveEquivalenceReport{}, fmt.Errorf("store: equivalence mismatch on event_ids: %d vs %d", nextA, nextB)
	}
	report.NextEventID = nextA

	_ = aTx.Rollback()
	_ = bTx.Rollback()

	if err := checkIntegrityAndFK(ctx, b.readerPool()); err != nil {
		return ArchiveEquivalenceReport{}, err
	}
	if err := b.FTSIndexConsistent(ctx); err != nil {
		return ArchiveEquivalenceReport{}, err
	}
	return report, nil
}

type rebuildEventRow struct {
	id            int64
	sessionID     string
	sourceID      string
	sourceOffset  int64
	timeMS        sql.NullInt64
	kind          string
	role          sql.NullString
	toolName      sql.NullString
	text          sql.NullString
	rawJSON       string
	metadata      string
	ordinal       sql.NullInt64
	duplicateOf   sql.NullInt64
	parserVersion int
}

func removeStageArtifacts(stagePath string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(stagePath + suffix)
	}
}

func finishStagedFile(stagePath, dstAbs string) (int64, error) {
	if err := os.Rename(stagePath, dstAbs); err != nil {
		return 0, fmt.Errorf("store: publish rebuilt database %s: %w", dstAbs, err)
	}
	dir, err := os.Open(filepath.Dir(dstAbs))
	if err != nil {
		return 0, fmt.Errorf("store: open destination dir: %w", err)
	}
	if err := dir.Sync(); err != nil {
		_ = dir.Close()
		return 0, fmt.Errorf("store: sync destination dir: %w", err)
	}
	if err := dir.Close(); err != nil {
		return 0, err
	}
	info, err := os.Stat(dstAbs)
	if err != nil {
		return 0, fmt.Errorf("store: stat published database %s: %w", dstAbs, err)
	}
	return info.Size(), nil
}

func CompactRebuildArchive(ctx context.Context, sourcePath, dstPath string, opts ArchiveRebuildOptions) (ArchiveSpaceReport, error) {
	srcAbs, err := filepath.Abs(sourcePath)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: resolve source %s: %w", sourcePath, err)
	}
	dstAbs, err := filepath.Abs(dstPath)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: resolve destination %s: %w", dstPath, err)
	}
	if srcAbs == dstAbs {
		return ArchiveSpaceReport{}, fmt.Errorf("store: rebuild destination %s must differ from source", dstAbs)
	}
	if _, err := os.Stat(dstAbs); err == nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: rebuild destination %s already exists", dstAbs)
	} else if !os.IsNotExist(err) {
		return ArchiveSpaceReport{}, fmt.Errorf("store: stat destination %s: %w", dstAbs, err)
	}

	srcMain, srcWAL, err := sourceFileSizes(srcAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	report := ArchiveSpaceReport{SourceBytes: srcMain, SourceWALBytes: srcWAL}

	margin := opts.SpaceMarginBytes
	if margin == 0 {
		margin = archiveSpaceMarginBytes
	}
	baseNeed := uint64(srcMain+srcWAL) + margin
	dstNeed := baseNeed
	if opts.KeepBackupPath != "" {
		backupAbs, err := filepath.Abs(opts.KeepBackupPath)
		if err != nil {
			return ArchiveSpaceReport{}, fmt.Errorf("store: resolve backup %s: %w", opts.KeepBackupPath, err)
		}
		if err := checkDestinationSpace(backupAbs, baseNeed, opts.FreeBytesFn); err != nil {
			return ArchiveSpaceReport{}, err
		}
		if sameDevice(backupAbs, dstAbs) {
			dstNeed += uint64(srcMain + srcWAL)
		}
	}
	if err := checkDestinationSpace(dstAbs, dstNeed, opts.FreeBytesFn); err != nil {
		return ArchiveSpaceReport{}, err
	}

	if opts.KeepBackupPath != "" {
		if err := Backup(ctx, srcAbs, opts.KeepBackupPath, nil); err != nil {
			return ArchiveSpaceReport{}, err
		}
		bInfo, err := os.Stat(opts.KeepBackupPath)
		if err != nil {
			return ArchiveSpaceReport{}, fmt.Errorf("store: stat backup %s: %w", opts.KeepBackupPath, err)
		}
		report.BackupBytes = bInfo.Size()
	}

	src, err := OpenReadOnly(srcAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	defer src.Close()

	wantVer, err := SchemaVersion()
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	gotVer, _, err := src.AppliedSchemaVersion(ctx)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	if gotVer != wantVer {
		return ArchiveSpaceReport{}, fmt.Errorf("store: source schema version %d differs from build %d", gotVer, wantVer)
	}

	stagePath := dstAbs + ".tmp"
	if _, err := os.Stat(stagePath); err == nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: staging path %s already exists", stagePath)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			removeStageArtifacts(stagePath)
		}
	}()

	stageDB, err := Open(ctx, stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	closeStage := true
	defer func() {
		if closeStage {
			_ = stageDB.Close()
		}
	}()

	srcTx, err := src.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: begin archive rebuild read: %w", err)
	}
	defer srcTx.Rollback()

	if err := verifyKnownUserTables(ctx, srcTx); err != nil {
		return ArchiveSpaceReport{}, err
	}

	dstTx, err := stageDB.writer.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: begin archive rebuild write: %w", err)
	}
	defer dstTx.Rollback()

	if err := convertEmptyDBToArchiveSchema(ctx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := copySupportTablesTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}

	insBlockStmt, err := dstTx.PrepareContext(ctx,
		`INSERT INTO event_blocks (format_version, source_id, record_count, uncompressed_bytes, sha256, payload)
		 VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: prepare block insert: %w", err)
	}
	defer insBlockStmt.Close()

	insPackedStmt, err := dstTx.PrepareContext(ctx,
		`INSERT INTO event_records
		 (id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
		  text, raw_json, metadata, ordinal, duplicate_of, parser_version, block_id, block_slot)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, ?, ?, ?, ?, ?)`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: prepare packed event insert: %w", err)
	}
	defer insPackedStmt.Close()

	insLiveStmt, err := dstTx.PrepareContext(ctx,
		`INSERT INTO event_records
		 (id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
		  text, raw_json, metadata, ordinal, duplicate_of, parser_version, block_id, block_slot)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL)`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: prepare live event insert: %w", err)
	}
	defer insLiveStmt.Close()

	packOpts := opts.packOptions()
	flushGroup := func(rows []rebuildEventRow) error {
		if len(rows) == 0 {
			return nil
		}
		packCount := len(rows)
		if packOpts.KeepTailEvents > 0 {
			if packCount <= packOpts.KeepTailEvents {
				packCount = 0
			} else {
				packCount -= packOpts.KeepTailEvents
			}
		}
		i := 0
		for i < packCount {
			var chunk []rebuildEventRow
			var slots []ArchiveSlot
			approx := 0
			for i < packCount && len(chunk) < packOpts.MaxRecordsPerBlock {
				r := rows[i]
				rowBytes := len(r.rawJSON) + len(r.metadata)
				if r.text.Valid {
					rowBytes += len(r.text.String)
				}
				if len(chunk) > 0 && approx+rowBytes > packOpts.TargetBlockBytes {
					break
				}
				chunk = append(chunk, r)
				slots = append(slots, ArchiveSlot{RawJSON: r.rawJSON, Text: r.text, Metadata: r.metadata})
				approx += rowBytes
				i++
			}
			blk, err := EncodeArchiveBlock(slots)
			if err != nil {
				return err
			}
			res, err := insBlockStmt.ExecContext(ctx,
				blk.FormatVersion, chunk[0].sourceID, blk.RecordCount, blk.UncompressedBytes, blk.SHA256, blk.Payload)
			if err != nil {
				return fmt.Errorf("store: insert archive block: %w", err)
			}
			blockID, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("store: archive block id: %w", err)
			}
			report.BlocksCreated++
			for slotIdx, r := range chunk {
				if _, err := insPackedStmt.ExecContext(ctx,
					r.id, r.sessionID, r.sourceID, r.sourceOffset, r.timeMS, r.kind, r.role, r.toolName,
					r.ordinal, r.duplicateOf, r.parserVersion, blockID, slotIdx); err != nil {
					return fmt.Errorf("store: insert packed event %d: %w", r.id, err)
				}
				report.EventsPacked++
			}
		}
		for ; i < len(rows); i++ {
			r := rows[i]
			if _, err := insLiveStmt.ExecContext(ctx,
				r.id, r.sessionID, r.sourceID, r.sourceOffset, r.timeMS, r.kind, r.role, r.toolName,
				r.text, r.rawJSON, r.metadata, r.ordinal, r.duplicateOf, r.parserVersion); err != nil {
				return fmt.Errorf("store: insert live tail event %d: %w", r.id, err)
			}
		}
		return nil
	}

	evRows, err := srcTx.QueryContext(ctx,
		`SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
		        text, raw_json, metadata, ordinal, duplicate_of, parser_version
		 FROM events
		 ORDER BY source_id, session_id, id`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: stream source events: %w", err)
	}
	var group []rebuildEventRow
	curSrc, curSess := "", ""
	for evRows.Next() {
		var r rebuildEventRow
		if err := evRows.Scan(
			&r.id, &r.sessionID, &r.sourceID, &r.sourceOffset, &r.timeMS, &r.kind, &r.role, &r.toolName,
			&r.text, &r.rawJSON, &r.metadata, &r.ordinal, &r.duplicateOf, &r.parserVersion,
		); err != nil {
			evRows.Close()
			return ArchiveSpaceReport{}, fmt.Errorf("store: scan source event: %w", err)
		}
		report.EventsCopied++
		if len(group) > 0 && (r.sourceID != curSrc || r.sessionID != curSess) {
			if err := flushGroup(group); err != nil {
				evRows.Close()
				return ArchiveSpaceReport{}, err
			}
			group = group[:0]
		}
		curSrc, curSess = r.sourceID, r.sessionID
		group = append(group, r)
	}
	if err := evRows.Err(); err != nil {
		evRows.Close()
		return ArchiveSpaceReport{}, fmt.Errorf("store: stream source events: %w", err)
	}
	evRows.Close()
	if err := flushGroup(group); err != nil {
		return ArchiveSpaceReport{}, err
	}

	if err := copyEventAnnotationsTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	for _, stmt := range []string{
		`INSERT INTO events_fts(events_fts) VALUES ('delete-all')`,
		`INSERT INTO events_fts(rowid, text) SELECT id, text FROM events WHERE text IS NOT NULL AND length(text) > 0`,
		`INSERT INTO events_fts(events_fts) VALUES ('optimize')`,
		`DELETE FROM event_cjk`,
		`INSERT INTO event_cjk(event_id, bigrams) SELECT id, b FROM (SELECT id, cjk_bigrams(text) AS b FROM events WHERE text IS NOT NULL AND length(text) > 0) WHERE b <> ''`,
	} {
		if _, err := dstTx.ExecContext(ctx, stmt); err != nil {
			return ArchiveSpaceReport{}, fmt.Errorf("store: rebuild search index: %w", err)
		}
	}
	if err := syncEventIDsTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := checkForeignKeysTx(ctx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := dstTx.Commit(); err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: commit rebuilt archive: %w", err)
	}
	stageDB.archive.Store(true)
	invalidateArchiveCache()
	_ = srcTx.Rollback()

	peak1, err := DatabaseBytes(stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	if _, err := stageDB.writer.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: checkpoint rebuilt archive: %w", err)
	}
	peak2, err := DatabaseBytes(stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	report.PeakDestinationBytes = max(peak1, peak2)

	if _, err := VerifyArchiveEquivalence(ctx, src, stageDB); err != nil {
		return ArchiveSpaceReport{}, err
	}

	closeStage = false
	if err := stageDB.Close(); err != nil {
		return ArchiveSpaceReport{}, err
	}
	dstSize, err := finishStagedFile(stagePath, dstAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	cleanupStage = false
	report.DestinationBytes = dstSize
	if dstSize > 0 {
		report.CompressionRatio = float64(srcMain+srcWAL) / float64(dstSize)
	}
	return report, nil
}

func ExportUnpackedArchive(ctx context.Context, sourcePath, dstPath string, opts ArchiveRebuildOptions) (ArchiveSpaceReport, error) {
	srcAbs, err := filepath.Abs(sourcePath)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: resolve source %s: %w", sourcePath, err)
	}
	dstAbs, err := filepath.Abs(dstPath)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: resolve destination %s: %w", dstPath, err)
	}
	if srcAbs == dstAbs {
		return ArchiveSpaceReport{}, fmt.Errorf("store: export destination %s must differ from source", dstAbs)
	}
	if _, err := os.Stat(dstAbs); err == nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: export destination %s already exists", dstAbs)
	} else if !os.IsNotExist(err) {
		return ArchiveSpaceReport{}, fmt.Errorf("store: stat destination %s: %w", dstAbs, err)
	}

	srcMain, srcWAL, err := sourceFileSizes(srcAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	report := ArchiveSpaceReport{SourceBytes: srcMain, SourceWALBytes: srcWAL}

	src, err := OpenReadOnly(srcAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	defer src.Close()

	wantVer, err := SchemaVersion()
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	gotVer, _, err := src.AppliedSchemaVersion(ctx)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	if gotVer != wantVer {
		return ArchiveSpaceReport{}, fmt.Errorf("store: source schema version %d differs from build %d", gotVer, wantVer)
	}

	var expandedBytes int64
	if src.ArchiveEnabled() {
		if err := src.readerPool().QueryRowContext(ctx,
			`SELECT coalesce(sum(uncompressed_bytes), 0) FROM event_blocks`).Scan(&expandedBytes); err != nil {
			return ArchiveSpaceReport{}, fmt.Errorf("store: estimate unpacked size: %w", err)
		}
	}
	margin := opts.SpaceMarginBytes
	if margin == 0 {
		margin = archiveSpaceMarginBytes
	}
	need := uint64(srcMain+srcWAL+expandedBytes) + margin
	if err := checkDestinationSpace(dstAbs, need, opts.FreeBytesFn); err != nil {
		return ArchiveSpaceReport{}, err
	}

	stagePath := dstAbs + ".tmp"
	if _, err := os.Stat(stagePath); err == nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: staging path %s already exists", stagePath)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			removeStageArtifacts(stagePath)
		}
	}()

	stageDB, err := Open(ctx, stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	closeStage := true
	defer func() {
		if closeStage {
			_ = stageDB.Close()
		}
	}()

	srcTx, err := src.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: begin archive export read: %w", err)
	}
	defer srcTx.Rollback()

	if err := verifyKnownUserTables(ctx, srcTx); err != nil {
		return ArchiveSpaceReport{}, err
	}

	dstTx, err := stageDB.writer.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: begin archive export write: %w", err)
	}
	defer dstTx.Rollback()

	if _, err := dstTx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: defer export foreign keys: %w", err)
	}
	if err := copySupportTablesTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}

	insStmt, err := dstTx.PrepareContext(ctx,
		`INSERT INTO events
		 (id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
		  text, raw_json, metadata, ordinal, duplicate_of, parser_version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: prepare unpacked event insert: %w", err)
	}
	defer insStmt.Close()

	evRows, err := srcTx.QueryContext(ctx,
		`SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name,
		        text, raw_json, metadata, ordinal, duplicate_of, parser_version
		 FROM events ORDER BY id`)
	if err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: stream events for export: %w", err)
	}
	for evRows.Next() {
		var r rebuildEventRow
		if err := evRows.Scan(
			&r.id, &r.sessionID, &r.sourceID, &r.sourceOffset, &r.timeMS, &r.kind, &r.role, &r.toolName,
			&r.text, &r.rawJSON, &r.metadata, &r.ordinal, &r.duplicateOf, &r.parserVersion,
		); err != nil {
			evRows.Close()
			return ArchiveSpaceReport{}, fmt.Errorf("store: scan event for export: %w", err)
		}
		if _, err := insStmt.ExecContext(ctx,
			r.id, r.sessionID, r.sourceID, r.sourceOffset, r.timeMS, r.kind, r.role, r.toolName,
			r.text, r.rawJSON, r.metadata, r.ordinal, r.duplicateOf, r.parserVersion); err != nil {
			evRows.Close()
			return ArchiveSpaceReport{}, fmt.Errorf("store: insert unpacked event %d: %w", r.id, err)
		}
		report.EventsCopied++
	}
	if err := evRows.Err(); err != nil {
		evRows.Close()
		return ArchiveSpaceReport{}, fmt.Errorf("store: stream events for export: %w", err)
	}
	evRows.Close()

	if err := copyEventAnnotationsTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := syncEventIDsTx(ctx, srcTx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := checkForeignKeysTx(ctx, dstTx); err != nil {
		return ArchiveSpaceReport{}, err
	}
	if err := dstTx.Commit(); err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: commit unpacked export: %w", err)
	}
	_ = srcTx.Rollback()

	peak1, err := DatabaseBytes(stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	if _, err := stageDB.writer.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return ArchiveSpaceReport{}, fmt.Errorf("store: checkpoint unpacked export: %w", err)
	}
	peak2, err := DatabaseBytes(stagePath)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	report.PeakDestinationBytes = max(peak1, peak2)

	if _, err := VerifyArchiveEquivalence(ctx, src, stageDB); err != nil {
		return ArchiveSpaceReport{}, err
	}

	closeStage = false
	if err := stageDB.Close(); err != nil {
		return ArchiveSpaceReport{}, err
	}
	dstSize, err := finishStagedFile(stagePath, dstAbs)
	if err != nil {
		return ArchiveSpaceReport{}, err
	}
	cleanupStage = false
	report.DestinationBytes = dstSize
	if dstSize > 0 {
		report.CompressionRatio = float64(srcMain+srcWAL) / float64(dstSize)
	}
	return report, nil
}
