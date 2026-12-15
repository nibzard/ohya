package main

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nibzard/ohya/internal/store"
)

type usageSession struct {
	ID          string
	Agent       string
	Project     string
	StartedAtMS int64
	LastEventMS int64
	FirstPrompt string
}

func collectSessionEvidence(ctx context.Context, reader *sql.DB, window usageWindow) (available, starts []usageSession, err error) {
	available, err = collectAvailableSessions(ctx, reader, window)
	if err != nil {
		return nil, nil, err
	}
	for _, session := range available {
		if usageSessionClass(session.FirstPrompt) == usageClassShortPrompt {
			starts, err = collectSessionStarts(ctx, reader)
			break
		}
	}
	return available, starts, err
}

func collectAvailableSessions(ctx context.Context, reader *sql.DB, window usageWindow) ([]usageSession, error) {
	sessions, err := usageSessionRows(ctx, reader, `
		SELECT s.id, s.agent, coalesce(s.repo, ''), coalesce(s.cwd, ''),
		       coalesce(s.started_at_ms, 0), coalesce(s.last_event_at_ms, 0), substr(coalesce(s.first_prompt, ''), 1, ?)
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
		SELECT s.id, s.agent, coalesce(s.repo, ''), coalesce(s.cwd, ''),
		       coalesce(s.started_at_ms, 0), coalesce(s.last_event_at_ms, 0), substr(coalesce(s.first_prompt, ''), 1, ?)
		FROM sessions s
		WHERE s.native_id NOT GLOB `+store.SyntheticNativeIDGLOB+`
		  AND s.last_event_at_ms IS NOT NULL AND length(s.first_prompt) BETWEEN 1 AND ?
		  AND s.first_prompt NOT LIKE 'Complete task %'
		  AND s.first_prompt NOT LIKE 'You are running in a deterministic RALF loop%'
		  AND s.first_prompt NOT LIKE 'Plan execution for Looper%'`,
		usageShortPromptChars+1, usageShortPromptChars)
	if err != nil {
		return nil, fmt.Errorf("session start query: %w", err)
	}
	return sessions, nil
}

func usageSessionRows(ctx context.Context, reader *sql.DB, query string, args ...any) ([]usageSession, error) {
	rows, err := reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, ctxErr(ctx, err)
	}
	defer rows.Close()
	var sessions []usageSession
	for rows.Next() {
		var session usageSession
		var repo, cwd string
		if err := rows.Scan(&session.ID, &session.Agent, &repo, &cwd,
			&session.StartedAtMS, &session.LastEventMS, &session.FirstPrompt); err != nil {
			return nil, ctxErr(ctx, err)
		}
		session.Project = repo
		if session.Project == "" {
			session.Project = cwd
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, ctxErr(ctx, err)
	}
	return sessions, nil
}

func usageSessionClass(prompt string) string {
	switch {
	case strings.HasPrefix(prompt, store.TaskRunPromptPrefix):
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
	if (session.StartedAtMS/1000*1000)-previous.LastEventMS >= usageTriggerGapMS || previous.Agent != session.Agent {
		return usageTriggerHit
	}
	return usageTriggerNone
}

func usageClassCounts(available, starts []usageSession, called map[string]bool) (byClass, byTrigger []usageClassCount) {
	classes, triggers := newUsageClassTally(usageSessionClasses), newUsageClassTally(usageTriggerClasses)
	history := make(map[string][]usageSession)
	for _, session := range starts {
		if session.Project != "" {
			history[session.Project] = append(history[session.Project], session)
		}
	}
	for _, sessions := range history {
		sort.Slice(sessions, func(i, j int) bool {
			if sessions[i].LastEventMS != sessions[j].LastEventMS {
				return sessions[i].LastEventMS < sessions[j].LastEventMS
			}
			return sessions[i].ID < sessions[j].ID
		})
	}
	for _, session := range available {
		class := usageSessionClass(session.FirstPrompt)
		classes.add(class, called[session.ID])
		if class == usageClassShortPrompt {
			sessions := history[session.Project]
			cutoff := (session.StartedAtMS / 1000 * 1000) - usageSettledLagMS
			i := sort.Search(len(sessions), func(i int) bool { return sessions[i].LastEventMS > cutoff })
			var previous usageSession
			if i > 0 {
				previous = sessions[i-1]
			}
			triggers.add(usageTriggerClass(session, previous), called[session.ID])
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
