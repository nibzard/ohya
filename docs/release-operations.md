# Release and recovery operations

The newest release is v0.11.0, published on 2026-12-16 from commit `a901dc1`.
It ships schema 19. The macOS archives are unsigned and the menu bar app
disk image uses ad-hoc signing.
[Release](https://github.com/nibzard/ohya/releases/tag/v0.11.0)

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
5. Assemble the checksums, formula, and draft cask. Run the Homebrew
   command in both Mac shells before running verify. The test uses a
   temporary tap and local archives. It refuses to modify an existing
   ohya formula or test tap. Check each library report for system
   libraries and record the environments and any limits in the release notes.
6. Publish only after qualification and explicit approval. Tag the exact
   qualified source. Publish the three archives, the disk image,
   `SHA256SUMS`, and `install.sh`. Update the public tap with the verified
   formula. Keep the draft cask local. Follow the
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
installer. Install with `brew install nibzard/tap/ohya` and upgrade with
`brew upgrade nibzard/tap/ohya`. The app uses the formula’s executable
when it resolves to the Homebrew path.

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

### Revoked devices after a restore

A revocation is one row of `registry.db` on the hub. A restore brings back the
registry of the backup. A device that the owner revoked after that backup is
active again on the restored hub. Keep a record of each revocation off the
host of the hub, because a restore also replaces what the hub stored later:

1. After each `ohya devices revoke`, save the list of the devices with the
   backups, off the host of the hub:

   ```sh
   ohya devices list --state <state-dir> --json > <private-archive>/devices-<date>.json
   ```

   A revoked device has `"state": "revoked"` in that file, and the time of
   the revocation in `revoked_at`.
2. Save the newest list with each backup of the state directory.
3. After a restore, before the hub serves, run this command for each device
   that the newest saved list shows as revoked:

   ```sh
   ohya devices reconcile-revocation --state <state-dir> \
     --revoked-at-ms <ms> <device-id>
   ```

   `<ms>` is the time of the revocation in Unix milliseconds. Without
   `--revoked-at-ms`, the registry records the time of the command. The
   command marks a device of the restored registry as revoked. It adds a
   revoked record for a device that was paired after the backup.
4. Run `ohya devices list --state <state-dir>`. Each of these devices shows
   `revoked`. Then start the hub.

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

The rehearsal ran before six commits that change the pass (`6525a79`,
`938bd6c`, `5ded527`, `e5fa613`, `b52917e`, `a187cd8`). Four of them
change how it classifies and words an error. One changes the wording of
its note on the write-ahead log (`5ded527`). One lets the final scan
finish after an interrupt (`e5fa613`). The parser output is the same in
both builds.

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
next pass. An annotate call fails, and the agent must call again. In
the rehearsal, 7 of 725 stretches lasted 5 seconds or longer. The
longest stretch was 20.6 seconds. It came from the first chunk, after
the chunk joined 1,364 sources that share its sessions. A chunk commits
all the sources that it joins in one transaction. It has no bound on
events, sources, or time.

Plan about 20 to 30 minutes for a hub of this size on a similar disk.
The rehearsal on the full copy ran steps 3 to 5 in that order.

1. Compare the `schema` value of `ohya version` with the schema of the
   hub that `ohya doctor` reports. A build from `main` after `5ad6595`
   applies migration 016 when it opens a schema 15 hub with a writer:
   `ohya mcp`, `serve`, `ingest`, `rederive`, `purge`, `annotate`,
   `sources reallow`, and `setup`. Writers of a release without
   migration 016, such as v0.8.6, then fail to open the hub with
   `migration 016 is applied but missing from the binary`. A writer of
   v0.8.6 that is already open, such as the `serve` and `ingest`
   services, keeps writing until it restarts. Run the pass with build
   `4acd23e`, the build of the rehearsal. That build is the file
   `/var/tmp/ohya-plan008-w1-rehearsal/ohya-4acd23e`. When the file is
   gone, check the revision out in a directory of its own and build it
   there: `git worktree add <dir> 4acd23e`, then
   `go build -tags sqlite_fts5 -o <dir>/ohya ./cmd/ohya`. Or wait for
   the next release, and run the pass after its `ohya setup` saved a
   recovery point and migrated the hub.
2. Run `ohya doctor` without `--deep`, with the installed release. On
   a schema 15 hub, a build from `main` reports a `schema_version`
   warning with the remedy `ohya ingest --once`. Step 5 tells you not
   to do that before the `ohya setup` of the next release. Expect the
   `parser_versions` warnings. They report the stale parser output,
   and their remedy names `ohya rederive`. Do not run it at this step.
   Step 3 says which build to use: on a host with v0.8.6, that command
   through `PATH` is the pass of that release in one transaction.
   Correct the other warnings, or write down why you keep one. The
   line `fts_index` then has the severity `ok`, and its detail says
   that the check was skipped. Read the line as skipped.
3. Run `ohya rederive` in a quiet window, with the build of step 1 by
   its path. On a host with v0.8.6 installed, `ohya rederive` through
   `PATH` is the single-transaction pass of that release. Start the pass
   under `nohup` or `tmux`: a closed terminal sends SIGHUP, and the pass
   does not report a stop then. The committed chunks stay. When the pass
   stops, do what the hint of the error says, and run it again. The pass
   continues after its committed chunks.
4. Run `ohya rederive` again until its JSON reports `events` 0 and
   `stale_sources` 0. A pass is complete when its exit code is 0 and
   its `error` is null. Stop and keep both messages when two runs stop
   at the same record or session: that cause does not clear on a rerun.
   A message that only names a source can come from a transient error,
   so rerun once more in that case.

   After the pass, check the other writers. Compare the samples of
   `history.jsonl` under `observe/` in the state directory from before
   and after the pass, and keep a copy: they stay for 24 hours. The hub
   service writes no log line for a batch that it gives up. Read its
   counter `hub_failures` there. A counter that a sample does not hold
   has the value 0. `ohya metrics` reads the same samples, but it
   reports a counter as unavailable when the first sample of its window
   has no value for it. So it does not show the first failure of a kind
   since the hub service started. Then count the lines `database is
   locked` in the journal of the ingest service (`journalctl --user -u
   ohya.service`). Each line holds the path of a session file, so print
   counts and times only. Do not count `failed` in the lines
   `imported`: the service prints that line only for a pass that
   imported events.
5. Run `ohya doctor --deep` once, after the pass, with the installed
   release or with build `4acd23e`. It copies the database to `TMPDIR`.
   It refuses to start without free disk of the size of the database and
   the write-ahead log, plus 10 percent and 64 MiB. For the live hub,
   that is about 30.3 GB. The command prints it as 28.2 GB, in binary
   units. It needs time in proportion to the database size: 24.4 minutes
   on the full copy. Do not run it during a pass. Its long read can keep
   the write-ahead log from truncating, and the pass then stops with
   `write_ahead_log_blocked` when the log reaches 2 GiB. A build from
   `main` also runs the check on a schema 15 hub, but it tells you to
   run `ohya ingest --once`. Do not do that before the `ohya setup` of
   the next release: that writer applies migration 016.

On the evening of 2026-12-07, the owner approved the pass, and steps 1
to 4 ran on the live hub. The pass of step 3 ran with build `4acd23e`
from 23:48:12 on 2026-12-07 to 00:10:01 on 2026-12-08. The second pass
of step 4 ran at 00:12 on 2026-12-08. At 23:43, the hub held 3,874,017
events in 10,978 sources on schema 15. The ingest service and the hub
service of v0.8.6 were running, with eleven `ohya mcp` processes: eight
of v0.8.6 and three of v0.8.4. The pass re-derived 2,911,911 events in
7,702 sessions and 619 chunks in 21 minutes 49 seconds.

The pass did not run in a quiet window. Another session ran five jobs on
the host. One reading of the one-minute load average, taken by hand at
23:57:32, was 35.8. `sar` has no sample between 23:50:01 and 00:10:01.
In the 10 minutes to 00:10:01, the last 10 of the pass, the CPU was
91 percent in user space and 3.5 percent idle. The disk was 36 percent
busy. The durations of this pass do not compare with the rehearsal.

- Nothing bounds the events or the time of the first source of a chunk.
  Only the disk rule limits its size. On the live hub, the first chunk
  of the Claude Code queue joined 670 more sources. The next expansion
  printed after 69,765 events were committed, so that chunk committed
  at most 69,765 events. The pass committed 73,184 more before the
  following expansion. The first chunk of the Codex queue joined 1
  source.
- Nobody timed the stretches of the write lock. The ingest service
  failed 11 times with `database is locked` on 4 sources, from 23:48:20
  to 23:50:00. Each failure came after a wait of 5 seconds. Four times,
  one failure came 5 seconds after another, so three stretches of the
  write lock lasted 10 seconds or more. The longest of them lasted at
  least 15 seconds. The ten failures to 23:49:18 leave at most 4.4
  seconds between two waits, so the pass held the write lock for at
  least 50 of 63 seconds. A failed source keeps its checkpoint, so the
  service reads it again on its next poll. The service logged no
  failure after 23:50:00. Its next line `imported` printed 7 seconds
  later, and a pass that imports nothing prints no line. How late the
  events of the four sources arrived was not measured.
- The hub service timed 110 store steps from 23:47 to 00:10, retries
  included: 109 batches and one step of another kind. The counters do
  not name that step: it can be a registration, a workspace write, or
  a probe. The service gave up 2 batches before 23:49:40. In the 23
  minutes before the pass, each store step took at most 100 ms. In the
  pass, 26 store steps took at most 100 ms, 41 took 100 ms to 1
  second, 37 took 1 to 5 seconds, and 6 took 5 to 30 seconds. After
  the sample at 23:50:40, the service had no busy outcome and no store
  step over 5 seconds. But 68 of the 91 store steps from that sample
  to the end of the pass took over 100 ms, and 32 took over 1 second.
  The last store step over 1 second ended before the sample at
  00:05:40, and the pass ended at 00:10:01. The pass did not measure
  whether the devices sent the two batches again.
- One call of `normalize` took 81.6 seconds and ended in the minute
  that ends at 23:56:40. That is longer than the request timeout of
  the uploader, 60 seconds. So the device that sent that batch got no
  acknowledgment in time and connected again. The hub admitted one
  connection in that minute, and no other from 22:00 to 02:44. The
  store step without a batch fell in that minute too, so it can come
  from that connection. After a connection, the uploader asks first
  for the cursor of each source, and the hub recorded no wait at a
  source gate over 25 ms. So no second copy of that batch reached the
  hub before the call ended. The hub counters do not show whether the
  device sent the bytes again. The cause of the call is not known.
- No `sql` call and no `annotate` call of the `ohya mcp` processes
  left a usage record during the pass. From 23:40 to 00:20, their
  usage records hold three `sql` calls, at 23:42 (two) and at 00:18,
  and all succeeded. A local call of `ohya sql`, `ohya search`,
  `ohya show`, or `ohya sessions` writes no usage record. So the
  record holds no test of the effect of the pass on the `sql` tool.
- A second pass, at 00:12, found nothing stale in 52 seconds. On the
  full copy, it took 2.2 seconds.
- `ohya doctor` passed before and after the pass. Before the pass, it
  reported the stale parser output. Its other warning names three `ohya
  mcp` processes of build v0.8.4. Their sessions get the query engine,
  the redaction, and the error hints of that build until they reconnect
  the MCP server. That build predates the content policy of ADR 0019.
- For the 3,865,392 events with an id at or below 3,865,454, the count,
  the total length of the raw records (16,069,186,957 characters), and
  the number of annotations (4) did not change. The hub held 8,625 more
  events at 23:43, and the measurement does not cover them. The text
  fell from 4,140,181,017 to 4,111,392,599 characters, a decrease of
  28,788,418, the same as on the full copy. The events with text fell
  from 1,960,431 to 1,954,660, and the full-text index held as many rows
  each time. The CJK side index fell from 2,900 to 2,891 rows. Codex
  sessions with a NULL `first_prompt` fell from 3,652 at 23:43 to 1,241
  at 00:13.
- SQLite's quick check passed and the foreign-key check found no
  violation, before and after the pass. The quick check covers the
  structure of the full-text index. It does not show that each row with
  text has its index entry.
- The hub service samples the size of the write-ahead log each minute.
  Its largest sample in the 24 hours around the pass is 181 MiB, at
  23:48:40, during the first chunk that joined sources. From 23:49:40 to
  the end of the pass, the samples show at most 24 MiB. Nobody measured
  the peak between two samples.
- Step 5 did not run: it needs about 30.3 GB free, and the host had
  15.9 GB. The full-text index of the live hub has no integrity check
  yet.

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
  machine (2026-11-16, notes-archive-2026-12-16.md). A build before 2026-11-24 restarted the copy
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
- v0.9.0 (commit `d09daf6`, schema 16) qualified locally. The Linux
  archive passed the Go checks, HTTPS bootstrap, and user-service smoke
  in a clean Ubuntu 22.04 KVM virtual machine (`ohya doctor` verified
  schema 16 after ingesting 16 fixture events). Linux race and packaging
  checks passed on the Ubuntu 24.04.5 development host (`d09daf6`).
  Both Mac archives passed the Go checks, HTTPS bootstrap, Homebrew
  smoke (with a private prefix clone outside `/tmp` for Intel under
  Rosetta on macOS 27.2.1), and temporary-label `launchd` capture
  fixture tests while preserving the existing Mac service PID. All 21
  Swift tests passed and the universal disk image passed
  `verify_disk_image`. Fresh installation under the normal Mac
  `com.nibzard.ohya` label and first launch in a clean account remain
  open. All six published GitHub assets matched the qualified builds
  byte for byte.
  The published installer (`install.sh --hub --json`) upgraded the live
  Linux hub in 9 s (the 30 GB database was already at schema 16, so
  backup was not needed) and restarted both `ohya.service` and
  `ohya-serve.service` on `v0.9.0` (`d09daf6`). `ohya doctor` exited 0
  with 20 passed checks and one `mcp_build` warning for 8 open agent
  sessions running older `ohya mcp` processes.
  [Release](https://github.com/nibzard/ohya/releases/tag/v0.9.0)
- v0.10.0 (commit `b14b0a2`, schema 16) qualified locally and was
  published on 2026-12-09. The Linux archive passed the Go checks, HTTPS
  bootstrap, and user-service smoke in a clean Ubuntu 22.04.5 KVM guest
  with 3 GB of memory (`ohya doctor` verified schema 16 after ingesting
  16 fixture events). Linux race and packaging checks passed on the
  Ubuntu 24.04.5 development host (`b14b0a2`), and all nine models
  passed `make tla` with the TLC heap limited to 2.7 GB. Both Mac
  archives passed the Go checks with `GOFLAGS=-count=1`, HTTPS
  bootstrap, temporary-label `launchd` capture fixture tests (the job
  kept one run; `ohya doctor` verified schema 16), `otool -L`, and the
  Homebrew smoke (with a private prefix clone for Intel under Rosetta
  on macOS 27.2.1) while the existing Mac service kept its PID. The Mac
  account has a live ohya service, so the checks of the `archive`
  command ran by hand under `umask 022`. At this commit,
  `TestHubCorruptIdentity` fails under `umask 077`; the fix follows the
  release. All 22 Swift tests passed, the universal disk image passed
  `verify_disk_image`, and `release-local.py verify` passed. Fresh
  installation under the normal Mac `com.nibzard.ohya` label, the first
  launch of the app in a clean account, and Intel hardware remain open.
  All six published GitHub assets matched the qualified files byte for
  byte. The published installer (`install.sh --hub --json`) ran on the
  Linux hub in 6 s (exit 0). The hub already ran the same bytes from the
  local archive, so no component changed. The installer restarted both
  services on `v0.10.0` (`b14b0a2`). `ohya doctor` exited 0 with 20
  passed checks and one `mcp_build` warning for 7 open agent sessions
  that run older `ohya mcp` processes. The Mac device (uploader v0.9.0,
  build `d09daf6`) synced with the `v0.10.0` hub after the restart. In
  5.5 min its counters show 30 batch attempts, 29 acknowledgments, 233
  inserted events, one read failure, and an empty backlog; the hub held
  its newest event from 2 s before the query. On 2026-12-09 at 23:55
  CET the owner updated the joined Mac from v0.9.0 to v0.10.0 with the
  executable inside `Ohya.app` (universal, 104 MB). The installer kept
  the v0.9.0 executable as a recovery copy and restarted the service
  under the normal label with an unchanged plist. Afterwards
  `ohya doctor` reported 16 passed checks and one `mcp_build` warning,
  and the device synced. A Homebrew install on the same Mac left an
  unused second copy at `/opt/homebrew/bin/ohya`; the owner removed it
  on 2026-12-10. Pass `HOMEBREW_NO_AUTOREMOVE=1` for a narrow
  `brew uninstall`: Homebrew 7 also removes each formula that it
  installed as a dependency and that no installed formula needs.
  [Release](https://github.com/nibzard/ohya/releases/tag/v0.10.0)
- v0.11.0 (commit `a901dc1`, schema 19) qualified locally and was
  published on 2026-12-16. The first candidate, `7a3ce49`, failed
  `make check` on both Mac architectures. Six tests added since v0.10.0
  assumed Linux paths or a systemd unit; `a901dc1` fixes them. The
  Linux archive passed the Go checks, HTTPS bootstrap, and user-service
  smoke in a clean Ubuntu 22.04.5 KVM guest with 3 GB of memory
  (`ohya doctor` verified schema 19 after ingesting 16 fixture events).
  `make check` and `make check-race` passed on the Ubuntu 24.04.5
  development host. In the race run, `TestIngestPerformanceFloor` took
  9 min while the host was out of swap; it passed alone in 15 s. All 12
  model configurations passed `make tla` with the TLC heap limited to
  2.9 GB. Both Mac archives passed the Go checks with
  `GOFLAGS=-count=1`, HTTPS bootstrap, temporary-label `launchd`
  capture (`ohya doctor` verified schema 19), `otool -L`, and the
  Homebrew smoke (with a private prefix clone for Intel under Rosetta
  on macOS 27.2.1) while the existing Mac service kept its PID. Run the
  two Mac architectures one after the other: in parallel, `registry`,
  `cloudclient`, and `memory-e2e` hung until the timeout. All 23 Swift
  tests passed, the universal disk image passed `verify_disk_image`, and
  `release-local.py verify` passed. Fresh installation under the normal
  Mac `com.nibzard.ohya` label, the first launch of the app in a clean
  account, and Intel hardware remain open. All six published GitHub
  assets matched the qualified files byte for byte, and the tap commit
  `bcd6794` publishes the qualified formula. The hub host was not
  updated: the recovery point of its 36 GB database needs about 49 GB
  of free space, and 22 GB was free.
  [Release](https://github.com/nibzard/ohya/releases/tag/v0.11.0)
- The installer refuses to replace an executable whose digest matches neither
  its receipt entry nor the previous one ("installed executable has changed;
  preserve it"). A copy installed by hand outside `install.sh` triggers this
  refusal. Restore the receipted executable, then rerun the installer.
- The published macOS archives are unsigned and not notarized
  (`signing=unverified`); Developer ID credentials are still required.
- The public tap serves the exact v0.11.0 formula qualified on Apple Silicon
  and under Rosetta. [Homebrew tap](https://github.com/nibzard/homebrew-tap)
- Pi 0.84.2 automatically discovered the compatibility extension and completed
  SQL and Unicode annotation round trips without model access.

The current local formula check runs `brew install`, `brew test`, setup
dry-run, and removal using the verified archives. The formula upgrade
against an installed prior version remains a separate clean-account test.
