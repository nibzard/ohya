package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const syntheticNativePrefix = "ohya-synthetic:"

const SyntheticNativeIDGLOB = "'" + syntheticNativePrefix + "*'"

func IsSyntheticNativeID(nativeID string) bool {
	return strings.HasPrefix(nativeID, syntheticNativePrefix)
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

func readPurged(ctx context.Context, q purgeQuerier, id string) (PurgedSourceInfo, error) {
	var p PurgedSourceInfo
	var native, firstNative, workspace sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id, workspace_path,
		        scope, purged_at_ms
		 FROM purged_sources WHERE source_id = ?`, id).
		Scan(&p.SourceID, &p.DeviceID, &p.Agent, &p.Path, &p.Cursor, &native, &firstNative, &workspace,
			&p.Scope, &p.PurgedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return PurgedSourceInfo{}, nil
	}
	if err != nil {
		return PurgedSourceInfo{}, fmt.Errorf("store: read purged source %s: %w", id, err)
	}
	p.NativeID = native.String
	p.FirstNativeID = firstNative.String
	p.Workspace = workspace.String
	return p, nil
}

type purgeQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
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

func planPurge(ctx context.Context, q purgeQuerier, sel PurgeSelector) (PurgePlan, error) {
	filter, args := sel.sessionFilter()
	return planPurgeWhere(ctx, q, filter, args)
}

func planPurgeWhere(ctx context.Context, q purgeQuerier, filter string, args []any) (PurgePlan, error) {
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

func checkSourceSessionsSelected(ctx context.Context, q purgeQuerier, sourceID string, selected map[string]bool) error {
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
		if !IsSyntheticNativeID(native) && !selected[sid] {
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
	txStart := time.Now()
	defer func() {
		d.observer.Observe("sqlite_transaction_duration", time.Since(txStart))
		if outcome, count := sqliteOutcome(err); count {
			d.observer.Add("sqlite_outcomes", 1, outcome)
		}
	}()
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
	var (
		deviceID, agent, path string
		firstNative           sql.NullString
		workspace             sql.NullString
	)
	err := tx.QueryRowContext(ctx,
		`SELECT device_id, agent, path, first_native_id, workspace_path
		 FROM sources WHERE id = ?`, src.ID).
		Scan(&deviceID, &agent, &path, &firstNative, &workspace)
	if err != nil {
		return fmt.Errorf("store: purge source %s: read source: %w", src.ID, err)
	}

	if !firstNative.Valid || firstNative.String == "" {
		var offsetZero sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT s.native_id FROM events e JOIN sessions s ON s.id = e.session_id
			 WHERE e.source_id = ? AND e.source_offset = 0`, src.ID).Scan(&offsetZero)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: purge source %s: read first native ID: %w", src.ID, err)
		}
		if offsetZero.Valid && offsetZero.String != "" {
			firstNative = offsetZero
		}
	}

	sessionRows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT session_id FROM events WHERE source_id = ? ORDER BY session_id`, src.ID)
	if err != nil {
		return fmt.Errorf("store: purge source %s: read sessions: %w", src.ID, err)
	}
	var sessions []string
	for sessionRows.Next() {
		var sid string
		if err := sessionRows.Scan(&sid); err != nil {
			sessionRows.Close()
			return fmt.Errorf("store: purge source %s: read session: %w", src.ID, err)
		}
		sessions = append(sessions, sid)
	}
	if err := sessionRows.Err(); err != nil {
		sessionRows.Close()
		return fmt.Errorf("store: purge source %s: read sessions: %w", src.ID, err)
	}
	sessionRows.Close()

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
	var native, first any
	if src.NativeID != "" {
		native = src.NativeID
	}
	if firstNative.Valid && firstNative.String != "" {
		first = firstNative.String
	} else if src.NativeID != "" {
		first = src.NativeID
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO purged_sources
		   (source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id, workspace_path,
		    scope, purged_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		src.ID, deviceID, agent, path, src.Cursor, native, first, workspace, scope, nowMS); err != nil {
		return fmt.Errorf("store: purge source %s: record tombstone: %w", src.ID, err)
	}
	return nil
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

func (d *DB) purgedSource(ctx context.Context, id string) (PurgedSourceInfo, error) {
	return readPurged(ctx, d.writer, id)
}

func (d *DB) ReallowSource(ctx context.Context, id string) (info PurgedSourceInfo, err error) {
	if id == "" {
		return PurgedSourceInfo{}, fmt.Errorf("store: reallow: empty source ID: %w", ErrNotPurged)
	}
	txStart := time.Now()
	defer func() {
		d.observer.Observe("sqlite_transaction_duration", time.Since(txStart))
		if outcome, count := sqliteOutcome(err); count {
			d.observer.Add("sqlite_outcomes", 1, outcome)
		}
	}()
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
	var firstNative any
	if p.FirstNativeID != "" {
		firstNative = p.FirstNativeID
	} else if p.NativeID != "" {
		firstNative = p.NativeID
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sources (id, device_id, agent, path, cursor_bytes, first_native_id, workspace_path, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.SourceID, p.DeviceID, p.Agent, p.Path, p.Cursor, firstNative, nullString(p.Workspace),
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
		`SELECT source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id, workspace_path,
		        scope, purged_at_ms
		 FROM purged_sources ORDER BY purged_at_ms ASC, source_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list purged sources: %w", err)
	}
	defer rows.Close()
	var out []PurgedSourceInfo
	for rows.Next() {
		var p PurgedSourceInfo
		var native, firstNative, workspace sql.NullString
		if err := rows.Scan(&p.SourceID, &p.DeviceID, &p.Agent, &p.Path, &p.Cursor, &native, &firstNative, &workspace, &p.Scope, &p.PurgedAtMS); err != nil {
			return nil, fmt.Errorf("store: list purged sources: %w", err)
		}
		p.NativeID = native.String
		p.FirstNativeID = firstNative.String
		p.Workspace = workspace.String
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
	txStart := time.Now()
	defer func() {
		d.observer.Observe("sqlite_transaction_duration", time.Since(txStart))
		if outcome, count := sqliteOutcome(err); count {
			d.observer.Add("sqlite_outcomes", 1, outcome)
		}
	}()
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
		if liveCursor > info.Cursor {
			info.Cursor = liveCursor
		}
		if err := purgeSourcesSharingSessionsTx(ctx, tx, info, archive); err != nil {
			return err
		}
		if err := purgeOneSourceTx(ctx, tx, PurgeSource{
			ID:       info.SourceID,
			DeviceID: info.DeviceID,
			Agent:    info.Agent,
			Path:     info.Path,
			Cursor:   info.Cursor,
			NativeID: info.NativeID,
		}, info.Scope, info.PurgedAtMS, archive); err != nil {
			return err
		}
	case errors.Is(err, sql.ErrNoRows):
		existing, rerr := readPurged(ctx, tx, info.SourceID)
		if rerr != nil {
			return rerr
		}
		if existing.SourceID != "" {
			newCursor := max(existing.Cursor, info.Cursor)
			if newCursor > existing.Cursor {
				if _, err := tx.ExecContext(ctx,
					`UPDATE purged_sources SET cursor_bytes = ?, purged_at_ms = ? WHERE source_id = ?`,
					newCursor, max(existing.PurgedAtMS, info.PurgedAtMS), info.SourceID); err != nil {
					return fmt.Errorf("store: reconcile purged source %s: update tombstone: %w", info.SourceID, err)
				}
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO purged_sources
				   (source_id, device_id, agent, path, cursor_bytes, native_id, first_native_id, workspace_path,
				    scope, purged_at_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				info.SourceID, info.DeviceID, info.Agent, info.Path, info.Cursor,
				nullString(info.NativeID), nullString(info.FirstNativeID), nullString(info.Workspace),
				info.Scope, info.PurgedAtMS); err != nil {
				return fmt.Errorf("store: reconcile purged source %s: insert tombstone: %w", info.SourceID, err)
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
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT s.id FROM events e JOIN sessions s ON s.id = e.session_id
		 WHERE e.source_id = ? AND s.native_id NOT GLOB `+SyntheticNativeIDGLOB, info.SourceID)
	if err != nil {
		return fmt.Errorf("store: reconcile purged source %s: read sessions: %w", info.SourceID, err)
	}
	var sessionIDs []string
	for rows.Next() {
		var sessionID string
		if err := rows.Scan(&sessionID); err != nil {
			rows.Close()
			return fmt.Errorf("store: reconcile purged source %s: read session: %w", info.SourceID, err)
		}
		sessionIDs = append(sessionIDs, sessionID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: reconcile purged source %s: read sessions: %w", info.SourceID, err)
	}
	rows.Close()
	for _, sessionID := range sessionIDs {
		plan, err := planPurgeWhere(ctx, tx, "s.id = ?", []any{sessionID})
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
	}
	return nil
}
