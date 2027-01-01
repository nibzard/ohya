# 0005: JSON output for the reporting commands

Status: accepted, 2026-11-14 (T062).

## Context

Every command that reports facts prints prose. An agent or script that needs
the numbers behind `ohya: imported 16 events from 1 sources`, the devices
list, or the version line must parse that prose, and every consumer
re-implements the parsing. T059 made the text uniform and T060 made the exit
codes a contract; machine-readable output is the missing third piece of the
same surface.

## Decision

The commands that report facts take a `--json` flag. Text stays the default;
nothing about the text output changes.

- Covered commands: `ingest --once`, `service status|start|stop|restart`,
  `search`, `show`, `sessions`, `sql`, `annotate`, `devices list`,
  `devices invite`, `devices invite-status`, `devices grant-invite`,
  `devices revoke-invite`, `devices revoke`, `devices reconcile-revocation`,
  `purge`, `sources reallow`, `sources reconcile-purge`, `rederive`,
  `doctor`, `usage`, `secrets scan`, `setup`, `uninstall`,
  `replica enroll|sync|status`,
  `cloud estimate|enroll|poll|status|export|migrate`,
  `fleet` (amendment of 2026-12-09), `version` (the observability
  reports `status`, `metrics`, `logs`, and `diagnose` also follow the
  envelope; see their own docs).
- Not covered, deliberately: `serve`, `mcp`, `join`, and the polling `ingest`
  are long-running or stream-oriented; a single trailing object helps no
  consumer of a process that never exits. No output-format registry and no
  streaming variant exist until a user needs one (YAGNI).

### The envelope

With `--json`, a command prints exactly one JSON object on stdout:

```json
{"schema_version":1,"command":"ohya devices list","data":{...},"error":null}
```

- `schema_version` is the envelope contract's version. It changes only on a
  breaking change — a field renamed or removed, or a meaning changed. Adding
  a field to `data`, a new error code, or a new covered command does not bump
  it. The version starts at 1.
- `command` is the command's own name as its `--help` prints it, for example
  `ohya devices list`.
- `data` carries the command's report on success and is `null` on failure.
- `error` is `null` on success; on failure it is
  `{"code":"<stable snake_case>","message":"...","hint":"..."}`. `message` is
  the same text the text output's stderr line carries. `hint` names the
  remedy when one exists and is `""` otherwise.

Diagnostics stay on stderr. The JSON never carries transcript content: the
report holds counts, IDs, states, timestamps, offsets and remedies only.
The join code from `devices invite` appears in `data` and nowhere else — a
failure envelope's `message` and `hint` never contain a code, because a
failed invite mints no code.

Exit codes are unchanged (T059, T060): 0 success, 1 failure, 2 usage error,
3 degraded `ingest --once`. A degraded pass (exit 3) is a completed pass:
`data` carries the counts including `failed` and `stopped`, and `error`
stays `null`. A pass of `ingest --once` that SIGINT or SIGTERM cuts is a
failure, not a completed pass (amendment of 2026-12-14): the process exits
1, `error` carries `interrupted`, and `data` is `null`, because the counts
of a partial pass are not a report. Usage errors (exit 2) keep the T059 text contract — one stderr
line plus a `--help` pointer, nothing on stdout — because they report an
unparseable command line before any command semantics exist; `--help`
remains their remedy.

### Data fields per command

Timestamps are RFC 3339 UTC strings.

- `ingest --once`: `events`, `sources`, `failed`, `stopped`, and `stops`, one
  entry per stopped source: `source_id`, `path`, `offset`, and `remedy`.
  `remedy` is a stable code, not prose: `increase_max_record_bytes` (a size
  stop, ADR 0004) or `repair_source_file` (every other stop). `excluded`
  (added 2026-11-20) is a per-agent map of session files skipped by
  `--exclude` globs at discovery; it is `{}` when no exclusion is
  configured.
- `devices list`: `devices` and `invitations`. A device carries `id`,
  `state`, `paired_at`, `last_path` and `last_sync_at` (both `null` until
  the first sync; `last_path` is `direct`, `relay`, or `unknown`),
  `can_invite`, and `revoked_at` (present only on a
  revoked device).
  An invitation carries `id`, `state`, `used_by` (present only when used),
  `created_at`, `expires_at`, and the derived `expired` flag. Empty
  collections are `[]`, never `null`.
- `devices invite`: `code` (the full join code — the output the operator
  asked for) and `expires_at`. With `--remote`, it also includes the
  public invitation `id`.
- `devices invite-status`: `id`, `state` (`open`, `used`, or `expired`),
  `expires_at`, and `used_by` when the invitation was used.
- `devices grant-invite` and `devices revoke-invite`: `device_id` and
  `can_invite`.
- `devices revoke`: `device_id`.
- `purge`: `dry_run` (`true` without `--apply`), `scope` (the selector
  text), `sessions` and `sources` (empty arrays, never `null`; a session
  carries `id`, `agent`, `device_id`, `native_id`, `events`; a source
  carries `id`, `agent`, `device_id`, `path`, `cursor_bytes`, `events`,
  `native_id`, and — only with `--apply` — `purged_at`), plus the
  `events` and `bytes` totals. The bytes are the evicted sources'
  committed cursors, the mirrored-transcript measure of ADR 0013.
- `sources reallow`: `source_id` and `cursor_bytes` (the restored cursor).
- `sources reconcile-purge` (amendment of 2026-12-14): `source_id` and
  `cursor_bytes`, the cursor of the tombstone as this hub keeps it after
  the commit: the larger of `--cursor` and the cursor that the hub already
  held for the source. Before, the command printed the value of the flag.
- `devices reconcile-revocation` (amendment of 2026-12-14): `device_id`.
- `rederive`: `events` (rows of sources that were stale when their chunk
  began; at the end of a complete pass, the stale rows of the plan),
  `sessions` (sessions finalized or dropped), `chunks` (committed
  transactions), `expansions` (chunks that rolled back because a touched
  session held rows from other sources), `stale_sources` (sources that
  received rows from an older parser build during the pass; rerun), and
  `duration_ms`.
- `doctor`: `findings`, one entry per check: `check`, `severity`
  (`ok`, `warn`, `error`, or `unknown`), `detail`, and `remedy` (the
  one-line remedy, `""` when none is owed). `unknown` marks the
  `stopped_sources` check when doctor could not read the hub database;
  its `detail` names the cause, and it does not change the exit code.
  Error findings ride in `data`, not in `error`: the findings are the
  report and the exit code is the verdict, exactly like a degraded ingest
  pass carries its stops through `data`.
- `version`: `version`, `revision`, `dirty`, `go`, `schema`, `parser.claude`,
  `parser.codex`, `parser.pi` (the T061 keys), plus `parser.antigravity`
  (amendment of 2026-12-07) and `parser.opencode` (amendment of 2026-12-14) —
  so one vocabulary spans the text line and the JSON object.
- `service status|start|stop|restart`: `service` (`service` or `hub-service`),
  `action`, `installed`, `edited`, `loaded`, `running`, `changed`, plus
  optional `path` and `detail`.
- `search`: `query`, `matches` (`[]` when empty; each item carries `event_id`,
  `session_id`, `agent`, optional `repo`/`cwd`/`time`/`time_ms`, and redacted,
  sanitized `excerpt`), `truncated`, optional `truncation_reason`, and
  optional `redactions`.
- `show`: `session` (`id`, `agent`, `device_id`, `native_id`, optional
  `repo`/`cwd`/`branch`/`model`/`first_prompt`/`started_at`/`started_at_ms`/
  `last_event_at`/`last_event_at_ms`/`settled`, and `event_count`), `events`
  (`[]` when empty, oldest first; each item carries `id`, optional
  `time`/`time_ms`/`role`/`tool_name`, `kind`, and `excerpt`), `truncated`,
  optional `truncation_reason`, and optional `redactions`.
- `sessions`: `sessions` (`[]` when empty, newest first, excluding synthetic
  `ohya-synthetic:` companions; same session shape as `show.session` with
  `settled` computed against the hub's 10-minute `events_settled` threshold),
  `truncated`, optional `truncation_reason`, and optional `redactions`.
- `sql`, `search`, `show`, and `sessions` add `source` and
  `replica_age_seconds` when a `--remote` command answers from the local
  read-only replica (amendment of 2026-12-14): `source` is `"replica"`, and
  `replica_age_seconds` is the age of the replica in seconds. The command
  prints one warning line on stderr in the text mode and in the JSON mode,
  and exits 0.
- `sql`, `search`, `show`, and `sessions` add `ingest` when they read a hub
  database, locally or over `--remote` (amendment of 2026-12-15): an object
  with `state` and, when a snapshot exists, `age_seconds`, the age of the
  newest snapshot of the ingest instance under Section "Amendment
  (2026-12-15): the recall commands name the state of the ingest". The
  field is absent when a command answers from a replica.
- `fleet` (amendment of 2026-12-09): `since`, `until`, `partial`, optional
  `notes`, `runs`, `unread_runs`, the four outcome counts `done`,
  `blocked`, `no_close_out`, and `in_progress`, `tasks` (`[]` when empty),
  and optional `redactions` and `injection_flags`. A task carries `task`,
  `title`, `project`, `runs`, the four counts, `state`, `last_run_at`,
  `last_run_session`, and `blockers` with `unblock_when` when the state is
  `blocked`. Tasks are scoped by workspace. `project` shows the Looper
  workspace path, the repository, or the working directory. `title`,
  `blockers`, and `unblock_when` are sanitized stored
  text, like the `excerpt` of the recall commands.

### Error codes

Codes are stable snake_case identifiers; consumers may branch on them.
Every failure maps to exactly one code.

| Code | Meaning | Hint |
|---|---|---|
| `internal_error` | Any failure no rule below classifies | — |
| `database_open_failed` | The hub database could not be opened (`ingest`, `rederive`, `purge`, `annotate`, `sources reallow`, `usage`, `fleet`, `mcp`, `secrets scan`, and the recall commands without `--remote`); for `annotate`, `usage`, `fleet`, `purge`, `rederive`, `mcp`, `secrets scan`, and the recall commands without `--remote`, also when its file does not exist. A missing file is not a failure of `ingest` and `sources reallow`: `ingest` creates the database and its directory, and `sources reallow` creates the database when its directory exists and reports this code when it does not | check the `--db` path and its permissions; when the open fails, `ingest --once`, `purge`, `annotate`, `sources reallow`, `usage`, `fleet`, `secrets scan`, and the recall commands add `another ohya process may hold the database` (`rederive` waits for the lock instead); for `annotate`, `mcp`, and the recall commands, when the file does not exist: run `ohya setup` to start capturing sessions, or pass `--remote` to query a joined hub; for `usage`, `fleet`, `purge`, and `rederive`, when the file does not exist: run `ohya setup` to start capturing sessions on this machine; for `secrets scan`, when the file does not exist: run the scan on the hub that holds the records, or pass `--db` |
| `insufficient_disk_space` | A command found less free disk than it needs (`rederive`: before a chunk, or SQLite reported a full disk inside a chunk or at the checkpoint after one; `setup`: a recovery point; `cloud migrate`: the staging directory cannot hold the hub; `replica sync`: less than 64 MiB stay free on the disk of the replica directory) | free space where the hint names it, then rerun |
| `interrupted` | SIGINT or SIGTERM stopped a command that runs once: `cloud migrate`, `cloud export`, `replica sync`, or `ingest --once`. The process exits 1, because the command did not finish. The polling `ingest`, `join`, and `serve` stop with exit 0 and print no JSON, as `mcp` does in each of its modes | the command to run again, and what stays |
| `migration_staging_incomplete` | `cloud migrate --resume` found staged files of a migration that are not complete | run `ohya cloud migrate --abort`, then start the migration again without `--resume` |
| `migration_staging_shared` | The staging directory of `cloud migrate` holds a file that is not a staged file of the migration. A new migration stops before it contacts the server; `--abort` ends the migration on the server and then reports the files that stay | pass `--staging-dir` a directory that holds the staged files of the migration only; the state directory is not one |
| `migration_not_found` | `cloud migrate --resume` found no migration of this hub in progress | run `ohya cloud migrate` without `--resume` to start a migration |
| `migration_delta_too_large` | `cloud migrate` built a delta above 4 GiB | run `ohya cloud migrate --abort`, then start the migration again when the hub changes less |
| `migration_stale_delta` | The server answered `409 stale_delta`: it stores a delta of this migration with a higher attempt number, so the state file of the migration is an older copy | run `ohya cloud migrate --abort`, then start the migration again without `--resume` |
| `replica_not_ready` | `replica status` found no state file, or `replica sync` found no enrollment in the state directory | run `ohya replica enroll`, then run `ohya replica sync` |
| `replica_sync_in_progress` | Another `replica sync` holds the lock file of the replica directory | wait until the other sync ends, then run the sync again |
| `replica_stalled` | `replica sync` got no header and no byte from the server for 2 minutes | check the connection to the server, then run the sync again |
| `replica_seed_pending` | The server answered `503` to the request of the seed of `replica sync` for 30 minutes | check the hub and the control plane on the server, then run the sync again |
| `replica_unauthorized` | The server answered `401` or `403` to a request of `replica sync` | request a new replica token, run `ohya replica enroll` with it, then run the sync again |
| `replica_server_error` | The server ended `replica sync` with an answer of another status, for example `404` with `seed_unavailable` or `500` | the message has the status and the code of the server; check the server, then run the sync again |
| `replica_open_failed` | `sql`, `search`, `show`, and `sessions` could not open the local read-only replica with `--replica`. A replica without a database file is `replica_not_ready`. A `--remote` command whose fallback cannot open the replica reports the failure of the hub, `hub_unreachable` | run `ohya replica sync` |
| `rederive_stopped` | `rederive` stopped on an interrupt, or on an error after it committed at least one chunk; a full disk and a blocked log are the two neighboring codes; any other error before the first commit is `internal_error` | the hint says whether committed chunks stay; rerun `ohya rederive` |
| `write_ahead_log_blocked` | `rederive` stopped because a reader kept the write-ahead log at 2 GiB or larger | wait until long readers finish, then rerun; the committed chunks stay |
| `state_recovery_failed` | The state directory's identity or checkpoint files exist but cannot be used (`ingest`) | restore them from a backup |
| `missing_agent_root` | A session directory passed with `--<agent>-root`, or an OpenCode database passed with `--opencode-db`, does not exist when the command starts (`ingest`, and `join`, which prints no JSON) | pass the flag or create the directory or database |
| `hub_identity_absent` | `devices invite` found no saved hub identity to compute an address from | run `ohya serve` once to create the hub identity, then retry |
| `registry_open_failed` | The device registry could not be opened (`devices` subcommands) | check the `--state` directory |
| `device_unknown` | A device command named a device that is not paired | run `ohya devices list` |
| `remote_invites_unsupported` | The hub lacks the invitation capability | upgrade ohya on the hub |
| `invite_permission_required` | A paired device requested an invite without a grant | run `ohya devices grant-invite <device-id>` on the hub |
| `invite_unavailable` | A device cannot read the requested invitation | check the ID and the device's permission on the hub |
| `device_already_revoked` | `devices revoke`, `devices grant-invite`, or `devices revoke-invite` named an already-revoked identity | revocation is final; re-admission needs a new identity |
| `service_not_configured` | `service start|stop|restart` found no owned setup receipt | run `ohya setup` (or `ohya setup --hub` for the hub service) first |
| `service_unit_missing` | the setup receipt exists, but its unit file is missing on disk | run `ohya setup` to recreate the service unit |
| `service_control_failed` | the user service manager failed a `service` action | check your user service manager and run `ohya doctor` |
| `not_paired` | a `--remote` recall command found no pairing credential or hub address | run `ohya join` first |
| `unauthorized` | the hub refused the device credential during remote recall | device was revoked or state belongs to a different hub |
| `fts_syntax_error` | `search` failed to parse an FTS5 query (for example unquoted punctuation) | wrap punctuation-bearing terms in double quotes |
| `session_not_found` | `show` named an unknown session ID | find session ids with `ohya search` or `ohya sessions` |
| `query_denied` / `query_failed` | the recall query of `sql`, `search`, `show`, or `sessions` was denied by the read-only policy or failed with no class below. The device reports a denial by its own check, and by the local engine, as `query_denied`. Over `--remote`, the hub sends a denial by its policy in its rejection frame, so the command reports `query_failed` | — |
| `empty_query` / `multiple_statements` / `query_too_large` | the recall commands refused the query before it ran: it holds no statement, more than one statement, or more than 64 KiB; with `--remote` the device refuses it before it connects, also when the hub is unreachable | `pass a SELECT or allow-listed read-only PRAGMA statement` / `pass exactly one SQL statement per call` / `shorten the query to at most 64 KiB` |
| `query_read_failed` | `ohya sql -` could not read the query from stdin | — |
| `query_deadline` / `annotate_deadline` | the execution deadline of the engine ended the call: of the local engine, or over `--remote` of a hub that sends its deadline with its own wire code | — |
| `server_busy` | every query slot of the engine was taken; over `--remote`, the hub has no free query slot, or it serves its bound of connections in total or for this device | `retry once an active query finishes`; for `annotate`: `retry once an active request finishes`; over `--remote`, both hints add `or a connection to the hub closes` |
| `annotate_rejected` | `annotate` refused the request: it is empty, it breaks a rule of the tool or of the store, or the hub rejected it; a hub below the deadline change sends its deadline as a rejection; a hub in `--read-only` mode sends its read-only code ([ADR 0025](0025-hosted-hub-contracts.md)) | for an empty request: `pass one JSON object matching {"operations":[...]}`; when the hub is in read-only mode: `the hub is in read-only mode; retry when the hub accepts writes again`; otherwise — |
| `annotate_too_large` | the annotate request holds more than 1 MiB; the device refuses it before it connects, and the hub refuses it too | keep the annotate request to at most 1 MiB |
| `annotate_read_failed` | `ohya annotate -` could not read the request from stdin | — |
| `annotate_failed` | `annotate` failed with no class above | — |
| `source_not_purged` | `sources reallow` named a source that is not purged | run `ohya purge` with the selectors of the purge; its report prints the purged source IDs |
| `reallow_failed` | `sources reallow` failed | check the hub database state and retry |
| `reconcile_purge_failed` | `sources reconcile-purge` could not replay the purge onto this hub | verify `--device-id` and `--agent` |
| `hub_unreachable` / `annotate_unreachable` | a `--remote` recall command got no answer from the hub: the dial, the hello, the request, or the reply failed on the connection. A hub at its bound of authenticating connections sends its busy answer and closes at once. The device can lose that answer, and the command then reports this code instead of `server_busy` | check the connection to the hub, then retry; for `annotate`: the hub may or may not have stored the request, and annotate is idempotent, so retry it |

Classification is by sentinel (`errors.Is`), never by matching message text:
`watch.ErrStateLost` and `device.ErrUnusable` map to `state_recovery_failed`,
`registry.ErrDeviceUnknown`, `registry.ErrAlreadyRevoked`, and
`registry.ErrDeviceRevoked` to their codes,
`hubsync.ErrTransport` to `hub_unreachable` and `annotate_unreachable`.
Six sentinels of `migrate`, `ErrDiskSpace`, `ErrSyncInProgress`, `ErrStalled`,
and `ErrSeedPending` of `replica` map to their codes in the same way. An interrupt
wraps `context.Canceled` at the call site of each command that runs once,
because the hint names that command.
Failures whose class only the failing call site knows are wrapped there;
`hub_identity_absent` wraps `address.ErrNoIdentity` at the invite call site.

## Consequences

Agents and scripts read one JSON object instead of parsing prose, and the
text output stays the default for humans. `schema_version` is a promise of
stability, so additive changes must not bump it — a golden test per command
pins the field names, and one shared struct decodes every command's output.
The exit-code contract does the heavy lifting for control flow; the envelope
carries the facts. Two sentinels were added where classification would
otherwise rest on prose (`registry.ErrAlreadyRevoked`,
`control.ErrNotProvisioned`); both preserve their messages' existing text.
Covering the long-running commands stays deliberately undone: a trailing
object after hours of serving serves no consumer, and inventing one now
would add contract surface without a user.

## Amendment (2026-11-16): transport code follows the address transport

[ADR 0011](0011-tailcat-address-transport.md) replaced the embedded
coordination plane with the Tailcat address transport. The table and the
sentinel list above are updated: `coordination_plane_absent` and
`control.ErrNotProvisioned` left with the plane (T123), and
`devices invite` fails with `hub_identity_absent` (wrapping
`address.ErrNoIdentity`, T122) when the state directory holds no hub
identity. No other code changed.

## Amendment (2026-12-07): `sessions` reads the settled state from a view

Migration 016 adds `sessions_settled`, the sessions idle at least 10
minutes without the synthetic companion sessions. The `settled` field of
each `ohya sessions` row now comes from that view, so the 10-minute cutoff
of that command is defined in the database. The output does not change:
the command still lists active sessions and marks them. A database or a
hub below schema 16 has no view, and there the command evaluates the
cutoff itself, so `--remote` keeps working with an older hub. The command
sends the query of the view first. Against an older hub that query fails
with `no such table: sessions_settled`, and over `--remote` the hub
stores one usage record with the outcome `sql_error` for it.

`ohya show` computes the `settled` field of its `session` shape from the
same cutoff in the command. The view has no row for a companion session,
so it cannot answer for every session that `ohya show` names.

## Amendment (2026-12-07): a failed transport is not a deadline

The table gets `hub_unreachable` and `annotate_unreachable`
([ADR 0003](0003-remote-query-annotate.md), amendment of the same date).
Before, a failed dial or a stalled connection left a `--remote` recall
command with `query_failed`, and the device-side usage record counted the
stall as `timeout`, the outcome of the 5 s SQL deadline.

The hub's execution deadline changes its code over `--remote` at the
same time, because the hub now sends it with its own wire code. `ohya
sql` reports `query_deadline`, where it reported `query_failed`. `ohya
annotate` reports `annotate_deadline`, where it reported
`annotate_rejected`, because the hub sent the deadline as a rejection. A
hub below this change still sends its deadline as a rejection, and the
commands report it as before.

The session repeats a failed exchange once on a new connection. When
that retry fails too, the error names the first attempt. A failed first
dial or hello returns at once. `annotate_unreachable` carries a hint,
because the request can reach the hub and lose its answer. A query
without a statement, with more than one statement, with a NUL byte, or
above 64 KiB, and an empty annotate request are not a failed transport:
the device refuses them before it connects to the hub, so it does not
send them and does not retry them. The commands report `empty_query`,
`multiple_statements`, `query_denied`, or `query_too_large` for the query
and `annotate_rejected` for the request, also with `--remote` and also
when the hub is unreachable.

The table now lists `empty_query`, `multiple_statements`,
`query_too_large`, and `annotate_rejected`, and the other codes that
`ohya sql` and `ohya annotate` report: `query_deadline`,
`annotate_deadline`, `server_busy`, `annotate_too_large`,
`annotate_failed`, `query_read_failed`, and `annotate_read_failed`.
They were missing from the table since the commands got them. The two
codes of `sources reallow`, `source_not_purged` and `reallow_failed`,
are in the table for the same reason. The recall commands report a busy
hub as `server_busy` since the same day; before, they reported
`query_failed`, where `ohya annotate` reported `server_busy`.

Over `--remote`, the hint of `server_busy` also names a closing
connection. The hub answers `busy` when its engine has no free slot, and
also when it serves its bound of connections, in total or for the device.
No query has to end for the second bound to open.

`ohya usage` reports a hub that it cannot open as `database_open_failed`
since the same day, with the hint of the recall commands. Before, it
reported `internal_error`. For a missing file, the hint of `usage`
names `ohya setup` only: the command reads no remote hub and has no
`--remote`. The table also says which commands report the code for a
missing file: the writer commands create the database there. The Hint
cell names the commands whose hint adds `another ohya process may hold
the database`. `rederive` waits for the lock, and its hint omits the
clause. The polling `ingest` waits too; it prints no JSON, so it prints
no hint, and a failed open prints its message on stderr.

A denial by the hub is `query_failed` over `--remote`, where the local
engine reports the same denial as `query_denied`: the wire has one code
for every rejection of the hub. The device refuses only a query above
64 KiB, without a statement, with more than one statement, or with a NUL
byte. Over `--remote`, only the hub applies the read-only policy. The
two codes differ for every statement that the policy denies, also when
the device and the hub run one version.

## Amendment (2026-12-07): a fourth parser key

The list of the `version` keys above is updated. Since commit `7a5b237`
(2026-11-22), `ohya version` also prints `parser.antigravity`, the output
version of the Antigravity parser. No other key changed.

## Amendment (2026-12-09): `fleet` reports Looper task runs

`ohya fleet` is a covered command. It reads the local hub database only
and has no `--remote`. The bullet in "Data fields per command" lists its
fields. The report is `partial` with a note when the window holds more
than 5,000 runs; the report then holds the 5,000 newest runs.

The decision says that the JSON never carries transcript content. `fleet`
is an exception of the same kind as the recall commands: `title`,
`blockers`, and `unblock_when` are stored text from the sessions of Looper
task runs. Without them the report cannot tell two tasks with one id apart,
and it cannot show why a task is blocked, which is the purpose of the
command. The command passes the three fields through the same redaction as
the recall commands, and it counts the replacements in `redactions` and
instruction-like phrases in `injection_flags`.

The command reports a hub that it cannot open as `database_open_failed`,
with the hint of `usage`. Every other failure is `internal_error`, also
when the `--deadline` ends the report: the command prints no partial
report on a deadline, because the counts of a partial read would be wrong.
Usage errors keep the text contract of exit code 2.

## Amendment (2026-12-10): the commands that run once

`ohya cloud migrate`, `ohya cloud export`, and `ohya replica sync` are
covered commands. They run once and can run for an hour on a hub of 30 GB.
A failure prints the envelope. An interrupt prints the envelope with the
code `interrupted`, and the process exits 1: the command did not finish.
The three commands print one line on stderr before the envelope, as
`rederive` does. The table has the rows of their codes.

The success output of the three commands did not change, with one
exception. `ohya replica sync` has the field `reason` in its data when the
sync seeds again. The field is absent when the sync needs no seed. A golden
test pins the fields (`TestReplicaSyncJSONGolden`).

An answer of the server that ends `ohya replica sync` has a class:
`replica_unauthorized`, `replica_server_error`, or `replica_seed_pending`.
The message keeps the status and the code of the server, because a script
can need them. Every other failure of the three commands stays
`internal_error`. `cloud migrate` and `cloud export` print
`internal_error` for an answer of the server.

## Amendment (2026-12-14): `doctor` says when a check could not run

The severity of a doctor finding has a fourth value, `unknown`. The stop
check, `stopped_sources`, reports it and names the cause in `detail` when
doctor could not read the hub database; before, it reported `ok` in that
case, although the codex and pi parsers need the first native ID that the
hub stores for a source. An unknown finding changes neither the exit
code nor the verdict: exit 0 still means that no finding is an error. The
text report counts the unknown checks in its summary line and no longer
prints `all checks passed` while one is unknown. `schema_version` stays
1: a consumer that treats every severity other than `error` as passing
keeps its result.

`doctor --max-record-bytes` above 1073741824 (1 GiB) is a usage error
(exit 2, text only). The stop check reads up to the bound plus one byte
of each source with pending bytes into memory, and the largest int64
overflowed that addition. The bound keeps the read finite and the
addition exact.

## Amendment (2026-12-14): `purge` and `rederive` never create the hub database

Both commands opened the hub database with an open that creates. On a
`--db` whose directory existed but whose file did not, `purge --apply`
created an empty hub, purged nothing, and exited 0; `rederive` created
one and reported that nothing was re-derived. With `--db` in a missing
directory, the same commands failed with the plain open error and its
hint. Since this day both commands refuse a `--db` whose file does not
exist before they open anything: the dry run and `--apply` of `purge`
alike. The failure is `database_open_failed` with the hint of `usage`,
exit 1, in text and with `--json`; the `message` names the missing
path. Nothing is created. The row of the code above says so.

## Amendment (2026-12-14): a signal stops `ohya mcp` cleanly

`ohya mcp` exited 1 and printed `ohya: context canceled` when a client
or a user stopped it with SIGINT or SIGTERM. `ingest`, `join`, and
`serve` exit 0 in that case. The server returns the cancel of its
context as an error. The command now treats the cancel of its signal
context as a clean stop in its three modes (a local database, a joined
hub, and a replica): the process exits 0 and prints nothing. The row of
`interrupted` names `mcp` with the commands that stop with exit 0.
`ohya mcp` prints no JSON, so the row changes its list only.

## Amendment (2026-12-14): `ohya mcp` refuses a missing database

`ohya mcp --db` created the directory and an empty hub database when
its path did not exist. The `sql` tool then answered `[[0]]` with no
error, so a wrong path looked like an empty memory. The command now
refuses a missing file as `ohya annotate` and the recall commands do:
it exits 1 with the message of a missing hub database and the hint of
`ohya sql`, before it completes a handshake, and it creates no
directory and no database. The row of `database_open_failed` lists
`mcp` with the commands that report the code for a missing file.
`ohya mcp` prints no JSON.

`ohya setup` verified its memory tools through that side effect: on a
state without a database, the `ohya mcp` process of the verification
created the database. Setup now creates a missing database itself,
with the current schema, before it verifies the memory tools. The
`memory` result reports a failure of that creation.

## Amendment (2026-12-14): `--instance` of the observability reports

`ohya status`, `ohya logs`, and `ohya metrics` take `--instance` with
the id of one instance: 32 lowercase hex characters. The exit codes of
the three commands for that flag:

| Value of `--instance` | Exit | Output |
|---|---|---|
| not 32 lowercase hex characters | 2 | the usage error of the decision above: one stderr line with a `--help` pointer, no envelope |
| well formed, no instance directory of that id | 3 | one envelope with `error: null`, no instance, and the finding `instance_not_found` in `data.findings` |
| well formed, no instance directory of that id, `logs --follow` | 1 | no envelope, like every failed follow; the stderr line names the id |

Before this amendment the three commands passed the value of the flag to
`observe.LoadInstanceView`. For `--instance short` that function answered
`observe: instance id "short" is not a valid directory name`. The command
returned that error unclassified, so the envelope printed it as
`internal_error` and the process exited 1. A well-formed id that named no
instance directory gave a phantom instance without a snapshot: `status`
and `metrics` exited 3 with a finding about a missing snapshot or history,
and `logs` exited 0 with `logs_complete`. The finding `instance_not_found`
is not an error code: a report of an unknown instance is a completed,
degraded report, and `error` stays `null`.

## Amendment (2026-12-14): a `--remote` recall command names the replica

When the primary is unreachable and a `--remote` recall command falls back
to the local read-only replica, the command prints one warning line on
stderr in the text mode and in the JSON mode, where the JSON mode printed
nothing. The command exits 0. The data of `sql`, `search`, `show`, and
`sessions` holds `source: "replica"` and `replica_age_seconds`, so a
consumer can see that the answer is old. Before, the data held no source.

`--remote` with `--replica` is a usage error of the recall commands, as it
was of `ohya mcp`: exit 2, one stderr line plus a `--help` pointer, and
nothing on stdout, also with `--json`. Before, the recall commands exited 1
with the code `conflicting_flags`, which this table never listed.

`ohya show` clips `session.first_prompt` to its first 200 characters, as
`ohya sessions` does. Before, the full prompt went through the 256 KiB
output bound of the engine, and a session with a prompt above that bound
was reported as `session_not_found`.

## Amendment (2026-12-14): a fifth parser key

The list of the `version` keys above is updated again. `ohya version`
prints `parser.opencode`, the output version of the OpenCode parser, the
fifth deriver of `internal/events`. `ohya status` already lists that
version under the agent name `opencode`. Before this amendment, the line
of a build with a changed OpenCode parser did not differ from the line of
a build with the former one, so the comparison before `ohya rederive`
could not tell the two binaries apart. No other key changed.

## Amendment (2026-12-15): the recall commands name the state of the ingest

A recall command read the hub database and reported the state of that
database alone. The database holds no fact about the ingest that feeds it.
When the ingest of the hub stopped, `ohya sessions`, `ohya search`, `ohya
show`, `ohya sql`, and the MCP tool `sql` kept their exit code 0 and
printed nothing on stderr, so an agent found the old sessions and no sign
that new sessions were missing.

Each result of `ohya sql`, `ohya search`, `ohya show`, and `ohya sessions`
now holds `ingest`, an object with `state` and, when a snapshot exists,
`age_seconds`: the age of the newest snapshot that an instance with the
role `ingest` published under the `observe/` tree of the state directory
of the database. The same object is in the structured content and in the
text content of the MCP tool `sql`, and in the reply of a `--remote`
query, which the hub fills from its own tree. `state` is one of:

- `fresh`: the newest snapshot is at most thirty seconds old and its
  process runs, or the command cannot probe that process. This is
  evidence of a recent snapshot. The progress field reports completed
  passes separately.
- `stale`: the snapshot is older than thirty seconds and its process
  runs or cannot be probed. The limit is the one of `ohya status`, and
  both commands read the same snapshot with the same rule.
- `stopped`: no process holds the pid of the newest snapshot, or the
  snapshot says that the process shut down. Sessions recorded after that
  snapshot can be missing.
- `unknown`: no instance with the role `ingest` published a readable
  snapshot. `ohya ingest --once` and `--observe off` publish none.

Both modes print one line of text on stderr when the state is `stale` or
`stopped`, like the warning of the replica fallback: `warning: ingest
stopped; its last snapshot is 2h0m old, so recent sessions may be
missing`. The exit code stays 0, because ADR 0005 makes a non-zero exit a
failed command: the answer about the stored sessions is correct, and a
caller that treats a non-zero exit as a failed recall would lose it. A
consumer that needs the state reads `ingest` in `data`, or the stderr
line. `ohya show` prints the line also when no session has the given id,
before its error: the session can be missing because the ingest stopped.
That command keeps exit 1 with `session_not_found`.

The field is absent in three cases: a command that answers from a replica
(`--replica`, or the fallback of a `--remote` command), because a device
cannot know the state of the ingest on the hub and the replica already
carries `source` and `replica_age_seconds`; a hub that predates this
amendment; and an `observe/` tree that the command cannot read. The field
describes the one ingest instance of the hub host. The ingest of a joined
device uploads to the hub and publishes under the state directory of that
device, so the hub does not report it.


### Ingest pass progress

A snapshot from a local ingest instance includes `ingest_progress`.
Recall exposes the same data in `ingest.progress`. If this object has no
`last_completed_at_ms`, the instance has yet to complete its first pass.
After each completed pass, including an idle pass, the object records the
completion time as Unix milliseconds and the counts in `failed_sources`
and `stopped_sources`. Interrupted passes keep the previous progress.
Old snapshots and snapshots reduced to fit the size limit can omit the object.

`ohya status` shows this progress for the ingest instance. When recall
returns no rows and the ingest snapshot is fresh, the CLI warns if the
first pass has yet to complete or the last pass reported source failures
or stops. Hub progress covers the hub's ingest process. It cannot verify
progress on paired devices.
