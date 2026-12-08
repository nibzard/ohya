# Notes

This file holds open items only: risks, open decisions, and ideas. Give one
topic per bullet, with a date, a file reference or a verification step, and
mark a claim that is not verified. Remove a bullet when it is resolved. The
notes up to 2026-12-06 are in `docs/notes/history.md`; durable decisions are
in `docs/adr/`. Never put secrets, transcripts, or large dumps here.

## Hub operations

- The live hub still needs `ohya rederive` (about 839k Claude Code rows, one
  transaction that holds the only writer connection for its full duration).
  The rehearsal of 2026-12-05 re-derived a 1.62 GB sample in 72 s with about
  46 s of writer unavailability and 2.22 GB of extra space. The full run
  needs 75.8 GB, and the host had 67.3 GB free. See "Re-derive rehearsal"
  in `docs/release-operations.md`.
- Open: batch the re-derive pass so that its write-ahead log stays bounded.
  A smaller log needs a design that keeps each session, its events, and the
  search index consistent (`internal/store/rederive.go`).
- Backup (2026-12-02): no schedule, and one copy on one disk. A backup below
  the virtual machine was not checked. Idle-time execution and incremental
  backup of the recovery point are not implemented.
- Secrets triage is not finished. The list of 2026-11-24 names 427 sessions
  with plausible matches, 61 of priority 1. The rescan of 2026-11-30 did not
  finish, nothing is purged since then, and the rotation state is not known.
  Rotate first, then purge.
- 170 real Claude Code sessions (85,936 events; count of 2026-11-30) exist
  only in `hub.db` and its backup. Unverified: Claude Code removes
  transcripts that are older than about 30 days on each device.

## Sync and devices

- `join` and `ingest` take no lock on their state directory, so two uploaders
  can run on one set of checkpoints. Whether an older acknowledgment can
  overwrite a newer one is unverified. A single-writer lock per state
  directory is the candidate fix; add it to the assumptions of `tla/Sync.tla`.
- An unused invitation stays redeemable after a rejoin, and no command
  revokes one. Consuming or revoking it changes the authorization state
  machine, so it needs a TLA+ update first.
- `ohya join CODE` puts the code into the shell history and the process
  list. `--join-code-env`, the installer `--join` prompt, and the menu bar
  app keep it out.
- After an upgrade, a joined device needs `ohya join CODE` and then
  `ohya setup`. Until setup replaces the service, two join processes run on
  one state directory. Error messages should point to the installer.
- The hub endpoint emits no authentication-failure or pairing transition
  events. `internal/uploader` alone emits `EventAuthFailure`.
- `doctor` does not scan the launchd plists of a macOS hub
  (`cmd/ohya/doctor.go`).
- `store.OpenReadOnly` has no busy retry, and macOS was not tested
  (`internal/store/store.go`).
- Unverified for the in-process netstack: a hub host that dies without FIN
  or RST is noticed only at the next exchange or by TCP keepalive.
- Open: after re-derivation, the original of a byte-identical pair follows
  the walk order, not the arrival order. Only the row id in `duplicate_of`
  moves. Decide whether this is the wanted order.
- A repair that keeps size and mtime needs a restart, and a pass with
  progress still rewrites the whole checkpoint file. If that dominates,
  move the checkpoints into SQLite; this needs an ADR.
- Session-start recall supports Codex and Claude Code only
  (`cmd/ohya/session_start.go`); Pi and Antigravity wait for evidence.
- Native launchd smoke of the stderr log file was never run. Unverified
  whether a later release did it.

## Store and search

- `LIKE` dominates the slow `sql` calls. No decision exists on a substring
  index (FTS5 trigram) or on a deadline hint. Commit `0d362ae` added a
  bounded-candidate recipe but no index.
- Open: a blob with role `system` (20 of 2,477 blobs in one sample) is in no
  transcript message, only in `raw_json`. The recall bench must show whether
  a search needs it.
- `internal/fixgen` generates no request-log records, so benchmark corpora
  lack about 20 % of the rows of a real Claude Code file.
- Hub size levers, none chosen: compress `raw_json` at rest (about 5 GB; SQL
  over `raw_json` then needs a decompress function), or derive `text` on
  demand (about 4 GB; costs query speed). Each needs an ADR.
- A `GROUP BY` over `events` joined to `sources` wrote 25 GB of temporary
  files in 30 minutes. Hub-wide analytics need a clone or
  `PRAGMA temp_store=MEMORY`.
- Bulk import idea: drop the FTS triggers and the derived indexes, then
  rebuild. Keep the one-transaction rebuild of `events_fts`.
- 274 historical sessions keep a NULL `repo` (2026-11-25; ADR 0009). Option
  A keeps ADR 0009. Option B lets a session inherit the repository of the
  sibling session nearest in time on the same device and directory; this
  needs a derivation change, a `DB.md` update, and `ohya rederive`.
- `hintLike` is wrong in 6 of 9 field errors, and the E1 hint of plan 007
  does not help the errors that need a column passed through a common table
  expression (`internal/memory/query.go`).

## Parsers and sources

- Pi: `reasoning` has no non-zero sample, and `cacheWrite1h` is 0 in every
  record. Both stay unmapped. Recheck when a non-zero sample appears.
- Idea: skip unchanged cold subtrees with directory mtimes or inotify and
  kqueue hints, with periodic fallback sweeps, to cut idle discovery CPU.

## Model checks and tests

- Next state-machine candidates, with the same fuzz pattern: hub ingest
  idempotency in `internal/store`, then the registry against `tla/Auth.tla`.
- Repeat all four freshness workloads on the relay path when a two-host
  relay environment exists (T065).
- Rules that wait for a check:
  - Bump the parser `OutputVersion` in the same commit as a behavior change.
  - `internal/store/ingest_test.go` mirrors the adapters of
    `internal/events`. Change both together.
  - Tests compare normalized paths. On macOS, `t.TempDir()` sits behind
    `/var`.
  - Every new exchange after hello must mirror the recovery read in
    `roundTrip` (`TestBusyHubRetries`).
  - Keep the near-miss negatives in `internal/secrets` in step with the
    pattern table.
  - Tests must stub `hubUnitMainPID` in `cmd/ohya`. The default invokes the
    real `systemctl`.
  - A benchmark over a bounded corpus re-primes or regenerates. It never
    calls `b.Fatalf` on exhaustion.
  - Repin the fixgen hashes and the tables in `docs/performance.md`
    together.
  - `go list -deps ./internal/uploader | grep go-sdk` must print nothing.
  - Verify the `launchctl print` parsing on a logged-in GUI Mac.
  - Stop a test child only after it did observable work. A SIGTERM in its
    first 300 ms arrives before its signal handler exists.
  - Regenerate `docs/assets/terminal.svg` when the output that it shows
    changes.

## Code structure

- Candidates: `store.DB.Writer()` returns the raw writer (about 300 test
  calls); `ohya usage` holds hub SQL and tool call record shapes in the CLI;
  `settledWindowClause` in `cmd/ohya/recall.go` copies the 10-minute rule of
  `events_settled`; a per-agent descriptor, because adding an agent needs
  edits in many places.
- Kept on purpose: consumer-side interfaces that test fakes implement;
  `store.DB.Ingest` owns cursor, overlap, and ownership rules in one
  transaction; `registry` depends on `hubsync`.

## Methods and external rules

- Ingest benchmarks on the shared VM disk vary by ±300 %. Compare with
  `TMPDIR=/dev/shm` and alternate the two test binaries.
- The `sql` tool returns JSON numbers, which decode as float64 in Go. A
  harness that parses IDs must use `CAST(id AS TEXT)`.
- Unverified, external: the verification gate runs `go mod download all`.
  Stage a `go.sum` from that command. A tidied `go.sum` fails the gate.
- Never run `codex login --with-api-key` against the real `~/.codex`. It
  replaces `auth.json`.
- `make tla` stays on TLC. everystate 0.4.1 gave wrong results on small
  specs.
