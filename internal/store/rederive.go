package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

type DeriveInput struct {
	Agent         string
	SourceID      string
	SourcePath    string
	SourceOffset  int64
	RawJSON       string
	FirstNativeID string
}

type Deriver func(DeriveInput) (Event, error)

type ParserDeriver struct {
	Agent         string
	OutputVersion int
	Derive        Deriver
}

type ReDeriveResult struct {
	Events   int
	Sessions int
}

type rebuiltSession struct {
	id string

	sessionDelta

	workspace    string
	promptSource string
}

func (d *DB) ReDerive(ctx context.Context, parsers []ParserDeriver) (ReDeriveResult, error) {
	return d.ReDeriveWithProgress(ctx, parsers, nil)
}

func (d *DB) ReDeriveWithProgress(ctx context.Context, parsers []ParserDeriver, progress func(stage string, events int)) (ReDeriveResult, error) {
	byAgent := make(map[string]ParserDeriver, len(parsers))
	for _, p := range parsers {
		switch {
		case !agentNameRE.MatchString(p.Agent):
			return ReDeriveResult{}, fmt.Errorf("store: re-derive: agent name %q is not a lowercase slug", p.Agent)
		case p.OutputVersion < 1:
			return ReDeriveResult{}, fmt.Errorf("store: re-derive agent %s: parser output version %d is below 1", p.Agent, p.OutputVersion)
		case p.Derive == nil:
			return ReDeriveResult{}, fmt.Errorf("store: re-derive agent %s: no derive function", p.Agent)
		}
		if _, dup := byAgent[p.Agent]; dup {
			return ReDeriveResult{}, fmt.Errorf("store: re-derive: agent %s is bound twice", p.Agent)
		}
		byAgent[p.Agent] = p
	}
	if len(byAgent) == 0 {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: no parsers given")
	}

	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: begin: %w", err)
	}
	defer tx.Rollback()

	var rebuild []string
	for _, agent := range slices.Sorted(maps.Keys(byAgent)) {
		p := byAgent[agent]
		var minV, maxV sql.NullInt64
		if err := tx.QueryRowContext(ctx,
			`SELECT min(e.parser_version), max(e.parser_version)
			 FROM events e JOIN sources s ON s.id = e.source_id
			 WHERE s.agent = ?`, agent).Scan(&minV, &maxV); err != nil {
			return ReDeriveResult{}, fmt.Errorf("store: re-derive agent %s: read versions: %w", agent, err)
		}
		if !maxV.Valid {
			continue
		}
		if maxV.Int64 > int64(p.OutputVersion) {
			return ReDeriveResult{}, fmt.Errorf("store: re-derive agent %s: stored rows carry parser output version %d above this build's %d; upgrade before re-deriving",
				agent, maxV.Int64, p.OutputVersion)
		}
		if minV.Int64 < int64(p.OutputVersion) {
			rebuild = append(rebuild, agent)
		}
	}
	if len(rebuild) == 0 {
		return ReDeriveResult{}, nil
	}
	space, err := MeasureReDeriveSpace(d.path)
	if err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: measure free space: %w", err)
	}
	if err := space.Check(); err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: %w", err)
	}

	if progress == nil {
		progress = func(string, int) {}
	}
	progress("preparing stale parser output", 0)
	for _, agent := range rebuild {
		if err := clearDerived(ctx, tx, agent); err != nil {
			return ReDeriveResult{}, err
		}
	}
	states := map[string]*rebuiltSession{}
	result := ReDeriveResult{}
	for _, agent := range rebuild {
		stage := "re-deriving " + agent + " events"
		progress(stage, result.Events)
		walked, err := rederiveAgent(ctx, tx, byAgent[agent], states, func(walked int) {
			progress(stage, result.Events+walked)
		})
		if err != nil {
			return ReDeriveResult{}, err
		}
		result.Events += walked
	}
	progress("updating session summaries", result.Events)
	for _, sid := range slices.Sorted(maps.Keys(states)) {
		if err := finalizeSession(ctx, tx, states[sid]); err != nil {
			return ReDeriveResult{}, err
		}
		result.Sessions++
	}
	for _, agent := range rebuild {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM sessions WHERE agent = ?
			   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.session_id = sessions.id)`,
			agent)
		if err != nil {
			return ReDeriveResult{}, fmt.Errorf("store: re-derive agent %s: drop empty sessions: %w", agent, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			result.Sessions += int(n)
		}
	}

	progress("rebuilding the full-text index", result.Events)
	if _, err := tx.ExecContext(ctx, `INSERT INTO events_fts(events_fts) VALUES ('delete-all')`); err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: clear events_fts: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO events_fts(rowid, text) SELECT id, text FROM events WHERE text IS NOT NULL AND length(text) > 0`); err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: rebuild events_fts: %w", err)
	}
	progress("rebuilding the CJK index", result.Events)
	if err := rebuildCJKIndex(ctx, tx); err != nil {
		return ReDeriveResult{}, err
	}
	progress("committing the rebuild", result.Events)
	if err := tx.Commit(); err != nil {
		return ReDeriveResult{}, fmt.Errorf("store: re-derive: commit: %w", err)
	}
	progress("checkpointing the write-ahead log", result.Events)
	if err := d.truncateWAL(ctx); err != nil {
		return result, fmt.Errorf("store: re-derive: the pass is committed, but the WAL checkpoint failed: %w", err)
	}
	return result, nil
}

func (d *DB) truncateWAL(ctx context.Context) error {
	var busy, log, checkpointed int
	err := d.writer.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &checkpointed)
	if err != nil && !busyDatabase(err) {
		return err
	}
	outcome := "ok"
	if err != nil || busy != 0 {
		outcome = "busy"
	}
	d.observer.Add("sqlite_outcomes", 1, outcome)
	return nil
}

var cjkIndexTriggers = []string{"event_cjk_fts_delete", "event_cjk_fts_insert"}

func rebuildCJKIndex(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name IN (`+
			placeholders(len(cjkIndexTriggers))+`)`, stringArgs(cjkIndexTriggers)...)
	if err != nil {
		return fmt.Errorf("store: re-derive: read the CJK index triggers: %w", err)
	}
	var definitions []string
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			rows.Close()
			return fmt.Errorf("store: re-derive: read the CJK index trigger: %w", err)
		}
		definitions = append(definitions, definition)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: re-derive: read the CJK index triggers: %w", err)
	}
	if len(definitions) != len(cjkIndexTriggers) {
		return fmt.Errorf("store: re-derive: the schema holds %d of its %d CJK index triggers",
			len(definitions), len(cjkIndexTriggers))
	}

	for _, trigger := range cjkIndexTriggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER `+trigger); err != nil {
			return fmt.Errorf("store: re-derive: drop CJK index trigger %s: %w", trigger, err)
		}
	}
	for _, step := range []struct{ what, sql string }{
		{"clear events_cjk_fts", `INSERT INTO events_cjk_fts(events_cjk_fts) VALUES ('delete-all')`},
		{"clear event_cjk", `DELETE FROM event_cjk`},
		{"rebuild event_cjk", `INSERT INTO event_cjk(event_id, bigrams)
		 SELECT id, b FROM (
		   SELECT id, cjk_bigrams(text) AS b FROM events WHERE text IS NOT NULL AND length(text) > 0)
		 WHERE b <> ''`},
		{"rebuild events_cjk_fts", `INSERT INTO events_cjk_fts(rowid, bigrams) SELECT event_id, bigrams FROM event_cjk`},
	} {
		if _, err := tx.ExecContext(ctx, step.sql); err != nil {
			return fmt.Errorf("store: re-derive: %s: %w", step.what, err)
		}
	}
	for _, definition := range definitions {
		if _, err := tx.ExecContext(ctx, definition); err != nil {
			return fmt.Errorf("store: re-derive: restore CJK index triggers: %w", err)
		}
	}
	return nil
}

func clearDerived(ctx context.Context, tx *sql.Tx, agent string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE events SET duplicate_of = id
		 WHERE ordinal IS NOT NULL AND duplicate_of IS NULL
		   AND source_id IN (SELECT id FROM sources WHERE agent = ?)`, agent); err != nil {
		return fmt.Errorf("store: re-derive agent %s: reset replay originals: %w", agent, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_token_usage
		 WHERE session_id IN (SELECT id FROM sessions WHERE agent = ?)`, agent); err != nil {
		return fmt.Errorf("store: re-derive agent %s: clear token totals: %w", agent, err)
	}
	return nil
}

type rederiveSource struct {
	id          string
	device      string
	path        string
	firstNative string
	workspace   string
}

type storedEvent struct {
	id     int64
	offset int64
	raw    string
}

const rederiveChunk = 128

func rederiveAgent(ctx context.Context, tx *sql.Tx, p ParserDeriver, states map[string]*rebuiltSession, progress func(int)) (int, error) {
	w, err := prepareEventWriter(ctx, tx,
		`UPDATE events SET
		   session_id = ?, time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?,
		   metadata = ?, ordinal = ?, duplicate_of = ?, parser_version = ?
		 WHERE id = ?`)
	if err != nil {
		return 0, fmt.Errorf("store: re-derive agent %s: %w", p.Agent, err)
	}
	defer w.Close()
	srcRows, err := tx.QueryContext(ctx,
		`SELECT id, device_id, path, first_native_id, workspace_path FROM sources WHERE agent = ? ORDER BY id`, p.Agent)
	if err != nil {
		return 0, fmt.Errorf("store: re-derive agent %s: list sources: %w", p.Agent, err)
	}
	var sources []rederiveSource
	for srcRows.Next() {
		var s rederiveSource
		var firstNative, workspace sql.NullString
		if err := srcRows.Scan(&s.id, &s.device, &s.path, &firstNative, &workspace); err != nil {
			srcRows.Close()
			return 0, fmt.Errorf("store: re-derive agent %s: read source: %w", p.Agent, err)
		}
		s.firstNative = firstNative.String
		s.workspace = workspace.String
		sources = append(sources, s)
	}
	if err := srcRows.Err(); err != nil {
		srcRows.Close()
		return 0, fmt.Errorf("store: re-derive agent %s: list sources: %w", p.Agent, err)
	}
	srcRows.Close()

	walked := 0
	for _, src := range sources {
		native := src.firstNative
		lastOffset := int64(-1)
		for {
			var chunk []storedEvent
			evRows, err := tx.QueryContext(ctx,
				`SELECT id, source_offset, raw_json FROM events
				 WHERE source_id = ? AND source_offset > ? ORDER BY source_offset LIMIT ?`,
				src.id, lastOffset, rederiveChunk)
			if err != nil {
				return 0, fmt.Errorf("store: re-derive source %s: read records: %w", src.id, err)
			}
			for evRows.Next() {
				var e storedEvent
				if err := evRows.Scan(&e.id, &e.offset, &e.raw); err != nil {
					evRows.Close()
					return 0, fmt.Errorf("store: re-derive source %s: read record: %w", src.id, err)
				}
				chunk = append(chunk, e)
			}
			if err := evRows.Err(); err != nil {
				evRows.Close()
				return 0, fmt.Errorf("store: re-derive source %s: read records: %w", src.id, err)
			}
			evRows.Close()
			if len(chunk) == 0 {
				break
			}

			if lastOffset == -1 && chunk[0].offset > 0 && native == "" {
				if err := tx.QueryRowContext(ctx,
					`SELECT s.native_id FROM events e JOIN sessions s ON s.id = e.session_id
					 WHERE e.id = ?`, chunk[0].id).Scan(&native); err != nil {
					return 0, fmt.Errorf("store: re-derive source %s: read first retained native ID: %w", src.id, err)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE sources SET first_native_id = ? WHERE id = ?`,
					native, src.id); err != nil {
					return 0, fmt.Errorf("store: re-derive source %s: update first native ID: %w", src.id, err)
				}
			}

			for _, e := range chunk {
				firstNative := native
				if e.offset == 0 {
					firstNative = ""
				}
				ev, err := p.Derive(DeriveInput{
					Agent: p.Agent, SourceID: src.id, SourcePath: src.path, SourceOffset: e.offset,
					RawJSON: e.raw, FirstNativeID: firstNative,
				})
				if err != nil {
					return 0, fmt.Errorf("store: re-derive source %s: record at offset %d: %w", src.id, e.offset, err)
				}
				if err := checkDerived(p, ev, e.id, e.offset, e.raw); err != nil {
					return 0, fmt.Errorf("store: re-derive source %s: %w", src.id, err)
				}
				if e.offset == 0 && ev.NativeID != src.firstNative {
					if _, err := tx.ExecContext(ctx,
						`UPDATE sources SET first_native_id = ? WHERE id = ?`,
						ev.NativeID, src.id); err != nil {
						return 0, fmt.Errorf("store: re-derive source %s: update first native ID: %w", src.id, err)
					}
					src.firstNative = ev.NativeID
				}
				native = ev.NativeID
				lastOffset = e.offset
				if err := rewriteEvent(ctx, w, src, p, e.id, ev, states); err != nil {
					return 0, err
				}
				walked++
			}
			progress(walked)
			if len(chunk) < rederiveChunk {
				break
			}
		}
	}
	return walked, nil
}

func checkDerived(p ParserDeriver, ev Event, id, offset int64, raw string) error {
	switch {
	case ev.Offset != offset:
		return fmt.Errorf("record %d: parser output starts at offset %d, but the stored record starts at %d: %w",
			id, ev.Offset, offset, ErrBatchRejected)
	case ev.End != offset+int64(len(raw))+1:
		return fmt.Errorf("record %d: parser output ends at %d, but the stored %d JSON bytes plus one terminator end at %d: %w",
			id, ev.End, len(raw), offset+int64(len(raw))+1, ErrBatchRejected)
	case ev.RawJSON != raw:
		return fmt.Errorf("record %d at offset %d: parser output rewrites the original record (%d and %d JSON bytes): %w",
			id, offset, len(raw), len(ev.RawJSON), ErrBatchRejected)
	case ev.NativeID == "":
		return fmt.Errorf("record %d at offset %d: parser output names no native session ID: %w", id, offset, ErrBatchRejected)
	case ev.HasOrdinal && ev.Ordinal < 0:
		return fmt.Errorf("record %d at offset %d: parser output has negative ordinal %d: %w", id, offset, ev.Ordinal, ErrBatchRejected)
	case ev.ParserVersion != p.OutputVersion:
		return fmt.Errorf("record %d at offset %d: parser output carries version %d, but the parser is bound as version %d: %w",
			id, offset, ev.ParserVersion, p.OutputVersion, ErrBatchRejected)
	}
	return nil
}

func rewriteEvent(ctx context.Context, w *eventWriter, src rederiveSource, p ParserDeriver, storedID int64, ev Event, states map[string]*rebuiltSession) error {
	sid := SessionID(src.device, p.Agent, ev.NativeID)
	if err := w.ensureSessionRow(ctx, sid, p.Agent, src.device, ev.NativeID); err != nil {
		return fmt.Errorf("store: re-derive source %s: ensure session: %w", src.id, err)
	}
	duplicateOf, err := w.originalOf(ctx, sid, &ev)
	if err != nil {
		return fmt.Errorf("store: re-derive source %s: look up ordinal at offset %d: %w", src.id, ev.Offset, err)
	}
	text := nullString(ev.Text)
	var dup any
	if duplicateOf.Valid {
		text = nil
		dup = duplicateOf.Int64
	}
	metadata := ev.Metadata
	if metadata == "" {
		metadata = "{}"
	}
	var timeMS any
	if ev.HasTime {
		timeMS = ev.TimeMS
	}
	var ordinal any
	if ev.HasOrdinal {
		ordinal = ev.Ordinal
	}
	if _, err := w.write.ExecContext(ctx,
		sid, timeMS, ev.Kind, nullString(ev.Role), nullString(ev.ToolName), text,
		metadata, ordinal, dup, p.OutputVersion, storedID); err != nil {
		return fmt.Errorf("store: re-derive source %s: rewrite record at offset %d: %w", src.id, ev.Offset, err)
	}
	if duplicateOf.Valid {
		return nil
	}

	st := states[sid]
	if st == nil {
		st = &rebuiltSession{id: sid}
		states[sid] = st
	}
	st.add(&ev)
	if st.workspace == "" {
		st.workspace = src.workspace
	}
	if ev.Prompt != "" {
		candidate := promptRef{SourceID: src.id, SourceOffset: ev.Offset}
		kept := promptRef{SourceID: st.promptSource, SourceOffset: st.promptOffset}
		if !st.hasPrompt || candidate.before(kept) {
			st.hasPrompt, st.prompt, st.promptOffset, st.promptSource = true, ev.Prompt, ev.Offset, src.id
		}
	}
	if err := w.insertUsage(ctx, sid, &ev); err != nil {
		return fmt.Errorf("store: re-derive source %s: count usage at offset %d: %w", src.id, ev.Offset, err)
	}
	return nil
}

func finalizeSession(ctx context.Context, tx *sql.Tx, st *rebuiltSession) error {
	var metadata, deviceID string
	if err := tx.QueryRowContext(ctx,
		`SELECT metadata, device_id FROM sessions WHERE id = ?`, st.id).Scan(&metadata, &deviceID); err != nil {
		return fmt.Errorf("store: re-derive session %s: read metadata: %w", st.id, err)
	}
	cwd := st.cwd
	if cwd == "" {
		cwd = st.workspace
	}
	repo := sql.NullString{String: st.repo, Valid: st.repo != ""}
	if !repo.Valid && cwd != "" {
		var err error
		if repo, err = workspaceRepo(ctx, tx, deviceID, cwd); err != nil {
			return fmt.Errorf("store: re-derive session %s: read workspace repository: %w", st.id, err)
		}
	}
	md := map[string]json.RawMessage{}
	if metadata != "" && metadata != "{}" {
		if err := json.Unmarshal([]byte(metadata), &md); err != nil {
			return fmt.Errorf("store: re-derive session %s: session metadata is not a JSON object: %w", st.id, err)
		}
	}
	var firstPrompt any
	if st.hasPrompt {
		firstPrompt = st.prompt
		encoded, err := json.Marshal(promptRef{SourceID: st.promptSource, SourceOffset: st.promptOffset})
		if err != nil {
			return fmt.Errorf("store: re-derive session %s: encode first-prompt reference: %w", st.id, err)
		}
		md["firstPromptRef"] = encoded
	} else {
		delete(md, "firstPromptRef")
	}
	encodedMetadata, err := json.Marshal(md)
	if err != nil {
		return fmt.Errorf("store: re-derive session %s: encode session metadata: %w", st.id, err)
	}
	var started, last any
	if st.hasMin {
		started = st.minMS
	}
	if st.hasMax {
		last = st.maxMS
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET
		   event_count = ?, started_at_ms = ?, last_event_at_ms = ?,
		   cwd = ?, branch = ?, repo = ?, model = ?, first_prompt = ?, metadata = ?
		 WHERE id = ?`,
		st.count, started, last,
		nullString(cwd), nullString(st.branch), repo, nullString(st.model),
		firstPrompt, string(encodedMetadata), st.id); err != nil {
		return fmt.Errorf("store: re-derive session %s: update aggregates: %w", st.id, err)
	}
	return nil
}
