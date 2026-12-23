package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nibzard/ohya/internal/mcpserver"
)

func SkillPath(o ClientOptions, c Client) (string, error) {
	var dir string
	switch c.Name {
	case "claude":
		getenv := o.Getenv
		if getenv == nil {
			getenv = os.Getenv
		}
		dir = getenv("CLAUDE_CONFIG_DIR")
		if dir == "" {
			dir = filepath.Join(o.Home, ".claude")
		}
	case "codex", "pi", "agy":
		if c.Config == "" {
			return "", fmt.Errorf("%s configuration path is empty", c.Name)
		}
		dir = filepath.Dir(c.Config)
	default:
		return "", fmt.Errorf("unsupported client %s", c.Name)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s skill root %q must be absolute", c.Name, dir)
	}
	return filepath.Join(dir, "skills", "ohya", "SKILL.md"), nil
}

func SkillContent() []byte {
	var b strings.Builder
	b.WriteString(`---
name: ohya
description: >-
  Shared local-first memory across Claude Code, Codex, Pi, Antigravity, and OpenCode sessions
  on all paired devices. Use when recalling prior decisions, handoffs, debugging
  history, unfinished work, cross-device context, or auditing and marking stale
  ohya history for owner purge.
---

# ohya — Shared Agent Memory

`)
	b.WriteString(mcpserver.MemoryInstructions)
	b.WriteString(`

## Querying ohya

- **Interactive recall (default):** call the MCP ` + "`sql`" + ` and ` + "`annotate`" + ` tools.
- **Scripted / shell-first pipelines:** run ` + "`ohya sql --json '<query>'`" + ` (or ` + "`-`" + ` for stdin) for queries and ` + "`ohya annotate --json '{\"operations\":[...]}'`" + ` (or ` + "`-`" + ` for stdin) to upsert or delete event annotations (add ` + "`--remote`" + ` on a joined device). Both route through the same engine, read-only SQLite authorizer, 500-row and 5 s query bounds, with a byte limit that depends on the client, egress secret redaction, ADR 0019 content policy, and hub-derived ` + "`writer_id`" + ` as the MCP tools. Never open ` + "`hub.db`" + ` directly with ` + "`sqlite3`" + `.
- **Keep results small & fast:** use ` + "`snippet(events_fts, 0, '[', ']', '...', 24)`" + ` for FTS matches, ` + "`substr(first_prompt, 1, 160)`" + ` for session lists, ` + "`datetime(col/1000, 'unixepoch')`" + ` for readable UTC times, ` + "`session_id = '...'`" + ` (indexed; never ` + "`LIKE '%...'`" + `), and covering subqueries over ` + "`events_settled`" + ` before sorting by ` + "`time_ms`" + `.
- **FTS5 quoting:** wrap punctuation-bearing terms (hyphens, slashes, apostrophes) in double quotes such as ` + "`'\"auth-refresh\"'`" + `.

## Why code exists

When the reason for a line or a commit is unclear, read the commit message and its git notes first. When they do not answer, run "The session behind a commit" in "Analytics and Security Review Playbook" below.

## Start and end of work

At the start of work in a repository, read back once. The recipes are in "Analytics and Security Review Playbook" below.

1. Run "The last close-out note of a repository" with the ` + "`repo`" + ` of the repository, or with ` + "`cwd`" + ` when ` + "`repo`" + ` is NULL. The row is the note that the last session left: its status, summary, decisions, lessons, and open work.
2. When no row returns, run "The handoff check at the start of work". An idle time of 7 days or more, or an ` + "`agent`" + ` that is not yours, is a trigger. Then run "Session handoff" for that id.
3. Check the drift with read-only git since the time of the row. Do not trust the note over the repository.

At the end of a session that changed files, made a decision, or left work open, leave a close-out note for the next session:

1. Run "The current session and its newest event" with your current session ID. Use the exact ID from the client, or construct it from the native ID, agent, and current writer ID in the sql tool description. If you cannot establish that identity or the query returns no event ID, skip the note.
2. Call ` + "`annotate`" + ` once with that event id:

{"operations":[{"op":"upsert","event_id":123456,"namespace":"session","key":"close-out","value":{"status":"done","summary":"What changed, and why.","decisions":["A decision and its reason."],"lessons":["What failed, and what to do instead."],"open_work":["The next step, with its file or command."]}}]}

` + "`status`" + ` is ` + "`done`" + `, ` + "`partial`" + `, or ` + "`blocked`" + `. Keep the note under 2 KB. Write what you can point to in the repository or in this session. When a person asks "what did we learn", read the notes of the repository with the first recipe and a larger limit.

## Core Recall Recipes

For "last session here", use the exact working directory and include active sessions. Add an agent filter when the user names one. Exclude your own live session when choosing a handoff, then read the chosen session by exact session ID from events. Check ingest health before concluding that history is missing.

` + "```sql" + `
SELECT id, device_id, agent, cwd, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc,
       EXISTS (SELECT 1 FROM sessions_settled WHERE id = s.id) AS settled
FROM sessions s WHERE cwd = '/path/to/project' AND agent = 'antigravity'
  AND native_id NOT GLOB 'ohya-synthetic:*'
ORDER BY last_event_at_ms DESC, id DESC LIMIT 5;
` + "```" + `

Find this project's sessions across all devices (settled sessions only: idle at least 10 minutes, without the internal ` + "`ohya-synthetic:`" + ` companions):

` + "```sql" + `
SELECT device_id, agent, cwd, substr(first_prompt, 1, 160) AS first_prompt, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions_settled WHERE repo = 'github.com/owner/name'
ORDER BY last_event_at_ms DESC LIMIT 10;
` + "```" + `

A repo filter skips every session whose ` + "`repo`" + ` is NULL. That is normal for ephemeral worktrees, for sessions in the home directory or under ` + "`/tmp`" + `, and for local repositories without an ` + "`origin`" + ` remote. When the results look thin, also try a ` + "`cwd`" + ` filter or the agent and time window recipe below. Read ` + "`sessions`" + ` itself for recent scoped lookups, totals, audits, or a session you name by ID.

Find settled sessions by agent and time window (` + "`claude-code`" + `, ` + "`codex`" + `, ` + "`pi`" + `, ` + "`opencode`" + `, ` + "`antigravity`" + `):

` + "```sql" + `
SELECT s.id, s.device_id, s.repo, substr(s.first_prompt, 1, 160) AS first_prompt, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions_settled s
WHERE s.agent = 'claude-code'
  AND s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
ORDER BY s.last_event_at_ms DESC LIMIT 20;
` + "```" + `

Full-text search with centered match snippet (relevance order):

` + "```sql" + `
SELECT e.id, e.session_id, s.agent, s.cwd, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
JOIN sessions s ON s.id = e.session_id
WHERE events_fts MATCH 'authentication AND refresh'
ORDER BY events_fts.rank LIMIT 10;
` + "```" + `

Newest full-text hits (apply ` + "`LIMIT`" + ` inside the ` + "`events_fts`" + ` subquery; ` + "`rowid`" + ` follows ingest order, not ` + "`time_ms`" + `, so a late-syncing device can sit out of order; the outer ` + "`ORDER BY e.time_ms DESC`" + ` sorts only that bounded set — widen the inner ` + "`LIMIT`" + ` or use ` + "`rank`" + ` when order matters):

` + "```sql" + `
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
       substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'authentication AND refresh'
               ORDER BY rowid DESC LIMIT 200)
ORDER BY e.time_ms DESC LIMIT 40;
` + "```" + `

Exact text within recent candidates. Use whole words for the full-text search, then apply the substring filter only to those ids. The inner limit can omit older hits. If evidence is missing, narrow to a likely session and time range, then use the substring filter. Use that approach for substrings inside a word.

` + "```sql" + `
SELECT e.id, e.session_id, substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts
               WHERE events_fts MATCH '"refresh the token"'
               ORDER BY rowid DESC LIMIT 1000)
  AND e.text LIKE '%refresh the token%'
ORDER BY e.time_ms DESC, e.id DESC LIMIT 40;
` + "```" + `

Page one or more sessions by ` + "`id`" + ` (the covering subquery sorts ids on ` + "`events_session_time`" + ` instead of reading wide rows into a temporary B-tree; advance ` + "`ev.id > last_id`" + ` for the next page):

` + "```sql" + `
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events_settled ev
  WHERE ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2') AND ev.id > 0
  ORDER BY ev.id LIMIT 50)
  AND e.duplicate_of IS NULL
ORDER BY e.id;
` + "```" + `

Read surrounding records around a hit in the same session:

` + "```sql" + `
SELECT e.id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, e.tool_name, substr(e.text, 1, 400) AS excerpt
FROM events e
WHERE e.session_id = 'claude-code:dev1:s1'
  AND e.duplicate_of IS NULL
  AND e.id BETWEEN 2-5 AND 2+5
ORDER BY e.id;
` + "```" + `

Count matching sessions and events in one pass:

` + "```sql" + `
SELECT count(DISTINCT e.session_id) AS sessions, count(*) AS events
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
WHERE events_fts MATCH 'authentication AND refresh';
` + "```" + `

## Garbage Audit Playbook

`)
	b.WriteString(mcpserver.GarbageAuditGuide())
	b.WriteString("\n## Analytics and Security Review Playbook\n\n")
	b.WriteString(mcpserver.AnalyticsReviewGuide("<your-writer-id>"))
	return []byte(b.String())
}

var skillClients = []string{"claude", "codex", "pi", "agy"}

func skillReceiptPath(state, name string) string {
	return filepath.Join(state, "setup", "skills", name+".json")
}

func ApplySkill(o ClientOptions, c Client) (bool, error) {
	path, err := SkillPath(o, c)
	if err != nil {
		return false, err
	}
	receipt := skillReceiptPath(o.State, c.Name)
	if _, err := os.Lstat(receipt); errors.Is(err, os.ErrNotExist) {
		if ownerPath, ownerReceipt, ok := sharedSkillOwner(o.State, c.Name, path); ok {
			path, receipt = ownerPath, ownerReceipt
		}
	}
	return ApplyFile(path, receipt, SkillContent())
}

func sharedSkillOwner(state, name, path string) (string, string, bool) {
	target, err := os.Stat(path)
	if err != nil {
		return "", "", false
	}
	for _, other := range skillClients {
		if other == name {
			continue
		}
		receipt := skillReceiptPath(state, other)
		r, err := loadFileReceipt(receipt)
		if err != nil {
			continue
		}
		owned, err := os.Stat(r.Path)
		if err == nil && os.SameFile(owned, target) {
			return r.Path, receipt, true
		}
	}
	return "", "", false
}

func RemoveSkill(state, name string) (bool, error) {
	if !slices.Contains(skillClients, name) {
		return false, fmt.Errorf("unsupported client %s", name)
	}
	receipt := skillReceiptPath(state, name)
	r, err := loadFileReceipt(receipt)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	changed, err := RemoveFile(receipt)
	if err != nil {
		return changed, err
	}
	_ = os.Remove(filepath.Dir(r.Path))
	return changed, nil
}
