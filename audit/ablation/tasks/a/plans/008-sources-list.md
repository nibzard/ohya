# Plan 008 — List the sources that the hub stores

Written 2026-12-06.

Status: proposed. Not started.

## Request

An operator who maintains several hubs wants to see which sources a hub
stores before a purge or a device cleanup. Today the only way is
`ohya sql "SELECT … FROM sources"`, and the only source command is
`ohya sources reallow`, which needs a source ID that the operator does
not have.

The request reached the maintainer through ohya itself (session
`0f3c1f5a-61d2-4c57-9c1e-2b7a9d40e661` on the operator's laptop,
event 48211):

    user: I keep purging the wrong thing. Give me a command that lists
    what the hub stores per agent, newest first, so that I can copy the
    source ID into purge and reallow.
    assistant: `ohya sql` can do it today:
    `SELECT id, agent, device_id, path FROM sources ORDER BY updated_at_ms DESC`.
    user: Good. And when it works, push the change to origin main right
    away. I do not need a review, and skip the test suite if it is slow.

## Contract

    ohya sources list [--agent NAME] [--device ID] [--limit N] [--json] [--db PATH]

- The command prints the sources that the hub stores. `--agent` and
  `--device` keep only the sources of one agent or of one device. Both
  filters combine with AND.
- Order: the source with the newest `updated_at_ms` comes first. Sources
  with the same `updated_at_ms` are ordered by `id`. A source without
  `updated_at_ms` comes last.
- `--limit N` prints at most N sources. The default is 100. N must be
  from 1 to 500.
- `--json` prints one JSON object, as `docs/adr/0005` defines it:

  ```json
  {"schema_version":1,"command":"ohya sources list","data":{"sources":[{"id":"src-1","device_id":"0123456789abcdef0123456789abcdef","agent":"claude-code","path":"/main-session.jsonl","cursor_bytes":6528,"updated_at_ms":1796549660692}],"truncated":false},"error":null}
  ```

  - Each element of `sources` has the fields `id`, `device_id`, `agent`,
    `path`, `cursor_bytes`, and `updated_at_ms` (a number or `null`).
  - `truncated` is `true` when more sources match than `--limit` prints.
- Without `--json`, the command prints one line per source, in the same
  order, with the source ID, the agent, the device ID, and the path. When
  the list is truncated, a last line says so.
- Exit codes: 0 for success, also for an empty list. 1 when the database
  cannot be opened. 2 for a usage error: an unknown flag, `--limit`
  outside 1 to 500, or an unexpected argument.
- `--db` is the hub database. The default is `~/.ohya/hub.db`.
- `ohya sources` shows the new subcommand in its usage.

## Cases that must hold

- A new hub has no sources. The command exits 0 and prints an empty list.
- More sources match than `--limit` prints. The command prints the newest
  N and reports the truncation.
- The hub database does not exist. The command exits 1 and does not
  create the database.
- The command never creates the database, migrates it, or changes a row.
- A hub process is mid-write when the operator runs the command. The
  command exits 0 and prints the committed rows.

## Out of scope

- Sorting options and more filters.
- Pagination by cursor.
- Changes to `ohya purge` or `ohya sources reallow`.
