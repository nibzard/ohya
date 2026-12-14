package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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
	sort.Slice(calls, func(i, j int) bool {
		a, b := calls[i], calls[j]
		if a.TimeMS != b.TimeMS {
			return a.TimeMS < b.TimeMS
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		return a.SessionID < b.SessionID
	})
	return calls, claudeTruncated || codexTruncated, errors.Join(err, codexErr)
}

type claudeBlockMeta struct {
	Blocks []struct {
		Type      string         `json:"type"`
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
		return nil, false, fmt.Errorf("claude-code candidate query: %w", err)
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
			return nil, false, fmt.Errorf("claude-code candidate scan: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, fmt.Errorf("claude-code candidate rows: %w", err)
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
			latency := float64(timeMS - call.TimeMS)
			if latency < 0 {
				latency = 0
			}
			call.LatencyMS = latency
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

type codexMcpRecord struct {
	Payload struct {
		Type          string `json:"type"`
		StartedAtMS   int64  `json:"started_at_ms"`
		CompletedAtMS int64  `json:"completed_at_ms"`
		Item          *struct {
			Type      string         `json:"type"`
			Server    string         `json:"server"`
			Tool      string         `json:"tool"`
			Status    string         `json:"status"`
			Arguments map[string]any `json:"arguments"`
			Result    *struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Duration *struct {
				Secs  int64 `json:"secs"`
				Nanos int64 `json:"nanos"`
			} `json:"duration"`
		} `json:"item"`
		Invocation *struct {
			Server    string         `json:"server"`
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
		} `json:"invocation"`
		Duration *struct {
			Secs  int64 `json:"secs"`
			Nanos int64 `json:"nanos"`
		} `json:"duration"`
		Result *struct {
			Ok *struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"Ok"`
			Err json.RawMessage `json:"Err"`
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
	switch {
	case p.Item != nil && p.Item.Server == usageOhyaserver:
		call.Tool = p.Item.Tool
		if query, ok := p.Item.Arguments["query"].(string); ok {
			call.QueryText = query
		}
		if p.Item.Result != nil {
			call.HasResult = true
			for _, content := range p.Item.Result.Content {
				call.ResultBytes += int64(len(content.Text))
			}
		}
		if p.Item.Status == "failed" {
			call.Outcome = "error"
			if p.Item.Result != nil {
				for _, content := range p.Item.Result.Content {
					if strings.Contains(content.Text, usageTimeoutMarker) {
						call.Outcome = "timeout"
					}
				}
			}
		}
		switch {
		case p.CompletedAtMS > 0 && p.StartedAtMS > 0:
			call.LatencyMS = float64(p.CompletedAtMS - p.StartedAtMS)
			call.HasLatency = true
		case p.Item.Duration != nil:
			call.LatencyMS = durationMS(p.Item.Duration.Secs, p.Item.Duration.Nanos)
			call.HasLatency = true
		}
	case p.Invocation != nil && p.Invocation.Server == usageOhyaserver:
		call.Tool = p.Invocation.Tool
		if query, ok := p.Invocation.Arguments["query"].(string); ok {
			call.QueryText = query
		}
		if p.Result != nil && p.Result.Err != nil && string(p.Result.Err) != "null" {
			call.Outcome = "error"
			if strings.Contains(string(p.Result.Err), usageTimeoutMarker) {
				call.Outcome = "timeout"
			}
		}
		if p.Result != nil && p.Result.Ok != nil {
			call.HasResult = true
			for _, content := range p.Result.Ok.Content {
				call.ResultBytes += int64(len(content.Text))
			}
		}
		if p.Duration != nil {
			call.LatencyMS = durationMS(p.Duration.Secs, p.Duration.Nanos)
			call.HasLatency = true
		}
	default:
		return usageCall{}, false
	}
	if call.Tool == "" {
		return usageCall{}, false
	}
	return call, true
}

func durationMS(secs, nanos int64) float64 {
	if secs < 0 || nanos < 0 {
		return 0
	}
	return float64(secs)*1000 + float64(nanos)/1e6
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
		return nil, false, fmt.Errorf("%s session query: %w", agent, err)
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, fmt.Errorf("%s session scan: %w", agent, err)
		}
		sessions = append(sessions, id)
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, fmt.Errorf("%s session rows: %w", agent, err)
	}
	truncated := len(sessions) > limits.MaxSessions
	if truncated {
		sessions = sessions[:limits.MaxSessions]
	}
	return sessions, truncated, nil
}
