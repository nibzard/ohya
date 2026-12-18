# ohya — Notes

Open working knowledge only: unresolved questions, pending decisions, and
unverified claims that the next task may need. `make check` caps this file
at 16 KiB (`repocheck`, rule `notes-size`).

- Add a dated bullet. One topic per bullet. Mark unverified claims, and
  name a file or a check that verifies them.
- Delete a bullet when it is resolved or disproved. Git history keeps it.
- Put durable decisions in the documentation, and a recurring lesson in a
  check or an API, not here.
- Never put secrets, transcripts, or large dumps here.

The notes up to 2026-12-16 are in
[notes-archive-2026-12-16.md](notes-archive-2026-12-16.md).
Each bullet below cites its source line there.

## Hub and release

- The hub host still runs v0.10.0 after the v0.11.0 release. Setup
  needs about 49 GB of free space for the recovery point of the 36 GB
  hub, and 22 GB was free on 2026-12-16. Free space or grow the disk,
  then install v0.11.0 on the hub (`docs/release-operations.md`).
- Install the fixed binary on the hub host, then run its `ohya setup` once
  more: the two unit files keep `StartLimitIntervalSec=60` and
  `StartLimitBurst=5` until setup writes them again. The new binary moves
  the hub to schema 19, and v0.10.0 then refuses that database
  (2026-12-15, archive L66).
- `ohya status` of the installed binary exits 3 with `sources_stopped`:
  one instance observes 2 stopped sources on the hub host (2026-12-15,
  archive L83).

## Decisions for the owner

- The memory budget of `sql` cannot see the text of an event. `snippet()`
  takes 52 s on an event with 100,000 instances of a term. Indexing only
  the first N bytes of `text` closes the gap, but needs a decision on N and
  an index rebuild on each hub ([ADR 0026](docs/adr/0026-statement-memory-budget.md),
  archive L74).
- A hub in `--read-only` mode pairs a device that holds a valid invitation,
  then refuses its registration. Decide whether the hub must refuse the
  pairing (archive L95).
- `AGENTS.md` prescribes `go run ./cmd/commentcheck` for a Swift-only
  change, but the tool reads `.go` files only. Let the tool read Swift, or
  drop the command from that line (archive L91).

## Open defects and gaps

- `ohya join` exits on each discovery error, also on one that occurs
  later. `Uploader.Run` returns the error of `discover()` at once
  (`internal/uploader/uploader.go`), and `join` then cancels the
  uploaders of all agents (`cmd/ohya/join.go`). One unreadable
  subdirectory under a root is enough (`cmd/ohya/discovery.go`,
  `walkDir`). Read in a code review on 2026-12-18, not reproduced.
  Decide: back off and retry as for `ErrDisconnected`, or exit only
  when a root is missing at start.
- A new session file can get the inode of a deleted, checkpointed source.
  The watcher then reports it as that source "replaced" and claims lost
  bytes, which is false. Unverified in production. A fix compares more
  than file identity, for example the head bytes (2026-11-23, archive
  L3386). The same reuse caused a test flake fixed on 2026-12-16
  (`80d5dd6`).
- `store.OpenReadOnly` has no retry, and macOS was not tested
  (archive L3214).
- A hub host that dies without FIN or RST is noticed only at the next
  exchange or by TCP keepalive. Unverified for the in-process netstack
  (archive L1409).
- A joined device upgraded from before Tailcat: an older acknowledgment
  written after a newer one is unverified (archive L3382).
- `ohya show` applies the 10-minute settle rule of `recall.go` itself,
  because the view also hides companion sessions (archive L3936).
- Long-running commands (`ingest`, `serve`, `join`) still print `ohya: …`
  log lines (archive L3509).
- `TestStatusChildLifecycleHealthyKilledDisabled` failed once in a full
  `make check` on 2026-12-16 (`status_e2e_test.go:151`: the ingest child
  with `--observe off` wrote no `device.json` within 10 s). It passed 5 of
  5 runs alone. Unverified cause; the test drops the stderr of the child,
  so print it on failure before a second look.
- `make check` fails outside a Git checkout, for example in a source
  archive: `repocheck` stops with "list Markdown files: exit status 128"
  (2026-12-16, ablation kit). Decide whether it must walk the tree
  instead, or name the cause in its error.
- Add a curated recall question with more than 10 candidates to
  `testdata/recall/`. No curated question has more than three
  (archive L88).
- `rederiveChunk` keeps `walked` and the counters of `chunk` outside
  the closure that `retryWriteLock` repeats (`internal/store/rederive.go`).
  A retry then starts with the state of the failed attempt. Unverified
  that a busy error can follow the first write of a chunk. Make the
  closure safe to repeat.
- `advanceBacklog` subtracts acknowledged bytes with no lower bound
  (`internal/uploader/uploader.go`), so `upload_backlog_bytes` can be
  negative until the next pass. The trigger is not reproduced. Clamp
  the value at zero.

## Unverified format facts

- Claude Code retention of 30 days explains the observed dates, but the
  deletion was not observed (archive L233).
- Codex `cache_write_input_tokens` is 0 in every sample, so it stays
  unmapped (archive L1068).
- Pi `reasoning` has no non-zero sample, so its relation to the output
  tokens stays unverified and unmapped (archive L1117).

## Replica checks on 2026-12-16

The client checks the final page digest and the file hash in one pass
over the staged database. Measure this pass and the initial copy on
large replicas before adding a persistent page index. An incremental
check must still detect damage to pages absent from the delta.

- 2026-12-16. A lost response to a replica token request can leave an
  unused credential on the server. Check `tla/ReplicaEnrollment.tla`
  and design a retry that survives a lost response before broad rollout.

## 2026-12-16 · Live handoff

Measure the first record after idle separately from sustained traffic.
Compare default polling with `OHYA_FRESH_UPLOAD_EVERY=2s` on large
session trees. Check processor use during active uploads and measure
handoff between two physical devices during cloud backup.

`TestHubRestoreReplaysRetainedFiles` once saw zero inserts on the first
pass after restart during `make check`. All 100 isolated repeats passed.
Check whether the old socket still appears open on that pass if this
recurs. The test calls `Sync` directly and bypasses polling.
