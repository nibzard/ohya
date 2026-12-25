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

- On 2026-12-20, the [storage budget](notes/storage-roofline.md) showed
  that 4× needs 4.63 GB more savings. Open question: how much can
  exact reuse of text in original records save on this hub while
  preserving historical parser output and query latency?

- 2026-12-20 · The installed binary and hub run local build `238b23b`.
  Only the hub restarted. The systemd user override in
  `ohya-serve.service.d/auto-pack.conf` sets `OHYA_AUTO_PACK=1`.
  Check the serve row in `ohya status` after upgrades. A release without
  this feature ignores the variable. Set it to 0, reload systemd and
  restart the hub to pause. The prior v0.11.0 binary and verification
  logs are in `~/ohya-artifacts/auto-pack-20261220-085117/`. The first
  1,878 Events packed into 79 blocks at 3.58× with the same digest over
  all 14 fields. Older agent connections need to reconnect to use
  `event_sizes`. Measure sustained growth after a week of normal use.

- The hub of the hub host is packed since 2026-12-19 (ADR 0027 layout,
  first real use). A build of `e9eefe1` plus the change that removes the
  30-minute limit of `store rebuild` ran it. 5,557,769 events,
  454,961 blocks, 37.67 GB to 14.05 GB
  (2.68×), peak staging 28.2 GB. Copy 31 min, search indexes and
  checkpoint 31 min, verify 54 min: services were stopped for 1 h 56 min.
  A comparison with the plain copy of the cutover found no difference:
  3,100 events through `ohya sql`, 882 events with a field over 1 MB and
  50,000 random events through the store reader, 300 whole sessions, the
  small tables, and 15 full-text queries (same hits; BM25 scores move in
  the 4th digit because the live index is larger). The owner deleted
  the plain copy on 2026-12-20, so a rollback needs `ohya store
  export-plain`. The setup recovery point of schema 16 (7.7 GB) stays.
  Open: `ohya rederive` for the parser version warnings rewrites rows
  and unpacks them to live, so measure the growth before running it.
- `ohya store analyze --deep` with the default 200 ranges exits 1 on
  the hub of the hub host: `sample range 85: empty, oversized or invalid
  record`. One record ends the whole analysis. `--ranges 80` passed and
  projects about 7 to 9 GB for a packed hub (2026-12-19, unverified).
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

- 2026-12-20. How much does historical evidence improve coding outcomes?
  Start with the [two-task pilot](notes/first-principles.md#where-to-resume).

- Inode number reuse in the watcher is fixed by the birth time of the
  inode ([ADR 0029](docs/adr/0029-birth-time-separates-file-incarnations.md),
  2026-12-19). The fix was not observed with real data. Open: XFS, btrfs
  and network file systems were not examined. A file system that reports a
  later birth time for a live file would make the watcher replace a source.
- 2026-12-25. Usage records count an OpenCode MCP client as `other`
  (`observe.MapClient`). An `opencode` value needs a new client constant,
  and an older reader refuses a record with a value that it does not know.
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
