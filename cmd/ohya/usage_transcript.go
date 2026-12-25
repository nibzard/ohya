package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func collectTranscriptCalls(ctx context.Context, reader *sql.DB, window usageWindow, limits usageLimits) ([]usageCall, bool, error) {
	claudeCalls, claudeTruncated, err := collectClaudeCodeCalls(ctx, reader, window, limits)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return nil, false, err
	}
	codexCalls, codexTruncated, codexErr := collectCodexCalls(ctx, reader, window, limits)
	if codexErr != nil && !errors.Is(codexErr, context.DeadlineExceeded) {
		return nil, false, codexErr
	}
	calls := append(claudeCalls, codexCalls...)
	slices.SortFunc(calls, func(a, b usageCall) int {
		return cmp.Or(cmp.Compare(a.TimeMS, b.TimeMS), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.SessionID, b.SessionID))
	})
	return calls, claudeTruncated || codexTruncated, errors.Join(err, codexErr)
}

type claudeBlockMeta struct {
	Blocks []struct {
		Name      string         `json:"name"`
		ID        string         `json:"id"`
		Input     map[string]any `json:"input"`
		ToolUseID string         `json:"tool_use_id"`
		IsError   *bool          `json:"is_error"`
	} `json:"blocks"`
}

func collectClaudeCodeCalls(ctx context.Context, reader *sql.DB, window usageWindow, limits usageLimits) ([]usageCall, bool, error) {
	rows, err := reader.QueryContext(ctx, `
		SELECT e.session_id, s.device_id, e.time_ms, e.metadata
		FROM events_fts f
		JOIN events e ON e.id = f.rowid AND e.duplicate_of IS NULL
		JOIN sessions s ON s.id = e.session_id
		WHERE events_fts MATCH ?
		  AND s.agent = ?
		  AND e.time_ms >= ? AND e.time_ms <= ?
		ORDER BY e.id
		LIMIT ?`,
		usageFTSMatch, usageClaudeAgent, window.SinceMS, window.UntilMS, limits.MaxCalls+1)
	if err != nil {
		return nil, false, fmt.Errorf("claude-code candidate query: %w", ctxErr(ctx, err))
	}
	defer rows.Close()
	type candidate struct {
		sessionID string
		deviceID  string
		timeMS    int64
		metadata  string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.sessionID, &c.deviceID, &c.timeMS, &c.metadata); err != nil {
			return nil, false, fmt.Errorf("claude-code candidate scan: %w", ctxErr(ctx, err))
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("claude-code candidate rows: %w", ctxErr(ctx, err))
	}
	truncated := len(candidates) > limits.MaxCalls
	if truncated {
		candidates = candidates[:limits.MaxCalls]
	}
	var calls []usageCall
	for _, c := range candidates {
		if ctx.Err() != nil {
			return calls, truncated, ctx.Err()
		}
		var meta claudeBlockMeta
		if err := json.Unmarshal([]byte(c.metadata), &meta); err != nil {
			continue
		}
		for _, block := range meta.Blocks {
			if !strings.HasPrefix(block.Name, "mcp__ohya__") || block.ID == "" {
				continue
			}
			call := usageCall{
				Agent:     usageClaudeAgent,
				DeviceID:  c.deviceID,
				SessionID: c.sessionID,
				Week:      isoWeek(c.timeMS),
				Tool:      strings.TrimPrefix(block.Name, "mcp__ohya__"),
				TimeMS:    c.timeMS,
				Outcome:   "no_result",
			}
			if query, ok := block.Input["query"].(string); ok {
				call.QueryText = query
			}
			pairClaudeResult(ctx, reader, &call, block.ID)
			calls = append(calls, call)
			if len(calls) >= limits.MaxCalls {
				return calls, true, nil
			}
		}
	}
	return calls, truncated, nil
}

func pairClaudeResult(ctx context.Context, reader *sql.DB, call *usageCall, callID string) {
	rows, err := reader.QueryContext(ctx, `
		SELECT e.time_ms, e.metadata, e.raw_json
		FROM events e
		WHERE e.session_id = ? AND e.duplicate_of IS NULL
		  AND e.time_ms >= ? AND e.metadata LIKE ?
		ORDER BY e.time_ms, e.id
		LIMIT 6`,
		call.SessionID, call.TimeMS, `%"`+callID+`"%`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var timeMS int64
		var metadata, raw string
		if err := rows.Scan(&timeMS, &metadata, &raw); err != nil {
			return
		}
		var meta claudeBlockMeta
		if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
			continue
		}
		for _, block := range meta.Blocks {
			if block.ToolUseID != callID {
				continue
			}
			result, ok := claudeResultText(raw, callID)
			if !ok {
				continue
			}
			call.LatencyMS = float64(max(0, timeMS-call.TimeMS))
			call.HasLatency = true
			call.ResultBytes = int64(len(result))
			call.HasResult = true
			call.Outcome = "ok"
			if block.IsError != nil && *block.IsError {
				call.Outcome = "error"
				if strings.Contains(result, usageTimeoutMarker) {
					call.Outcome = "timeout"
				}
			}
			return
		}
	}
}

func claudeResultText(raw, callID string) (string, bool) {
	var record struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return "", false
	}
	var blocks []struct {
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(record.Message.Content, &blocks); err != nil {
		return "", false
	}
	for _, block := range blocks {
		if block.ToolUseID != callID {
			continue
		}
		var text string
		if err := json.Unmarshal(block.Content, &text); err == nil {
			return text, true
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(block.Content, &parts); err != nil {
			return "", false
		}
		var texts []string
		for _, part := range parts {
			if part.Type == "text" {
				texts = append(texts, part.Text)
			}
		}
		return strings.Join(texts, "\n"), true
	}
	return "", false
}

type codexDuration struct {
	Secs  int64 `json:"secs"`
	Nanos int64 `json:"nanos"`
}

type codexToolResult struct {
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
}

func (r codexToolResult) bytes() int64 {
	var total int64
	for _, content := range r.Content {
		total += int64(len(content.Text))
	}
	return total
}

type codexMcpRecord struct {
	Payload struct {
		StartedAtMS   int64 `json:"started_at_ms"`
		CompletedAtMS int64 `json:"completed_at_ms"`
		Item          *struct {
			Server    string           `json:"server"`
			Tool      string           `json:"tool"`
			Status    string           `json:"status"`
			Arguments map[string]any   `json:"arguments"`
			Result    *codexToolResult `json:"result"`
			Duration  *codexDuration   `json:"duration"`
		} `json:"item"`
		Invocation *struct {
			Server    string         `json:"server"`
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
		} `json:"invocation"`
		Duration *codexDuration `json:"duration"`
		Result   *struct {
			Ok  *codexToolResult `json:"Ok"`
			Err json.RawMessage  `json:"Err"`
		} `json:"result"`
	} `json:"payload"`
}

func collectCodexCalls(ctx context.Context, reader *sql.DB, window usageWindow, limits usageLimits) ([]usageCall, bool, error) {
	sessions, truncated, err := windowSessions(ctx, reader, usageCodexAgent, window, limits)
	if err != nil {
		return nil, false, err
	}
	var calls []usageCall
	for _, sessionID := range sessions {
		if ctx.Err() != nil {
			return calls, truncated, ctx.Err()
		}
		rows, err := reader.QueryContext(ctx, `
			SELECT e.session_id, s.device_id, e.time_ms, e.raw_json
			FROM events e JOIN sessions s ON s.id = e.session_id
			WHERE e.session_id = ? AND e.kind = 'event_msg' AND e.duplicate_of IS NULL
			  AND e.time_ms >= ? AND e.time_ms <= ?
			  AND (
			    (json_extract(e.raw_json, '$.payload.type') = 'item_completed'
			     AND json_extract(e.raw_json, '$.payload.item.type') = 'McpToolCall'
			     AND json_extract(e.raw_json, '$.payload.item.server') = ?
			    ) OR (
			     json_extract(e.raw_json, '$.payload.type') = 'mcp_tool_call_end'
			     AND json_extract(e.raw_json, '$.payload.invocation.server') = ?
			    ))
			ORDER BY e.id`,
			sessionID, window.SinceMS, window.UntilMS, usageOhyaserver, usageOhyaserver)
		if err != nil {
			return calls, truncated, fmt.Errorf("codex call query: %w", err)
		}
		for rows.Next() {
			var sessionID, deviceID, raw string
			var timeMS int64
			if err := rows.Scan(&sessionID, &deviceID, &timeMS, &raw); err != nil {
				rows.Close()
				return nil, false, fmt.Errorf("codex call scan: %w", err)
			}
			call, ok := codexCallFromRecord(raw, sessionID, deviceID, timeMS)
			if !ok {
				continue
			}
			calls = append(calls, call)
			if len(calls) >= limits.MaxCalls {
				rows.Close()
				return calls, true, nil
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			if ctx.Err() != nil {
				return calls, truncated, ctx.Err()
			}
			return nil, false, fmt.Errorf("codex call rows: %w", err)
		}
		rows.Close()
	}
	return calls, truncated, nil
}

func codexCallFromRecord(raw, sessionID, deviceID string, timeMS int64) (usageCall, bool) {
	var record codexMcpRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return usageCall{}, false
	}
	call := usageCall{
		Agent:     usageCodexAgent,
		DeviceID:  deviceID,
		SessionID: sessionID,
		Week:      isoWeek(timeMS),
		TimeMS:    timeMS,
		Outcome:   "ok",
	}
	p := record.Payload
	var arguments map[string]any
	var result *codexToolResult
	var duration *codexDuration
	failure := ""
	switch {
	case p.Item != nil && p.Item.Server == usageOhyaserver:
		call.Tool, arguments, result, duration = p.Item.Tool, p.Item.Arguments, p.Item.Result, p.Item.Duration
		if p.Item.Status == "failed" {
			call.Outcome = "error"
			if result != nil {
				for _, content := range result.Content {
					failure += content.Text + "\n"
				}
			}
		}
	case p.Invocation != nil && p.Invocation.Server == usageOhyaserver:
		call.Tool, arguments, duration = p.Invocation.Tool, p.Invocation.Arguments, p.Duration
		if p.Result != nil {
			result = p.Result.Ok
			if p.Result.Err != nil && string(p.Result.Err) != "null" {
				call.Outcome = "error"
				failure = string(p.Result.Err)
			}
		}
	}
	if call.Tool == "" {
		return usageCall{}, false
	}
	if strings.Contains(failure, usageTimeoutMarker) {
		call.Outcome = "timeout"
	}
	call.QueryText, _ = arguments["query"].(string)
	if result != nil {
		call.HasResult = true
		call.ResultBytes = result.bytes()
	}
	switch {
	case p.Item != nil && p.CompletedAtMS > 0 && p.StartedAtMS > 0:
		call.HasLatency = true
		call.LatencyMS = float64(p.CompletedAtMS - p.StartedAtMS)
	case duration != nil:
		call.HasLatency = true
		call.LatencyMS = durationMS(*duration)
	}
	return call, true
}

func durationMS(d codexDuration) float64 {
	if d.Secs < 0 || d.Nanos < 0 {
		return 0
	}
	return float64(d.Secs)*1000 + float64(d.Nanos)/1e6
}

func windowSessions(ctx context.Context, reader *sql.DB, agent string, window usageWindow, limits usageLimits) ([]string, bool, error) {
	rows, err := reader.QueryContext(ctx, `
		SELECT id FROM sessions
		WHERE agent = ? AND last_event_at_ms >= ?
		  AND (started_at_ms IS NULL OR started_at_ms <= ?)
		ORDER BY id
		LIMIT ?`,
		agent, window.SinceMS, window.UntilMS, limits.MaxSessions+1)
	if err != nil {
		return nil, false, fmt.Errorf("%s session query: %w", agent, ctxErr(ctx, err))
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, fmt.Errorf("%s session scan: %w", agent, ctxErr(ctx, err))
		}
		sessions = append(sessions, id)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("%s session rows: %w", agent, ctxErr(ctx, err))
	}
	truncated := len(sessions) > limits.MaxSessions
	if truncated {
		sessions = sessions[:limits.MaxSessions]
	}
	return sessions, truncated, nil
}
