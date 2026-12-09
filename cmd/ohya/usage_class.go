package main

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type usageSession struct {
	ID          string
	Agent       string
	DeviceID    string
	Project     string
	StartedAtMS int64
	FirstPrompt string
}

func collectSessionEvidence(ctx context.Context, reader *sql.DB, window usageWindow) (available, starts []usageSession, err error) {
	available, err = collectAvailableSessions(ctx, reader, window)
	if err != nil {
		return nil, nil, err
	}
	if starts, err = collectSessionStarts(ctx, reader); err != nil {
		return nil, nil, err
	}
	return available, starts, nil
}

func collectAvailableSessions(ctx context.Context, reader *sql.DB, window usageWindow) ([]usageSession, error) {
	sessions, err := usageSessionRows(ctx, reader, `
		SELECT s.id, s.agent, s.device_id, coalesce(s.repo, ''), coalesce(s.cwd, ''),
		       coalesce(s.started_at_ms, 0), substr(coalesce(s.first_prompt, ''), 1, ?)
		FROM sessions s
		WHERE s.agent = ? AND s.last_event_at_ms >= ?
		  AND (s.started_at_ms IS NULL OR s.started_at_ms <= ?)
		  AND EXISTS (
		    SELECT 1 FROM events e
		    WHERE e.session_id = s.id AND e.kind = 'attachment'
		      AND e.time_ms <= ?
		      AND json_extract(e.raw_json, '$.attachment.type') IN ('prompt_snapshot', 'deferred_tools_delta')
		      AND (e.raw_json LIKE '%mcp__ohya__sql%' OR e.raw_json LIKE '%mcp__ohya__annotate%')
		    LIMIT 1)
		ORDER BY s.id`,
		usageShortPromptChars+1, usageClaudeAgent, window.SinceMS, window.UntilMS, window.UntilMS)
	if err != nil {
		return nil, fmt.Errorf("availability query: %w", err)
	}
	return sessions, nil
}

func collectSessionStarts(ctx context.Context, reader *sql.DB) ([]usageSession, error) {
	sessions, err := usageSessionRows(ctx, reader, `
		SELECT s.id, s.agent, s.device_id, coalesce(s.repo, ''), coalesce(s.cwd, ''),
		       coalesce(s.started_at_ms, 0), substr(coalesce(s.first_prompt, ''), 1, ?)
		FROM sessions s
		WHERE s.native_id NOT LIKE 'ohya-synthetic:%'
		ORDER BY s.id`,
		usageShortPromptChars+1)
	if err != nil {
		return nil, fmt.Errorf("session start query: %w", err)
	}
	return sessions, nil
}

func usageSessionRows(ctx context.Context, reader *sql.DB, query string, args ...any) ([]usageSession, error) {
	rows, err := reader.QueryContext(ctx, query, args...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	defer rows.Close()
	var sessions []usageSession
	for rows.Next() {
		var session usageSession
		var repo, cwd string
		if err := rows.Scan(&session.ID, &session.Agent, &session.DeviceID, &repo, &cwd,
			&session.StartedAtMS, &session.FirstPrompt); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		session.Project = repo
		if session.Project == "" {
			session.Project = cwd
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return sessions, nil
}

func usageSessionClass(prompt string) string {
	switch {
	case strings.HasPrefix(prompt, "Complete task "):
		return usageClassLooperTask
	case prompt != "" && utf8.RuneCountInString(prompt) <= usageShortPromptChars:
		return usageClassShortPrompt
	}
	return usageClassOther
}

func usageTriggerClass(session, previous usageSession) string {
	if previous.ID == "" {
		return usageTriggerFirst
	}
	longGap := session.StartedAtMS > 0 && previous.StartedAtMS > 0 &&
		session.StartedAtMS-previous.StartedAtMS >= usageTriggerGapMS
	if longGap || previous.DeviceID != session.DeviceID || previous.Agent != session.Agent {
		return usageTriggerHit
	}
	return usageTriggerNone
}

func usageClassCounts(available, starts []usageSession, called map[string]bool) (byClass, byTrigger []usageClassCount) {
	classes, triggers := newUsageClassTally(usageSessionClasses), newUsageClassTally(usageTriggerClasses)
	shortPrompt := map[string]bool{}
	for _, session := range available {
		class := usageSessionClass(session.FirstPrompt)
		classes.add(class, called[session.ID])
		if class == usageClassShortPrompt {
			shortPrompt[session.ID] = true
		}
	}
	ordered := append([]usageSession(nil), starts...)
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		if a.StartedAtMS != b.StartedAtMS {
			return a.StartedAtMS < b.StartedAtMS
		}
		return a.ID < b.ID
	})
	previous := map[string]usageSession{}
	for _, session := range ordered {
		if usageSessionClass(session.FirstPrompt) != usageClassShortPrompt {
			continue
		}
		if shortPrompt[session.ID] {
			triggers.add(usageTriggerClass(session, previous[session.Project]), called[session.ID])
		}
		if session.Project != "" {
			previous[session.Project] = session
		}
	}
	return classes.rows, triggers.rows
}

type usageClassTally struct {
	rows  []usageClassCount
	index map[string]int
}

func newUsageClassTally(classes []string) *usageClassTally {
	tally := &usageClassTally{rows: make([]usageClassCount, len(classes)), index: map[string]int{}}
	for i, class := range classes {
		tally.rows[i].Class = class
		tally.index[class] = i
	}
	return tally
}

func (t *usageClassTally) add(class string, called bool) {
	row := &t.rows[t.index[class]]
	row.Sessions++
	if called {
		row.Called++
	}
}
