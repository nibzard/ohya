# Release and recovery operations

The newest release is v0.8.6, published on 2026-12-02 from commit `7c27a6d`.
It ships schema 15. The macOS archives are unsigned and the menu bar app
disk image uses ad-hoc signing.
[Release](https://github.com/nibzard/ohya/releases/tag/v0.8.6)

## Qualify a local release

GitHub hosts the source, tags, and published downloads. Its optional
Linux workflow is a diagnostic. Release qualification runs on the Linux
development environment and the Apple Silicon Mac.

1. Choose a version and a clean source commit on `main`. Add its version
   and schema to `releasedSchemas` and the upgrade policy in DB.md.
   Fetch tags and check out that exact commit on each release host. Use
   a separate absolute artifact directory outside the checkout.
2. Run `make check-race` and `make tla` once on Linux. For the Linux
   archive, use an Ubuntu 22.04 amd64 development system with a logged-in
   test account. On that host and in a native Apple Silicon shell, run
   the archive command below. It runs the Go checks, verifies the
   packaged HTTPS bootstrap, checks the real user service with a synthetic
   transcript, and records the dynamic library report.
3. On the Apple Silicon Mac, install Rosetta and unpack the amd64 Go
   toolchain alongside the arm64 one. Open an Intel shell with
   `arch -x86_64 /bin/bash`. Put the amd64 Go `bin` and the Intel
   Homebrew `bin` ahead of their arm64 equivalents on `PATH`. Verify
   `uname -m` reports `x86_64` and `go env GOHOSTARCH` reports `amd64`.
   Run the same archive command in that shell. The evidence records
   that the Intel checks ran under Rosetta.
   [Apple Rosetta guide](https://support.apple.com/en-euro/102527)
   [Homebrew architecture and prefixes](https://docs.brew.sh/FAQ#why-is-the-default-installation-prefix-opthomebrew-on-apple-silicon)
4. Collect the completed platform outputs into one directory. Keep every
   output and use the exact bytes that passed. Each host produces the
   same version-pinned `install.sh`. On the Mac, return to a native
   shell and run the app command. It runs Swift tests and a build,
   packages the two verified archives into the disk image, then mounts
   the image read-only to check both binaries, the signatures, the
   deployment targets, and the release identity. Test both first-run
   choices in a separate Mac test account. Use a test hub for **Join a hub**.
5. Assemble the checksums, draft formula, and draft cask. Run the Homebrew
   command in both Mac shells before running verify. The test uses a
   temporary tap and local archives. It refuses to modify an existing
   ohya formula or test tap. Check each library report for system
   libraries and record the environments and any limits in the release notes.
6. Publish only after qualification and explicit approval. Tag the exact
   qualified source. Publish the three archives, the disk image,
   `SHA256SUMS`, and `install.sh`. Keep the draft formula and cask local
   until the Homebrew tap exists. Follow the
   [release skill](../.agents/skills/ohya-release/SKILL.md) for publication
   and post-release verification.

Run the archive command once per architecture:

```sh
python3 scripts/release-local.py archive "$version" "$artifacts"
```

Run the following on the Mac after collecting all three archives. Run
`homebrew` once in each architecture shell:

```sh
python3 scripts/release-local.py app "$version" "$artifacts"
python3 scripts/release-local.py assemble "$version" "$artifacts"
python3 scripts/release-local.py homebrew "$version" "$artifacts"
python3 scripts/release-local.py verify "$version" "$artifacts"
```

`archive` refuses an account with an existing ohya service. It changes no
agent configuration or shell profile. Use a separate account with an
active user service manager. `verify` checks the exact sources, checksums,
and qualification evidence before publication. If packaging stops after
writing an archive or disk image, retry in a fresh directory with the
already-qualified inputs copied in.

Write the OS and architecture used for the tests in the release notes.
An Intel run under Rosetta supplies translated execution evidence. A
minimum deployment target records binary compatibility. Hardware
validation and testing on older OS versions require access to those
environments.

## Sign macOS artifacts

Use a Developer ID Application certificate and a private keychain profile
prepared outside the installer. On a native Mac, pass `--sign-identity` and
`--notary-profile` to `scripts/package.sh`. The script signs the executable
with hardened runtime and a secure timestamp, verifies the code signature,
submits a ZIP payload with `notarytool`, and requires an Accepted result before
creating the final tar archive and checksums. It does not receive raw account
passwords. Review Apple's submission log, including warnings.

The menu bar app follows the same rule. `macos/OhyaMenuBar/scripts/package-app.sh`
takes the same `--sign-identity` and `--notary-profile`, signs the bundled
universal `ohya` and then `Ohya.app` with hardened runtime, signs the DMG,
submits it with `notarytool`, requires an Accepted result, and staples the
ticket to the DMG. Run it on a Mac with the two signed native `ohya`
executables, so the bundled copy has the same bytes as the signed archives.
Without signing options it signs ad-hoc and records `signing=adhoc`.

Standalone executables cannot have notarization tickets stapled to them;
Gatekeeper retrieves their tickets online. Test the actual download and first
launch on a clean Mac. Do not strip quarantine attributes or disable Gatekeeper
as a workaround. Retain the execution evidence for both architectures. Unsigned archives
remain marked `signing=unverified`.

Sources checked 2026-11-15:
[Apple notarization workflow](https://developer.apple.com/documentation/security/customizing-the-notarization-workflow)
and [Apple signing requirements](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution).

## macOS menu bar app

The local app step verifies the disk image on macOS. For the first-run
test, open it in a clean account, drag the app to Applications, and test
**Use this Mac** and **Join a hub**. A join pairs a real device, so use a
test hub. An ad-hoc signed app needs **Open Anyway** in Privacy & Security
on its first launch from a browser download. State that in the release
notes until the app is notarized.

## Homebrew ownership

The formula installs only the executable. Run `ohya setup` after installing or
upgrading it. The setup engine preserves a stable Homebrew link in service and
agent entries. It never replaces package manager files through the standalone
installer. A future one-command Homebrew entry point can combine package
installation and setup, once the tap and release URLs exist.

Test formula installation, `brew test`, upgrade, and removal in both Mac
architecture shells. `ohya uninstall` disconnects integrations but keeps the Homebrew
executable; `brew uninstall` owns its removal. The formula generator and local
checksum tests accompany the Homebrew smoke in each Mac shell.

## Backup and restore

Setup automatically saves a consistent SQLite recovery point before a build
with a different schema version reopens an existing local database, and keeps
the two newest points. It contains committed WAL pages, and remains private
and separate from agent transcript directories. Each point is one file,
`hub.db.zst`: setup copies the database through the SQLite backup API,
compresses the copy with zstd, reads the compressed file back to verify it,
and then removes the plain copy. To inspect a point, extract it into an
isolated directory:

```sh
zstd -d ~/.ohya/setup/backups/recovery-<id>/hub.db.zst -o /isolated/hub.db
```

Points saved before this change hold a plain `hub.db`. This is a database recovery
point, not a coordinated backup of every device and its checkpoints.

For a full writable restore, stop ingestion, serving, uploading, and MCP writer
processes before backing up the complete ohya state directory. Include custom
database locations, matching checkpoint files, device identities, registry,
the hub's saved transport identity, and credentials. Keep that archive
private. Agent source
logs remain on their original devices and must remain available for replay.
Never copy only a live SQLite database file and omit its WAL.

Restore a stopped backup as a matching set with a compatible binary. Do not
combine a rolled-back database with newer acknowledged checkpoints. A hub
restored behind a device's acknowledged cursor needs explicit replay recovery;
the uploader reports regression instead of silently discarding events. Do not
delete identities or checkpoints to suppress that diagnostic.

Use automatic database-only recovery points for evidence recovery in an
isolated directory unless you also have matching state and a verified restore
procedure. Keep the failed database and its WAL files together for diagnosis.
A binary downgrade cannot undo a schema migration or newer parser output.

### Re-derive rehearsal

On 2026-12-05, a 1.62 GB sample from the v0.8.6 recovery point contained
170,399 events in 919 sources. The single-transaction `ohya rederive` of
that build re-derived 157,399 Claude Code and Codex events in 72 seconds.
A write-lock probe sampled every half-second observed about 46 seconds
of writer unavailability. Peak extra allocated space was 2.22 GB,
including 1.53 GB for the write-ahead log and 0.70 GB for SQLite
temporary files. Event counts, ID bounds, and source cursor totals were
unchanged. SQLite's quick check and foreign-key check passed. A second
run found no stale events. That build needed about 75.8 GB for a full
copy of the recovery point, above the free space of the hub host, so
the chunked `ohya rederive` replaced it.

On 2026-12-07, the chunked `ohya rederive` ran on a full copy of the
same recovery point: 23.64 GB, 3,461,702 events in 10,227 sources, on
schema 15. Build `4acd23e` re-derived 2,911,911 stale Claude Code and
Codex events in 7,702 sessions and 659 chunks in 18 minutes 18 seconds
on a shared virtual disk.

- Peak extra disk use was 456.9 MiB, almost all write-ahead log. The
  database grew by 12.3 MiB.
- The pass held the write lock in 725 stretches, with a median of 0.85 s
  and a 95th percentile of 2.6 s. The longest stretch was 20.6 s, at the
  start of the pass. Other writers reached the database between the
  stretches.
- The event count, the event ID bounds, the session count, the
  annotations, the usage records, and the source cursor totals did not
  change. SQLite's quick check passed and the foreign-key check found no
  violation.
- Claude Code sources moved to parser output version 3 and Codex sources
  to version 5. Codex sessions without a first prompt fell from 3,652 to
  1,241.
- `ohya doctor --deep` exited 0 in 24.4 minutes. The schema, the parser
  versions, and the FTS5 integrity check passed.
- A second `ohya rederive` found no stale source. The pass took 2.2
  seconds.

The rehearsal ran before six commits that change how the pass classifies
and words an error (`6525a79`, `938bd6c`, `5ded527`, `e5fa613`,
`b52917e`, `a187cd8`). One of them lets the final scan finish after an
interrupt. The parser output is the same in both builds.

An earlier build of the chunked re-derive (`9b8cdc6`) rewrote every key
column of each row and needed 1,088 MiB at peak and 28.4 minutes for the
same pass ([Re-derivation](../DB.md#re-derivation)). The gate of plan
008 was a peak below 512 MiB.

### Live pass of the re-derive

The pass does not stop reads, and it does not queue writers. A writer
that needs the write lock, such as ingest and annotate, waits up to one
busy timeout of 5 seconds. A longer stretch makes that write fail with
`database is locked`. The hub service gives up a batch after about 15
seconds and sends no acknowledgment. The device sends the batch again
later. The ingest service reports the source and reads it again on its
next pass. An annotate call fails, and the agent must call again. In the
rehearsal, 7 of 725 stretches lasted 5 seconds or longer. The longest
stretch was 20.6 seconds, in the first chunk.

Plan about 20 to 30 minutes for a hub of this size on a similar disk.
The rehearsal on the full copy ran steps 3 to 5 in that order.

1. Compare the revision of `ohya version` with the schema of the hub. A
   build from `main` after `5ad6595` applies migration 016 when it opens
   a schema 15 hub with a writer: `ohya mcp`, `serve`, `ingest`,
   `rederive`, `purge`, `annotate`, `sources reallow`, and `setup`.
   Writers of a release without migration 016, such as v0.8.6, then fail
   to open the hub with `migration 016 is applied but missing from the
   binary`. A writer of v0.8.6 that is already open, such as the `serve`
   and `ingest` services, keeps writing until it restarts. Run the pass
   with build `4acd23e`, the build of the rehearsal. Or wait for the
   next release, and run the pass after its `ohya setup` saved a
   recovery point and migrated the hub.
2. Run `ohya doctor` without `--deep`. Correct what it reports.
3. Run `ohya rederive` in a quiet window. When it stops, do what the
   hint of the error says, and run it again. The pass continues after
   its committed chunks.
4. Run `ohya rederive` again until it reports that nothing is stale.
5. Run `ohya doctor --deep` once, after the pass. It needs free disk a
   little more than the database size under `TMPDIR`. Do not run it
   during a pass. Its long read can keep the write-ahead log from
   truncating, and the pass then stops with `write_ahead_log_blocked`
   when the log reaches 2 GiB.

## Recovery point cost

Before a recovery copy, setup checks free space on the filesystem holding
`<state>/setup/backups` and refuses without writing anything when free space is
below the database size plus its WAL, a 10 percent margin, 64 MiB, and a
quarter of the database size for the compressed file. The plain copy and the
compressed file exist together until the compression is verified. The
failure names the free and required bytes and the remedy: remove old recovery
points under that directory (each kept point holds one full copy), free space,
or run setup with `--state` on a disk with more room.

Compression adds to the stop of ingestion. On 1 GiB of the hub's recovery
point (2026-12-01), zstd at the default level made the copy 5.3 times smaller
at about 196 MB/s; the best level gained 10 percent more at 56 MB/s. During
the upgrade to v0.8.5 on the same busy VM, the 22.5 GB copy became a 4.87 GB
`hub.db.zst` (4.6 times smaller). The compression and the read-back took
13 minutes, while the load average was up to 27, so budget about 30 s per GB
on a busy disk.

Budget the copy itself from the database size, because the copy writes about
one database in pages:

- Fast SSD: the stepped copy loop moves at most about 100 MiB/s, so expect
  about 10 s per GB at the ceiling.
- Busy emulated or spinning disks: minutes per GB.
- Measured worst case: a 13.1 GB recovery point on a saturated single-disk VM
  took 8.5 h, about 39 min per GB, and starved every other process on the
  machine (2026-11-16, NOTES.md). A build before 2026-11-24 restarted the copy
  from the first page at each commit from another connection. The copy now
  holds one read snapshot ([ADR 0008](adr/0008-integrated-setup.md)), so budget
  from a measurement with a current build. Schedule migrations on slow disks
  for idle time; while the copy runs, setup holds the setup lock and owned
  ingestion is stopped.
- Measured with a current build (2026-11-24): a 16.9 GiB hub copied in
  11 min 21 s on the VM above, while a test run loaded the disk (26 to 71
  MiB/s). Ingestion was stopped for that time.
- Measured during the upgrade to v0.8.0 (2026-11-25) on the same VM: a
  17.0 GiB recovery point took 11 min 43 s, then migration 009 took 3 min
  50 s and grew the file by 120 MiB. Ingestion was stopped for 15 min 35 s,
  and devices could not sync for about 15 min 37 s.

After the copy, setup applies the pending migrations itself, before it
changes a service file ([ADR 0008](adr/0008-integrated-setup.md), "Recovery
points"). The migration has no time limit and adds to the stop of ingestion:
migration 009 took 3 min 41 s on a copy of that hub. While the migration
runs, it holds the write lock. Processes that are already open can still
read. A service that starts during the migration (`ohya serve` or the
ingest service) waits for the lock and logs `ohya: hub database is busy,
waiting for its write lock` at most once per 5 s. A new `ohya mcp` process
completes its handshake at once. Each tool call then waits up to its
deadline and answers that the hub database is still opening, until the
migration commits; the same session serves the tools after that. A
one-shot command that opens the database with a writer, such as `ohya
ingest --once`, fails after one busy timeout (5 s) with `database is
locked` and a hint. Run it again after the migration. `ohya rederive` waits
for the lock instead.
A batch that the running hub service (`ohya serve`) tries
to commit waits for the lock on each of its three attempts and gives up
after about 15 s with no acknowledgment for the batch, so the device keeps
its checkpoint and sends the same bytes on a later pass
([sync protocol](sync-protocol.md)), and no event is lost. The hub service
of v0.7.1 or earlier, which runs during the first upgrade with this build,
gives up at once.
An agent session that starts during the migration has no memory tools for
that time, so plan the upgrade of a large hub for a quiet time.

After the upgrade, agent sessions that were open keep their `ohya mcp`
process on the old build until they reconnect the MCP server (`/mcp` in
Claude Code) or a new session starts. `ohya doctor` reports each such
process as an `mcp_build` warning. `ohya setup` ends with the same report
as an `mcp-builds` warning, so the upgrade command itself shows it.

Setup reports the estimated copy size before starting and a progress line on
stderr at every further 10 percent of the copy. A copy whose average rate
stays below 256 KiB/s is aborted; the deadline scales with the database size,
so the measured worst case above still completes. An interrupted or refused
copy leaves no partial recovery point behind: the copy is staged under a
hidden directory and renamed into place only after it succeeds, and staging
left by a killed run is removed on the next run.

## Purge and recovery points

Migration 008 (`purged_sources`, [ADR 0013](adr/0013-owner-scoped-session-purge.md))
and migration 009 (`workspace_path` of a source,
[ADR 0018](adr/0018-device-observed-source-workspace.md)) are schema-only,
but the next `ohya setup` run after each of these upgrades takes one more
full recovery copy, because the schema of the database is behind the build.
Migration 009 also drops `sources.file_identity` and builds the index
`events_source_parser_version`. On a copy of a hub with 2.9 million events
(18.15 GB) that took 3 min 41 s and grew the file by 117 MiB (2026-11-24).
So the cost above applies once per hub and per migration. Check the free
space before you upgrade. Beyond that:

- `ohya purge` frees pages but does not shrink the database file; the freed
  pages are reused by later writes. Shrinking needs an operator-run VACUUM,
  which is deliberately not part of the command.
- A recovery copy taken before a purge still contains the purged data, and
  restoring it undoes the purge completely — the deleted rows return and the
  tombstones vanish, so devices keep syncing normally afterwards. Treat every
  pre-purge recovery point as still holding everything the purge removed, and
  prune recovery points after a deliberate purge if the removed data must not
  survive in copies.

## Current verification limits

- v0.1.0 (commit `8fb3d2e`, dirty=false) was published on 2026-11-15 for
  darwin-arm64, darwin-amd64, and linux-amd64 after the hosted matrix passed:
  packaging, HTTPS bootstrap, user-service ingestion smoke, doctor,
  native-dependency inspection, and Homebrew install, test, and removal on
  both macOS architectures.
- v0.1.1 (commit `dab456e`) followed the same day: it fixes the launchctl
  readiness parse for logged-in GUI Macs and was verified end to end on
  macOS 27.2.1 arm64 through the released installer.
- v0.1.2 (commit `6ed9fc3`, dirty=false) was published on 2026-11-16 after
  the full hosted matrix passed (run 43844322695; the darwin-arm64 build ran
  on attempt 2 because no hosted runner picked up attempt 1). It adds schema 7
  (workspaces) and cuts idle ingest checkpoint writes. The released installer
  upgraded the linux-amd64 hub host end to end; `ohya doctor` exited 0.
- v0.2.0 (commit `3e6adba`, dirty=false) was published on 2026-11-17 after
  the full hosted matrix passed (run 44087678215). The first candidate
  (run 44085094843, commit `49170ee`) failed all three native builds:
  perf/recallduration used a linux-only syscall, and three tests assumed
  fast clocks, fine timestamp granularity, or unnormalized paths. The fixes
  at `3e6adba` split evictCache by filename constraint and hardened the
  tests. v0.2.0 adds usage instrumentation with the `ohya usage`, `status`,
  `metrics`, `logs`, and `diagnose` commands, and replaces the embedded
  Headscale stack with the Tailcat transport plus `ohya setup --hub` and a
  one-line device join. The released installer upgraded the linux-amd64 hub
  host end to end; `ohya doctor` exited 0 with the three long-standing
  stopped sources (ADR 0004) as the only warnings.
- v0.3.0 (commit `3fe9f4e`, dirty=false) was published on 2026-11-20 after
  the full hosted matrix passed (run 44814572741) and local `make check` +
  `make tla` passed with zero errors. The first candidate (run 44813684376,
  commit `69b2112`) passed Ubuntu 22.04 and failed on macOS in
  `TestDiscoverSessionFilesExcludeMatchesSymlinkedPathForm` due to `/var ->
  /private/var` temp-dir symlinks; fixed at `3fe9f4e`. v0.3.0 adds schema 8
  (ADR 0013 owner-scoped purge & `ohya sources reallow`), `--exclude`
  discovery scope controls (ADR 0016), negotiated zstd batch upload
  (ADR 0014), `ohya search`/`ohya show`, secret-shaped value redaction,
  parser upgrades (`claudecode` v2, `codex` v4, `pi` v3), and end-to-end
  reliability/security/observability hardening. The released installer
  upgraded the linux-amd64 hub host end to end; `ohya.service` and
  `ohya-serve.service` are active.
- v0.4.0 (commit `ae217b7`, dirty=false) was published on 2026-11-22 after
  the full hosted matrix passed (run 45070974033) and local `make check` +
  `make tla` passed with zero errors. v0.4.0 stays on schema 8 and adds
  clean-shutdown snapshot markers (`stopped: true`), periodic stale
  instance cleanup, retained-instance folding (`--all`) and live-only
  daemon duplicate detection in `ohya status` and `ohya metrics`, unified
  TTY/NO_COLOR styled CLI formatting, `ohya status --remote` hub
  aggregates (Plan 001 M5, `Auth.tla` verified), `ohya service
  status|start|stop|restart`, `ohya sessions` plus `--json` for
  `search`/`show`, `64 MiB` `journal_size_limit` with WAL truncation after
  `rederive`, and the native SwiftUI `macos/OhyaMenuBar` app source (ADR
  0017). The released installer upgraded the linux-amd64 hub host end to
  end; after restarting `ohya-serve.service`, both `ohya doctor` and
  `ohya status` exited 0.
- v0.5.0 (commit `8d9c99e`, dirty=false) was published on 2026-11-22 after
  the full hosted matrix passed (run 45076216169) and local `make check` +
  `make tla` passed with zero errors. v0.5.0 stays on schema 8 and adds
  first-class Antigravity (`agy`) support (`internal/antigravity` parser v1,
  `--antigravity-root` discovery of append-only `transcript_full.jsonl`,
  `agy` MCP wiring in `ohya setup`/`uninstall`/`doctor`, `parser.antigravity`
  version/status reporting) plus `cmd/recall-bench`. End-to-end upgrade on
  the linux-amd64 host via `install.sh` caught that `agy` initializes a
  0-byte `~/.gemini/config/mcp_config.json`, which `setup.ApplyJSONEntry`
  rejected with `unexpected end of JSON input`.
- v0.5.1 (commit `ac46079`, dirty=false) followed the same day after the full
  hosted matrix passed (run 45078362626) and local `make check` passed with
  zero errors. It treats empty or whitespace-only JSON MCP configs as `{}` in
  `setup.ApplyJSONEntry` and project preflight while preserving original bytes
  in backups and still rejecting malformed JSON. The released installer
  upgraded the linux-amd64 hub host end to end with exit 0, configured all
  four clients (`claude`, `codex`, `pi`, `agy`), ingested all 40 local
  Antigravity conversations (`antigravity 1`), and after restarting
  `ohya-serve.service`, both `ohya doctor` and `ohya status` exited 0.
- v0.6.0 (commit `66ccefc`, dirty=false) was published on 2026-11-23 after
  the full hosted matrix passed (run 45160837836) and local `make check` +
  `make tla` passed with zero errors. v0.6.0 stays on schema 8 and adds
  on-demand MCP guide resources (`ohya://guides/garbage-audit`,
  `ohya://guides/analytics-and-review`) trimming upfront MCP schemas from
  15.4 KB to <8 KB, FTS5 `snippet()` / UTC timestamp / `session_id` /
  context-around-hit / one-hit-per-session / agent-window / FTS-count
  recipes, the `ohya sql` CLI subcommand, owned cross-harness
  `skills/ohya/SKILL.md` installation (`claude`, `codex`, `pi`, `agy`), and
  `cmd/recall-bench` repeatability and grading hygiene (`local-echo`
  rejection on `remote-only` questions, max-usage timeout parsing, unbilled
  timeout cost markers). The released installer upgraded the linux-amd64 hub
  host end to end with exit 0, installed all four skills, restarted
  `ohya-serve.service`, and both `ohya doctor` (20/20 `ok`) and `ohya status`
  exited 0.
- v0.7.0 (commit `60eb331`, dirty=false) was published on 2026-11-23 after
  all eight candidate jobs passed (run 45265203682) and local `make check` +
  `make tla` passed with zero errors. It is the first release with the menu
  bar app: `Ohya_v0.7.0_macos.dmg` holds a universal app built with the
  macOS 26.5 SDK (minimum macOS 15) and a universal `ohya` with the same
  release identity as the archives. Schema stays 8. The released installer
  upgraded a joined MacBook with exit 0, and `ohya doctor` reported 15 ok
  checks. Not done before publication: opening this exact DMG on a clean Mac
  and testing both first-run choices; earlier builds of the app passed that
  test on a Mac with ohya installed. GitHub dropped queued macOS arm64 jobs
  twice for lack of capacity; rerunning only the failed jobs on the same
  commit recovered the run.
- v0.6.1 (commit `bf50937`, dirty=false) was published on 2026-11-23 after
  the full hosted matrix passed (run 45180792640) and local `make check` +
  `make tla` passed with zero errors. v0.6.1 stays on schema 8 and changes
  only CLI text output: terminal-width fitting, shorter `sessions` and
  `search` records, `doctor` remedies only on failing checks, `metrics`
  counter tables, aligned `setup` rows, and tidier help. It also records
  v0.6.0 and v0.6.1 in `releasedSchemas`; v0.6.0 had shipped without that
  record, which failed `TestReleasedSchemasMatchPublishedTags`. The
  released installer upgraded the linux-amd64 hub host with exit 0; after
  restarting `ohya-serve.service`, `ohya doctor` reported no errors. The
  upgrade showed that v0.6.1 marks the healthy setup statuses `running`,
  `ready`, and `not needed` with the warning mark; the fix is on `main` for
  the next release.
- v0.7.1 (commit `08b3538`, dirty=false) was published on 2026-11-24 after
  all eight candidate jobs passed on one run (run 45499259636) and local
  `make check` + `make tla` passed with zero errors on the release commit.
  It is a patch release on schema 8: an upgrade from v0.3.0 or later runs
  no migration and needs no recovery copy. It holds the fixes of 2026-11-24
  and not the schema 9 change, so it was cut from the branch
  `release/v0.7.1`, which starts at `5f2d015` with eleven cherry-picks;
  `main` already carried schema 9. The released installer upgraded the
  linux-amd64 hub host from v0.7.0 in 14 s with exit 0: `backup: not
  needed`, both services running, and `ohya doctor` exited 0 with 20 ok
  checks after 144 s. The macOS arm64 job queued for about eight minutes
  for lack of capacity and then ran; no rerun was needed. Not done: this
  DMG was not opened on a Mac.
- v0.8.0 (commit `915df53`, dirty=false) was published on 2026-11-25 after
  all eight candidate jobs passed on run 45709812198 and local `make check` +
  `make tla` passed with zero errors on the release commit. It is the first
  release on schema 9. Attempt 1 failed the macOS Intel job in `make check`:
  `TestLargeFileUploadsInBoundedBatches` reached the 10 s request timeout of
  its test fixture while other packages loaded the runner (the test ran
  11.28 s). The rerun of that job on the same commit passed. The test now
  uses the production request timeout. The released installer upgraded the
  linux-amd64 hub host from v0.7.1 with exit 0 in 15 min 42 s: `backup:
  saved`, `schema: updated` from 8 to 9, both services running, `hub:
  ready`, `memory: ready`, and an `mcp-builds` warning for one `ohya mcp`
  process of v0.7.0. `ohya doctor` exited 0 in under one second with 20 ok
  checks and that `mcp_build` warning. The MacBook synced again 45 s after
  the hub restart. On its first pass the ingest service set the working
  directory of 68 of 74 Antigravity sessions, and 40 of them have a
  repository. Not done: `ohya rederive` on the hub for Claude Code parser
  output version 3, and opening this DMG on a Mac.
- v0.8.1 (commit `ca4579c`, dirty=false) was published on 2026-11-26 after
  all eight candidate jobs passed on the first attempt of run 45799280418
  and local `make check` (`GOFLAGS=-count=1`) + `make tla` passed with zero
  errors on the release commit. It is the first release on schema 10
  (migration 010 adds the empty table `local_ingest_devices`). The released
  installer upgraded the macOS arm64 joined device from v0.8.0 with exit 0:
  `service: running`, `memory: ready`, and an `mcp-builds` warning for two
  older `ohya mcp` processes; `ohya doctor` reported only that warning. The
  DMG was opened on that Mac: the app runs as 0.8.1 from `/Applications`.
  The hub host was upgraded afterwards: migration 010 ran after a 17.2 GB
  recovery point, but `ohya serve` kept the v0.8.0 process until a manual
  `ohya service restart --hub`, because `install.sh` runs setup without
  `--hub`. v0.8.2 fixes that.
- v0.8.2 (commit `7bd2e5f`, dirty=false) was published on 2026-11-26 after
  all eight candidate jobs passed on the first attempt of run 45843831770
  and local `make check` (`GOFLAGS=-count=1`) + `make tla` passed with zero
  errors on the release commit. Schema 10, no migration. A plain setup now
  restarts an owned `ohya serve` service, and setup accepts a reformatted
  Codex entry with the same values. The released installer upgraded the
  macOS arm64 joined device from v0.8.1 with exit 0; `ohya doctor` reported
  only an `mcp_build` warning for two older `ohya mcp` processes. The app
  0.8.2 runs from `/Applications`. The released installer then upgraded the
  linux-amd64 hub host from v0.8.1: `backup: not needed`, `service`,
  `hub-service: running`, `hub: ready`, `memory: ready`, and an
  `mcp-builds` warning for two `ohya mcp` processes of v0.8.1. Serve then
  reported v0.8.2 and the hub device ID in `ohya status --remote`. The fix
  applied to that same upgrade, because `install.sh` runs the setup of the
  downloaded executable.
- v0.8.3 (commit `7a8c82a`, dirty=false) was published on 2026-11-26 after
  all eight candidate jobs passed on the first attempt of run 45903154661
  and local `make check` (`GOFLAGS=-count=1`) + `make tla` passed with zero
  errors on the release commit. Schema 10, no migration. It adds the
  `CapBatchProbes` capability and the `ohya mcp --remote` keepalive. The
  released installer (`install.sh --hub --json`) upgraded the linux-amd64
  hub host from v0.8.2 in 8 s with exit 0: `backup: not needed`,
  `service` and `hub-service: running`, `hub: ready`, `memory: ready`, and
  an `mcp-builds` warning for three `ohya mcp` processes of v0.8.2. The
  macOS joined device and the app were not upgraded or opened for this
  release.
- v0.8.4 (commit `18eab6f`, schema 11) passed local `make check` and
  `make tla`. All eight native candidate jobs passed on attempt 1.
  The published six assets matched the qualified files byte for byte.
  An isolated Linux install upgraded 16 events and a 6,528-byte source
  cursor from schema 10 to schema 11. The schema 10 recovery point stayed
  readable, and `ohya doctor` exited successfully.
  On the live Linux hub, setup saved a 17.7 GiB recovery point. Its first
  migration attempt reached the SQLite write-lock timeout. A newly started
  Model Context Protocol (MCP) process held that lock and committed
  migration 011 about 4 min 24 s after it started. The hub service was
  stopped for 3 min 3 s. Rerunning the installer after the commit took
  9 s and restarted both services on v0.8.4. `ohya doctor` reported
  20 checks passed and one warning for older MCP processes.
  On 2026-11-30 the released installer (`install.sh --json`) upgraded
  the macOS arm64 joined device from v0.8.3 with exit 0: `service:
  running`, `memory: ready`, and an `mcp-builds` warning for one older
  `ohya mcp` process. The dry run of the extracted executable planned
  no configuration change, and the rerun needed no join code. `ohya
  doctor` reported 15 passed checks and only that warning. The v0.8.4
  DMG was opened on that Mac: `Ohya.app` was copied to `/Applications`
  with `ditto` and launched with `open`; its login item stayed enabled.
  The menu bar icon was not checked, because the run came from a
  terminal. `spctl` rejects the ad-hoc signed app. The download had no
  quarantine attribute, because `curl` sets none, and the app launched
  with no prompt. A download through a browser, which needs **Open
  Anyway**, was not tested.
  First launch on a graphical Mac remains unmeasured.
  [Candidate run](https://github.com/nibzard/ohya/actions/runs/45914898304)
- v0.8.5 (commit `9b8f2e7`, schema 14) passed local `make check` and
  `make tla`. The first candidate run on `1493814` failed: three new
  uploader rename tests compared the hub path with the unresolved
  macOS temporary path; `9b8f2e7` fixed the tests. On the second run,
  macOS arm64 failed once in the racy
  `TestReconnectProbesExistingSourceWithoutReRegistering`, and
  two reruns were cancelled because GitHub had no arm64 runner. The
  fourth attempt passed all eight jobs. The six published assets matched
  the verified files.
  On the live Linux hub (22.5 GB, 6,724 watched sources), the released
  `install.sh --hub --json` exited 0 after 74 min: the recovery copy took
  24 min, compression and the read-back 13 min (4.87 GB `hub.db.zst`),
  and migrations 012 to 014 about 37 min at about 6 MB/s of reads. The
  load average was up to 27 because of other jobs. Local ingestion was
  stopped for that time; `ohya serve` ran and restarted at the end.
  `ohya doctor` reported only an `mcp_build` warning. The MacBook had not
  synced again 30 s after the hub restart; its reconnection was not
  checked. The macOS device and the app were not upgraded.
  [Candidate run](https://github.com/nibzard/ohya/actions/runs/46734289446)
- v0.8.6 (commit `7c27a6d`, schema 15) qualified locally. The Linux
  archive passed the Go checks, HTTPS bootstrap, and user-service smoke
  in an Ubuntu 22.04.5 virtual machine. Linux race checks passed. The
  model inputs matched the locally checked source.
  Both Mac archives passed the Go checks, HTTPS bootstrap, Homebrew
  smoke, and a fixture under a temporary launchd label. Intel checks ran
  under Rosetta on macOS 27.2.1, with a private Homebrew prefix. All 19
  Swift tests passed and the universal disk image passed its checks.
  Fresh installation under the normal Mac label and first launch in a
  clean account remain open. The user approved publication with these
  limits.
  The published installer upgraded the live Linux hub in 33 min 19 s.
  It saved a 5.20 GB compressed recovery point and applied migration 015.
  Both services ran the published executable after the restart. Doctor
  exited 0 with two parser-version warnings and one warning for open
  agent sessions that still use older MCP processes.
  The published installer also upgraded the joined Apple Silicon Mac
  from v0.8.4. Setup with the user's tool path configured all four agent
  integrations. Remote status reached the v0.8.6 hub on a direct path.
  Doctor reported 15 passed checks and one warning for older MCP
  processes. The menu bar app was updated from the verified disk image
  and relaunched. The previous app bundle was retained for rollback.
  [Release](https://github.com/nibzard/ohya/releases/tag/v0.8.6)
- The installer refuses to replace an executable whose digest matches neither
  its receipt entry nor the previous one ("installed executable has changed;
  preserve it"). A copy installed by hand outside `install.sh` triggers this
  refusal. Restore the receipted executable, then rerun the installer.
- The published macOS archives are unsigned and not notarized
  (`signing=unverified`); Developer ID credentials are still required.
- No Homebrew tap is published; the qualified formula from the candidate run
  is ready for a future tap.
- Pi 0.84.2 automatically discovered the compatibility extension and completed
  SQL and Unicode annotation round trips without model access.

The current local formula check runs `brew install`, `brew test`, setup
dry-run, and removal using the verified archives. The formula upgrade
against an installed prior version remains a separate clean-account test.
