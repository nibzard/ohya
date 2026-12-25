# Project learnings

## 2026-12-23 · macOS moves a birth time back

On APFS, `touch -t` with an older time also lowers the birth time of the
file, and it stays there. Compare birth times by order, not by equality.
Run the watcher tests on a Mac before a change to file identity ships.

## 2026-12-20 · Compare retrieval against final replies

In the [recall experiments](notes/recall-experiments.md), the first
eligible reply differed from the marked final reply in 61 of 77 cases.
Measure both. With the project known, the existing full-text index found
49 final replies in the first ten hits. Adding vectors found 51.

## 2026-12-20 · Packed hub disk usage

The six full-text data, document size, and index tables total 1.764 GB
on the 14.05 GB hub. Measure them with the aggregate mode of SQLite
`dbstat` during an audit. Avoid scanning them for each status report.
The ratio from the worker covers new block payloads only.

## 2026-12-20 · Read sizes from packed Events

Event 2433136 has a 5,049,370-byte compressed block and an 8,507,359-byte
raw field. Both exceed the 4 MiB statement ceiling. Returning a length
from the decoder alone does not solve the block fetch. Use `event_sizes`
and keep the caller's limit in place for field results.

## 2026-12-19 · Hub upgrade to v0.11.0 and a pack attempt

- The upgrade of the 35.1 GiB hub from schema 16 to 19 took 17 minutes:
  recovery copy, zstd (7.7 GB `hub.db.zst`), read-back, migration. Setup
  also rewrote both unit files with `StartLimitIntervalSec=0`.
- `ohya store rebuild` writes all of its output in one transaction, so
  the staging WAL holds the whole copy until the checkpoint. Budget the
  free space for the WAL and the checkpointed file together.
- `ohya store rebuild` verifies against a new read of the source after
  the copy. On a live hub a new event fails that check, so a run with the
  services running measures speed only.
- Every `ohya mcp` server keeps `hub.db`, its WAL and its shared memory
  file open and never reopens them. SQLite deletes the WAL by name when
  the last connection of a process closes, so stop every such process
  before you replace `hub.db`. Rename the source before a long rebuild:
  a client that restarts then cannot open it.
- The packed hub was 14.05 GB, not the 7 to 9 GB that `analyze --deep`
  projected from 40,000 events. The search indexes are the likely gap;
  measure them before you trust the projection for another hub.

## 2026-12-17 · Ablation round 2 on a shared host

- A headless 45-minute session of `glm-5.4` uses a large part of the
  5-hour quota of the plan. Other sessions on the same plan share the
  quota and the request rate. Runs ended on 429 with codes 1308 (usage)
  and 1302 (rate). The reset time in the message is UTC+8.
- Claude Code stops an idle background batch when host memory is low.
  Concurrent `rustc` builds and a VM caused each stop, not the runs.
  Stop the leftover `abl-*` unit after such a stop; no harness records it.
- Each scored session reached the limit of 45 minutes, so P2 (final
  summary) fails in most runs. The task is near the ceiling (93 to 97).
- Removing the `MANIFESTO.md` line stopped each run from reading it, with
  no loss of score. The TLA+ line changed nothing on a task whose plan
  already asks for the model change; test it on a task that does not.

## 2026-12-16 · macOS test paths

- On macOS, `t.TempDir()` returns a path under `/var`, and `/var` is a
  link to `/private/var`. The watcher stores the resolved path. A test
  that compares a stored path or scrubs a command output must resolve
  its temporary directory with `filepath.EvalSymlinks` first.
- `os.TempDir()` keeps the trailing slash of `TMPDIR` on macOS. Clean
  it before you compare it with a joined path.
- A test that plans a service must use `runtime.GOOS`. A Linux unit on
  a Mac fails with "setup receipt belongs to another service".
- Six tests added between v0.10.0 and v0.11.0 failed only on macOS.
  Run `go test ./...` on the Mac before the release qualification.
- Run the Mac architectures one after the other. Two suites at the same
  time, one under Rosetta, made `registry`, `cloudclient`, and
  `memory-e2e` hang until the timeout. Each passes alone.

## 2026-12-15 · Recent recall and ingest progress

- A fresh ingest snapshot proves recent publication. A completed pass
  separately confirms that the instance processed its configured sources,
  including idle passes with no new records. Pass failures and stops
  qualify that result. See [ADR 0005](docs/adr/0005-json-output.md).
- For the latest session in a directory, scope recall by exact working
  directory and agent and include active sessions. Use the settled view
  for broad recall. See [the command reference](docs/reference.md).

## 2026-12-15 · Fix campaign of the audit

- Give each unit of a fix campaign its own worktree and branch. A fix
  agent, a review agent, and a repair agent then run at the same time
  without a conflict. The log of the campaign is
  `/notes/2026-12-12-ohya-fix-log.md`.
- A review proves a test with a mutation. A fixture that runs the real
  command must use a scratch database. Since 2026-12-16 the `TestMain`
  of `cmd/ohya` gives the whole suite and its child processes a scratch
  `HOME`, and `cmd/repocheck` rejects home resolution outside the
  non-test files of `package main`.
- Move a branch to `main` before its repair, so that the repair reads
  the documents that the merged units wrote.
- Two units that each merge clean can still break the build together.
  One unit added a test that read the exported test clock of
  `internal/observe`, and a later unit made that clock unexported.
  Run the tests after the rebase and before the merge.
- Stop the chain when a resolution script fails. `git add` and
  `git rebase --continue` after `;` put a conflict block into a commit.
- A test that asserts an exact age from the real clock fails by chance
  (4 of 40 runs in one review). Give the test a clock.
- A child process of a test needs its own log. `make check-race` on
  `./...` found a race between the copier of a child and a plain
  buffer that the test read (`cmd/ohya/setup_hub_e2e_test.go`).
- A field that only tests read can be the only proof of one step.
  `opencode.SyncStats.Sessions` stays because the mirror files of
  OpenCode show a cumulative total only.
- The flag `-cleanup` of TLC 1.8.0 removes the whole `states` directory
  of the working directory. `tla/run-tlc.sh` passes no such flag and
  removes only its own state. `make tla` needs a worktree on disk; the
  passing runs gave Java 2700 MB of heap in a scope of `MemoryMax=4G`.
- A gate on the frames of a loop does not gate the handshake before
  it. A hub in `--read-only` mode still pairs a device.
- The model provider has two limits. The burst limit (`429`, code
  1302) ends one agent after three refusals about 33 seconds apart.
  The usage limit stops all agents for five hours. A workflow must
  retry a stage with a wait that grows.
- Read a commit hash and a time from `git` and from `date`. A hash or
  a time from memory is wrong by one entry.

## 2026-12-14 · Recovery

- [Purge replay](internal/store/purge.go) needs the stored Session ID.
  Two Devices can report the same native ID for different Sessions.
- [Archive migration](internal/store/archive_migrate.go) reads the newest
  Events first. This keeps the live tail out of the packing buffer.
  The destination filesystem must support hard links for publication.
- [Cloud export](internal/cloudclient/client.go) keeps previous files
  outside the staging directory. A later export removes stale stages.

## 2026-12-14 · Hub storage

- [Page accounting](docs/storage-benchmark.md) found 4.13 MiB of
  reusable pages in every scratch database. Compare both allocated
  and occupied space. Reusing exact quoted text saved 3.09 MiB at
  64 KiB. This makes the compressed text part of the original record.
  A rebuild must restore both parts before running the parser.

- [Separate text frames](docs/storage-benchmark.md) reduced search p95
  from 29.80 to 9.08 ms with 1 MiB raw blocks and no dictionary.
  The prefix dictionary saved only 1.5% to 2.7% of total space across
  four block sizes. At 64 KiB without a dictionary, record p95 fell
  to 0.224 ms. Measure analytics separately from single-record reads.

- A smaller database can cost more to search. On 20,000 Events, 1 MiB
  raw blocks used 4.48× less space. Median in-memory snippet search took
  25.4 ms instead of 4.0 ms. Count actual block decodes, including repeated
  reads by the search index. See the [reader benchmark](docs/storage-benchmark.md).

- Test the exact ordering of a snippet query. With a row ID tie-breaker,
  ranking first cut raw 256 KiB block loads from 520 to 152 across
  20 searches. With rank alone, both queries loaded 380 blocks for
  400 hits. Compare layouts with the same query.

- Count both calls and Sessions before selecting fields to keep
  uncompressed. In 30 days, 13 of 100 calling Sessions named `raw_json`.
  Three Sessions accounted for 409 of 484 such queries. See
  `/notes/2026-12-14-ohya-hub-storage.md`.

- Measure compression against the whole database. On 100,000 Events,
  Zstandard reduced raw records by 2.18× individually and 4.31× in
  groups of 500. Adding text and metadata increased the compressed
  sample from 100.5 to 110.9 MB. The search index still needs its own
  budget. Its block payload alone took 1.46 GiB on a 31.88 GiB hub.
  See [plan 004](plans/004-storage-efficiency.md) and
  `/notes/2026-12-14-ohya-hub-storage.md`.

- Count repetition after compression. In the same sample, 135 MB of
  long JSON strings repeated. A shared dictionary of exact strings saved
  only 1.1 MB over compressed blocks before lookup costs. With stronger
  compression, storing derived text and metadata alongside raw records
  cost 9.1 MB extra. Test read latency before removing those fields.

- Compare delta savings after compression and include SQLite indexes.
  On 200,000 Events, deltas copied 37.28 MB of raw spans but saved
  1.47 MB after compression. Templates, deltas and search deduplication
  together saved 1.47% over the [plain layout](docs/storage-analysis.md).

- A separate two-pass test shared only repeated runs of at least 1 KiB
  in Base64 alphabets. The lookup index and shared values included,
  it saved 3.51% and 5.68% across the two samples. Fewer than 300 Events
  drove each result. See the [follow-up](docs/storage-analysis.md#follow-up-on-long-encoded-values).

## 2026-12-13 · Statement memory budget of the `sql` tool (H2)

- One limit on one value does not bound a statement. SQLite multiplies
  it: 128 columns of 4 MiB, a sorter that holds wide records, one node
  for each element of a JSON document. Run `EXPLAIN` and count what the
  statement holds at once ([ADR 0026](docs/adr/0026-statement-memory-budget.md)).
- The plan costs time on each query. One scan for each call, each
  transfer, or each writer makes the cost quadratic: 2.4 s for 4000
  subqueries and 5.6 s for 20,000 rows of `VALUES`. Test the plan with
  statements of 64 KiB, and make one pass for each item.
- Read the case of an opcode in the interpreter, not its comment.
  `EndCoroutine` has the comment `in1` and writes its register. A flag
  of the control flow was dead for that reason, and a mutation showed it.
- A mutation that no test detects has two causes: the test is weak, or
  the code is dead. Find the cause before you add a test. My first edge
  test put the jump target at the next address, so the fall-through hid
  the edge.
- `OP_ReleaseReg` exists in debug builds of SQLite only. The generator
  emits it inside `#ifdef SQLITE_DEBUG`.
- The sorter writes its array to a file when the array reaches the size
  of the page cache. A reader with a cache of 2 MiB writes one small file
  for each wide record.
- Linux creates the temporary files of SQLite without a name
  (`O_TMPFILE`). The directory lists nothing. Read their sizes through
  `/proc/self/fd`.
- SQLite 3.54.1 accepts `strftime('%s', 'now')` in a generated column.
- A view with `UNION ALL` doubles the program of each query that reads
  it: 117 instructions instead of 53 for one page of events.
- Verify each number of a document again before you commit it. After a
  context summary, several numbers of my first draft of the ADR were
  wrong: the plan time of large statements, the items of the reserve,
  and the rule for literal full-text patterns.
- A register keeps a bound only while each writer keeps it. A column
  that replaced a `char()` result in the same register removed the bound
  in the program and not in my model. A synthetic test found it. Read
  the write path of a state again when you add a transfer.
- A test that builds its input from the constant that it checks cannot
  see a change of the constant. Pin the boundary with a literal.
- A mutation can break the end of a fixed-point loop. Give each
  mutation run a short timeout, or one mutant holds the lock for the
  whole timeout.
- The compiler of SQLite reuses the number of a cursor: an ephemeral
  table first, then a table cursor of the main loop. A number that the
  program gives to a table cursor follows no record.
- `OP_SorterData` writes the record to register P2 and points the
  pseudo cursor P3 at it. `OP_OpenPseudo P1 P2` reads register P2.
- SQLite checks the interrupt flag between two opcodes only.
  `snippet()` on an event with 100,000 instances of a term runs for
  52 s. The deadline and the heap limit cannot bound one call of a
  function.
- When the disk is full, put `GOCACHE` and `GOTMPDIR` on `/dev/shm`.
  The cache of the two packages that I tested takes 283 MB there.

## 2026-12-12 · Audit part 4

- A test can run each line and still be unable to fail. Read a test with
  a mutation: replace the line that it protects through `go test
  -overlay`, and run the test. Part 4 found 9 such tests of medium
  severity and 53 test defects of low severity.
- Repeat each mutation alone, in its own overlay. Two changes in one
  overlay do not show which one the test needs. A mutation that only the
  finder ran is not a proof.
- A verifier that stops on `[1302]` leaves no line in the journal of the
  workflow. The digest then shows it as running. Read the last
  `assistant` entry of its transcript. Then verify its findings
  yourself.
- Do not start a workflow while another one of the session runs. Both
  share the limit of requests in flight. Two verifiers stopped when the
  third workflow of part 4 began.
- A dated record is not a defect when no reader relies on it today. A
  plan that names a path that moved is a lead. A plan with the status
  `implemented` that names a command flag that does not exist is a
  defect.
- Read the prompt of the demo before you report its fixture. A reader
  reported `date.today()` in `demo/shopfront` against `utc_today()` of
  the tests. That difference is the scene of the demo
  (`demo/record.sh:10`).
- A symmetry over the devices lets `AuthWide` end in TLC. `Symmetry ==
  Permutations(Devices)` with model values found no error in 4 min 18 s
  on 112.8 million generated states. My run without it did not finish.
  `notes-archive-2026-12-16.md` records 59 minutes for it on the image of the CI. A
  symmetry is sound only when each action and each property stays the
  same under it. A finder showed that by reading. No tool proved it.
- An experiment that reaches the service code needs a fake `systemctl`
  first on `PATH`. The names `ohya.service` and `ohya-serve.service` are
  the units that run on the hub host.
- A script that writes a long list must give the same file on a second
  run. The script of part 4 numbers the entries, wraps the lines, and
  replaces one region of the report. Run it again on a copy, and compare
  the two files.
- `du -s .` prints one total when its other arguments are under `.`. Run
  `du` once for each directory.
- Read the counters of the live `ohya status` before you end. It showed
  14 failures of a snapshot write on 6 instances. No command and no log
  holds the cause while the process runs. No finder reported it.

## 2026-12-11 · Recall during an ingest outage

- A successful query can return stale history after the ingest service
  reaches its restart limit. Check the user service and the source file
  when a known recent session is missing. See
  `/notes/2026-12-11-ohya-walnut-recall.md`.

## 2026-12-11 · Bug and orphan audit

- The static checks found no defect in the code of the binary: tests,
  `go vet`, the race detector, 18 short fuzz runs, and 8 of 9 TLC models
  were green at `6f52f2a`. Agents that read the code found 38 defects in
  `cmd/ohya`, and a second agent confirmed 31 of them by reproduction.
  Most defects sat in edge cases of flags and reports, where no test
  looks.
- `govulncheck` named a reachable advisory. Only a frame on the wire
  proved the effect on the hub. The regression test of the fixed
  dependency gives that frame. Keep such a frame as a test of the path
  of the product (`internal/hubsync/batch.go`,
  `internal/replica/applier.go`).
- A short fuzz run does not clear a decoder. My first run reported a
  crash that did not reproduce: the harness decoded without the output
  cap of ohya, and the kernel stopped the worker for lack of memory.
  Fuzz a decompressor with the cap of the product in place, and read
  `memory.events` of the cgroup before you blame a library.
- The API of the agents has two limits. `[1302]` limits the requests in
  flight: with 4 agents, an agent stops for good. `[1308]` limits the
  use per 5 hours: it stops everything until the reset time. Six
  finders at full budget, and my own work in the main loop, used one
  window. Each finder made 43 to 105 tool calls in 21 to 39 minutes
  and wrote about 0.4 million tokens. Run at most 3 agents in flight,
  keep the main loop idle, give each finder a budget, and keep each
  result in a journal that a resume reads.
- An agent that sets `HOME` to a scratch directory makes `go` download a
  toolchain and every module again (1.6 GB for one agent). The volume was
  98 percent full. Keep `HOME` for `go build` and `go test`. Set `HOME`
  only for the built binary, and delete binaries before you return.
- Check each number of a summary against the log before you write it
  down. A summary said "10 of 11 models"; the log shows 9 models and 8
  passes.
- `cat` and `rg` without a path wait on stdin. `pkill -f PATTERN` can
  match the shell that runs it. `cut -c` truncates a long source line and
  corrupts a copy: extract data with a program.
- The harness rejects report files from a sub-agent, so a finder cannot
  keep a checkpoint. The journal of the workflow is the only record that
  survives a stop.
- Two readers of one line can disagree. Finder S5 traced the product of
  the page count and the page size and found no hole. Finder X1 found
  the wrap to 0 that skips the disk guard. Check each multiplication of
  two values that a peer sends for a wrap to 0.
- The scratch tests of the finders are the evidence. I re-ran 17 tests
  with `go test -overlay`, and each test showed its defect. Ask a finder
  for one test per finding, with the defect in a log line.
- Rate a defect by its effect. A finder rated a panic on the path of a
  deadline as medium. The effect is the effect of a crafted frame: one
  paired device stops the hub.
- A small budget keeps many finders inside one window. A budget of at
  most 35 tool calls in 14 turns, and at most 2 runs of a test, let 20
  finders finish in 2 hours and 25 minutes. Each finder made 29 to 49
  tool calls in 10 to 26 minutes. The finders found 79 candidates. 20
  were defects of an earlier part, and 59 were new. Merge the result of
  each part against the entries that exist before you count.
- Read the code of each low defect yourself. A script that prints the
  claim of the finder and 13 lines of the code made the pass cheap: 42
  sites in 5 commands. Each claim agreed with the code.
- A mutation is the proof of a defect in a test. Replace the line that
  the test protects through `go test -overlay`, and run the test.
  `TestProtectedStore` passed with the invitation secret in clear text.
  Close the database before you read a SQLite file: the row can be in
  the write-ahead log.
- Read the state of the services of the host after a heavy run. On
  2026-12-11 from 08:35 to 08:38 CET, the hub host ran out of memory.
  The OOM killer ended 74 processes in 15 units, and this session
  stopped with them. The process that used the memory is unknown: the
  kernel log is not readable for my user. A limit of 5 starts in 60
  seconds then kept `ohya.service` and `ohya-serve.service` in the
  state `failed` for more than 7 hours. The unit template has no start
  limit since `2f8439f` of 2026-12-14
  ([ADR 0008](docs/adr/0008-integrated-setup.md)). Run a heavy check
  under `systemd-run --scope -p MemoryMax=`, and run `systemctl --user
  --failed` before you report.

## 2026-12-10 · Replica of a large hub

- The peak of `HeapAlloc` includes garbage up to the goal of the
  garbage collector. With the default of 100 percent and a live heap
  of 30 MiB, the same sync showed 74 MiB. Set
  `debug.SetGCPercent(10)` in a test that measures memory. The values
  of the migration tests are upper bounds.
  [Test](internal/replica/stream_test.go)
- A fake server in the test process adds its own allocations to the
  measurement. Make it stream as the real server does: a base64
  encoder into the response and `Flush` after each delta. A fake that
  builds the whole answer showed 160 to 187 MiB for a sync that needs
  128 MiB.
- The decoder of the standard library holds the text of one value of
  a JSON array that `Token` reads. One delta of 24 MiB is 32 MiB of
  base64 text and keeps 128 MiB of heap. A binary answer for a delta
  would remove it.
- A syntax error of `Decoder.Token` is not stored in the decoder. A
  loop that asks `More()` again after the error turns forever on the
  same byte. Return at the first error. The fuzzer stops with no
  progress when a worker hangs.
- The minimizer of the fuzzer of Go runs for at most 60 seconds. It
  looks like a stall with `0/sec`. A signal to the workers leaves an
  input file that is not the defect.
- Two renames need a record between them. Write the new state into a
  pending file with the identity of the new file, rename the
  database, and then rename the state file. The inode, the size, and
  the modification time tell the next process whether to commit the
  pending file. The model `ReplicaClientPublish.tla` in `ohya-cloud`
  shows that a stop costs no seed.
- A fixed name for a staging file lets two processes publish a file
  that is not complete. The released client has the same defect. A
  lock file with `flock` refuses the second process.
- One timer for the header and the body gives one rule. The timeout
  of the response header had no class. Start the stall guard before
  the request, and stop it when the body closes.
- Do no long work while an answer is open. The copy of a database of
  30 GB takes minutes. The stall rule stopped the sync, and a proxy
  closes a connection that reads nothing. Write the answer to a
  temporary file, close the connection, and copy then.
  [Test](internal/replica/stream_test.go)

## 2026-12-10 · Migration of a large hub

- A handler of a test server that blocks must read the body of the
  request first. The server of Go starts to watch the connection for a
  close after the handler reads the body. A handler that blocks without
  a read never sees that the client went away, and the test hangs.
  [Test](internal/migrate/migrate_test.go)
- The backup interface of SQLite needs a source in the write-ahead log
  mode. A test that copies a hub with `store.Backup` must set
  `PRAGMA journal_mode = WAL` on its fixture. The installed database of
  the cloud is in the delete mode until the hub process opens it.
- The total of the allocations is not the memory that a process holds.
  A migration of a hub of 16 MiB and one of 64 MiB allocate about the
  same total, because the test blobs do not compress. Sample
  `HeapAlloc` during the run to get the peak.
  [Test](internal/migrate/migrate_test.go)
- A closed socket still sends its data. A request of a process that
  stopped can arrive at the server late. Give each attempt of a request
  a number, and make the server refuse a lower number.
  [Sender](internal/migrate/migrate.go)
- The decoder of zstd allocates the window of its frame at its start. A
  reader that reads only the header of a delta allocates about 9 MiB.
  The measurement is in `ohya-cloud`.
- The transport of Go sends a request again after a lost connection only
  when `GetBody` is set and the method is idempotent or the request has
  `X-Idempotency-Key`. A chunk has both. A delta has neither, so the
  transport never sends a delta two times.

## 2026-12-10 · Export of a large hub

- Read the whole body before you compare the digest of an archive. A
  zstd reader stops at the end of its frame. Bytes after the frame
  must also go to the hash, or the digest of the archive is wrong.
  [Test](internal/cloudclient/client_test.go)
- Send more than one zstd block when a test interrupts a stream. The
  decoder writes no byte before it has a full block of 128 KiB. A
  prefix of 64 KiB gave the client nothing to write, and the test
  hung.
- Keep large test fixtures small under the race detector. The detector
  needs about five times the memory of the test. Eight archives of
  256 MiB reached 9 GB, and the kernel stopped the test binary. The
  file `memory.events` in the cgroup of the session shows the count
  of `oom_kill`.

## 2026-12-09 · Publication

- Compare the published files with the qualified files. `gh release
  download` into a new directory and `cmp` for each file prove that
  GitHub holds the qualified bytes. The addresses of the formula answer
  with status 200 some seconds after the release exists.
- Expect a restart of both services at each `ohya install --hub`, also
  when the executable is current. The installer of v0.10.0 restarted
  `ohya.service` and `ohya-serve.service` with no changed component.
- Identify a device before you read its registry entry. The hub registry
  holds two active and two revoked devices. I read the entry that paired
  on 2026-12-08 as the Mac, but the Mac paired on 2026-11-15. Compare
  the entry with `topology.device_id` of `ohya status --json` on the
  device.
- Prove a sync with events and counters, not with a registry time. On
  the hub, `max(last_event_at_ms)` of the sessions of a device gives the
  age of its newest event. Two samples of the uploader counters give the
  batches, the failures, and the backlog. The uploader v0.9.0 synced
  with the hub v0.10.0: 30 batch attempts and one read failure in
  5.5 min.
- A Homebrew install does not replace a standalone executable on a
  Mac. `~/.local/bin` precedes `/opt/homebrew/bin` in `PATH` and in the
  resolution order of the app, so the Homebrew copy stays unused and
  `brew upgrade` does not update the executable in use. The app's
  installer did the real update: it copied its bundled executable to
  `~/.local/bin`, kept a recovery copy, and restarted the service.
- Pass `HOMEBREW_NO_AUTOREMOVE=1` for a narrow `brew uninstall` on the
  Mac of the owner. Homebrew 7 also removes each formula that it
  installed as a dependency and that no installed formula needs. The
  removal of the unused copy took 24 such formulae with it.
  `scripts/homebrew-install-smoke.sh` already sets the variable.

## 2026-12-09 · macOS release checks

- Set the mode of a test file after the write. `os.WriteFile` applies
  the umask of the caller: under `umask 077` a file written with mode
  `0640` is `0600`. `TestHubCorruptIdentity` failed in the macOS checks
  of v0.10.0 for this reason. The test now calls `os.Chmod`, and the
  complete Go checks pass under `umask 077`.
  [Test](internal/transport/address/address_test.go)
- Prove a Rosetta shell with `uname -m`. On macOS, `arch` prints `i386`
  for an Intel 64-bit process. `go env GOHOSTARCH` prints `amd64`.
- Read the run count of a `launchd` job. `launchctl print` shows
  `last exit code` for each job, so the key does not prove an exit.
  `runs = 1` with `last exit code = (never exited)` proves that the job
  did not restart.
- Set `COPYFILE_DISABLE=1` when `tar` streams files from macOS to
  another system. Without it, each file with an extended attribute adds
  a `._name` file to the stream.

## 2026-12-09 · Release evidence on a shared host

- Limit the heap of TLC when other work shares the memory of the host.
  `tla/run-tlc.sh` sets `-XX:MaxRAMPercentage=75`. The environment
  variable `_JAVA_OPTIONS=-XX:MaxRAMPercentage=25` overrides it: all nine
  models pass in about 34 minutes with 2.7 GB of heap. Without the limit,
  the kernel stopped TLC and three processes of another session.
- Run one heavy step at a time. The guest of the archive command takes
  3 GB and TLC takes 3.25 GB. The complete archive command of v0.10.0
  passed in a guest with 3 GB of memory in 5 min 35 s.
- Take the Go toolchain from the directory that `go.mod` selects.
  `go env GOROOT` outside the repository returns Go 1.22.2, and
  `GOTOOLCHAIN` selects 1.27.3 inside the repository. Compare `go version`
  of the guest and of the host before the archive command.
- Read the help text again when a review fix changes behavior. The review
  fix `b4d8c8a` added the workspace and the device to the key of a task
  in the fleet report, and the help stayed behind. No test held the
  sentence.
- Check each claim of the release notes against the code before the notes
  ship. Two claims of the draft of v0.10.0 were stale: the size of the
  trigger sentence and the rule of a trigger.
- Test a flow with the real binary on an isolated hub. `ohya ingest --once`
  with an explicit `--db`, `--state`, and `--claude-root` imports a small
  fixture corpus into a temporary hub (18 events in 0.2 s). Pass each agent
  root, because an omitted root is the real directory of that agent. A
  script that follows the text of the skill through MCP does what an agent
  does.

## 2026-12-09 · Ledger recipe and the byte limit

- Test a published recipe through the MCP tool, not only through the
  command line. The ledger of 30 days fit the limit of 256 KiB of the
  command line and did not fit the 45,056 bytes of the server: an agent
  received 307 of 410 rows. A row of the ledger is about 150 bytes, so the
  window of the recipe is 14 days, and its text names the byte limit.
  [Guide](internal/mcpserver/guides.go)
- A hint for a truncated result names each way to make the result smaller.
  The hint for the byte limit named shorter text and fewer columns. A
  result of many short rows needs fewer rows.
  [Hints](internal/memory/query.go)

## 2026-12-09 · Recall review fixes

- Scope a retry lookup by device and Looper workspace before applying the
  row limit. The current writer ID identifies the recording device.
  [Recall query](internal/store/taskrun.go)
- Use the exact session ID for annotations. An agent and directory can
  match two simultaneous sessions, including sessions on different devices.
  [Close-out procedure](internal/setup/skill.go)
- Use the same prior-session filter and idle clock for the handoff and
  its usage baseline. Omit rates when the transcript call scan is partial.
  [Usage report](docs/reference.md#the-usage-report)

## 2026-12-09 · Recall triggers and the fleet ledger

- The ohya skill body reaches few agents. In 30 days, 9 of 170 short-prompt
  sessions with the tools loaded the skill. None of the 282 Looper task
  runs loaded it. The MCP instructions reach each session with the tools,
  so a trigger sentence belongs there.
  [Instructions](internal/mcpserver/server.go)
- Read the end of a run with the rule of the tool that writes it. Looper
  takes the `StructuredOutput` call of Claude Code, or else the final
  assistant text when it holds one JSON object. A rule that reads the
  call only skipped 102 Codex runs of 939, and 20 of them were blocked.
  [Rule](internal/store/taskrun.go)
- A lookup with no bound reads the whole session and can hit the 5 s
  deadline. Read the last 12 events of a session on `events_session_time`,
  then filter. On the hub, the rule of the last 12 events matched a search
  of the whole run for 939 of 939 runs. `ohya fleet --since 90d` takes
  0.06 s on warm pages.
- A cold read costs 0.10 ms to 0.14 ms per event on the VM. A warm read
  costs 0.003 ms to 0.004 ms. So about 40,000 cold events fit in the
  deadline of 5 s. A study of the live hub needs a copy.
- A time window does not bound a set of events. The Looper runs of 30 days
  hold 456,713 events, and a count of tool calls over them hit the
  deadline. Pick a set by a limit, read `sum(event_count)` of the set, and
  then read its events.
  [Guide](internal/mcpserver/guides.go)
- Run each new recipe through `ohya sql --json` on the live hub before it
  ships. A recipe that fails there teaches the wrong lesson, and the seeded
  hub of the test is too small to show it.
- `ToolDescription` and `AnalyticsReviewGuide` are format strings. Write
  `%%s` in a `strftime` call in their source. `GarbageAuditGuide` and the
  skill body are raw strings and take `%s`.
- `ohya usage` now sorts the sessions with the tools into three classes
  (`short_prompt`, `looper_task_run`, `other`) and the short-prompt
  sessions into three trigger classes. One command gives the baseline for
  a test of a trigger sentence.
  [Usage report](docs/reference.md#the-usage-report)
- The key of an annotation admits letters, digits, and `_ - . /`. A
  session id has colons, so it cannot be a key. The close-out note uses
  the namespace `session` and the key `close-out`, like `tags.garbage`
  and `security.review`, and the reader finds it through the event.
  [Recipes](internal/mcpserver/guides.go)
- A live session reaches the hub some seconds after its write. So a
  session can leave a note about itself at the end, and the next session
  reads the note while the first one is still live. `events_settled`
  would make the next session wait 10 minutes.
  [Skill](internal/setup/skill.go)
- Looper reads the earlier runs of a task when `LOOPER_RECALL=ohya` is
  set (Looper branch `recall-earlier-runs`, commit `a1d9ee5`, not on
  `main`). Its paragraph holds a copy of the recipe of one task. A change
  to that recipe needs a copy in `earlierRunsSQL` there.
- Measure the effect of a trigger sentence over 6 to 8 weeks. The trigger
  class has about 13 sessions with the tool in a week.
  [Study](/notes/2026-12-08-ohya-data-opportunity-map.md)

## 2026-12-08 · macOS distribution

- The public tap formula for v0.9.0 matches the archived formula qualified
  on Apple Silicon and under Rosetta. Homebrew owns the executable.
  [Formula](https://github.com/nibzard/homebrew-tap/blob/main/Formula/ohya.rb)
- On Rex, `make check-macos` passed all 22 Swift tests and the app build
  at `9659a1c`. An isolated app model test with command fixtures verified
  the two-click migration flow and display of service recovery details.
  The Linux setup test exercises service restart failure and recovery.
  [Setup tests](internal/setup/service_setup_test.go)
- Homebrew casks retain quarantine. Keep the ad-hoc app as an optional
  download and document Apple's **Open Anyway** flow. Revisit notarization
  if an eligible publisher joins.
  [Homebrew security](https://docs.brew.sh/Homebrew-Security-and-Supply-Chain)
  [Apple launch instructions](https://support.apple.com/en-us/102445)

## 2026-12-08 · Off-site hub backup

- A measured 21.3 GB hub snapshot compressed to 3.81 GiB. The paced copy took
  24 minutes. An unthrottled attempt stalled hub queries. Measure disk load
  and write-ahead log growth before choosing a recurring copy schedule.
  [Hub backup notes](notes-archive-2026-12-16.md)
- A database recovery point preserves committed data. A writable restore also
  needs compatible hub state and cursor reconciliation. Replay depends on
  retained source files. Test purges and device revocations across a restore.
  [Recovery guide](docs/release-operations.md#backup-and-restore)
  [Sync protocol](docs/sync-protocol.md)
- The provider choice can stay independent of hub synchronization. Cloudflare
  R2 offers S3-compatible object storage and free direct egress. Backblaze B2
  has a lower storage list rate. Compare retained bytes and restore traffic.
  [R2 pricing](https://developers.cloudflare.com/r2/pricing/)
  [B2 pricing](https://www.backblaze.com/cloud-storage/pricing/)

## 2026-12-08 · Hosted hub and replicas

- The hub already accepts compressed source batches and serves remote queries
  and annotation writes. Each uploader's checkpoints belong to one hub.
  [Architecture](ARCHITECTURE.md)
- Device upload and hub replication use different positions. A source cursor
  tracks input bytes. A replica position must cover committed database changes,
  including annotations, purges and search updates.
  [Sync protocol](docs/sync-protocol.md)
  [Litestream architecture](https://litestream.io/how-it-works/)

## 2026-12-08 · Hosted hub costs

- A provider's shared local disk can cost less than a separate block volume
  for each hub. A $5 monthly plan with a 100% markup permits $2.50 in direct
  costs. Price the plan from measured accounts per host, backup bytes, payment
  fees and support time. Verify recovery from an off-site copy because the
  local disk stays with the host.
  [Local disk pricing](https://www.netcup.com/en/server/local-block-storage)
  [Local disk behavior](https://www.netcup.com/en/helpcenter/documentation/server/local-block-storage)
- Polar is the preferred checkout model for EU tax handling. Model the
  customer price with tax included under a hard $5 cap. Polar charges its fee
  on the full checkout amount. Use net revenue after tax for the margin.
  [Polar tax coverage](https://polar.sh/features/merchant-of-record)
  [Polar fees](https://polar.sh/docs/merchant-of-record/fees)
- A permanent 50% founders discount at $30 per year saves eleven fixed
  checkout fees compared with charging $2.50 every month. At 25% tax, the
  estimated costs miss the per-founder margin target on both schedules.
  Cap the offer and measure the cost.
  [Polar discounts](https://polar.sh/features/discounts)

## 2026-12-08 · Live re-derive pass

- A chunk commits all the sources that it joins in one transaction, with
  no bound. On the live hub, the pass held the write lock for at least 50
  of 63 seconds. The ingest service failed 11 times, and the hub service
  gave up 2 batches. The decision on a bound is open.
  [Release operations](docs/release-operations.md#live-pass-of-the-re-derive)
- The hub service writes no log line for a batch that it gives up.
  `ohya metrics` does not show the first failure of a kind. Compare the
  samples of `history.jsonl` from before and after a pass, and keep a
  copy: they stay for 24 hours.
  [Open items, plan 008 state](notes-archive-2026-12-16.md)
- A store step of the hub that takes over 60 seconds costs a device its
  acknowledgment: the request timeout of the uploader is 60 seconds. One
  call of `normalize` took 81.6 seconds in the pass. Its cause is not
  known.
- The deep check of `ohya doctor` needs the database and the write-ahead
  log, plus 10 percent and 64 MiB, as free disk. For the live hub, that
  was about 30.3 GB. [Doctor](docs/reference.md#commands)

## Packed replicas (2026-12-14)

A seed can pass the SQLite integrity check even when the reader cannot
open the `events` view. Test a payload column through the replica reader.
The [store driver](internal/store/cjk.go) registers the archive decoder
on each connection. Keep the replica connection in query-only mode.

## 2026-12-16 · Upload scheduling

The freshness test used to pass an explicit interval on every run.
Omit the flag to measure the default behavior. Use
`OHYA_FRESH_UPLOAD_EVERY=2s` for the previous fixed schedule.
The [test](cmd/ohya/freshness_test.go) reads live events through a
remote query. It does not measure local replica refresh.

## 2026-12-19 · Tolerant session discovery

A walk that returns an error for one unreadable entry stops the capture
of every agent on the device. Skip the entry, return it with its cause,
and report it through the gauge that `ohya status` already reads
([ADR 0028](docs/adr/0028-tolerant-session-discovery.md)). Two details
cost a retry each:

- The text of an `os` error repeats the path (`open /x: permission
  denied`). Strip the operation with `errors.As` on `*fs.PathError` when
  the message already names the path.
- `runJoin` runs with no network in a test: a saved credential, a saved
  hub address of an unpaired device, and a context that is canceled
  before the call. `reportJoinTransport` returns at once then. Cancel
  the context before the call, or the test waits on the hub.


## 2026-12-19 · Backlog after a hub regression

A hub restored from a backup while a device holds new records makes the
uploader replay the retained file. The replay also sent bytes that
waited before the checkpoint. `advanceBacklog` subtracted all of them
from a backlog that held only the new bytes, and `upload_backlog_bytes`
went negative. The pass now remembers the cursor of each source when it
measured the backlog and subtracts only the bytes after that cursor.

- Reproduce it in a test with one source: `VACUUM INTO` a backup, stop
  the hub, append a record, serve the backup, and sync once. The gauge
  read -109 before the fix.
- `sent` adds up over the passes of one drain. A drain ends only when a
  pass finds no pending bytes, so end one drain with one more `Sync`
  before a test starts the next.
- Call `f.up.Close()` after the hub of a test stops. The next pass then
  dials the new hub and cannot reuse the old socket.

## 2026-12-19 · Re-derive chunk after a busy commit

`rederiveChunk` kept the queue index, the walked sources, and the
counters outside the closure that `retryWriteLock` repeats. A repeated
attempt then committed a chunk that walked nothing. The pass reported
the rows of the pulled source as derived and left them stale. The
closure resets that state first now.

- A reader blocks the commit of a writer only in the rollback journal.
  A test that needs a real busy commit switches the hub with
  `PRAGMA journal_mode = DELETE`. Close the reader pool first. An idle
  reader keeps the WAL open, and the switch fails with "database is
  locked".
- Make the blocked commit the first commit of the pass.
  `truncateWAL` sets `busy_timeout` back to 5000 ms after each committed
  chunk. The attempt then takes the whole window of `retryBusy`, which
  stops without a repeat.
- Release the reader lock when the repeated attempt walks the first row
  of the blocked chunk again. A repeat that keeps the state of the
  failed attempt never walks, so the lock stays and the pass ends after
  5 s.
- `assertSessionAggregatesMatch` calls `FTSIndexConsistent`, which
  opens a reader pool that requires WAL. Switch the hub back to WAL and
  open the pool again before the last assertions.

## 2026-12-19 · Read-only open and a held database

`store.OpenReadOnly` returned the bare `database is locked` of SQLite
and did not repeat its attempt. It now repeats like the bounded
`store.Open` does, and its error names the lock. The read-only open has
no option to wait, because no service opens a database only to read.

- A read-only connection in WAL mode does not wait for a write
  transaction. Under `BEGIN IMMEDIATE` on another connection, the open
  returned in 1 ms.
- A connection in the exclusive locking mode blocks a read-only open of
  the same process. Close every other connection to that database
  first. The holder then cannot get its lock, and the test measures the
  holder instead of the open.
- An attempt of a read-only connection waits one busy timeout inside
  SQLite (measured: 5.009 s). The window of `retryBusy` ends with that
  attempt. A test can show the error text and the bound, but no repeat:
  no reader error that returns at once is known.
- A reader that starts while another process recovers the write-ahead
  log waits for the recovery and succeeds. Four read-only opens and two
  writer opens started at one time on a log without its shared-memory
  file: 20 rounds with 64 MB and 8 rounds with 2 GB gave 112 read-only
  opens and 56 writer opens with no failure. The slowest read-only open
  waited 1.44 s on the 2 GB log.
- Read the locks of SQLite in its source before a design depends on
  them. `sqlite3BtreeBeginTrans` repeats `lockBtree` with the busy
  handler while the connection has no transaction, so a read does not
  return busy at once. `walTryBeginRead` returns `SQLITE_PROTOCOL` only
  after 100 attempts with sleeps, and `sqliteOutcome` does not count
  that code as busy.
- macOS was not tested.

## 2026-12-19 · Inode number reuse and the birth time

The kernel gives the inode number of a deleted file to the next file that
is created in the same directory. The watcher read a new session file with
that number as the old source that moved, and then as a replacement. A
checkpoint now stores the birth time of its inode, and a file with the same
identity and another birth time is another incarnation
([ADR 0029](docs/adr/0029-birth-time-separates-file-incarnations.md)).

- ext4 gives a freed inode number to the next file in 200 of 200 tries
  (Linux 6.8.0-151-generic). tmpfs gave no new file the number of a deleted
  file in 64 tries. Tests that need a reuse skip on tmpfs.
- The `syscall` package of Go has no `statx`. Read the birth time with
  `unix.Statx` and `unix.STATX_BTIME` from `golang.org/x/sys/unix`, a
  dependency that the module already had. Ask for `STATX_BASIC_STATS` too:
  the inode number of the reply shows that the path still holds the
  probed file.
- A file system without a birth time does not set the `STATX_BTIME` bit:
  `generic_fillattr` in `fs/stat.c` fills none. Treat an unknown birth
  time as "no decision", never as "another file". The first `sameBirth`
  read 0 as another birth time, so a poll that swapped a file for a FIFO in
  the same pass reported a replacement instead of a withheld source.
- Verify the birth time in the verified open too. A read of a stale
  outcome after a reuse bound the source to the new file, because a
  checkpoint at cursor 0 verifies no bytes. Fuzz seed 151 found this.
- Read the birth time of a verified open from the open file: `statx` with
  `AT_EMPTY_PATH` on its descriptor on Linux, and `fstat` on macOS. A read
  by path reports no birth time when another file holds the path after the
  open. A new file with the inode number of the source then passes the
  check. `os.File.Fd` switches the descriptor to blocking mode; the
  regular-file check runs before that read.
- Cross-vet the tests for the other platform. `GOOS=darwin CGO_ENABLED=0
  go vet -tags sqlite_fts5 ./internal/watch/` found a helper in the macOS
  file that had the name of a test function.
- The birth time has the granularity of the coarse kernel clock: 1 ms
  with `CONFIG_HZ=1000` (76 distinct values for 3000 files, minimum gap
  1.000079 ms). A test that needs two different birth times waits for the
  next tick: create, compare, remove, sleep 1 ms, and repeat.
- The birth time stayed equal after an append, a truncation, new time
  stamps, a mode change, and a hardlink, on ext4 and on tmpfs.
- A poll that sees no change costs the same as before. Alternated runs of
  `BenchmarkPollUnchanged` on 500 files gave 689 to 737 µs before and 695
  to 714 µs after, with 1032 allocations each.
- With the rule removed, 89 of the 200 fuzz seeds fail, and four example
  tests. Without the check in the verified open alone, two seeds fail, and
  two example tests. Keep the seed lengths: the corpus depends on the
  reuse that ext4 does by itself.
- The macOS code was cross-compiled and vetted, not run.

## 2026-12-19 · Incremental packing

The manual pack command checks every archive block for unused blocks.
The first packed hub has 454,961 blocks. Background packing only reads
live candidates through the partial index. Packing a live Event cannot
orphan an existing block. See [ADR 0027](docs/adr/0027-opt-in-archive-block-storage.md).

## 2026-12-20 · Hub storage budget

The [full hub measurement](notes/storage-roofline.md) separates compressed
frames from all other bytes. Each part alone exceeds the 10× budget.
Compare complete databases at the same Event cutoff when testing a new
layout. Include page waste and indexes in the comparison.

## 2026-12-20 · Measuring the value of history

The [first-principles report](notes/first-principles.md) proposes comparing
the same task with documentation, Ohya, and directly supplied evidence.
This separates the value of history from the cost of finding it.

## 2026-12-24 · Offline recall through MCP

The join state of a device holds the hub address and the credential. The
replica holds the hub ID of the control plane. Nothing tied the two, so a
device with a replica of another hub could answer from the wrong hub
offline. The hub reports its ID in its diagnostics. The device asks once,
while the hub is reachable, and saves `hub-id.json`. The fallback of
`ohya mcp --remote` and of the recall commands uses one rule in
`cmd/ohya/fallback.go`. See [plan 011](plans/011-offline-recall.md).

## 2026-12-24 · Background replica sync

`ohya-replica.service` is a long-running `ohya replica sync --every 5m0s`.
A systemd timer has no launchd twin in the setup template, so a loop
keeps one unit shape for both platforms. A device without a network fails
each attempt. The loop prints only a change of the result, and the
back-off grows to 1 hour, so an offline laptop writes few log lines.

## 2026-12-25 · Review of the whole code base

- Publish a value while you hold the lock that computed it. A gauge group
  published its sum after the unlock, so an older sum could be last.
- Return an error for the one source that has a problem, and let the other
  sources continue. One shortened file stopped every upload of a device.
- When you share code between parsers, scanners, or wire decoders, compare
  the old and the new code on random input before you delete the old code.
  The comparison found a changed decode order that no test covered.
- A token bucket must hold the largest single request. `uploadbench`
  blocked forever at a low rate, because its bucket was smaller than one
  chunk.
