package mcpserver

import (
	"fmt"
	"strings"

	"github.com/nibzard/ohya/internal/memory"
)

const GuideRecipesURI = "ohya://guides/recipes"

const coreRecallRecipes = `Recipes (substr/snippet; datetime(col/1000,'unixepoch'); session_id =, no LIKE; search text with MATCH; covering subqueries on events_settled):

Recent sessions:
SELECT id, agent, substr(first_prompt,1,160) AS first_prompt, datetime(last_event_at_ms/1000,'unixepoch') AS last_utc, event_count FROM sessions_settled ORDER BY last_event_at_ms DESC LIMIT 5;

Project sessions (repo=host/path; repo is often NULL: then try cwd/window):
SELECT device_id, agent, cwd, substr(first_prompt,1,160) AS first_prompt, datetime(last_event_at_ms/1000,'unixepoch') AS last_utc FROM sessions_settled
WHERE repo = 'github.com/owner/name' ORDER BY last_event_at_ms DESC LIMIT 10;

By agent/window (claude-code, codex, pi, opencode, antigravity):
SELECT s.id, s.device_id, s.repo, substr(s.first_prompt,1,160) AS first_prompt, datetime(s.last_event_at_ms/1000,'unixepoch') AS last_utc
FROM sessions_settled s WHERE s.agent = 'claude-code' AND s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400)*1000
ORDER BY s.last_event_at_ms DESC LIMIT 20;

Project recent events:
SELECT e.id, e.session_id, datetime(e.time_ms/1000,'unixepoch') AS utc_time, e.kind, e.role, substr(e.text,1,300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id WHERE s.repo = 'github.com/owner/name' ORDER BY ev.time_ms DESC LIMIT 5)
ORDER BY e.time_ms DESC;

Date-bounded recall:
SELECT e.id, e.session_id, datetime(e.time_ms/1000,'unixepoch') AS utc_time, e.kind, e.role, substr(e.text,1,300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400)*1000 AND ev.time_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400)*1000
  ORDER BY ev.time_ms DESC LIMIT 20)
ORDER BY e.time_ms DESC;

Resume, step 1 — repo's last settled session:
SELECT s.id, s.agent, s.device_id, substr(s.first_prompt,1,160) AS first_prompt, datetime(s.last_event_at_ms/1000,'unixepoch') AS last_utc
FROM sessions_settled s WHERE s.repo = 'github.com/owner/name'
ORDER BY s.last_event_at_ms DESC LIMIT 1;

For the latest session in a directory, use sessions with exact cwd, optional agent, and native_id NOT GLOB 'ohya-synthetic:*'. Include active sessions and check ingest health.

Resume, step 2 — newest 50 records oldest-first:
SELECT e.id, datetime(e.time_ms/1000,'unixepoch') AS utc_time, e.kind, e.role, e.tool_name, substr(e.text,1,400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events ev WHERE ev.session_id = 'claude-code:dev1:s1' AND ev.duplicate_of IS NULL ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50)
ORDER BY e.time_ms, e.id;

Full-text search (BM25 + snippet; wrap punctuation terms in double quotes e.g. '"auth-refresh"'):
SELECT e.id, e.session_id, s.agent, s.cwd, datetime(e.time_ms/1000,'unixepoch') AS utc_time, snippet(events_fts,0,'[',']','...',24) AS excerpt
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid JOIN sessions s ON s.id = e.session_id
WHERE events_fts MATCH 'authentication AND refresh' ORDER BY events_fts.rank LIMIT 10;

Recent exact text: bound FTS ids before LIKE. Drop LIKE for word matches. Rowid follows ingest order. The window can omit older hits.
SELECT e.id, e.session_id, substr(e.text,1,400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH '"refresh the token"' ORDER BY rowid DESC LIMIT 1000)
  AND e.text LIKE '%refresh the token%'
ORDER BY e.time_ms DESC LIMIT 40;

Context around a hit:
SELECT e.id, datetime(e.time_ms/1000,'unixepoch') AS utc_time, e.kind, e.role, e.tool_name, substr(e.text,1,400) AS excerpt
FROM events e WHERE e.session_id = 'claude-code:dev1:s1' AND e.duplicate_of IS NULL AND e.id BETWEEN 2-5 AND 2+5 ORDER BY e.id;

Count matching sessions and events:
SELECT count(DISTINCT e.session_id) AS sessions, count(*) AS events
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'authentication AND refresh';

Inspect one record by id:
SELECT id, kind, role, tool_name, datetime(time_ms/1000,'unixepoch') AS utc_time, text FROM events WHERE id = 42;`

func SlimToolDescription(o memory.Options) string {
	o = o.WithDefaults()
	var b strings.Builder
	fmt.Fprintf(&b, `Run one read-only SQL statement (SELECT or read-only PRAGMA; writes/DDL/ATTACH/extensions denied); returns JSON rows.

Bounds: %d rows, %d B JSON, %s deadline, %d concurrent ("truncated": true, truncation_reason). Redaction: [redacted:<kind>], "redactions" count (best-effort; ohya purge deletes). Writer ID: %s

Tables/views (sqlite_master, PRAGMA table_info/index_list, EXPLAIN QUERY PLAN):
- sessions, sessions_settled (idle >=10m, no synthetic rows)(id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt, started_at_ms, last_event_at_ms, event_count, metadata)
- events(id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, raw_json, metadata, ordinal, duplicate_of, parser_version)
- events_settled (idle >=10m, with duplicates); events_fts (FTS5 on text, rowid=events.id); events_cjk_fts (CJK via cjk_bigrams())
- workspaces, sources, session_token_usage, event_annotations, schema_migrations

Invariants:
- For the latest session, query sessions by exact cwd or repo and optional agent; exclude native_id GLOB 'ohya-synthetic:*'. Read its events by session_id. For broad recall use settled views; filter duplicate_of IS NULL.
- id = agent:device_id:native_id; repo = host/path (NULL for worktrees, home, /tmp, no origin: try cwd/time window); *_ms = epoch ms via datetime(col/1000,'unixepoch').
- Quote punctuation in MATCH (e.g. '"auth-refresh"'). Limit FTS ids before joins, sorts, or LIKE. For substrings, scope to a session and time range. For totals, use sum(event_count) in place of count(*) on events.
- Keep results compact (<44 KiB): project substr() on text, first_prompt, and raw_json, and use small LIMIT.

Guides: %s, %s, %s.
`, o.MaxRows, o.MaxOutputBytes, o.Deadline, o.MaxConcurrency, o.WriterID, GuideRecipesURI, GuideGarbageAuditURI, GuideAnalyticsReviewURI)
	return b.String()
}

func RecipesGuide() string {
	return "Core recall SQL recipes for the ohya sql tool.\n\n" + coreRecallRecipes + "\n"
}
