# 0021: OpenCode source through an append-only mirror

Status: accepted, 2026-11-29 (T158). Supersedes the per-session
`sources.cursor_bytes` sketch in the spike note
(`/notes/2026-11-27-opencode-source-spike.md`).

## Context

OpenCode 2.x stores sessions in SQLite (`opencode.db`), not in append-only
files. The store contract is byte-oriented: a batch is contiguous, each
record ends at `offset + len(raw_json) + 1`, and the hub stores the
cursor as `sources.cursor_bytes`. The spike proposed a sequence number as
the cursor. That breaks the contract, and it would force changes to
`validateBatch`, the uploader, and the sync model.

Rows also change after insert: 27 of 31 `session_message` rows in the
local database had `time_updated > time_created`. A reader must not trust
a row before OpenCode completes it.

## Decision

1. **A mirror turns the database into the file shape ohya already
   handles.** `internal/opencode` reads `session_v2` and `session_message`
   with a read-only connection (`mode=ro`, `query_only`) and appends one
   JSON line per complete message to `<state>/opencode/<session id>.jsonl`.
   The first line is a `session` header with the directory and project.
   Every other line wraps the original `data` JSON with `sessionID`, `seq`,
   `messageID`, `type`, and `timeCreated`. No other table is read, so
   credential tables are never opened.
2. **Complete messages only.** A `user` or `idle` row is complete on
   insert. An `assistant` row is complete when `data.time.completed` is
   set. The exporter stops at the first incomplete row, so a line is
   written once and never changes.
3. **The mirror is the cursor.** The exporter reads the last `seq` from
   the mirror file, trims a partial last line after a crash, and appends
   rows with a larger `seq`. It keeps no other state. Deleting the mirror
   rebuilds the same bytes, because the header holds only stable fields and
   the lines hold no volatile ones.
4. **The existing pipeline does the rest.** `ohya ingest` and `ohya join`
   watch the mirror directory like any agent root. Offsets, partial lines,
   replay, exclusion, upload, purge, and doctor need no new code. The agent
   name is `opencode`, and a parser (`internal/opencode`) normalizes each
   line. Each line carries its own `sessionID`, so no record depends on an
   earlier one.
5. **Scope.** Only the v2 tables (`session_v2`, `session_message`) are
   mirrored. The legacy `session`, `message`, and `part` tables, and the
   `event` log, are not. An unsupported database (a missing required table)
   is reported on stderr and does not stop other agents. Skipped sessions
   and exporter failures degrade a one-shot import and appear in capture
   status. An older hub can refuse this agent until the device reconnects
   to an upgraded hub.
6. **Exclusion.** `--exclude` matches the database path. A match skips
   OpenCode. `--opencode-db ''` disables it.

## Consequences

- Each mirrored session is stored twice on the device, once in OpenCode
  and once as the mirror. The mirror is small next to the hub.
- A later change to a row that the exporter already wrote is not seen. The
  hub keeps the first complete version. If a row shrinks (a smaller
  `max(seq)` than the mirror), the mirror stays as is.
- If OpenCode rewrites an exported row while the mirror is lost, a rebuilt
  mirror differs, and the hub reports the source as diverged, as for any
  rewritten file.
- A message that never completes (a crashed assistant turn) blocks later
  messages of that session until it completes. This favors no skipped data
  over freshness.
- A new OpenCode schema surfaces as a named error, not silent loss.
- No sync or authorization state changes, so no TLA+ model changes.
