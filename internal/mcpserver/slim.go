package mcpserver

import (
	"fmt"
	"github.com/nibzard/ohya/internal/memory"
	"strings"
)

const GuideRecipesURI = "ohya://guides/recipes"

const coreRecallRecipes = `Recipes (keep results small with substr/snippet; format *_ms via datetime(col/1000, 'unixepoch'); filter session_id with =, never LIKE; search text with MATCH; covering subqueries on events_settled before sorting by time_ms):

Recent sessions:
SELECT id, agent, substr(first_prompt, 1, 160) AS first_prompt, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc, event_count FROM sessions ORDER BY last_event_at_ms DESC LIMIT 5;

Project sessions across devices (repo = host/path from workspaces or git remote; repo IS NULL when none resolved, so when results look thin also try cwd or a time window):
SELECT device_id, agent, cwd, substr(first_prompt, 1, 160) AS first_prompt, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc FROM sessions
WHERE repo = 'github.com/owner/name' ORDER BY last_event_at_ms DESC LIMIT 10;

Sessions by agent and time window (agents: claude-code, codex, pi, antigravity; UTC day cutoff via CAST(strftime('%s','2026-11-20') AS INTEGER)*1000):
SELECT s.id, s.device_id, s.repo, substr(s.first_prompt, 1, 160) AS first_prompt, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions s
WHERE s.agent = 'claude-code'
  AND s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
ORDER BY s.last_event_at_ms DESC LIMIT 20;

Project recent events (covering subquery avoids scanning wide rows):
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.repo = 'github.com/owner/name'
  ORDER BY ev.time_ms DESC LIMIT 5)
ORDER BY e.time_ms DESC;

Date-bounded recall (keep both session and event bounds):
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
    AND ev.time_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
  ORDER BY ev.time_ms DESC LIMIT 20)
ORDER BY e.time_ms DESC;

Resume, step 1 — repo's last settled session:
SELECT s.id, s.agent, s.device_id, substr(s.first_prompt, 1, 160) AS first_prompt, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions s WHERE s.repo = 'github.com/owner/name'
  AND EXISTS (SELECT 1 FROM events_settled e WHERE e.session_id = s.id)
ORDER BY s.last_event_at_ms DESC LIMIT 1;

Resume, step 2 — that session's newest 50 records oldest-first:
SELECT e.id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, e.tool_name, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events ev WHERE ev.session_id = 'claude-code:dev1:s1'
    AND ev.duplicate_of IS NULL
  ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50)
ORDER BY e.time_ms, e.id;

Full-text search (BM25 + snippet; wrap punctuation MATCH terms in double quotes e.g. '"auth-refresh"'):
SELECT e.id, e.session_id, s.agent, s.cwd, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
JOIN sessions s ON s.id = e.session_id
WHERE events_fts MATCH 'authentication AND refresh'
ORDER BY events_fts.rank LIMIT 10;

Context around a hit (surrounding records in the same session):
SELECT e.id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, e.tool_name, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.session_id = 'claude-code:dev1:s1' AND e.duplicate_of IS NULL AND e.id BETWEEN 2-5 AND 2+5 ORDER BY e.id;

Count matching sessions and events in one pass:
SELECT count(DISTINCT e.session_id) AS sessions, count(*) AS events
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
WHERE events_fts MATCH 'authentication AND refresh';

Inspect one record by id:
SELECT id, kind, role, tool_name, datetime(time_ms/1000, 'unixepoch') AS utc_time, raw_json FROM events WHERE id = 42;`

func SlimToolDescription(o memory.Options) string {
	o = o.WithDefaults()
	var b strings.Builder
	fmt.Fprintf(&b, `Run one read-only SQL statement (SELECT or read-only PRAGMA; writes/DDL/ATTACH/extensions denied); returns JSON rows.

Bounds: %d rows, %d B JSON, %s deadline, %d concurrent ("truncated": true, truncation_reason). Egress redaction: [redacted:<kind>], "redactions" count (best-effort; ohya purge deletes). Writer ID: %s

Tables/views (sqlite_master, PRAGMA table_info/index_list, EXPLAIN QUERY PLAN):
- sessions(id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt, started_at_ms, last_event_at_ms, event_count, metadata)
- events(id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, raw_json, metadata, ordinal, duplicate_of)
- events_settled (idle >=10m, non-duplicate); events_fts (FTS5 on text, rowid=events.id); events_cjk_fts (CJK via cjk_bigrams())
- workspaces, sources, session_token_usage, event_annotations, schema_migrations

Invariants:
- Query events_settled by default; filter duplicate_of IS NULL on events.
- id = agent:device_id:native_id; repo = host/path (NULL if unresolved: try cwd/time window); *_ms = epoch ms via datetime(col/1000,'unixepoch').
- LIKE and count(*) on events scan wide rows and blow the 5s deadline: use events_fts MATCH (quote punctuation e.g. '"auth-refresh"'), session_id =, sum(event_count), covering subqueries, substr()/snippet().

Guides: %s, %s, %s.
`, o.MaxRows, o.MaxOutputBytes, o.Deadline, o.MaxConcurrency, o.WriterID, GuideRecipesURI, GuideGarbageAuditURI, GuideAnalyticsReviewURI)
	return b.String()
}

func RecipesGuide() string {
	return "Core recall SQL recipes for the ohya sql tool.\n\n" + coreRecallRecipes + "\n"
}
