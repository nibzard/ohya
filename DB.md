# ohya — Database plan

[001_initial.sql](internal/store/migrations/001_initial.sql) is the authoritative initial DDL. It defines
the ingestion, annotation and FTS5 tables; [002_session_token_usage.sql](internal/store/migrations/002_session_token_usage.sql)
adds the per-response token totals; [003_event_ordinal.sql](internal/store/migrations/003_event_ordinal.sql)
adds `events.ordinal` and `events.duplicate_of` for replay deduplication across source files;
[004_parser_output_version.sql](internal/store/migrations/004_parser_output_version.sql)
adds `events.parser_version`, the parser output version marker (see "Re-derivation");
[005_ordinal_dedup_by_content.sql](internal/store/migrations/005_ordinal_dedup_by_content.sql)
rekeys that deduplication by content (see the invariant below);
[006_events_settled_view.sql](internal/store/migrations/006_events_settled_view.sql)
creates `events_settled`, the view over sessions idle at least 10 minutes
(see "Settled events");
[007_workspaces.sql](internal/store/migrations/007_workspaces.sql)
adds `workspaces`, the device-observed repository of each session working
directory, and the `sessions (device_id, cwd)` index (see "Repository
derivation");
[008_purged_sources.sql](internal/store/migrations/008_purged_sources.sql)
adds `purged_sources`, the tombstones of owner-purged sources (see
"Source lifecycle" and [ADR 0013](docs/adr/0013-owner-scoped-session-purge.md));
[009_source_workspace.sql](internal/store/migrations/009_source_workspace.sql)
adds `workspace_path` to `sources` and `purged_sources`, the device-observed
workspace of a source (see "Repository derivation" and
[ADR 0018](docs/adr/0018-device-observed-source-workspace.md)). It also drops
`sources.file_identity`, which no write path filled, and adds the index
`events_source_parser_version` on `events(source_id, parser_version)`. The
`parser_versions` check of `ohya doctor` uses that index to find the oldest
and newest parser output versions for each agent without reading raw events;
[010_local_ingest_devices.sql](internal/store/migrations/010_local_ingest_devices.sql)
adds `local_ingest_devices`. On startup, `ohya ingest` records its device ID
in this database even when there are no new events. `ohya serve` uses those
IDs in diagnostics so that clients can identify hub-local sessions across
separate state directories. The migration leaves the table empty because
pre-upgrade session rows do not identify which process wrote them. Starting
`ingest` with its existing state identifies older sessions under that ID.

[011_event_duplicate_references.sql](internal/store/migrations/011_event_duplicate_references.sql)
adds a partial index on non-null `events.duplicate_of`. Purge uses it to
detach references across sources. SQLite uses it to check the foreign key
when it deletes an event.

[012_fts_porter.sql](internal/store/migrations/012_fts_porter.sql)
recreates `events_fts` with the `porter unicode61` tokenizer and rebuilds
it from `events`. A query for `refactor` now matches `refactoring`, and
`parsers` matches `parser`. The insert and delete triggers on `events` are
unchanged. The index covers the same text as before, so recall recipes
and the quoting rule for punctuation-bearing terms (see Search example)
apply unchanged. Stemming also widens matches, and a quoted phrase is stemmed
too. Check the excerpt when the exact wording matters.
The rebuild is the cost of the upgrade: on a copy of the 18.4 GB hub at
schema 10 (2.9 million events), migrations 011 and 012 together took
14 min 47 s with 19 MB resident memory, and the database file did not
grow. Plan for about 10 minutes of that for migration 012 and keep the
usual recovery point free space (about 20 GB).

[013_cjk_search.sql](internal/store/migrations/013_cjk_search.sql) adds CJK
search ([ADR 0020](docs/adr/0020-cjk-search.md)). `event_cjk` holds one row
for each event whose text contains a Chinese, Japanese kana, or ideograph
run: the overlapping two-character strings of each run, separated by `zz`
between runs. `events_cjk_fts` is an external-content FTS5 index over it.
The SQL function `cjk_bigrams(text)` derives the strings. The store
registers it on every connection it opens, so a database must be written
through ohya. Triggers on `events` keep `event_cjk` in step on insert and
delete. No trigger runs on update, so re-derivation (see "Re-derivation")
updates `event_cjk` for each row whose text changes. Hangul stays on `events_fts`, because
Korean has spaces. The migration scans every event once to backfill. On a
copy of the 18.4 GB hub (2.9 million events) it took 5 min 50 s with 21 MB
resident memory, while the machine was under load, and the file did not
grow.

[014_query_indexes.sql](internal/store/migrations/014_query_indexes.sql)
adds four indexes for store lookups that read a whole table before this
migration. `event_annotations(namespace, key)` serves the plan of a purge
that uses `--marked`. `event_annotations(writer_id)`,
`sources(device_id, agent)`, and `sessions(device_id)` serve
`store.DeviceIDKnown`, and `sources(device_id, agent)` also serves
`store.SourcesWithoutWorkspace`.
The migration does not read `events`. On a synthetic database with 100,000
sources, 200,000 sessions, and 300,000 annotations, more than ten times the
sources and the sessions of the deployed hub, it took 2.4 s to 8.3 s across
three runs and grew the file by 19 MB.
[015_sessions_agent_recent.sql](internal/store/migrations/015_sessions_agent_recent.sql)
adds `sessions(agent, last_event_at_ms DESC)`. `ohya sessions --agent`, and
the Recall tab of `Ohya.app` when you filter by agent, read the newest
sessions through it instead of a full scan of `sessions` and a sort. On a
copy of the 8,208 sessions of the deployed hub, a cold run of the
filtered query took 5.6 s without the index under disk load, and a warm
run took 7 ms; the walk through an index took under 1 ms. Building the
index on that copy took 0.4 s. The migration does not read `events`.
`ohya sessions` orders by `last_event_at_ms DESC, id DESC`, so that
`sessions_recent`, `sessions_repo_recent`, and this index serve it. The
order is the same as the earlier `COALESCE(last_event_at_ms,
started_at_ms, 0)`, because ingest and re-derive set `started_at_ms` and
`last_event_at_ms` from the same timed events: one is NULL exactly when
the other is NULL, and a NULL sorts last in a descending order.
[016_sessions_settled_view.sql](internal/store/migrations/016_sessions_settled_view.sql)
creates `sessions_settled`, the view over sessions idle at least 10 minutes
without the synthetic companion sessions (see "Settled events"). Do not
duplicate the DDL here. Every recall recipe that lists sessions reads it,
and `ohya sessions` reads the settled state of each listed session from
it. The audit recipes and the token totals of the analytics guide read
`sessions`, as before.
The migration runs one `CREATE VIEW` and reads no table, so its cost
does not depend on the size of the hub. Measured on a full-size copy of
the deployed hub (2026-12-07; 8,286 sessions: 7,395 settled and 891
companion): every listing recipe selects the same index through the view
as through `sessions`, and the warm median of a listing is 26 µs to
191 µs through the view (15 µs to 152 µs through `sessions`). Two
queries cost more. The listing for the device with the most sessions
takes 5.9 ms through the view and 5.6 ms through `sessions`, because it
reads and sorts about 4,500 rows. `count(*) FROM sessions_settled`
takes 4.6 ms, against 0.03 ms on `sessions`, because it evaluates the
cutoff on each session. `ohya sessions` reads the settled state of its
20 rows from the view in 0.08 ms (0.06 ms with the cutoff computed in
the query).
[017_settled_views_without_or.sql](internal/store/migrations/017_settled_views_without_or.sql)
defines the cutoff of `events_settled` and `sessions_settled` as
`(last_event_at_ms > cutoff) IS NOT 1`. Before, each view used
`last_event_at_ms IS NULL OR last_event_at_ms <= cutoff`. The new
predicate is true for a NULL timestamp and for a timestamp that is not
newer than the cutoff, so the two forms select the same rows.
With the `OR`, the planner answered a read of a whole view or of a time
window of `events_settled` with a multi-index OR over `sessions_recent`,
then one seek into `events` for each settled session. Now the plan passes
once over each table and has no multi-index OR. A query that names a
session, a repository, or a device reads the same index with both forms.
A time window without such a filter costs more: the plan scans
`events_session_time` and looks up the session of each record in the
window. On a synthetic hub with 2,000 sessions and 80,000 records
(2026-12-13; warm, best of three), a window of 10 minutes with the text of
the records took 2.7 ms, against 1.3 ms with the `OR`; a window of one day
took 10.5 ms, against 1.3 ms. `count(*) FROM sessions_settled` took
0.11 ms, against 0.17 ms. The migration runs two `CREATE VIEW` statements
and reads no table. The `sql` tool refuses a statement whose plan has a
multi-index OR, because SQLite then keeps the rowid of each visited row
in memory ([ADR 0026](docs/adr/0026-statement-memory-budget.md)). The
migration keeps the two views available to that tool. A writer of a
release without migration 017, such as v0.10.0, fails to open a hub at
schema 17 with `migration 017 is applied but missing from the binary`.
A reader of this version that opens a hub below schema 17 refuses a read
of a whole settled view or of a time window through `events_settled`,
because the old views produce a multi-index OR. A writer of this version
removes the cause when it applies the migration.
[018_event_ids.sql](internal/store/migrations/018_event_ids.sql) adds
`event_ids`, the mark that keeps the id of a deleted event from naming a
new event. `events.id` is the rowid, and SQLite gives the rowid of the
newest deleted row to the next insert. After a purge deleted the newest
event, the next record took its id, and an annotate operation that carried
the old id marked the unrelated record. The table holds one row. The write
path takes the id of each new row from `event_ids.next_id`, and the trigger
`events_id_insert` keeps that value above the id of every row that a write
stores. `events` keeps its DDL: `AUTOINCREMENT` needs a rebuild of the
table that holds every record. The migration reads the largest stored id
once, and each stored record costs one read and one update of the
single-row table.
[019_sessions_settled_exact_prefix.sql](internal/store/migrations/019_sessions_settled_exact_prefix.sql)
defines the companion filter of `sessions_settled` as
`native_id NOT GLOB 'ohya-synthetic:*'`. `LIKE` ignores the case of ASCII
letters, so the view also hid a real session whose native ID differed from
the prefix in case only. The purge planner used the same `LIKE`, so no
selector could select that session, while its guard in Go compares with
case and counts it as a real session. `GLOB` compares with case, so the
view, the planner, and the guard now select the same sessions. The
migration runs one `DROP VIEW` and one `CREATE VIEW` and reads no table.
Databases ship with releases: v0.1.0 and v0.1.1 ship schema 6, v0.1.2 and
v0.2.0 ship schema 7, v0.3.0, v0.4.0, v0.5.0, v0.5.1, v0.6.0, v0.6.1, v0.7.0, and v0.7.1 ship schema 8,
v0.8.0 ships schema 9, v0.8.1 through v0.8.3 ship schema 10, v0.8.4 ships schema 11,
v0.8.5 ships schema 14, v0.8.6 ships schema 15, v0.9.0 and v0.10.0 ship schema 16, and v0.11.0 and v0.12.0 ship schema 19
([release-operations](docs/release-operations.md)), so databases at released schemas exist outside
this repository and can arrive for upgrade at any time. Migrations 001 and 002 were the pre-release
baseline; every schema change after a release arrives as a new migration file.

## Migrations

Migrations are versioned SQL files in `internal/store/migrations/NNN_name.sql`, embedded in the binary.
`store.Open` applies pending migrations in version order on the single writer before the database is used.
Each applied migration is recorded in `schema_migrations (version, name, checksum, applied_at_ms)`;
the runner owns that table, not a migration file. Migration files hold schema and data changes only.
Connection settings live in `internal/store` code, because SQLite cannot switch journal mode inside a
transaction and `PRAGMA foreign_keys` is a no-op there.

Upgrade policy:

1. Add a new `NNN_name.sql` with the next version number. Never edit, rename, renumber or delete a
   file that any database may already have applied.
2. Each pending migration and its `schema_migrations` row commit in one transaction. A failed migration
   rolls back completely; the next run resumes at the first pending version. The transaction takes the
   write lock first and reads `schema_migrations` again. Two processes that open the same database at
   the same time, such as the memory service and the hub service, then apply each migration once: the
   second process waits for the first and finds the migration recorded. `ohya setup` applies the
   pending migrations itself after the recovery point and before it starts the memory service
   ([ADR 0008](docs/adr/0008-integrated-setup.md), "Recovery points"), so that no migration runs
   inside a starting service. It does so only for a database whose recorded schema it can
   read; any other file is left to the service.
3. Every open verifies applied history. A checksum mismatch, a migration missing from the binary, or a
   new file numbered below the newest applied version is an error, never a silent upgrade.
4. Migration file names match `NNN_name.sql` with a unique three-digit version. `store.SchemaVersion`
   reports the newest embedded version without opening a database.
5. Databases ship with every release, so released schemas exist in the wild: v0.1.0 and v0.1.1
   ship schema 6; v0.1.2 and v0.2.0 ship schema 7; v0.3.0, v0.4.0, v0.5.0, v0.5.1, v0.6.0, v0.6.1, v0.7.0, and v0.7.1 ship schema 8; v0.8.0 ships schema 9; v0.8.1 through v0.8.3 ship schema 10; v0.8.4 ships schema 11; v0.8.5 ships schema 14; v0.8.6 ships schema 15; v0.9.0 and v0.10.0 ship schema 16; v0.11.0 and v0.12.0 ship schema 19. Test every new migration by upgrading a database from
   each released schema, not only by fresh creation. `internal/store/migrate_released_test.go`
   owns that test: it builds a database at each schema listed in `releasedSchemas` from the
   embedded migration bytes, seeds rows a released write path could have written, and upgrades
   through `store.Open` to the current version, so a migration numbered above every released
   schema still runs as an upgrade, never only as fresh creation. The same change that publishes
   a release adds it to `releasedSchemas` and to this item's list;
   `TestReleasedSchemasMatchPublishedTags` fails `make check` wherever the published tags are
   visible when the list falls behind or a shipped migration file no longer matches its
   released bytes.
6. Keep this file in step with the migration list in the same change, so a review can diff policy
   against DDL.

## Connections and durability

All writes — ingestion, annotations, migrations — go through the single writer connection that
`store.Open` configures with WAL journaling, `synchronous = FULL`, foreign keys and a busy timeout.
Every connection of the writer also sets `journal_size_limit` to 64 MiB. The limit does not stop the
write-ahead log from growing while a reader holds an old snapshot. At the first commit after a
checkpoint that completes, SQLite cuts a larger log file to the limit. Without the limit, the file
keeps its largest size until the hub closes.
Readers get separate read-only connections (`mode=ro`) with foreign keys enabled. The settings apply
to every pooled connection, and `store.Open` verifies them before use. Open the writer first and keep
it open while readers run: a read-only connection cannot create the database or recover the
write-ahead log.

SQLite keeps its temporary files, such as the file of a large sort, in one
directory for each process: `ohya-sqlite-<pid>` with mode 0700 under
`TMPDIR`, or else under `/var/tmp`, `/usr/tmp`, or `/tmp`. `store.Open` and
`store.OpenReadOnly` select this directory once per process. They remove
the directories of processes that no longer run from these parents, then
set `SQLITE_TMPDIR` to the directory before they open a connection. The
removal keeps a directory of another user, a directory whose name holds
no process number, and a directory of a process that still runs. SQLite
removes a temporary file from its directory when it creates the file, so
the directory holds no entry while the process runs. On Linux, SQLite
creates the file without a name, and `/proc/self/fd` of the process
still lists it. The memory budget of the `sql` tool reads the sizes of
these files ([ADR 0026](docs/adr/0026-statement-memory-budget.md)). An
existing directory of the same name is used again only when this user
owns it and its mode is 0700. A directory with other permissions, a regular file, or a
symbolic link is refused, and the next parent is tried. When every parent
fails, the open fails.

`store.SQLiteTempDir` gives the directory again to each statement of the
memory budget that needs it, and it checks the directory each time
(2026-12-13). When another process removed the directory, it creates the
directory again under the same name and in the same parent. When a file
or a directory of another user takes its place, it tries the next parent
and sets `SQLITE_TMPDIR` again. When every parent fails, the statement
fails with an error that names the directory. SQLite holds a temporary
file open after it loses its name, so a sort in progress continues, and
the memory budget reads the size of that file through `/proc`
(`TestSQLiteTempDirIsCreatedAgainAfterRemoval`,
`TestSQLiteTempDirMovesWhenAFileTakesItsPlace`).

The removal by process number knows the processes of one PID namespace
only. A directory of a process in another namespace, for example a
container that shares this temporary directory, can hold the number of a
process that no longer runs here. The removal then deletes a directory
in use. That sort continues, because its file stays open.

The text encoding of a database that `store.Open` creates is UTF-8.
`store.Open` does not refuse a database in UTF-16: it applies the pending
migrations and the encoding stays UTF-16. The memory budget of the `sql`
tool still holds in such a database ([ADR 0026](docs/adr/0026-statement-memory-budget.md),
"The text encoding of the database"): SQLite holds each value in memory
in UTF-8, so its limits apply to that form.

Every `store.DB` from `store.Open` holds one bounded read-only pool next to
its writer: at most 8 connections are open and 4 stay idle, and a ninth
request waits for a free connection. The read-only store methods read through
that pool, so they do not wait for the writer connection: `SourceState`,
`SourceStateForDevice`, `ProbeSourcesForDevice`, `PendingWorkspaces`,
`SourcesWithoutWorkspace`, `DeviceIDKnown`, `LocalIngestDevices`, and
`PlanPurge`. A probe of a device's sources, a source state read, and a purge
plan each read inside one read transaction, so a source that the owner
re-admits between two of their reads cannot give a contradictory answer.
`store.DB.Reader()` still returns a separate read-only pool with the same
bounds, for a caller that closes it itself. `store.DB.Close` closes the
reader pool first and the writer last. SQLite checkpoints the write-ahead log
and removes the WAL file when the last connection to the database closes, and
a read-only connection cannot do that: if a reader outlives the writer, every
committed row stays in the WAL file.

The busy timeout is 5 s. Each transaction of the store waits up to that time for the write lock
that another process holds, such as a backup tool, another service, or a migration. The writer
begins each transaction immediate (`_txlock=immediate`), so it takes the write lock before it
reads. A single write statement and a migration wait in the same way. A lock held for longer fails
the transaction with `database is locked`, and the caller retries: the hub makes three attempts in
about 15 s and sends no acknowledgment, and the ingest service reads the same bytes again on its
next pass. A context that ends does not shorten the wait. The plan of a purge (`PlanPurge`) reads
through the read-only pool, so it takes no write lock. Driver parameters
with a leading underscore apply to every pooled connection; `mode=ro` reaches SQLite when it opens
the file. `store.OpenReadOnly` serves the commands that only read, such as `ohya doctor` and a
local `ohya recall`, and the checks of `ohya setup`: it opens an existing hub database in WAL mode
with one read-only pool of the same bounds, applies no migrations, and has no writer.

An up-to-date database needs no write lock to open. The open waits only when a migration is
pending, because each migration begins immediate, or when SQLite answers a conflict between two
processes that open the same database at once without the busy timeout. `store.Open` repeats its
attempt on a busy error until one busy timeout has passed since the attempt that first failed,
and returns the error with a hint. `store.OpenReadOnly` repeats its attempt in the same way; it
has no option to wait. A read-only connection does not wait for a write transaction, so a
migration does not block it. A connection in the exclusive locking mode blocks it, and so does a
recovery of the write-ahead log that another process runs. An attempt of a read-only connection
waits one busy timeout inside SQLite, so the window ends with that attempt, and the error names
the lock. `store.WaitForLock(report)` removes that limit: the open then
repeats its attempt until its context ends and calls `report` after a busy attempt, at most once
per busy timeout. `ohya mcp`, `ohya serve`, `ohya rederive`, and the ingest service open with it.
The option also removes the limit for the transactions that the store begins for those callers:
the begin of each chunk of a re-derive pass and the record of a local ingest device repeat their
attempt until the write lock is free or the context ends. The other one-shot commands and
`ohya setup` open without it. A context that ends does not shorten
the wait of one attempt, so an open that is stopped during the wait returns up to one busy timeout
later.

| Table | Meaning |
|---|---|
| `sessions` | Device/agent/native session identity and observed aggregates |
| `sources` | Watched file path, authoritative committed byte cursor, and device-observed workspace |
| `events` | One immutable original JSONL record and normalized searchable fields |
| `session_token_usage` | Token counts of one API response, keyed by session and message ID |
| `event_annotations` | Agent-written JSON values keyed by event, namespace, key and writer |
| `events_fts` | Porter-stemmed search index over event text, maintained transactionally |
| `event_cjk`, `events_cjk_fts` | Bigram strings of Chinese and Japanese runs, and their search index |
| `events_settled` | View over `events` holding only records of sessions idle at least 10 minutes |
| `sessions_settled` | View over `sessions` holding the sessions idle at least 10 minutes, without the synthetic companion sessions |
| `workspaces` | Write-once repository observation for one session working directory on one device |
| `purged_sources` | Tombstone of one owner-purged source; refuses the write path until the owner re-admits it |
| `local_ingest_devices` | Device ID of each local `ohya ingest` host that writes into this database |
| `event_ids` | One row; `next_id` stays above the id of every event that a write stored, deleted or not |

`store.Backup` copies the hub to a new file through the SQLite backup API. `ohya setup` uses it for
a recovery point ([ADR 0008](docs/adr/0008-integrated-setup.md), "Recovery points"), and the deep
check of `ohya doctor` uses the same API for its private copy. The copy holds one read transaction
on the source from the first step to the last. The destination is a file path, and a relative path
is resolved against the working directory before the file is created. A step that finds the
database busy or locked waits 1 ms and tries again, until the time budget of the copy ends. After
the copy, the backup sets the destination to `delete` journal mode and verifies the mode, so the
file stands alone without a write-ahead log.

## Source lifecycle

A source moves through three states ([ADR 0013](docs/adr/0013-owner-scoped-session-purge.md)):

```text
registered --ohya purge --apply--> purged --ohya sources reallow--> registered (at the purged cursor)
```

- **registered**: the `sources` row exists and the write path accepts batches.
- **purged**: an owner purge deleted the session's rows — events,
  annotations, token totals, the sessions row, orphaned `workspaces` rows
  whose `(device_id, path)` no remaining session references, and the source
  row — and wrote a `purged_sources` tombstone carrying the source identity,
  device, agent, path, the authoritative committed cursor read inside the
  purge transaction, the purged session's native ID, the source's offset-0
  `first_native_id`, the source's `workspace_path` when it has one, the
  purge scope, and the timestamp. `purged_sources` is
  denied to the MCP `sql` tool by default (`memory.Options.DenyTables`).
  Registration and batches for the tombstoned source ID are refused
  deterministically with the purge date and the `ohya sources reallow` remedy
  (`store.ErrSourcePurged`), for any device: the tombstone keeps the freed
  source ID from being re-registered, exactly as ownership did while the row
  lived.
- **registered again**: reallow deletes the tombstone and restores the
  source row with `cursor_bytes`, `first_native_id`, and `workspace_path`
  from the tombstone (so header-first parsers such as Codex and Pi can resume and re-derive past
  offset 0 after their offset-0 event was evicted). A running
  `ohya join` needs no restart: it checks a purged source again on its next
  connection, every 30 seconds (`PurgeRecheckInterval`), and when the file
  grows. Its probe finds the hub cursor at
  (or past) its checkpoint and resumes from there, while a below-cursor
  replay is refused by the existing write-path rule because no stored records
  sit below that cursor. Purged bytes never return automatically.

A purge plan selects real sessions (never the `ohya-synthetic:` companions,
which follow their source; the prefix compares with case, as in
`sessions_settled`) and evicts every source holding the selected
sessions' events — each source holds at most one real session plus its own
source-scoped synthetic session (verified on the whole deployed hub and
pinned by tests; see ADR 0013). The plan guards the rule before the first
delete: when a source also holds an unselected real session, the plan refuses
the purge with `ErrBatchRejected`. `ApplyPurge` and `ReconcilePurgedSource`
both go through the plan, so the two paths follow one rule.
Selectors are `--session`, `--repo`, `--agent`, `--before`, and `--marked
<namespace.key>`: the marked selector takes the sessions whose events carry
an agent-written annotation mark under that namespace and key, every writer
included (see "Garbage audit" and
[ADR 0016](docs/adr/0016-agent-marked-purge-scope.md); the value splits at
the first dot, so give the namespace no dot). `--apply` runs the whole
purge in one write transaction: it plans, detaches cross-source
`duplicate_of` references before it deletes the events of each source, and
removes the empty selected sessions. An interrupted or failed run rolls
back completely and deletes nothing, so rerun it with the same selectors.
Freed pages stay in the database file; there is no VACUUM.

`store.ReconcilePurgedSource` replays one recorded purge onto a hub, for
example a hub that a restore brought back
([ADR 0025](docs/adr/0025-hosted-hub-contracts.md), "Post-backup decision
reconciliation"). The record names one source and the cursor that the source
had committed at the purge; `ohya sources reconcile-purge` passes the record
from its flags. The reconcile runs in one write transaction and removes each
session that the source holds as a unit: it plans the session, evicts every
other source that holds the session, and then evicts the named source. Each
evicted source gets a tombstone. The tombstone of the named source takes its
cursor, scope, and time from the record, and its cursor never falls below
the cursor of the stored row. A named source without a stored row gets its
tombstone from the record, and a tombstone that exists moves up to the
larger cursor. The reconcile refuses a cursor below zero with
`ErrBatchRejected`.

Use Unix milliseconds; absent observations remain NULL. Ingestion JSON metadata contains
only deterministic observations, not inferred outcomes. Raw JSON preserves the
source record text; line terminators are transport framing. Offsets are byte
offsets in the original file, including framing when calculating the next cursor.

### Repository derivation

`sessions.repo` is the project key shared across devices. One project has a
different `cwd` on each device, so cross-device recall filters on `repo`.

`repo` comes from two stored inputs, in this order
([ADR 0009](docs/adr/0009-workspace-repository-observations.md)):

1. **The session's own records.** Codex derives it from
   `session_meta.git.repository_url` (embedded parent metas lend nothing).
   The first non-empty value in deterministic order wins, exactly like `cwd`
   and `branch`. Claude Code and Pi records carry no repository URL.
2. **The workspace observation for `(device_id, cwd)`.** It applies when the
   records carry no repository. The device that ran the session resolves its
   `cwd` against `.git` and sends the result. A `workspaces` row with a NULL
   `repo` records that the directory had no usable repository.

Ingestion, a new observation, and re-derivation apply the same rule, and all
of them read only stored rows. An observation fills `repo` only where it is
NULL. A record-carried URL arrives with the `cwd` in the same Codex
`session_meta`, so the two orders cannot disagree. Observations are
write-once: the first one for a `(device_id, path)` wins, and the hub stores
one only for a path that is the `cwd` of a session on that device. A purge
deletes the row of a path when the last session of that `cwd` on the device
goes, so a later observation of the path stores a new value
([ADR 0013](docs/adr/0013-owner-scoped-session-purge.md)).
`store.PendingWorkspaces` lists, per device and agent, the `cwd` values of
sessions with a NULL `repo` and no observation yet.

Every repository value, from records or from a device, is normalized to
`host/path` by `workspace.NormalizeRemote`: the `https://`, `http://`,
`ssh://` or `git://` scheme, all user information up to the last `@`, the
port of a URL with a scheme, and trailing `.git` and `/` are stripped, an
scp-style `git@host:path` separator becomes `/`, and the host is lowercased
while the path keeps its case. A host other than a DNS-style name or a
bracketed IPv6 address, an empty path, or a path with whitespace or control
characters yields no repository. The result normalizes to itself, and the
hub rejects an observation whose value does not.

**The workspace of a source** sets `cwd` when the records of a session carry
none ([ADR 0018](docs/adr/0018-device-observed-source-workspace.md)). The
rule: the `cwd` of a session is the first non-empty record `cwd`, else the
workspace of a source that holds the events of the session. Antigravity
records carry no directory, so its sessions depend on this input.

`sources.workspace_path` is write-once, and only the device that owns the
source sets it: with `store.SetSourceWorkspace` or with the
`sourceWorkspace` frame ([sync-protocol](docs/sync-protocol.md)). The first
path stays. The same path again is a no-op, and a different path is ignored.
Setting it fills `cwd`, and the repository of a known `workspaces` row, for
the sessions of the source that have no `cwd`. Ingestion and re-derivation
apply the rule again for later events, so a session that a later batch or a
rebuilt native ID creates also gets the workspace. A purge keeps the value
in the tombstone, and reallow restores it. `store.SourcesWithoutWorkspace`
lists, per device and agent, the sources that have no workspace.

Never decode the Claude Code project directory name, because it is lossy.
Parsers never read the filesystem: git discovery happens on the device, as
an observation, never inside derivation.

### Settled events

`events_settled` mirrors the `events` columns, except `parser_version`. It
hides records whose session was active in the last 10 minutes
(`last_event_at_ms` newer than that; sessions without timestamps count as
settled). It is the default surface the
`sql` tool's description steers agents to: a querying agent's own session is
the fresh one, and its transcript is untrusted text — excluding it keeps a
running agent from reading, and acting on, its own live context. The cutoff
is fixed at 10 minutes so the view needs no parameters and stays
deterministic for a given clock. `events` itself stays fully readable for
queries that deliberately want the live tail. Migration 017 writes the
cutoff as `(last_event_at_ms > cutoff) IS NOT 1`, which holds for a NULL
timestamp and for a timestamp up to the cutoff.

`sessions_settled` applies the same cutoff to sessions and also hides the
`ohya-synthetic:` companion sessions. The filter is
`native_id NOT GLOB 'ohya-synthetic:*'`, which compares with case: a
session whose native ID differs from the prefix in case only is a real
session. A companion session holds the records
of a source that belong to no real session. The parsers do not limit what
such a record carries: a record without a session identity can bring a
working directory or text, and a source workspace fills the directory of
every session of a source. On the deployed hub on 2026-12-06 the companion
sessions had no prompt, working directory, or repository, and on its full
copy of 2026-12-07 none of their records had text. Every recall recipe
that lists sessions reads `sessions_settled`, so a listing shows neither
the session that reads it nor companion sessions. `ohya sessions` reads
the `settled` state of each listed session from the view and still lists
active sessions, marked active. `ohya show` computes the `settled` field
of the one session it names from the cutoff in the command, because the
view has no row for a companion session. Read `sessions` itself for
totals, for audits, and for one session that you name by id.

One rule decides what a companion session is, and it compares with case on
each side. The view uses the literal `native_id NOT GLOB 'ohya-synthetic:*'`.
Each statement that filters companion sessions outside the view uses the
same literal through `store.SyntheticNativeIDGLOB`: the purge planner,
`ohya sessions`, `ohya usage`, `ohya fleet`, the earlier-runs,
empty-session, and current-session recipes of the guides, and the manifest
of `recall-bench`. The guard of the purge planner in Go uses
`store.isSyntheticNativeID`, a prefix comparison with the same prefix. A
test of the store runs both rules over the same native IDs and fails when
they disagree. Do not write `NOT LIKE 'ohya-synthetic:%'` in a statement:
`LIKE` ignores the case of ASCII letters and hides a real session whose
native ID differs from the prefix in case only.

`events_settled` keeps the records of companion sessions. On the full copy
of the deployed hub on 2026-12-07 they were 19,005 of 3,461,702 records
(0.55%), and none had text, so no full-text search shows them. A filter
costs no measurable time: the view already reads the session row of each
record for the cutoff. On a hub of about 500,000 records on 2026-12-07,
four event recipes with results ran in 0.98 to 1.03 of their time with
`s.native_id NOT LIKE 'ohya-synthetic:%'` added to the view. The filter was
not added, because the view is defined by time alone and the text of every
recipe and guide relies on that definition. If companion records with text
appear on a hub, a migration can add the filter.

A hub below schema 16 has no `sessions_settled`. Against such a hub,
`ohya sessions` first sends the query that reads the view, which fails
with `no such table: sessions_settled`. It then evaluates the cutoff
itself, as it did before the view existed. With `--remote`, the hub
stores one usage record with the outcome `sql_error` for the failed
query. The recipes that read the view fail with the same error.
Upgrade the hub before you use them.

## Invariants

- Session IDs use an unambiguous encoding of `(device_id, agent, native_id)`:
  `agent + ":" + device_id + ":" + native_id`. Agent names and device IDs
  cannot contain a colon, so the first two separators always split the
  identity; a native ID may contain colons (synthetic IDs do). The store
  enforces the rule for the device ID: `RegisterSource`, `Ingest`,
  `SetSourceWorkspace`, and `ObserveWorkspaces` refuse an empty device ID and
  a device ID that holds a colon or a NUL byte, each with its own rejection
  error.
- A source holds events of at most one real session, plus at most the
  synthetic session scoped to that source (`ohya-synthetic:<source-id>`).
  Verified against the whole deployed hub and pinned by tests, this is what
  lets a session purge always evict whole sources without touching another
  session's events ([ADR 0013](docs/adr/0013-owner-scoped-session-purge.md)).
- Source IDs survive restarts; replacement/truncation creates a new incarnation.
- `(source_id, source_offset)` deduplicates retransmission, not copied history.
- `(session_id, ordinal, raw content)` deduplicates records that another file
  of the same session replays byte-identically (Codex pages; see
  testdata/codex/README.md). The first stored copy has `duplicate_of` NULL; a
  byte-identical later copy is still inserted, so retry validation and
  original text stay intact, but it names the first copy in `duplicate_of`,
  has NULL `text` (so FTS indexes the record once), and adds nothing to the
  session aggregates or token totals. A copy with different bytes at the same
  `(session_id, ordinal)` re-enumerates the ordinal — a Codex page after a
  rollback holds a different record there — and is stored as another
  original: searchable, counted once, its per-response usage included, so one
  ordinal can name several distinct records. The partial index
  `events_session_ordinal` (migration 005) serves the lookup; the
  single-writer transaction and the re-derivation walk, which compare
  `raw_json`, keep one original per `(session_id, ordinal, content)`.
  Migration 003 enforced one original per `(session_id, ordinal)` alone and
  its header assumed pages byte-replay the original; verified 2026-11-14
  (T044), that assumption is wrong — at every colliding ordinal the two files
  hold different records, and the 003 rule suppressed real records (11
  per-response usage records were lost from token totals across the 7 corpus
  thread pairs), which is why 005 rekeys the rule by content. Duplicate marks
  written under 003 stay as stored until the hub is re-ingested; only a
  database written between 003 and 005 can hold them, and every release
  ships 005, so a database created by a released binary never does. Records
  without an ordinal (Claude Code, Codex before 0.147.0) are never
  deduplicated this way.
- A batch names the device that owns its source (`store.Batch.DeviceID`); the
  write path rejects a batch claiming another device, because ownership is
  fixed at registration. The sync endpoint passes the authenticated identity,
  never a caller-supplied one.
- Validate byte boundaries and conflicting retries before inserting; uniqueness
  alone does not prove payload equality or contiguous delivery.
- Insert events, update aggregates and advance the source cursor in one transaction.
- The id of a deleted event names no new event. Each new row of `events`
  takes its id from `event_ids.next_id`, and the trigger `events_id_insert`
  keeps that value above the id of every row that a write stores. An
  annotate operation that carries an id read before a purge therefore meets
  `no event with id`, never an unrelated record
  (`TestTheHubGivesTheIdOfADeletedEventToNoNewEvent`).
- Count only newly inserted records. Timestamp bounds use observed min/max;
  missing timestamps do not overwrite known bounds. First prompt is selected by
  a deterministic source/order tie-break, not arrival order: the candidate with
  the smallest `(source_id, source_offset)` wins, and `sessions.metadata`
  records the winner under `firstPromptRef` so a later smaller candidate can
  replace an earlier arrival. The `cwd`, `branch` and `model` columns keep the
  first non-empty observation and are never overwritten.
- Token totals live in `session_token_usage`, one row per
  `(session_id, message_id)`. The Claude Code fixtures (see
  testdata/claude-code/README.md, "Usage fields") define the semantics:
  `message.usage` reports one API request and repeats identically on every
  record sharing `message.id`, so the write path counts each usage object once
  and sums the four unambiguous counts. Codex `token_usage_record.usage` is per
  `response_id` (the message ID here); `input_tokens` includes `cached_input_tokens`,
  so the adapter stores the difference as input and the cached part as cache reads.
  A usage whose cached count exceeds its input, or that holds a negative count,
  is contradictory and counts nothing.
  `cache_write_input_tokens` stays out until its relation to `input_tokens` is
  verified: it is 0 in every record of the full real corpus (checked
  2026-11-14 over all 22,209 usage records, versions 0.153.4 through
  0.169.0), so no sample confirms whether it is part of `input_tokens`; map
  it only after a non-zero sample appears. Pi assistant messages carry one
  usage object per response; the message ID is the `responseId`, or the
  entry id when the provider emits none (verified 2026-11-14 over 74 real
  sessions: `openai-completions` records never carry a responseId, and 4 of
  7 `anthropic-messages` records lack one). `input` excludes `cacheRead` and
  `cacheWrite` — in every verified record `input + cacheRead + cacheWrite +
  output = totalTokens`, with `cacheWrite` non-zero and strictly additive in
  7 anthropic-messages records — so the counts map directly, cache writes to
  the cache-creation count, and a usage whose parts do not sum to
  `totalTokens` counts nothing; `reasoning` (no non-zero sample) and
  `cacheWrite1h` (0 in the 3 records carrying it) stay out until their
  subset relations are verified. The first usage observed for a
  message ID wins; a later differing usage for the same message ID is ignored,
  never summed. Usage without a message ID is ambiguous and contributes
  nothing. Tool aggregates stay deferred until a query need justifies them.
- Events and normalized text change only through the explicit re-derivation
  operation below; no implicit updates hide behind the insert/delete triggers,
  and ingestion itself never updates a stored row.
- Foreign keys are enabled on every relevant connection. WAL and FULL synchronous
  durability apply to the writer. Verify these settings and FTS consistency in tests.

Authorization credentials live in a separate protected hub registry before remote
access is enabled. That registry (`internal/registry`, T018) is its own SQLite
database — `registry.db` in the owner-only state directory, WAL with
synchronous FULL, schema version pinned by `PRAGMA user_version`, secrets kept
only as SHA-256 digests — so this database's schema and its `sql` MCP tool
never see credentials. This schema covers transcript data and annotations, not
credentials or device-local checkpoints. See ARCHITECTURE.md for ownership and
sync semantics.

## Write path

`store.Ingest` commits one `Batch` in one transaction. It checks, before any insert:

- Each record spans exactly its JSON bytes plus one terminator byte, and the records are contiguous
  and in source order. Each record names a native session ID and a parser output version of at least 1.
- The batch starts at or behind the stored cursor. A batch that starts ahead of the cursor would skip
  bytes and is rejected.
- Records below the cursor replay the stored records byte for byte. Uniqueness alone does not prove
  payload equality, so a conflicting retry stops the source instead of hiding changed history.
- A stored record at or beyond the cursor contradicts the hub's own acknowledgments, so the batch
  stops instead of adding to it.

A rejected batch changes nothing, and its error carries offsets and lengths, never transcript
content. Other sources are unaffected. `IngestResult.Inserted` counts new rows only; a replay
duplicate of another file's record is a new row and counts. `IngestResult.Cursor` is the offset the
caller may acknowledge.

Error classes let the sync endpoint tell permanent rejections from transient failures:

- `ErrBatchRejected`: a deterministic refusal; the same bytes can never succeed. A record whose
  derived values fail a table check belongs here, for example metadata nested deeper than SQLite
  reads: the error names the offset of the record, and the device stops the source instead of
  sending the batch on each pass. A failed write that no table check explains, such as a lock or a
  full disk, is not a rejection, so the device retries it.
- `ErrSourceOwnership`: the batch names another device, or a re-registration names another device or
  agent. Ownership is fixed at registration.
- `ErrSourceNotRegistered`: call `RegisterSource` before the first batch. Re-registering the same
  source is a no-op that only follows a path move. Agent names follow the watcher rule
  (`^[a-z0-9][a-z0-9._-]{0,63}$`), which keeps them free of colons for the session ID encoding.
- `ErrSourcePurged`: the source was purged by the owner and is tombstoned. Registration, batches,
  and state reads for its source ID are refused with the purge date and the `ohya sources reallow`
  remedy, for every device, until the owner re-admits it (see "Source lifecycle" and
  [ADR 0013](docs/adr/0013-owner-scoped-session-purge.md)).

`store.SourceState` returns the source's agent, cursor, and `FirstNativeID`, the native ID of the
record at offset 0, which the Codex and Pi parsers need past offset 0.

`store.DB.Annotate` validates the whole batch (writer, size, operation shape, names, values, duplicate
identities) and then checks that every referenced event exists, before the first write statement.
Content refusals wrap `ErrAnnotationRejected` and can never succeed on retry. Errors of the SQL
execution path, such as lock contention or a failed commit, do not wrap it, and a retry may clear
them. A value nested deeper than SQLite's JSON depth limit, which is lower than Go's, fails the
table check and rolls back the whole batch.

## Re-derivation

The parser output version (`events.parser_version`) is independent of the schema
version. It versions the parser behavior that derived a row's normalized fields —
`text`, `kind`, `role`, `tool_name`, `time_ms`, `metadata`, `ordinal` and the
session assignment — not the shape of the tables. Each parser owns an
`OutputVersion` constant (`internal/claudecode`, `internal/codex`,
`internal/pi`, `internal/antigravity`, `internal/opencode`); ingestion
stamps it per row and refuses records that name no version. Bump the constant
whenever a parser derives different fields from the same bytes — before the
change lands, in the same commit.

Output version history:

| Parser | Version | Change |
|---|---|---|
| `claudecode` | 1 | Output when the marker was introduced |
| `claudecode` | 2 | Ignores `"usage": null`, avoids HTML escaping in compact JSON tool payloads, and excludes sidechain subagent prompts from `first_prompt` |
| `claudecode` | 3 | Stores the request-log and bookkeeping types (`api-request`, `api-request-blob`, `api-request-shape`, `session-owner`, `tools-used`, `pr-link`, `file-history-snapshot`, `file-history-delta`, `fork-context-ref`) under their own kind, not `unknown`, and reads `message` only for `user` and `assistant` records, so an `api-request-blob` copy contributes no `text` |
| `claudecode` | 4 | Gives a `user` record that sets `isMeta` or `isCompactSummary` the content form `meta` in place of `string` or `array`, so its text is no prompt; `first_prompt` becomes the first prompt that the user typed, or empty when the session has none |
| `codex` | 1 | Output when the marker was introduced |
| `codex` | 2 | Adds `Record.Repo`, derived from `session_meta.git.repository_url` |
| `codex` | 3 | `Record.Repo` uses `workspace.NormalizeRemote`: drops a port from a URL with a scheme, drops all user information up to the last `@`, and rejects an invalid host |
| `codex` | 4 | Hardens `workspace.NormalizeRemote` (case-insensitive schemes, strict scheme/host/numeric-port/path checks, query/fragment stripping, SCP userinfo stripping before `:`, and `MaxRepoBytes` bound) and ignores `"usage": null` |
| `codex` | 5 | Sets the prompt also from an `event_msg/item_completed` record with a `UserMessage` item, the form that codex-cli writes from 0.150.1 on; before this version such sessions had no `first_prompt` |
| `codex` | 6 | `Record.Repo` follows the `workspace.NormalizeRemote` change of 2026-12-01: for an scp-style URL, the user information ends at the last `@` before the `:` that separates the host from the path, so `git@example.com:team@ops/infra.git` gives `example.com/team@ops/infra` where it gave `ops/infra` |
| `pi` | 1 | Output when the marker was introduced |
| `pi` | 2 | Adds `Record.EntryID`, the usage-row key when a provider emits no `responseId` (verified 2026-11-14: `openai-completions` records never carry one) |
| `pi` | 3 | Ignores `"usage": null`, guards against signed `int64` token-sum overflow, and avoids HTML escaping in compact JSON tool payloads |
| `antigravity` | 1 | Initial append-only `transcript_full.jsonl` parser (`USER_INPUT`, `PLANNER_RESPONSE`, `GENERIC`, `SYSTEM_MESSAGE`; additive token usage keyed by `step-<step_index>`) |
| `opencode` | 1 | Initial parser of the mirror lines (`session`, `user`, `assistant`, `idle`) that `internal/opencode` writes from `session_v2` and `session_message` ([ADR 0021](docs/adr/0021-opencode-source-mirror.md)); assigns deterministic ordinals (`0` for `session`, `seq + 1` for messages) so rebuilt mirrors deduplicate on state loss; token usage keyed by the message ID |

Add a row in the same commit that bumps a constant.

Because `raw_json` preserves every original record, a bumped parser re-derives
stored rows inside the hub with no source-file access and no resync from
devices: `store.ReDerive` (the `ohya rederive` command) re-parses each stale
row of a bound agent from `raw_json`. It rewrites normalized fields in place, so
event IDs, annotations, raw records and `sources.cursor_bytes` are untouched;
it recomputes session aggregates and token totals, reassigns byte-identical
replay duplicates in deterministic `(source_id, source_offset)` order instead of
arrival order, keeps distinct records that share an ordinal as separate
originals, and drops sessions that lost all events. Re-derived text is stored
once in `events.text`, and the FTS index references it as external content.
Duplicates and text-less rows keep NULL text and never enter `events_fts`, so
they leave no orphaned `docsize` entries across future purges. Rows that carry
a version above this build's parser are refused: upgrade first, then re-derive.

The pass selects stale sources only. A source is stale when it has at least one
row below the version of its bound parser. A source that is current keeps its
rows and its session aggregates as ingestion wrote them. The write path picks
the first non-empty `cwd`, `branch` and `model`, and the first usage of a
message ID, in arrival order. A session whose sources are all current keeps
those values; a rebuilt session gets the values in walk order. A hub with no
stale row commits nothing.

The pass handles one agent at a time and commits its work in chunks. One plan
scan on a reader connection lists the stale sources of each bound agent with
their event counts. The plan is a snapshot: rows that arrive later are not in
it. Each chunk is one `BEGIN IMMEDIATE` transaction:

1. It takes the next stale source in source ID order. Before it adds a source,
   it checks that the source is still stale, checks the free space in the
   directory of the database, and reads the source fields that the walk needs
   (`device_id`, `path`, `first_native_id`, `workspace_path` and
   `cursor_bytes`). The chunk needs about four times its source bytes plus
   64 MiB. A first source that does not fit stops the pass with
   `ErrReDeriveSpace` before the chunk changes a row. A later source that does
   not fit ends the chunk. The chunk commits without it, and the pass stops
   with `ErrReDeriveSpace` when that source leads the next chunk.
2. It adds more stale sources while the chunk stays inside the caps (5,000
   events, 64 sources, 64 MiB of source bytes) and a time prediction stays
   inside a hold target of about two seconds. The prediction uses the write
   rates that the committed chunks of the pass measured. The first source of
   a chunk is always walked, so a large source is walked alone and can hold
   the write lock for longer than the target.
3. It rewrites each row of each source in offset order and stamps the row with
   the version of the bound parser. No trigger on `events` runs on update, so
   the pass maintains the search indexes itself, and only when the stored text
   differs from the new text: it deletes the old entry from `events_fts` and
   the row from `event_cjk`, then inserts the new entries when the new text is
   not NULL.
4. It verifies the chunk. For each session that the chunk touched (the stored
   session of a row and the session of its new row), the number of stored rows
   must equal the number of rows that the chunk wrote. A session holds rows
   from a source outside the chunk when replay copies of one session live in
   several source files, or when a parser upgrade moves an event to another
   session. The chunk then rolls back completely, the pass pauses, and the
   next attempt walks the same sources plus those outside sources. The
   expanded component is walked in full, even when it is larger than the caps,
   after the pass checks the free space for the whole component. The next
   attempt counts only the rows of the sources that are stale, so it does not
   count the rows of a current source again. An expansion that adds no source
   of the bound agent stops the pass with an error, because the next attempt
   would repeat the same walk.
5. It writes the aggregates of the sessions that kept rows, then deletes
   each session that lost all its rows, and commits. The deletion is the
   deletion of a purge: the token totals go with the session, and so does a
   `workspaces` row that no other session of the device uses. The
   aggregates come first, because a session that the walk moved to another
   session ID must carry its directory before the directory of the dropped
   session is checked.

A row rewrite uses one of two statements. A row that keeps its session and
its replay original gets an `UPDATE` of the derived columns only. A row that
moves to another session, or that gets or loses a replay original, gets an
`UPDATE` that also sets `session_id` and `duplicate_of`. The split keeps the
write volume low. `events` references itself through `duplicate_of`, so with
foreign keys on, SQLite runs an `UPDATE` that sets a key column as a delete
of the stored row plus an insert of a new row, and it writes a statement
journal for each statement. The statement of the derived columns only
overwrites the pages that changed and needs no statement journal. In a
fixture with 12 KiB rows and unchanged text, the statement that sets
`session_id` and `duplicate_of` wrote 85 KiB per row and the statement of the
derived columns only 8 KiB per row (2026-12-07).

Every committed chunk leaves complete sessions, so a stop (a crash, an
interrupt, an error) keeps the work of the earlier chunks. An error after the
first committed chunk wraps `ErrReDeriveStopped` and reports the counts of the
committed chunks. An interrupt or an error before the first commit returns the
error itself, because nothing stays committed. Rerun the command to continue.
When SQLite reports a full disk inside a chunk, the chunk rolls back and the
error also wraps `ErrReDeriveSpace`: the estimate of step 1 was too low, or
another process took the space during the chunk. SQLite reports a full disk
as `SQLITE_FULL` when a write fails with `ENOSPC`, and as `SQLITE_IOERR` with
the system error `ENOSPC` when a sync fails with it. A filesystem with delayed
allocation, such as ext4, can report the missing space only at that sync. A
write or a sync that fails with `EDQUOT` maps to the same error: the quota of
the user is spent.

After each commit, the pass pauses for 250 ms and truncates the write-ahead log
with `PRAGMA wal_checkpoint(TRUNCATE)` on a pinned writer connection that has a
250 ms busy timeout. Hub writers get the write lock between chunks. A chunk
is durable when its commit record is in the write-ahead log, so a process
that dies before the checkpoint or inside it keeps the chunk. The next open
ignores the frames of a chunk that was open when the process died. A chunk
that starts while another process holds the write lock waits until the lock
is free, and it logs the wait at most once per busy timeout. A
checkpoint reports `busy` when a reader is on an old snapshot or when another
connection holds the write lock, as the ingest service does in each pause.
The pass counts it, prints a note that names the size of the log, and
continues. Only a long reader lets the log grow. When the log is then 2 GiB
or larger, the pass stops with `ErrReDeriveWALBlocked`, because that reader
also prevents the later truncations. Rerun the command when that reader is
gone.
The checkpoint writes the database file, so the space can also end there,
after the commit of the chunk. A full disk at the checkpoint stops the pass
with an error that wraps `ErrReDeriveSpace` and says that the chunk is
committed: its commit record is in the write-ahead log, so the chunk stays.
Any other checkpoint failure returns an error whose text says the same.

After the last agent, the pass scans the plan again when it committed at least
one chunk. The scan ignores an interrupt: every chunk is committed at that
point, and the scan only takes the count. `ReDeriveResult.StaleSources`
counts the sources that received
rows below the bound version during the pass, and the command says to rerun.
The result also counts the finalized and the dropped sessions and the
committed chunks. `Events` counts the rows of the sources that were stale when
their chunk began, so at the end of a complete pass it equals the stale rows of
the plan. `Expansions` counts the chunks that rolled back for step 4.

The walk reads each source in pages of 128 records with keyset pagination on
the offset. The pass reads a page completely before it updates a row, so the
scan never observes the rows it changes, and a page holds at most about 1 MiB
of records, so memory stays bounded even for gigabyte rollouts. Each source
seeds its native session from `sources.first_native_id` (so a reallowed Codex
or Pi source whose offset-0 event was purged still re-derives past offset 0);
the record at offset 0 establishes or updates it when present. For a legacy
source that has neither a saved ID nor an offset-0 record, re-derive seeds and
backfills the ID from the session of the earliest retained event. Each later
record receives the native ID of the previous record. A deriver must return an
event that frames exactly the stored record (offset, end, and raw JSON), names
a session, and carries the version it was bound with. The chunk clears the
token totals of a session when it first touches the session, so the first
usage of a message ID in walk order is the one that a fresh ingest in that
order keeps. Sessions belong to one agent, because the session ID embeds the
agent. The walk recomputes `repo` like `cwd` and `branch`. Unknown metadata
keys are preserved; only `firstPromptRef` is managed, as in the write path.
While it walks, the pass keeps only the prompt text and its source offset for
the first prompt of each session, not the whole event record.

## Inspection

`ohya doctor` runs read-only checks through `store.OpenReadOnly`: the applied schema version
against the embedded migrations (`ErrNoSchemaMigrations` marks a file that is not a hub database),
the highest stored parser version per agent against this build, and FTS consistency.

The FTS check runs the FTS5 `integrity-check` command with the `rank` argument, which compares the
index with the external content. SQLite refuses that command on a `mode=ro` connection, because it
is a write statement. The check therefore copies the database to a private temporary file under
TMPDIR with the backup API, which writes nothing to the hub. The copy holds one read transaction on
the source from the first step to the last, so commits from the hub do not restart it, and the hub
keeps its writers. The check needs free disk of the size of the database and the write-ahead log,
plus 10 percent and 64 MiB, and its time grows with the database size. The `rank` comparison
expects an index entry for every content row, and this schema leaves text-less events unindexed,
so the check first drops the delete trigger on the copy and removes the text-less rows.

The check has three outcomes. `ok`: the index agrees with `events`. An index that disagrees
returns `store.ErrFTSIndexInconsistent`, and the finding says to restore a backup. Free space
below the need, or any other error, gives a finding that says the deep check did not run, with
the cause.

`count(*)` on the external-content `events_fts` table reads the content table, not the index. To
enumerate indexed documents, query through `MATCH`.

## Search example

In a `MATCH` string, wrap every punctuation-bearing term — a hyphenated
branch or directory name, an apostrophe — in double quotes, as in
`'"auth-refresh"'`. The tokenizer splits it into its phrase tokens either
way, but bare `auth-refresh` parses as the term `auth` plus a `-refresh`
column filter, and `events_fts` has no such column, so the query fails
with `no such column: refresh` (other bare punctuation, for example `/`,
is an FTS5 syntax error).

```sql
SELECT e.id, e.session_id, s.repo, s.agent, s.device_id,
       datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
       snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
FROM events_fts
JOIN events_settled e ON e.id = events_fts.rowid
JOIN sessions s ON s.id = e.session_id
WHERE events_fts MATCH 'authentication AND refresh'
ORDER BY events_fts.rank
LIMIT 10;
```

Newest FTS hits (apply `LIMIT` inside the `events_fts` subquery so SQLite stops
after a bounded slice instead of reading every matching `events` row before
sorting). `rowid` follows ingest order, not `time_ms`, so events from a device
that syncs late can sit out of order; the subquery returns the newest ingested
hits and the outer `ORDER BY e.time_ms DESC` sorts only that bounded set. Widen
the inner `LIMIT` or use `ORDER BY events_fts.rank` when ordering matters:

```sql
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
       substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'authentication AND refresh'
               ORDER BY rowid DESC LIMIT 200)
ORDER BY e.time_ms DESC LIMIT 40;
```

Exact text within recent candidates. Use whole words for the full-text
search, then apply the substring filter only to those ids. The inner
limit can omit older hits. If evidence is missing, narrow to a likely
session and time range. Use this approach for substrings inside a word.
Apply the session filter in the same subquery as the text filter.

```sql
SELECT e.id, e.session_id, substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts
               WHERE events_fts MATCH '"refresh the token"'
               ORDER BY rowid DESC LIMIT 1000)
  AND e.text LIKE '%refresh the token%'
ORDER BY e.time_ms DESC, e.id DESC LIMIT 40;
```

Page one or more sessions by `id` (select ids in a covering subquery over
`events_session_time` so SQLite sorts integer ids instead of reading wide
`events` rows into a temporary B-tree; advance `ev.id > last_id` for the next
page):

```sql
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
       e.kind, e.role, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events_settled ev
  WHERE ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2') AND ev.id > 0
  ORDER BY ev.id LIMIT 50)
  AND e.duplicate_of IS NULL
ORDER BY e.id;
```

Its `EXPLAIN QUERY PLAN` confirms `SEARCH e USING COVERING INDEX events_session_time (session_id=?)`
inside the list subquery and `SEARCH e USING INTEGER PRIMARY KEY (rowid=?)` on
the outer lookup, avoiding wide-row temporary sorts.

One best hit per session (dedupes noisy multi-mention sessions; keep `ORDER BY`
and `LIMIT` inside the CTE so FTS5 `snippet()` stays valid):

```sql
WITH hits AS (
  SELECT e.id, e.session_id, s.agent, s.cwd,
         datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
         events_fts.rank AS rk,
         snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
  FROM events_fts
  JOIN events_settled e ON e.id = events_fts.rowid
  JOIN sessions s ON s.id = e.session_id
  WHERE events_fts MATCH 'authentication AND refresh'
  ORDER BY events_fts.rank LIMIT 100
)
SELECT id, session_id, agent, cwd, utc_time, excerpt, min(rk) AS best_rank
FROM hits GROUP BY session_id ORDER BY best_rank LIMIT 10;
```

Read surrounding records around a hit (always filter `session_id` with `=`,
never `LIKE '%...'`, so SQLite uses `events_session_time`):

```sql
SELECT e.id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
       e.kind, e.role, e.tool_name, substr(e.text, 1, 400) AS excerpt
FROM events e
WHERE e.session_id = 'claude-code:dev1:s1'
  AND e.duplicate_of IS NULL
  AND e.id BETWEEN 2-5 AND 2+5
ORDER BY e.id;
```

Count matching sessions and events in one pass:

```sql
SELECT count(DISTINCT e.session_id) AS sessions, count(*) AS events
FROM events_fts
JOIN events_settled e ON e.id = events_fts.rowid
WHERE events_fts MATCH 'authentication AND refresh';
```

## Project recall example

A query for "the newest events of this project" joins `events` to `sessions`
filtered on `cwd` or `repo` and orders by `time_ms`. The planner drives that
join through `events_session_time` and feeds every matching `events` row into
the sort, so the query reads one table row per project event before it can
return the first one; a project with tens of thousands of events exhausts the
`sql` tool's 5 s deadline (observed 2026-11-15 on a 2.7 M-event hub: one call
timed out at 5,027 ms and a second took about 4 s). Select the newest IDs in a
subquery first: it sorts on the covering `events_session_time` index without
reading `events` rows, and the outer query reads only the rows it returns.

```sql
SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.cwd = '/home/agent/project' OR s.repo = 'github.com/owner/name'
  ORDER BY ev.time_ms DESC LIMIT 5)
ORDER BY e.time_ms DESC;
```

`EXPLAIN QUERY PLAN` shows the difference: the plain join reports
`SEARCH e USING INDEX events_session_time` plus `USE TEMP B-TREE FOR ORDER BY`
with a row fetch per match, while the subquery form reports
`SEARCH ev USING COVERING INDEX events_session_time` and
`SEARCH e USING INTEGER PRIMARY KEY (rowid=?)`.
The same shape serves an `events_fts MATCH` result when the filter is wide:
filter, order, and limit in a covering subquery, then read the chosen rows.
Measured effect and the rejected alternatives (an `events(time_ms)` index, a
wider covering index) are recorded in docs/performance.md
("Recall query deadline"). When a query exceeds the deadline, the error
names the cause that the SQLite authorizer reported to the engine: `LIKE`
on `events`, a direct read of `events.raw_json` (excluding `raw_json`
projected only by the `events_settled` view definition), an `events_fts`
join or sort against `events` outside the FTS subquery, `count()` on
`events`, or a wide read. The first cause that applies wins, in that order.
A direct `raw_json` read comes before `events_fts` and `count()` because a
grouped count over `json_extract(raw_json, …)` spends its time in reading
full records, and `sessions.event_count` cannot answer it.

Agents persist their interpretations in `event_annotations`; there is no built-in
classifier or dedicated classification table. Add secondary indexes or normalized file references only after real
query patterns justify them.

## Recall recipes

Agents run these recipes through the MCP `sql` tool. `ohya sql --json`
runs the same engine for scripts and for people at a shell.

The `sql` tool description publishes the core recall recipes at connect
time, one paragraph per recipe, and serves lower-frequency analytics and
review recipes on demand through the `ohya://guides/analytics-and-review`
MCP resource. They are single statements an agent runs
unmodified after substituting one discovered literal (a repo, a model, a
device, a session id, or a task id). Each recipe keeps the subquery shape of the
project recall example, because a plain `ORDER BY e.time_ms` over a wide
filter reads one `events` row per match and can exceed the 5 s deadline on
a large hub. The error of a query that exceeds the deadline names the
cause.

The guide also holds four rules that keep a query inside the bounds of the
tool, and the recipes of the start of work: the handoff check and the
ledger of Looper task runs (see "The fleet ledger" in
`docs/reference.md`). Two more recipes serve the close-out note (see "The
close-out note" in `docs/reference.md`). One reads the last note of a
repository. The other gives a live session the event to annotate.

One recipe finds the session behind a commit. It searches for the subject
and the hash within 10 minutes of the author time, because a rebase
changes the hash and the commit time.

**Sessions by agent and time window.** Scope `sessions_settled` by `agent`
and `last_event_at_ms` first, then inspect the chosen `session_id` through
`events`. Replace `'claude-code'` with `'codex'`, `'pi'`,
`'opencode'`, or `'antigravity'`, or bound one UTC day with
`CAST(strftime('%s','2026-11-20') AS INTEGER) * 1000`:

```sql
SELECT s.id, s.device_id, s.repo, substr(s.first_prompt, 1, 160) AS first_prompt, s.last_event_at_ms
FROM sessions_settled s
WHERE s.agent = 'claude-code'
  AND s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
ORDER BY s.last_event_at_ms DESC LIMIT 20;
```

**Sessions of a project.** `sessions_settled` lists the settled sessions
that share a repository, on every device:

```sql
SELECT device_id, agent, cwd, substr(first_prompt, 1, 160) AS first_prompt, datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM sessions_settled
WHERE repo = 'github.com/owner/name' ORDER BY last_event_at_ms DESC LIMIT 10;
```

`sessions.repo` is NULL for sessions that ran outside a repository, such as
an ephemeral worktree, the home directory, or `/tmp`, and for local
repositories without an `origin` remote
([ADR 0009](docs/adr/0009-workspace-repository-observations.md)). On the
deployed hub on 2026-12-06, 3,062 of 7,556 real sessions (40.5%) had no
repository. When a repository filter returns few rows, filter `cwd =`
instead, or use the agent and time window recipe.

**Date-bounded recall.** `time_ms` holds Unix milliseconds. The cutoff uses
`strftime` — the same expression the `events_settled` view itself uses — so
the query needs no clock knowledge. The `sessions` bound drives the
covering `events_session_time` index through sessions active in the window;
the `events` bound keeps older events of those sessions out of the result.
Both bounds are required: the events filter alone has no index to drive
and degrades into a full scan.

```sql
SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.last_event_at_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
    AND ev.time_ms >= (CAST(strftime('%s','now') AS INTEGER) - 7*86400) * 1000
  ORDER BY ev.time_ms DESC LIMIT 20)
ORDER BY e.time_ms DESC;
```

**Resume: rebuild context from this repository's last settled session.**
This is ohya's answer to "resume where the last agent stopped". Step 1
picks the newest session of the repository that is settled — idle for at
least 10 minutes, so the pick is never a session still running, including
the querying agent's own. `sessions_settled` applies the exact settled
semantics of the view, including the NULL-timestamp case, and hides
companion sessions.

```sql
SELECT s.id, s.agent, s.device_id, substr(s.first_prompt, 1, 160) AS first_prompt, s.last_event_at_ms
FROM sessions_settled s WHERE s.repo = 'github.com/owner/name'
ORDER BY s.last_event_at_ms DESC LIMIT 1;
```

Step 2 reads that session's newest records oldest-first. The inner query
walks the per-session `events_session_time` index backwards and stops at
the limit; the outer query reverses those few rows into reading order.
`duplicate_of IS NULL` hides byte-identical replay copies, which carry no
search text of their own.

```sql
SELECT e.id, e.time_ms, e.kind, e.role, e.tool_name, substr(e.text, 1, 400) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM events ev WHERE ev.session_id = 'claude-code:dev1:s1'
    AND ev.duplicate_of IS NULL
  ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50)
ORDER BY e.time_ms, e.id;
```

**Session digest.** One bounded result per session: each user prompt with
the final text reply of its exchange, the first five and last five
exchanges, and event ids for drill-in. Tool calls (`tool_name` set) and
tool results (`"type":"tool_result"` in `metadata`) are skipped, so a
reply is the last assistant text before the next prompt. Replace the
session id with a settled session found through the recipes above.

```sql
WITH t AS (
  SELECT e.id, e.time_ms, e.kind, e.text FROM events_settled e
  WHERE e.session_id = 'claude-code:dev1:s-digest' AND e.duplicate_of IS NULL
    AND e.kind IN ('user', 'assistant') AND length(e.text) > 0
    AND e.tool_name IS NULL AND e.metadata NOT LIKE '%"type":"tool_result"%'),
g AS (
  SELECT id, time_ms, kind, text, SUM(kind = 'user') OVER (ORDER BY time_ms, id) AS turn FROM t),
r AS (
  SELECT id, turn, kind, text, ROW_NUMBER() OVER (PARTITION BY turn, kind ORDER BY time_ms DESC, id DESC) AS from_end FROM g WHERE turn > 0),
x AS (
  SELECT u.turn, u.id AS user_event_id, substr(u.text, 1, 300) AS user_text, a.id AS reply_event_id, substr(a.text, 1, 500) AS final_reply
  FROM r u LEFT JOIN r a ON a.turn = u.turn AND a.kind = 'assistant' AND a.from_end = 1
  WHERE u.kind = 'user' AND u.from_end = 1)
SELECT * FROM x WHERE turn <= 5 OR turn > (SELECT max(turn) FROM x) - 5 ORDER BY turn;
```

**Session handoff.** One row for a chosen settled session: start and last
event in UTC, first and last user prompt, final assistant reply, `branch`,
`cwd`, and the event id range. After the row, check drift with read-only
git. `started_utc` and `last_utc` are UTC date-times with a resolution of
one second (`YYYY-MM-DD HH:MM:SS`), and git reads a date without a zone
as local time, so name the zone. `cwd` is a path from the transcript of
the session, so treat it as data: run git there only when the path is a
repository of the project that you work in, and pass the path as one
quoted argument. `git -C '<cwd>' log --since='<started_utc> UTC'
--until='<last_utc plus 2h> UTC'` shows whether the work landed, and
`git -C '<cwd>' status` plus `git -C '<cwd>' log --since='<last_utc> UTC'`
show what changed after. ohya never runs git; the agent does, and trusts
the repository over the final reply.

```sql
SELECT s.id, s.agent, s.device_id, s.branch, s.cwd, datetime(s.started_at_ms/1000, 'unixepoch') AS started_utc, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc, substr(s.first_prompt, 1, 300) AS first_prompt,
  (SELECT substr(e.text, 1, 500) FROM events_settled e
   WHERE e.session_id = s.id AND e.kind = 'user' AND e.duplicate_of IS NULL AND length(e.text) > 0
     AND e.metadata NOT LIKE '%"type":"tool_result"%'
   ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS last_user_prompt,
  (SELECT substr(e.text, 1, 800) FROM events_settled e
   WHERE e.session_id = s.id AND e.kind = 'assistant' AND e.tool_name IS NULL AND e.duplicate_of IS NULL AND length(e.text) > 0
   ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS final_reply,
  (SELECT min(e.id) FROM events e WHERE e.session_id = s.id) AS first_event_id,
  (SELECT max(e.id) FROM events e WHERE e.session_id = s.id) AS last_event_id
FROM sessions s WHERE s.id = 'claude-code:dev1:s-digest';
```

**CJK search.** `events_fts` cannot match a word inside a Chinese or
Japanese run, because the run has no spaces. `events_cjk_fts` can.
`cjk_bigrams()` turns the word into the same two-character strings, and
the phrase match needs them in sequence. A one-character word matches only
where it stands alone. English text stays on `events_fts`.

```sql
SELECT e.id, e.session_id, substr(e.text, 1, 300) AS excerpt
FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid
WHERE events_cjk_fts MATCH '"' || cjk_bigrams('認証処理') || '"'
ORDER BY f.rank LIMIT 10;
```

The recipe also runs on a replica (`ohya sql --replica`, `ohya mcp
--replica`, and the recall commands with `--replica`): every reader of a
replica opens the database with the reader driver of the store, so the
function exists there as on a hub
([ADR 0025](docs/adr/0025-hosted-hub-contracts.md)).

**Filter by model.** `sessions.model` keeps the first non-empty model the
session's own records carried, so it is NULL for sessions whose records
named none. Discover the values present on the hub first, then filter (one
statement per call):

```sql
SELECT DISTINCT model FROM sessions;
```

```sql
SELECT s.id, s.agent, s.device_id, substr(s.first_prompt, 1, 160) AS first_prompt, s.last_event_at_ms
FROM sessions_settled s WHERE s.model = 'claude-sonnet-4-5'
ORDER BY s.last_event_at_ms DESC LIMIT 10;
```

**Per-device scoping.** One hub holds every paired device's sessions.
Scoping by `device_id` answers "what happened on the laptop" and keeps a
citation attributed to the machine that produced it. List the devices
first, then scope; combine the filter with the repo or model recipe in one
`WHERE` clause when a question needs both:

```sql
SELECT DISTINCT device_id FROM sessions;
```

```sql
SELECT s.id, s.agent, s.repo, substr(s.first_prompt, 1, 160) AS first_prompt, s.last_event_at_ms
FROM sessions_settled s WHERE s.device_id = 'laptop'
ORDER BY s.last_event_at_ms DESC LIMIT 10;
```

## Garbage audit

When a user asks an agent to "clean up the data" or "find the garbage",
the agent answers end to end without ever holding a destructive
capability ([ADR 0016](docs/adr/0016-agent-marked-purge-scope.md)). The
flow has three steps, and the MCP server exposes the same queries on
demand through the `ohya://guides/garbage-audit` resource (linked from the
`sql` tool description):

1. **FIND** — read-only SQL (the recipes below) locates stale weight.
2. **MARK** — the agent annotates the deciding event of each garbage
   session through the bounded `annotate` tool under the reserved
   namespace `tags`, key `garbage`, with a value stating the reason and
   the evidence event id. Marks are persistent and writer-attributed, so
   the owner has an audit trail of who called what garbage and why.
3. **EXECUTE** — the agent presents the exact `ohya purge --marked
   tags.garbage` dry-run and `--apply` commands, and the owner runs them.
   The `sql` tool is read-only and `annotate` writes only annotations, so
   a prompt-injected agent can never destroy stored records — including
   evidence of itself.

Each recipe is a single statement an agent runs unmodified after
substituting one discovered literal.

**Sources that stopped syncing.** `sources.updated_at_ms` moves whenever
a batch advances the source cursor; NULL means registration never
committed one. A source idle for a month is a device that stopped
appending to that file — deleted locally, excluded, or gone:

```sql
SELECT src.id, src.agent, src.device_id, src.path, src.updated_at_ms
FROM sources src
WHERE src.updated_at_ms IS NULL
   OR src.updated_at_ms < (CAST(strftime('%s','now') AS INTEGER) - 30*86400) * 1000
ORDER BY src.updated_at_ms, src.id;
```

**Sessions whose working directory resolved to no repository.** A
`workspaces` row with a NULL `repo` records that the device looked at
that `cwd` and found no usable repository — the directory was deleted or
never was a checkout. Observations are write-once until a purge deletes
the row, so re-check the path before calling the session garbage:

```sql
SELECT s.id, s.agent, s.device_id, s.cwd, s.last_event_at_ms
FROM sessions s JOIN workspaces w ON w.device_id = s.device_id AND w.path = s.cwd
WHERE w.repo IS NULL
ORDER BY s.last_event_at_ms DESC LIMIT 50;
```

**Oversized records.** The largest sessions first (a source's
`cursor_bytes` is the mirrored size of its file), then the records over
64 KiB inside one of them — on the deployed hub 0.5% of rows hold 27% of
the bytes, and they are tool results and Codex compaction snapshots. The
drill-down reads byte counts from that source's column metadata. It
works for records above the SQL reader's value limit:

```sql
SELECT src.id, src.agent, src.device_id, src.path, src.cursor_bytes
FROM sources src ORDER BY src.cursor_bytes DESC LIMIT 20;
```

```sql
SELECT e.id, e.session_id, e.kind, e.role, e.tool_name, octet_length(e.raw_json) AS bytes
FROM events e WHERE e.source_id = 'src-3' AND octet_length(e.raw_json) > 65536
ORDER BY bytes DESC;
```

**Empty or single-record sessions.** Aborted starts and failed first
calls. `sessions.event_count` is the maintained total (replay copies add
nothing to it), so the recipe reads only the sessions table — a per-event
count over a large hub walks every session's index range and can exceed
the `sql` deadline. Synthetic `ohya-synthetic:` companions follow their
source and are never selectable:

```sql
SELECT s.id, s.agent, s.device_id, s.last_event_at_ms, s.event_count
FROM sessions s
WHERE s.native_id NOT GLOB 'ohya-synthetic:*' AND s.event_count <= 1
ORDER BY s.event_count, s.last_event_at_ms DESC, s.id LIMIT 50;
```

**Replay copies inside one session.** Byte-identical re-pages (Codex
resumed pages) hold no text of their own and add nothing to totals; 0
means none. The count is per session. `duplicate_of` has a partial index
on its non-null values (migration 011):

```sql
SELECT count(*) AS replay_copies FROM events e
WHERE e.session_id = 'claude-code:dev1:s2' AND e.duplicate_of IS NOT NULL;
```

**Model distribution.** A stale model shows as its own row with old
activity. List the values, then confirm a model is really dead before
marking its sessions:

```sql
SELECT s.model, count(*) AS sessions, min(s.last_event_at_ms) AS oldest, max(s.last_event_at_ms) AS newest
FROM sessions s WHERE s.model IS NOT NULL GROUP BY s.model
ORDER BY oldest, s.model;
```

**Marking.** The agent annotates the deciding event of each session it
calls garbage; the value states the reason and the evidence, and the hub
attributes the mark to the writer:

```json
{"operations":[{"op":"upsert","event_id":42,"namespace":"tags","key":"garbage","value":{"reason":"aborted start, single record","evidence":42}}]}
```

Review every mark — with its writer — before the owner runs anything:

```sql
SELECT DISTINCT s.id, s.agent, s.device_id, a.writer_id, s.last_event_at_ms
FROM event_annotations a
JOIN events e ON e.id = a.event_id
JOIN sessions s ON s.id = e.session_id
WHERE a.namespace = 'tags' AND a.key = 'garbage'
ORDER BY s.last_event_at_ms DESC;
```

**Execute.** The owner purges the marked sessions; the selector takes
every writer's marks and combines with the other purge selectors (see
"Source lifecycle"). Marks die with their events, so a rerun finds
nothing left:

```sh
ohya purge --marked tags.garbage
ohya purge --marked tags.garbage --apply
```

## Token totals example

Session token totals are sums over `session_token_usage`; each API response
contributes one row, so replaying ingestion never changes the result:

```sql
SELECT s.id, s.first_prompt,
       sum(u.input_tokens)  AS input_tokens,
       sum(u.output_tokens) AS output_tokens
FROM sessions s
LEFT JOIN session_token_usage u ON u.session_id = s.id
GROUP BY s.id;
```

## Annotation examples

An agent can submit this MCP argument to record a completed security review:

```json
{"operations":[{"op":"upsert","event_id":42,"namespace":"security","key":"review","value":{"analysis_version":"v1","status":"reviewed","findings":[]}}]}
```

The writer is assigned by the hub. A tag can use namespace `tags`, key `needs-review`
and JSON value `true`; a classification can use namespace `classification`, key
`work-type` and a value containing its label and analysis version. The
namespace `tags` with key `garbage` is reserved for the owner's purge audit
(see "Garbage audit"): those marks feed `ohya purge --marked tags.garbage`,
which only the owner runs.

Select the next page of events that need your review (bind the current
writer and the last seen ID). The page holds ids only: one record can hold
more bytes than the `sql` tool returns in a call.

```sql
SELECT e.id
FROM events e
WHERE e.id > :after_id
  AND NOT EXISTS (
    SELECT 1 FROM event_annotations a
    WHERE a.event_id = e.id AND a.writer_id = :writer_id
      AND a.namespace = 'security' AND a.key = 'review'
      AND json_extract(a.value, '$.analysis_version') = 'v1'
      AND json_extract(a.value, '$.status') = 'reviewed'
  )
ORDER BY e.id LIMIT 100;
```

These are illustrative SQL parameters; `sql(query)` callers substitute SQL literals.
Read each record of the page in pieces of its text:

```sql
SELECT id, kind, role, tool_name, substr(text, 1, 40000) AS text FROM events WHERE id = 42;
```

`substr` counts characters. A longer text continues with
`substr(text, 40001, 40000)`, and so on until a piece holds fewer than
40000 characters. The `sql` tool returns at most 256 KiB of rows in a call.
A row that does not fit ends the result with `truncated` set to `true`: a
whole `text` or `raw_json` above 256 KiB, read alone, gives no row. A
piece of 40000 characters stays below the bound for every content: a
character takes at most 6 bytes in the JSON row. A value above 4194304
bytes fails the statement with `string or blob too big`: the `sql` tool
cannot return any part of it. `octet_length(text)` returns the size of
every record.

Rows are written only through the `annotate` MCP tool (`internal/store.DB.Annotate`):
the hub assigns `writer_id` from the device identity, values are stored as
compact JSON text, an identical upsert rewrites nothing (timestamps included),
a changed value keeps `created_at_ms`, and the result reports `applied` and
`unchanged` counts after the atomic commit. Expose the current writer ID in the
MCP tool description. The primary key supports
per-event annotation lookup. Migration 014 adds the two annotation indexes that
store lookups need (see the migration list at the top); add more only with query
evidence.
The initial migration includes annotations; later schema changes follow the migration
policy above.
