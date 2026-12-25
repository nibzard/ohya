package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/record"
)

const SyntheticNativeIDGLOB = "'" + record.SyntheticNativeIDPrefix + "*'"

func isSyntheticNativeID(nativeID string) bool {
	return strings.HasPrefix(nativeID, record.SyntheticNativeIDPrefix)
}

var ErrSourcePurged = errors.New("store: source was purged by the owner")

var ErrNotPurged = errors.New("store: source is not purged")

type PurgeSelector struct {
	Session   string
	Repo      string
	Agent     string
	HasBefore bool
	BeforeMS  int64

	MarkedNamespace string
	MarkedKey       string
}

func ParseMarkSelector(mark string) (namespace, key string, err error) {
	ns, key, ok := strings.Cut(mark, ".")
	switch {
	case !ok || ns == "" || key == "":
		return "", "", fmt.Errorf("marked selector %q must be namespace.key, for example tags.garbage", mark)
	case !annotationNameRE.MatchString(ns) || !annotationNameRE.MatchString(key):
		return "", "", fmt.Errorf("marked selector %q holds an invalid namespace or key; each holds 1 to 128 ASCII characters from letters, digits and _ - . /", mark)
	}
	return ns, key, nil
}

func (s PurgeSelector) beforeActive() bool {
	return s.HasBefore || s.BeforeMS != 0
}

func (s PurgeSelector) markedActive() bool {
	return s.MarkedNamespace != "" || s.MarkedKey != ""
}

func (s PurgeSelector) Empty() bool {
	return s.Session == "" && s.Repo == "" && s.Agent == "" && !s.beforeActive() && !s.markedActive()
}

func (s PurgeSelector) validate() error {
	if s.MarkedNamespace == "" && s.MarkedKey == "" {
		return nil
	}
	if s.MarkedNamespace == "" || s.MarkedKey == "" {
		return fmt.Errorf("store: purge marked selector needs both a namespace and a key, for example tags.garbage: %w", ErrBatchRejected)
	}
	return nil
}

func (s PurgeSelector) Scope() string {
	var parts []string
	if s.Session != "" {
		parts = append(parts, "session="+s.Session)
	}
	if s.Repo != "" {
		parts = append(parts, "repo="+s.Repo)
	}
	if s.Agent != "" {
		parts = append(parts, "agent="+s.Agent)
	}
	if s.beforeActive() {
		parts = append(parts, "before="+time.UnixMilli(s.BeforeMS).UTC().Format(time.RFC3339))
	}
	if s.MarkedNamespace != "" && s.MarkedKey != "" {
		parts = append(parts, "marked="+s.MarkedNamespace+"."+s.MarkedKey)
	}
	return strings.Join(parts, " ")
}

func (s PurgeSelector) sessionFilter() (string, []any) {
	conds := []string{"s.native_id NOT GLOB " + SyntheticNativeIDGLOB}
	var args []any
	if s.Session != "" {
		conds = append(conds, "s.native_id = ?")
		args = append(args, s.Session)
	}
	if s.Repo != "" {
		conds = append(conds, "s.repo = ?")
		args = append(args, s.Repo)
	}
	if s.Agent != "" {
		conds = append(conds, "s.agent = ?")
		args = append(args, s.Agent)
	}
	if s.beforeActive() {
		conds = append(conds, "COALESCE(s.last_event_at_ms, s.started_at_ms) IS NOT NULL")
		conds = append(conds, "COALESCE(s.last_event_at_ms, s.started_at_ms) < ?")
		args = append(args, s.BeforeMS)
	}
	if s.MarkedNamespace != "" && s.MarkedKey != "" {
		conds = append(conds, `s.id IN (
		   SELECT e.session_id FROM events e
		   JOIN event_annotations a ON a.event_id = e.id
		   WHERE a.namespace = ? AND a.key = ?)`)
		args = append(args, s.MarkedNamespace, s.MarkedKey)
	}
	return strings.Join(conds, " AND "), args
}

type PurgeSession struct {
	ID       string
	Agent    string
	DeviceID string
	NativeID string
	Events   int64
}

type PurgeSource struct {
	ID       string
	DeviceID string
	Agent    string
	Path     string
	Cursor   int64
	Events   int64
	NativeID string
}

type PurgePlan struct {
	Sessions []PurgeSession
	Sources  []PurgeSource
	Events   int64
	Bytes    int64
}

type PurgedSourceInfo struct {
	SourceID      string
	DeviceID      string
	Agent         string
	Path          string
	Cursor        int64
	NativeID      string
	FirstNativeID string
	Workspace     string
	Scope         string
	PurgedAtMS    int64
}

func (p PurgedSourceInfo) refusal() error {
	return fmt.Errorf("store: source %s was purged by the owner on %s (scope %s); re-admission is an owner action: run 'ohya sources reallow %s' on the hub: %w",
		p.SourceID, msRFC3339(p.PurgedAtMS), p.Scope, p.SourceID, ErrSourcePurged)
}

func msRFC3339(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

const purgedSourceColumns = `source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id, workspace_path,
	scope, purged_at_ms`

func scanPurged(scan func(...any) error) (PurgedSourceInfo, error) {
	var p PurgedSourceInfo
	var native, firstNative, workspace sql.NullString
	if err := scan(&p.SourceID, &p.DeviceID, &p.Agent, &p.Path, &p.Cursor, &native, &firstNative, &workspace,
		&p.Scope, &p.PurgedAtMS); err != nil {
		return PurgedSourceInfo{}, err
	}
	p.NativeID, p.FirstNativeID, p.Workspace = native.String, firstNative.String, workspace.String
	return p, nil
}

func readPurged(ctx context.Context, q queryRunner, id string) (PurgedSourceInfo, error) {
	p, err := scanPurged(q.QueryRowContext(ctx,
		`SELECT `+purgedSourceColumns+` FROM purged_sources WHERE source_id = ?`, id).Scan)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PurgedSourceInfo{}, fmt.Errorf("store: read purged source %s: %w", id, err)
	}
	return p, nil
}

func insertPurgedTx(ctx context.Context, tx *sql.Tx, p PurgedSourceInfo) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO purged_sources (`+purgedSourceColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.SourceID, p.DeviceID, p.Agent, p.Path, p.Cursor, nullString(p.NativeID), nullString(p.FirstNativeID),
		nullString(p.Workspace), p.Scope, p.PurgedAtMS); err != nil {
		return fmt.Errorf("store: purge source %s: record tombstone: %w", p.SourceID, err)
	}
	return nil
}

func queryStrings(ctx context.Context, q queryRunner, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) PlanPurge(ctx context.Context, sel PurgeSelector) (PurgePlan, error) {
	if sel.Empty() {
		return PurgePlan{}, fmt.Errorf("store: purge needs at least one selector: %w", ErrBatchRejected)
	}
	if err := sel.validate(); err != nil {
		return PurgePlan{}, err
	}
	tx, err := d.readerPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PurgePlan{}, fmt.Errorf("store: plan purge: begin: %w", err)
	}
	defer tx.Rollback()
	return planPurge(ctx, tx, sel)
}

func planPurge(ctx context.Context, q queryRunner, sel PurgeSelector) (PurgePlan, error) {
	filter, args := sel.sessionFilter()
	return planPurgeWhere(ctx, q, filter, args)
}

func planPurgeWhere(ctx context.Context, q queryRunner, filter string, args []any) (PurgePlan, error) {
	plan := PurgePlan{Sessions: []PurgeSession{}, Sources: []PurgeSource{}}

	sessionRows, err := q.QueryContext(ctx,
		`SELECT s.id, s.agent, s.device_id, s.native_id,
		        (SELECT count(*) FROM events e WHERE e.session_id = s.id)
		 FROM sessions s WHERE `+filter+` ORDER BY s.id`, args...)
	if err != nil {
		return PurgePlan{}, fmt.Errorf("store: plan purge: read sessions: %w", err)
	}
	selected := map[string]bool{}
	for sessionRows.Next() {
		var ps PurgeSession
		if err := sessionRows.Scan(&ps.ID, &ps.Agent, &ps.DeviceID, &ps.NativeID, &ps.Events); err != nil {
			sessionRows.Close()
			return PurgePlan{}, fmt.Errorf("store: plan purge: read session: %w", err)
		}
		plan.Sessions = append(plan.Sessions, ps)
		selected[ps.ID] = true
	}
	if err := sessionRows.Err(); err != nil {
		sessionRows.Close()
		return PurgePlan{}, fmt.Errorf("store: plan purge: read sessions: %w", err)
	}
	sessionRows.Close()
	if len(selected) == 0 {
		return plan, nil
	}

	sourceRows, err := q.QueryContext(ctx,
		`SELECT src.id, src.device_id, src.agent, src.path, src.cursor_bytes,
		        (SELECT count(*) FROM events e WHERE e.source_id = src.id),
		        (SELECT s.native_id FROM sessions s
		         WHERE s.id IN (SELECT DISTINCT e.session_id FROM events e WHERE e.source_id = src.id)
		         ORDER BY (s.native_id GLOB `+SyntheticNativeIDGLOB+`), s.native_id LIMIT 1)
		 FROM sources src
		 WHERE src.id IN (
		   SELECT DISTINCT e.source_id FROM events e
		   JOIN sessions s ON s.id = e.session_id
		   WHERE `+filter+`
		 )
		 ORDER BY src.id`,
		args...)
	if err != nil {
		return PurgePlan{}, fmt.Errorf("store: plan purge: read sources: %w", err)
	}
	for sourceRows.Next() {
		var ps PurgeSource
		var native sql.NullString
		if err := sourceRows.Scan(&ps.ID, &ps.DeviceID, &ps.Agent, &ps.Path, &ps.Cursor, &ps.Events, &native); err != nil {
			sourceRows.Close()
			return PurgePlan{}, fmt.Errorf("store: plan purge: read source: %w", err)
		}
		ps.NativeID = native.String
		plan.Sources = append(plan.Sources, ps)
		plan.Events += ps.Events
		plan.Bytes += ps.Cursor
	}
	if err := sourceRows.Err(); err != nil {
		sourceRows.Close()
		return PurgePlan{}, fmt.Errorf("store: plan purge: read sources: %w", err)
	}
	sourceRows.Close()

	for _, src := range plan.Sources {
		if err := checkSourceSessionsSelected(ctx, q, src.ID, selected); err != nil {
			return PurgePlan{}, err
		}
	}
	return plan, nil
}

func checkSourceSessionsSelected(ctx context.Context, q queryRunner, sourceID string, selected map[string]bool) error {
	rows, err := q.QueryContext(ctx,
		`SELECT DISTINCT s.id, s.native_id
		 FROM events e JOIN sessions s ON s.id = e.session_id
		 WHERE e.source_id = ?
		 ORDER BY s.id`, sourceID)
	if err != nil {
		return fmt.Errorf("store: purge source %s: check sessions: %w", sourceID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var sid, native string
		if err := rows.Scan(&sid, &native); err != nil {
			return fmt.Errorf("store: purge source %s: check session: %w", sourceID, err)
		}
		if !isSyntheticNativeID(native) && !selected[sid] {
			return fmt.Errorf("store: purge source %s: source also holds unselected session %s; refusing to evict it: %w",
				sourceID, sid, ErrBatchRejected)
		}
	}
	return rows.Err()
}

func (d *DB) ApplyPurge(ctx context.Context, sel PurgeSelector) (plan PurgePlan, result PurgeResult, err error) {
	if sel.Empty() {
		return PurgePlan{}, PurgeResult{}, fmt.Errorf("store: purge needs at least one selector: %w", ErrBatchRejected)
	}
	if err := sel.validate(); err != nil {
		return PurgePlan{}, PurgeResult{}, err
	}
	defer d.observeTransaction(time.Now(), &err)
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return PurgePlan{}, PurgeResult{}, fmt.Errorf("store: purge: begin: %w", err)
	}
	defer tx.Rollback()

	plan, err = planPurge(ctx, tx, sel)
	if err != nil {
		return PurgePlan{}, PurgeResult{}, err
	}
	result = PurgeResult{Plan: plan, PurgedAtMS: time.Now().UnixMilli()}
	archive := d.ArchiveEnabled()
	for _, src := range plan.Sources {
		if err := purgeOneSourceTx(ctx, tx, src, sel.Scope(), result.PurgedAtMS, archive); err != nil {
			return plan, PurgeResult{}, err
		}
	}
	if err := dropEmptySelectedSessionsTx(ctx, tx, plan); err != nil {
		return plan, PurgeResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return plan, PurgeResult{}, fmt.Errorf("store: purge: commit: %w", err)
	}
	if archive {
		invalidateArchiveCache()
	}
	return plan, result, nil
}

type PurgeResult struct {
	Plan       PurgePlan
	PurgedAtMS int64
}

func purgeOneSourceTx(ctx context.Context, tx *sql.Tx, src PurgeSource, scope string, nowMS int64, archive bool) error {
	tombstone := PurgedSourceInfo{SourceID: src.ID, Cursor: src.Cursor, NativeID: src.NativeID, Scope: scope, PurgedAtMS: nowMS}
	var recordedNative, offsetZeroNative, workspace sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT device_id, agent, path, first_native_id, workspace_path,
		        (SELECT s.native_id FROM events e JOIN sessions s ON s.id = e.session_id
		         WHERE e.source_id = src.id AND e.source_offset = 0)
		 FROM sources src WHERE id = ?`, src.ID).
		Scan(&tombstone.DeviceID, &tombstone.Agent, &tombstone.Path, &recordedNative, &workspace, &offsetZeroNative)
	if err != nil {
		return fmt.Errorf("store: purge source %s: read source: %w", src.ID, err)
	}
	tombstone.FirstNativeID = cmp.Or(recordedNative.String, offsetZeroNative.String, src.NativeID)
	tombstone.Workspace = workspace.String

	sessions, err := queryStrings(ctx, tx,
		`SELECT DISTINCT session_id FROM events WHERE source_id = ? ORDER BY session_id`, src.ID)
	if err != nil {
		return fmt.Errorf("store: purge source %s: read sessions: %w", src.ID, err)
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM event_annotations WHERE event_id IN
		   (SELECT id FROM events WHERE source_id = ?)`, src.ID); err != nil {
		return fmt.Errorf("store: purge source %s: delete annotations: %w", src.ID, err)
	}
	table := "events"
	if archive {
		table = "event_records"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+table+` SET duplicate_of = NULL
		 WHERE source_id != ?
		   AND duplicate_of IN (SELECT id FROM `+table+` WHERE source_id = ?)`,
		src.ID, src.ID); err != nil {
		return fmt.Errorf("store: purge source %s: detach cross-source duplicates: %w", src.ID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM `+table+` WHERE source_id = ?`, src.ID); err != nil {
		return fmt.Errorf("store: purge source %s: delete events: %w", src.ID, err)
	}
	if archive {
		if _, err := tx.ExecContext(ctx, `DELETE FROM event_blocks WHERE source_id = ?`, src.ID); err != nil {
			return fmt.Errorf("store: purge source %s: delete archive blocks: %w", src.ID, err)
		}
	}
	for _, sid := range sessions {
		if _, err := dropSessionIfEmpty(ctx, tx, sid); err != nil {
			return fmt.Errorf("store: purge source %s: %w", src.ID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sources WHERE id = ?`, src.ID); err != nil {
		return fmt.Errorf("store: purge source %s: delete source: %w", src.ID, err)
	}
	return insertPurgedTx(ctx, tx, tombstone)
}

func dropSessionIfEmpty(ctx context.Context, tx *sql.Tx, sid string) (bool, error) {
	var hasEvents bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM events WHERE session_id = ?)`, sid).Scan(&hasEvents); err != nil {
		return false, fmt.Errorf("read session %s events: %w", sid, err)
	}
	if hasEvents {
		return false, nil
	}
	var deviceID string
	var cwd sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT device_id, cwd FROM sessions WHERE id = ?`, sid).Scan(&deviceID, &cwd)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read session %s workspace: %w", sid, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_token_usage WHERE session_id = ?`, sid); err != nil {
		return false, fmt.Errorf("delete token usage of session %s: %w", sid, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM sessions WHERE id = ?`, sid); err != nil {
		return false, fmt.Errorf("delete session %s: %w", sid, err)
	}
	if cwd.Valid && cwd.String != "" {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM workspaces
			 WHERE device_id = ? AND path = ?
			   AND NOT EXISTS (SELECT 1 FROM sessions WHERE device_id = ? AND cwd = ?)`,
			deviceID, cwd.String, deviceID, cwd.String); err != nil {
			return false, fmt.Errorf("prune workspace for session %s: %w", sid, err)
		}
	}
	return true, nil
}

func dropEmptySelectedSessionsTx(ctx context.Context, tx *sql.Tx, plan PurgePlan) error {
	for _, ps := range plan.Sessions {
		if _, err := dropSessionIfEmpty(ctx, tx, ps.ID); err != nil {
			return fmt.Errorf("store: purge: %w", err)
		}
	}
	return nil
}

func (d *DB) ReallowSource(ctx context.Context, id string) (info PurgedSourceInfo, err error) {
	if id == "" {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow: empty source ID: %w", ErrNotPurged)
	}
	defer d.observeTransaction(time.Now(), &err)
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: begin: %w", id, err)
	}
	defer tx.Rollback()
	p, err := readPurged(ctx, tx, id)
	if err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: %w", id, err)
	}
	if p.SourceID == "" {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: no purged source with this ID: %w", id, ErrNotPurged)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM purged_sources WHERE source_id = ?`, id); err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: remove tombstone: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sources (id, device_id, agent, path, cursor_bytes, first_native_id, workspace_path, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.SourceID, p.DeviceID, p.Agent, p.Path, p.Cursor, nullString(cmp.Or(p.FirstNativeID, p.NativeID)), nullString(p.Workspace),
		time.Now().UnixMilli()); err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: restore source: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow %s: commit: %w", id, err)
	}
	return p, nil
}

func (d *DB) ListPurgedSources(ctx context.Context) ([]PurgedSourceInfo, error) {
	rows, err := d.readerPool().QueryContext(ctx,
		`SELECT `+purgedSourceColumns+` FROM purged_sources ORDER BY purged_at_ms ASC, source_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list purged sources: %w", err)
	}
	defer rows.Close()
	var out []PurgedSourceInfo
	for rows.Next() {
		p, err := scanPurged(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list purged sources: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) ReconcilePurgedSource(ctx context.Context, info PurgedSourceInfo) (err error) {
	if info.SourceID == "" || info.DeviceID == "" || info.Agent == "" {
		return fmt.Errorf("store: reconcile purged source: source_id, device_id, and agent are required: %w", ErrBatchRejected)
	}
	if info.Cursor < 0 {
		return fmt.Errorf("store: reconcile purged source %s: cursor_bytes must be 0 or more: %w", info.SourceID, ErrBatchRejected)
	}
	if info.Path == "" {
		info.Path = "/reconciled/" + info.SourceID
	}
	if info.Scope == "" {
		info.Scope = "reconciled"
	}
	if info.PurgedAtMS <= 0 {
		info.PurgedAtMS = time.Now().UnixMilli()
	}
	defer d.observeTransaction(time.Now(), &err)
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: reconcile purged source %s: begin: %w", info.SourceID, err)
	}
	defer tx.Rollback()

	var liveCursor int64
	err = tx.QueryRowContext(ctx, `SELECT cursor_bytes FROM sources WHERE id = ?`, info.SourceID).Scan(&liveCursor)
	archive := d.ArchiveEnabled()
	switch {
	case err == nil:
		info.Cursor = max(info.Cursor, liveCursor)
		if err := purgeSourcesSharingSessionsTx(ctx, tx, info, archive); err != nil {
			return err
		}
		src := PurgeSource{ID: info.SourceID, Cursor: info.Cursor, NativeID: info.NativeID}
		if err := purgeOneSourceTx(ctx, tx, src, info.Scope, info.PurgedAtMS, archive); err != nil {
			return err
		}
	case errors.Is(err, sql.ErrNoRows):
		existing, rerr := readPurged(ctx, tx, info.SourceID)
		if rerr != nil {
			return rerr
		}
		if existing.SourceID == "" {
			if err := insertPurgedTx(ctx, tx, info); err != nil {
				return err
			}
		} else if info.Cursor > existing.Cursor {
			if _, err := tx.ExecContext(ctx,
				`UPDATE purged_sources SET cursor_bytes = ?, purged_at_ms = ? WHERE source_id = ?`,
				info.Cursor, max(existing.PurgedAtMS, info.PurgedAtMS), info.SourceID); err != nil {
				return fmt.Errorf("store: reconcile purged source %s: update tombstone: %w", info.SourceID, err)
			}
		}
	default:
		return fmt.Errorf("store: reconcile purged source %s: %w", info.SourceID, err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if archive {
		invalidateArchiveCache()
	}
	return nil
}

func purgeSourcesSharingSessionsTx(ctx context.Context, tx *sql.Tx, info PurgedSourceInfo, archive bool) error {
	plan, err := planPurgeWhere(ctx, tx,
		`s.id IN (SELECT e.session_id FROM events e WHERE e.source_id = ?)
		 AND s.native_id NOT GLOB `+SyntheticNativeIDGLOB, []any{info.SourceID})
	if err != nil {
		return fmt.Errorf("store: reconcile purged source %s: %w", info.SourceID, err)
	}
	for _, src := range plan.Sources {
		if src.ID == info.SourceID {
			continue
		}
		if err := purgeOneSourceTx(ctx, tx, src, info.Scope, info.PurgedAtMS, archive); err != nil {
			return err
		}
	}
	return nil
}
