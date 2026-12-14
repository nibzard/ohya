package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
)

var oracleCJKTriggers = []string{"event_cjk_fts_delete", "event_cjk_fts_insert"}

func oracleReDerive(ctx context.Context, d *DB, parsers []ParserDeriver) error {
	byAgent, err := rederiveBindings(parsers)
	if err != nil {
		return err
	}
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("oracle: begin: %w", err)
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
			return fmt.Errorf("oracle agent %s: read versions: %w", agent, err)
		}
		if !maxV.Valid || maxV.Int64 > int64(p.OutputVersion) || minV.Int64 >= int64(p.OutputVersion) {
			continue
		}
		rebuild = append(rebuild, agent)
	}
	if len(rebuild) == 0 {
		return nil
	}
	for _, agent := range rebuild {
		if err := oracleClearDerived(ctx, tx, agent); err != nil {
			return err
		}
	}
	states := map[string]*rebuiltSession{}
	for _, agent := range rebuild {
		if err := oracleWalkAgent(ctx, tx, byAgent[agent], states); err != nil {
			return err
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(states)) {
		if err := finalizeSession(ctx, tx, states[sid]); err != nil {
			return err
		}
	}
	for _, agent := range rebuild {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM sessions WHERE agent = ?
			   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.session_id = sessions.id)`, agent); err != nil {
			return fmt.Errorf("oracle agent %s: drop empty sessions: %w", agent, err)
		}
	}
	for _, step := range []string{
		`INSERT INTO events_fts(events_fts) VALUES ('delete-all')`,
		`INSERT INTO events_fts(rowid, text) SELECT id, text FROM events WHERE text IS NOT NULL AND length(text) > 0`,
	} {
		if _, err := tx.ExecContext(ctx, step); err != nil {
			return fmt.Errorf("oracle: rebuild events_fts: %w", err)
		}
	}
	if err := oracleRebuildCJKIndex(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func oracleClearDerived(ctx context.Context, tx *sql.Tx, agent string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE events SET duplicate_of = id
		 WHERE ordinal IS NOT NULL AND duplicate_of IS NULL
		   AND source_id IN (SELECT id FROM sources WHERE agent = ?)`, agent); err != nil {
		return fmt.Errorf("oracle agent %s: reset replay originals: %w", agent, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_token_usage
		 WHERE session_id IN (SELECT id FROM sessions WHERE agent = ?)`, agent); err != nil {
		return fmt.Errorf("oracle agent %s: clear token totals: %w", agent, err)
	}
	return nil
}

type oracleSource struct {
	id          string
	device      string
	path        string
	firstNative string
	workspace   string
}

type oracleRecord struct {
	id     int64
	offset int64
	raw    string
}

func oracleWalkAgent(ctx context.Context, tx *sql.Tx, p ParserDeriver, states map[string]*rebuiltSession) error {
	payloads, err := prepareArrivalPayloadReader(ctx, tx)
	if err != nil {
		return fmt.Errorf("oracle agent %s: %w", p.Agent, err)
	}
	defer payloads.Close()
	w, err := prepareEventWriter(ctx, tx, payloads,
		`UPDATE events SET
		   session_id = ?, time_ms = ?, kind = ?, role = ?, tool_name = ?, text = ?,
		   metadata = ?, ordinal = ?, duplicate_of = ?, parser_version = ?
		 WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("oracle agent %s: %w", p.Agent, err)
	}
	defer w.Close()
	srcRows, err := tx.QueryContext(ctx,
		`SELECT id, device_id, path, first_native_id, workspace_path FROM sources WHERE agent = ? ORDER BY id`, p.Agent)
	if err != nil {
		return fmt.Errorf("oracle agent %s: list sources: %w", p.Agent, err)
	}
	var sources []oracleSource
	for srcRows.Next() {
		var s oracleSource
		var firstNative, workspace sql.NullString
		if err := srcRows.Scan(&s.id, &s.device, &s.path, &firstNative, &workspace); err != nil {
			srcRows.Close()
			return fmt.Errorf("oracle agent %s: read source: %w", p.Agent, err)
		}
		s.firstNative = firstNative.String
		s.workspace = workspace.String
		sources = append(sources, s)
	}
	if err := srcRows.Err(); err != nil {
		srcRows.Close()
		return fmt.Errorf("oracle agent %s: list sources: %w", p.Agent, err)
	}
	srcRows.Close()

	for _, src := range sources {
		native := src.firstNative
		lastOffset := int64(-1)
		for {
			var page []oracleRecord
			evRows, err := tx.QueryContext(ctx,
				`SELECT id, source_offset, raw_json FROM events
				 WHERE source_id = ? AND source_offset > ? ORDER BY source_offset LIMIT 128`,
				src.id, lastOffset)
			if err != nil {
				return fmt.Errorf("oracle source %s: read records: %w", src.id, err)
			}
			for evRows.Next() {
				var e oracleRecord
				if err := evRows.Scan(&e.id, &e.offset, &e.raw); err != nil {
					evRows.Close()
					return fmt.Errorf("oracle source %s: read record: %w", src.id, err)
				}
				page = append(page, e)
			}
			if err := evRows.Err(); err != nil {
				evRows.Close()
				return fmt.Errorf("oracle source %s: read records: %w", src.id, err)
			}
			evRows.Close()
			if len(page) == 0 {
				break
			}
			if lastOffset == -1 && page[0].offset > 0 && native == "" {
				if err := tx.QueryRowContext(ctx,
					`SELECT s.native_id FROM events e JOIN sessions s ON s.id = e.session_id
					 WHERE e.id = ?`, page[0].id).Scan(&native); err != nil {
					return fmt.Errorf("oracle source %s: read first retained native ID: %w", src.id, err)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE sources SET first_native_id = ? WHERE id = ?`,
					native, src.id); err != nil {
					return fmt.Errorf("oracle source %s: update first native ID: %w", src.id, err)
				}
			}
			for _, e := range page {
				firstNative := native
				if e.offset == 0 {
					firstNative = ""
				}
				ev, err := p.Derive(DeriveInput{
					Agent: p.Agent, SourceID: src.id, SourcePath: src.path, SourceOffset: e.offset,
					RawJSON: e.raw, FirstNativeID: firstNative,
				})
				if err != nil {
					return fmt.Errorf("oracle source %s: record at offset %d: %w", src.id, e.offset, err)
				}
				if err := checkDerived(p, ev, e.id, e.offset, e.raw); err != nil {
					return fmt.Errorf("oracle source %s: %w", src.id, err)
				}
				if e.offset == 0 && ev.NativeID != src.firstNative {
					if _, err := tx.ExecContext(ctx,
						`UPDATE sources SET first_native_id = ? WHERE id = ?`,
						ev.NativeID, src.id); err != nil {
						return fmt.Errorf("oracle source %s: update first native ID: %w", src.id, err)
					}
					src.firstNative = ev.NativeID
				}
				native = ev.NativeID
				lastOffset = e.offset
				if err := oracleRewriteEvent(ctx, w, src, p, e.id, ev, states); err != nil {
					return err
				}
			}
			if len(page) < 128 {
				break
			}
		}
	}
	return nil
}

func oracleRewriteEvent(ctx context.Context, w *eventWriter, src oracleSource, p ParserDeriver, storedID int64, ev Event, states map[string]*rebuiltSession) error {
	sid := SessionID(src.device, p.Agent, ev.NativeID)
	if err := w.ensureSessionRow(ctx, sid, p.Agent, src.device, ev.NativeID); err != nil {
		return fmt.Errorf("oracle source %s: ensure session: %w", src.id, err)
	}
	duplicateOf, err := w.originalOf(ctx, sid, &ev)
	if err != nil {
		return fmt.Errorf("oracle source %s: look up ordinal at offset %d: %w", src.id, ev.Offset, err)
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
		return fmt.Errorf("oracle source %s: rewrite record at offset %d: %w", src.id, ev.Offset, err)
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
		return fmt.Errorf("oracle source %s: count usage at offset %d: %w", src.id, ev.Offset, err)
	}
	return nil
}

func oracleRebuildCJKIndex(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name IN (`+
			placeholders(len(oracleCJKTriggers))+`)`, stringArgs(oracleCJKTriggers)...)
	if err != nil {
		return fmt.Errorf("oracle: read the CJK index triggers: %w", err)
	}
	var definitions []string
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			rows.Close()
			return fmt.Errorf("oracle: read the CJK index trigger: %w", err)
		}
		definitions = append(definitions, definition)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("oracle: read the CJK index triggers: %w", err)
	}
	for _, trigger := range oracleCJKTriggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER `+trigger); err != nil {
			return fmt.Errorf("oracle: drop CJK index trigger %s: %w", trigger, err)
		}
	}
	for _, step := range []string{
		`INSERT INTO events_cjk_fts(events_cjk_fts) VALUES ('delete-all')`,
		`DELETE FROM event_cjk`,
		`INSERT INTO event_cjk(event_id, bigrams)
		 SELECT id, b FROM (
		   SELECT id, cjk_bigrams(text) AS b FROM events WHERE text IS NOT NULL AND length(text) > 0)
		 WHERE b <> ''`,
		`INSERT INTO events_cjk_fts(rowid, bigrams) SELECT event_id, bigrams FROM event_cjk`,
	} {
		if _, err := tx.ExecContext(ctx, step); err != nil {
			return fmt.Errorf("oracle: rebuild the CJK index: %w", err)
		}
	}
	for _, definition := range definitions {
		if _, err := tx.ExecContext(ctx, definition); err != nil {
			return fmt.Errorf("oracle: restore CJK index triggers: %w", err)
		}
	}
	return nil
}
