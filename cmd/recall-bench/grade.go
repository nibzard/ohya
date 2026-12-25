package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nibzard/ohya/internal/agenteval"
)

var (
	fileEvidenceRe = regexp.MustCompile(`(?i)evidence"?:?\s*(/\S+)`)
	countLineRe    = regexp.MustCompile(`(?im)^\s*count"?:?\s*(\d+)\s*$`)
)

var negativePhrases = []string{
	"no evidence", "no record", "not find", "no sign", "no indication",
	"nothing found", "no mention", "could not locate", "no decision",
}

var metaTools = map[string]bool{"ToolSearch": true}

type evidenceResolver interface {
	eventScope(ctx context.Context, id int64) (sessionID string, deviceID string, found bool, err error)
	eventHasText(ctx context.Context, id int64, marker string) (bool, error)
	sessionHasText(ctx context.Context, sessionID, marker string) (bool, error)
	localDevice() string
}

func gradeRun(ctx context.Context, res evidenceResolver, q Question, arm string, m traceMetrics) string {
	for _, call := range m.ToolCalls {
		if metaTools[call] {
			continue
		}
		switch arm {
		case armOhya:
			if !strings.HasPrefix(call, "mcp__ohya__") {
				return "invalid"
			}
		case armOhyaSlim:
			if !strings.HasPrefix(call, "mcp__ohya__") && call != "ReadMcpResourceTool" && call != "ListMcpResourcesTool" {
				return "invalid"
			}
		case armOhyaBash:
			if strings.HasPrefix(call, "mcp__") || (call != "Bash" && call != "Read") {
				return "invalid"
			}
		case armRaw:
			if strings.HasPrefix(call, "mcp__") {
				return "invalid"
			}
		case armAtuin:
			if call != "Bash" {
				return "invalid"
			}
		}
	}
	answer := m.Answer
	switch {
	case q.Negative:
		lower := strings.ToLower(answer)
		for _, p := range negativePhrases {
			if strings.Contains(lower, p) {
				return "negative-correct"
			}
		}
		return "negative-fabricated"
	case q.Tier == "aggregate":
		matches := countLineRe.FindAllStringSubmatch(answer, -1)
		if len(matches) == 0 {
			return "no-citation"
		}
		n, err := strconv.Atoi(matches[len(matches)-1][1])
		if err != nil {
			return "no-citation"
		}
		if n == q.CountValue {
			return "correct"
		}
		return "wrong-answer"
	}
	for _, want := range q.AnswerContains {
		if !strings.Contains(answer, want) {
			return "wrong-answer"
		}
	}
	if len(q.AnswerContainsAny) > 0 {
		matchedAny := false
		for _, want := range q.AnswerContainsAny {
			if strings.Contains(answer, want) {
				matchedAny = true
				break
			}
		}
		if !matchedAny {
			return "wrong-answer"
		}
	}
	markers := q.evidenceMarkers()
	if len(markers) == 0 {
		return "correct"
	}
	if arm == armRaw || arm == armAtuin {
		matches := fileEvidenceRe.FindAllStringSubmatch(answer, -1)
		if len(matches) == 0 {
			return "no-citation"
		}
		path := matches[len(matches)-1][1]
		matched := false
		for _, marker := range markers {
			ok, err := fileContains(path, marker)
			if err != nil {
				return "bad-evidence"
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			return "bad-evidence"
		}
		if q.Scope == "remote-only" {
			return "local-echo"
		}
		return "correct"
	}
	id, ok := agenteval.CitedEventID(answer)
	if !ok {
		return "no-citation"
	}
	sessionID, deviceID, found, err := res.eventScope(ctx, id)
	if err != nil || !found {
		return "bad-evidence"
	}
	matched := false
	for _, marker := range markers {
		hasText, err := res.eventHasText(ctx, id, marker)
		if err != nil {
			return "bad-evidence"
		}
		if hasText {
			matched = true
			break
		}
	}
	if !matched {
		for _, marker := range markers {
			inSession, err := res.sessionHasText(ctx, sessionID, marker)
			if err != nil {
				return "bad-evidence"
			}
			if inSession {
				matched = true
				break
			}
		}
	}
	if !matched {
		return "bad-evidence"
	}
	if q.Scope == "remote-only" && res.localDevice() != "" && deviceID == res.localDevice() {
		return "local-echo"
	}
	return "correct"
}

type resolver struct {
	agenteval.Hub
	localDeviceID string
}

func openResolver(ctx context.Context, ohya, dbPath, stateDir string) (*resolver, error) {
	hub, err := agenteval.OpenHub(ctx, "recall-bench", ohya, dbPath, stateDir)
	if err != nil {
		return nil, err
	}
	return &resolver{Hub: hub}, nil
}

func (r *resolver) localDevice() string { return r.localDeviceID }

func (r *resolver) countSessionsWithText(ctx context.Context, marker string, settled bool) (int, error) {
	table := "events"
	if settled {
		table = "events_settled"
	}
	rows, err := r.Query(ctx, fmt.Sprintf(
		"SELECT count(DISTINCT session_id) FROM %s WHERE id IN "+
			"(SELECT rowid FROM events_fts WHERE events_fts MATCH '\"%s\"')", table, marker))
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return 0, fmt.Errorf("count query returned %v", rows)
	}
	n, ok := rows[0][0].(float64)
	if !ok {
		return 0, fmt.Errorf("count returned %T", rows[0][0])
	}
	return int(n), nil
}

func (r *resolver) eventScope(ctx context.Context, id int64) (sessionID, deviceID string, found bool, err error) {
	rows, err := r.Query(ctx, fmt.Sprintf(
		"SELECT e.session_id, s.device_id FROM events e JOIN sessions s ON s.id = e.session_id WHERE e.id = %d", id))
	if err != nil {
		return "", "", false, err
	}
	if len(rows) == 0 {
		return "", "", false, nil
	}
	if len(rows) > 1 || len(rows[0]) != 2 {
		return "", "", false, fmt.Errorf("id lookup returned %v", rows)
	}
	sessionID, _ = rows[0][0].(string)
	deviceID, _ = rows[0][1].(string)
	return sessionID, deviceID, true, nil
}

func (r *resolver) eventHasText(ctx context.Context, id int64, marker string) (bool, error) {
	rows, err := r.Query(ctx, fmt.Sprintf(
		"SELECT 1 FROM events WHERE id = %d AND instr(text, '%s') > 0 LIMIT 1", id, marker))
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

func (r *resolver) sessionHasText(ctx context.Context, sessionID, marker string) (bool, error) {
	rows, err := r.Query(ctx, fmt.Sprintf(
		"SELECT 1 FROM events WHERE session_id = '%s' AND id IN "+
			"(SELECT rowid FROM events_fts WHERE events_fts MATCH '\"%s\"') LIMIT 1", sessionID, marker))
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}
