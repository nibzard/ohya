# ohya — Measured performance limits

This document records what the hub costs to run, measured on real code paths
with a reproducible corpus. Operators use it to plan disk, memory and time
budgets; engineers use it as the baseline before any optimization. Every
number below was measured on 2026-11-14 on the reference machine in the next
section; absolute values do not transfer to other hardware, but the ratios
and the scaling behavior do.

Note of 2026-12-07: commit `f0661b0` moved the query engine from
`internal/mcpserver/` to `internal/memory/`. Sections that were measured
before that move name the package `internal/mcpserver`. Three places run
the package of today: the command under "Query latency at one million
events", the regression guards, and the benchmark command of the
instrumentation overhead baseline (T097).

## Method

All measurements run on synthetic corpora from `internal/fixgen`:
deterministic session generators for every supported agent format (the same
record kinds, field shapes and size distribution verified in each
`testdata/<agent>/README.md`). All three draw texts from one skewed word
distribution, so per-agent numbers differ in record envelope and parser, not
in text volume: mean record size is about 3.2 KB for Claude Code, 3.7 KB for
Codex rollouts and 4.7 KB for Pi sessions. No real transcripts are committed
or required. The same seed always produces the same bytes.

Corpus shape (`internal/fixgen`, `cmd/genfixture`):

- Generators read no clock or environment. Timestamps count from
  2026-01-01T00:00:00.000Z, and sessions start eight hours apart.
- The default shape follows the verified real corpus averages: main
  sessions of about 512 KiB (the real mean is 756 KB per session including
  subagent transcripts) and a mean of two subagent files per session. Each
  subagent file is about a quarter of its main file. The per-session count
  is a uniform draw around the mean, capped at 4.
- Word choice is skewed: the probability index is squared, so the first
  vocabulary words dominate and the tail stays rare. About 3% of texts
  carry one marker word, which gives selective full-text matches. About a
  third of filler lines look like code.
- Claude Code: one file per session under the encoded `cwd` directory, and
  subagent transcripts under `<session>/subagents/` that reuse the parent
  `sessionId` with `isSidechain` and `agentId`. Each assistant response has
  one to four blocks that share one `message.id` and one usage object.
- Codex: one rollout per thread under `YYYY/MM/DD/`. Ordinals start at the
  `session_meta` record. Usage records carry per-response usage plus
  running turn and thread totals, and the cached part stays within
  `input_tokens`. Subagent rollouts open with their own `session_meta` and
  embed the parent's as line two. Resumed pages test write-path
  deduplication, not parse cost, so the corpus omits them.
- Pi: one file per session in the 1.5.2 shape, including the `system`
  entry and `durationMs`. Every assistant message carries one usage object
  keyed by its `responseId`, where `input + cacheRead + output =
  totalTokens` and `cacheWrite` and `reasoning` stay 0. Pi has no subagent
  files, so the subagent setting does not apply.

Tests in `internal/fixgen` pin the generator contract: every file parses
to its end through the production parser and adapter, commits through the
real write path, and a repeated batch inserts nothing.

Reproduce with:

```sh
make bench                                   # ingestion + query benchmarks, 32 MiB corpus
OHYA_BENCH_MIB=128 make bench                # larger volume
go run ./cmd/genfixture -root /tmp/corpus    # on-disk Claude Code corpus
go run ./cmd/genfixture -agent codex -root /tmp/corpus-codex
go run ./cmd/genfixture -agent pi -root /tmp/corpus-pi
make build
/usr/bin/time -v ./bin/ohya ingest --once --claude-root /tmp/corpus \
    --codex-root '' --pi-root '' --antigravity-root '' --opencode-db '' \
    --db /tmp/hub.db --state /tmp/state
```

For the Codex corpus, set `CODEX_HOME` to a fresh empty directory and use
`--codex-root /tmp/corpus-codex`. This keeps the operator’s Codex archives
out of the fixture import. For the Pi corpus use `--pi-root /tmp/corpus-pi`.
Disable the unused agent roots and start with a fresh database and state
directory for each import. The empty `--opencode-db` keeps the OpenCode
database of the operator out of the import; `ohya ingest` reads it at its
default path when the flag is absent.

Benchmarks write only to temporary directories; profiles and other generated
outputs belong under `perf/` (gitignored).

Reference machine: one shared Linux VM (kernel 6.8, ext4), 12th-generation
laptop CPU reporting 8 cores to Go, Go 1.27.3, CGO build with the SQLite
driver's bundled SQLite, WAL journaling and `synchronous = FULL` — the
shipped durability configuration. The disk serves other tenants, so
fsync-bound numbers vary between runs; every fsync-sensitive figure below
states its observed spread.

## Benchmark corpus fixtures

The benchmarks above run on one agent format at a time. Workloads that must
look like a real hub (T069) use two named mixed-agent fixtures, generated by
`fixgen.ImportMix` and `fixgen.QueryMix` and written by `cmd/genfixture -agent
mix`. Both hold all three agent formats in the proportions of the machine's
observed corpus, measured 2026-11-15:

| Anchor | Claude Code | Codex | Pi |
|---|---|---|---|
| Main sessions/threads | 1,042 | 1,600 (derived) | 74 |
| Mean main file | 1.27 MiB (observed 1.29 GiB / 1,042) | 1.17 MiB (2.93 GiB / 2,495 files) | 28 KiB (2.1 MiB / 74) |
| Subagent files per session | 1.25 (1,280 observed) | 2 (generator default) | none |
| Mean record, full records | 3.4 KB | 3.7 KB | 5.0 KB (2.7 KB at the observed 28 KiB session size) |

The Codex thread count is derived, not observed: the generator omits resumed
pages (they test write-path deduplication, not parse cost), so thread count is
the byte volume divided by one main rollout plus its subagent rollouts. The
fixtures therefore carry Codex's observed bytes and file sizes with fewer,
self-contained threads.

The **import fixture** (`-fixture import`, scale `1/32` of the observed session
counts) keeps real record sizes and real session fan-out at a reduced total:

| Agent | Sessions | Files | Records | Bytes | Mean/max record |
|---|---|---|---|---|---|
| claude-code | 33 | 55 | 15,033 | 48.8 MiB | 3,407 / 25,492 B |
| codex | 50 | 134 | 24,947 | 88.0 MiB | 3,699 / 24,478 B |
| pi | 2 | 2 | 40 | 105 KiB | 2,702 / 21,381 B |
| Total | 85 | 191 | 40,020 | 137.0 MiB | |

The **query fixture** (`-fixture query`) targets about one million events for
the BM25 workload without a 3 GiB input (the perf plan's open question): the
same agent mix and session fan-out with every record's text divided by eight
and session byte targets divided by four, so each session still holds roughly
its real event count. Mean records land at 765–889 B, dominated by the JSON
envelope; total volume shrinks 4.4x per event:

| Agent | Sessions | Files | Records | Bytes | Mean/max record |
|---|---|---|---|---|---|
| claude-code | 729 | 1,303 | 326,614 | 277.2 MiB | 889 / 3,750 B |
| codex | 1,120 | 2,794 | 641,706 | 468.7 MiB | 765 / 3,341 B |
| pi | 52 | 52 | 684 | 539 KiB | 806 / 3,316 B |
| Total | 1,901 | 4,149 | 969,004 | 746.4 MiB | |

Records and events are one to one in every fixture: each parser maps every
parsed record to exactly one event, and `fixgen.MeasureMix` counts through the
production parsers, so the numbers above are event counts, not line counts.

Regenerate (seed 7 is the canonical seed; the same seed reproduces the same
bytes):

```sh
go run ./cmd/genfixture -agent mix -fixture import -root /tmp/ohya-import
go run ./cmd/genfixture -agent mix -fixture query  -root /tmp/ohya-query
make build
import_state=$(mktemp -d)
mkdir "$import_state/codex-home"
CODEX_HOME="$import_state/codex-home" /usr/bin/time -v ./bin/ohya ingest --once \
    --claude-root /tmp/ohya-import/claude-code \
    --codex-root /tmp/ohya-import/codex \
    --pi-root /tmp/ohya-import/pi --antigravity-root '' \
    --opencode-db '' \
    --db "$import_state/hub.db" --state "$import_state/state"
```

`genfixture` prints the stats table above (sessions, files, records, events,
bytes, record sizes per agent) on every run. Generating the query fixture
holds it in memory (about 800 MB peak; 21 s on the reference machine). The
import fixture imports end to end as 40,020 events from 191 sources; a second
`ingest --once` pass is a no-op. `BenchmarkIngestCorpusMix` in
`internal/events` runs the same mixed shape in process at
`OHYA_BENCH_MIB` volume.

Determinism is pinned by tests, not convention: `TestAgentCorpusStableHash`
and `TestGenerateMixIsDeterministic` (`internal/fixgen`) assert stable SHA-256
hashes over the generated bytes, so any change to generator output — including
accidental rng-call reordering — fails `make check` until the hash and the
measurements above are repinned together. `TestNamedFixtureStats` regenerates
both named fixtures at full scale and asserts their event counts (40k ±50%,
one million ±5%); it runs only with `OHYA_MIX_VERIFY=1` because it needs about
1 GiB of memory:

```sh
OHYA_MIX_VERIFY=1 go test -tags sqlite_fts5 -run TestNamedFixtureStats -v ./internal/fixgen
```

Generated corpora are never committed. `testdata/bench/` is gitignored for
runs kept inside the checkout; `perf/` holds benchmark output.

## Freshness

By default, `ohya join` waits two seconds between idle passes.
When the hub acknowledges new bytes, the uploader for that agent checks
every 500 milliseconds for five seconds. Each new acknowledgment of
progress restarts the window. A first message after idle can still wait
two seconds before upload starts. Disconnects retain the existing retry
schedule. Set `--interval 2s` to restore fixed polling.

For live sessions, target visibility within two seconds for 95% of
records and five seconds for 99%. Measure the first message after idle
separately. Track replica refresh and offline catch-up separately.

Freshness lag is the steering metric: the wall-clock time from a complete,
newline-terminated record appended on a device to that record being returned
by a query through the remote `sql` tool. The harness lives in
`cmd/ohya/freshness_test.go` (`TestFreshnessSmoke`). It drives the real
stack with the child-process pattern of `cmd/ohya/serve_e2e_test.go`: a
`child-serve` hub, a `child-join` uploader, and a remote `child-mcp` observer,
all on one host over the local tailnet path.

Measurement contract (performance plan of 2026-11-15, summarized in
`notes-archive-2026-12-16.md`):

- Every appended record carries a unique marker (`ohyafresh-<run>-<seq>`),
  and the observer finds it by polling the direct `events` table — never
  `events_settled`, which hides the last ten minutes by design.
- The appender and the observer share one process and one monotonic clock.
  The harness never subtracts wall-clock timestamps from different hosts.
- The append workload runs at a fixed rate with bounded duration and never
  waits for visibility, so queue growth cannot hide behind the measurement.
  Append timing carries a random phase offset against the upload interval
  plus ±10% jitter, reproducible through `OHYA_FRESH_SEED`.
- Polling gives an upper bound on visibility. The report states the polling
  resolution, query durations, sample count, per-sample budget, and both
  timeout classes: samples that missed the budget while visible, and samples
  still outstanding when the drain window closed. Timed-out samples stay in
  the distribution at drain-window lower bounds and are never removed.

Run the smoke check (default configuration, about 100 samples, roughly 45 s):

```sh
go test -tags sqlite_fts5 -run TestFreshnessSmoke -v ./cmd/ohya
```

`make check` runs this default configuration. `make freshness-load` runs
the same test with a light loaded configuration — a second device of
32 MiB, a backlog writer at 256 KB/s, and one query round per second
(`FRESH_DEVICES`, `FRESH_DEVICE_MIB`, `FRESH_BACKLOG_BPS`, and
`FRESH_QUERIES_EVERY` override the four values) — and stays out of
`make check`. The loaded paths of the harness (the extra devices, the
backlog writer, and the loaded query session) run only with the knobs
below, so run that target after a change to them.

Both configurations fail on the same conditions: a poll query that
fails, a record that never reaches the hub, and a sample that is not
visible within the `OHYA_FRESH_TIMEOUT` budget. The loaded run also
fails when a loaded query fails or takes longer than the query deadline
of 5 s. These two bounds are not latency thresholds: the test asserts
nothing below them, and the log holds the lag distribution of the run.
A run of 2026-12-15 on a Linux development host had, under the light
load, a maximum lag of 2.26 s against the 30 s budget and a maximum
loaded query of 28 ms against the deadline.

The test skips under `-short`, and on macOS only when `CI` is set, like
the serve end-to-end tests. Knobs, all optional environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `OHYA_FRESH_SAMPLES` | `100` | Records appended per run |
| `OHYA_FRESH_APPEND_EVERY` | `200ms` | Fixed append period (±10% jitter) |
| `OHYA_FRESH_POLL_EVERY` | `100ms` | Observer polling resolution |
| `OHYA_FRESH_TIMEOUT` | `30s` | Per-sample visibility budget |
| `OHYA_FRESH_UPLOAD_EVERY` | Unset | Set a fixed uploader `--interval` for comparison |
| `OHYA_FRESH_SEED` | random | Seed for phase offset and jitter |

A run of roughly 100 samples is a smoke check only. Numbers used for p99
claims need at least 1,000 samples and repeated runs (backlog T070); the
in-test run exists to prove the harness and the stack, not to set baselines.
The workload-matrix runs below follow that rule.

Smoke result, 2026-11-15, reference machine, default configuration
(2 s upload interval, 100 samples, 200 ms append period, 100 ms polling,
30 s budget, random phase 1.59 s): lag p50 1.178 s, p95 2.043 s, p99 2.154 s,
max 2.247 s; 223 poll queries, 0 errors, query duration p50 1.4 ms, max
2.4 ms; 0 timeouts, 0 outstanding records; 116 hub events (16 fixture plus
100 appended). The distribution sits just under the upload interval, which
consumes most of the freshness budget before parsing, transport, and commit.
The first exchange through the remote session cost 2 ms because the
transport was already warm; a cold first dial costs seconds (see the serve
end-to-end notes in `notes-archive-2026-12-16.md`).

## Workload matrix baselines

Measured 2026-11-15 (T070) per the performance plan's Phase 0 step 2: the
four workloads of the measurement contract on the direct local-tailnet path,
each combining freshness with every guardrail so an import improvement cannot
hide a search regression. The DERP relay leg is not measured here; it stays
with backlog T065. The matrix and its T074 repetition predate the Tailcat
address transport (ADR 0011): they ran on the embedded-coordination stack
that T123 removed, so repeat them alongside the relay measurement before
treating a number as a current-transport baseline.

### Environment

| Item | Value |
|---|---|
| Commit | measurement code at `f8fe1fb`, `2b3d5a4`, `e1e327a` (worktree of `1fa94e2` + these) |
| Date | 2026-11-15 |
| Hardware | shared Linux VM, 12th-generation laptop CPU, 8 cores, 12 GiB RAM |
| Storage | `/dev/sda1`, ext4, ~195 GB, about half full, serving other tenants |
| Operating system | Linux 6.8.0-147-generic (x86-64) |
| Go | 1.27.3, CGO build |
| SQLite | 3.54.1 (bundled with mattn/go-sqlite3 v1.14.53), WAL, `synchronous = FULL` |
| Transport path | direct local tailnet: serve, join, and observer on one host through the embedded coordination plane |
| Polling intervals | uploader passes 2 s (shipped default); observer 100 ms; resource sampler 250 ms (200 ms in the import workload); import drain poll 500 ms; restart-marker poll 100 ms |
| Batch limits | sync batches 8 MiB / 65,536 records; record size limit 1 MiB (ADR 0004); sql tool 5 s deadline, 500 rows, 256 KiB (44 KiB since commit `fd61ec4`, see the status below) |
| Cache state | OS page cache warm: same-host processes, repeated runs on the same fixtures; fsync-bound numbers still swing with tenant load |

Status 2026-12-06, updated 2026-12-15: the row "Batch limits" describes the
code at the measurement. Commit `25a832d` (2026-11-15) raised the record
bound to 32 MiB and the sync batch window to 64 MiB
(`internal/hubsync/protocol.go`). Commit `fd61ec4` (2026-12-08) lowered the
default output limit of the `sql` tool on `ohya mcp` from 256 KiB to 44 KiB
(`mcpserver.DefaultMaxOutputBytes`; `--max-bytes` overrides it). The engine
default of `internal/memory` stays 256 KiB; `ohya sql` and the query limit
of `ohya serve` use it.

### Workload 1: steady appends on an idle hub

Configuration: 1,000 marker appends at 200 ms (±10% jitter, random phase),
one joined device with its fixture session, 2 s upload interval, 100 ms
observer polling, 30 s per-sample budget. Two runs, seeds 1001 and 1002
(`OHYA_FRESH_SAMPLES=1000 OHYA_FRESH_SEED=<seed> go test -tags sqlite_fts5
-run TestFreshnessSmoke -v ./cmd/ohya`).

| Metric | Run A (seed 1001) | Run B (seed 1002) |
|---|---|---|
| Freshness lag p50 | 1.079 s | 1.061 s |
| Freshness lag p95 | 1.945 s | 1.999 s |
| Freshness lag p99 | 2.058 s | 2.070 s |
| Freshness lag max | 2.115 s | 2.149 s |
| Visible / timeouts / outstanding | 1000 / 0 / 0 | 1000 / 0 / 0 |
| Poll queries (errors) | 2010 (0) | 1994 (0) |
| Marker query duration p50 / p95 / max | 1.38 / 1.76 / 2.94 ms | 1.39 / 1.79 / 2.92 ms |
| Hub idle RSS over 5 s (mean = max) | 65 MiB | 65 MiB |
| Hub idle CPU over 5 s | 0.00–0.01 s | 0.00–0.01 s |
| Hub peak RSS (serve, whole run) | 72 MiB | 70 MiB |
| Hub CPU (serve, whole run) | 2.31 s | 2.31 s |
| Uploader peak RSS (join) | 59 MiB | 59 MiB |
| Uploader CPU | 1.43 s | 1.44 s |
| Hub database size | 1,016 events, under 1 MiB | same |
| Peak WAL size | 3 MiB | 3 MiB |

The distribution sits just under the 2 s upload interval: the pass interval,
not the write path, spends the freshness budget, matching the T068 smoke
observation at 100 samples.

### Workload 2: live appends while another source uploads a backlog

Workload 1 plus a second source on the same device receiving synthetic
records (~355 B each) at a fixed 1.5 MB/s for the whole window. Two runs,
seeds 1003 and 1004 (`OHYA_FRESH_SAMPLES=1000 OHYA_FRESH_BACKLOG_BPS=1500000
OHYA_FRESH_SEED=<seed>`, same test).

| Metric | Run A (seed 1003) | Run B (seed 1004) |
|---|---|---|
| Freshness lag p50 | 1.830 s | 1.868 s |
| Freshness lag p95 | 3.827 s | 3.785 s |
| Freshness lag p99 | 4.401 s | 4.174 s |
| Freshness lag max | 5.218 s | 4.548 s |
| Visible / timeouts / outstanding | 1000 / 0 / 0 | 1000 / 0 / 0 |
| Poll queries (errors) | 2013 (0) | 2012 (0) |
| Marker query duration p50 / p95 / max | 5.5 / 8.8 / 13.6 ms | 5.6 / 8.8 / 15.2 ms |
| Backlog written / acknowledged / outstanding at drain | 299.4 / 293.4 / 6.0 MB | 299.3 / 294.2 / 5.1 MB |
| Hub events at drain | 1,041,608 | 1,044,268 |
| Hub peak RSS | 140 MiB | 133 MiB |
| Hub CPU over ~230 s window | 87.5 s | 88.4 s |
| Uploader peak RSS | 90 MiB | 95 MiB |
| Uploader CPU | 3.19 s | 3.14 s |
| Hub database size | 910 MiB | 910 MiB |
| Peak WAL size | 30 MiB | 32 MiB |

The sustained commit stream roughly doubles the freshness budget: p50 rises
from ~1.07 s to ~1.85 s and p99 from ~2.06 s to ~4.2–4.4 s. The hub keeps up
with the 1.5 MB/s backlog (about 6 MB outstanding at drain, one to two
passes), but the marker session's small batches now queue behind multi-megabyte
backlog batches inside the same 2 s pass. The sustained drain of ~355 B
records ran at about 1.5 MB/s (≈4,200 events/s); comparing that per byte with
the 3.4 KB-record import of workload 4 is confounded by the fsync swing, which
moved that import between 0.3 and 5.6 MiB/s across its runs.

Peak WAL under sustained concurrent write and read reached 30–32 MiB — well
above the 4–6 MiB observed during a pure import. Between auto-checkpoints the
writer appends while scans of the growing `events` table hold read snapshots;
the WAL carries every commit until a checkpoint can complete. Plan WAL
headroom accordingly: tens of MiB, not the single-digit import figure.

### Workload 3: multiple devices uploading while fixed search queries run

Workload 1 plus two more devices, each joining at window start with its own
192 MiB-class fixture corpus (claude-code shape, seeds 701/702; 288.4 MB and
282.2 MB on disk), uploading concurrently with the live-append device, while
a second remote sql session runs the fixed BM25 workload (the six patterns of
`BenchmarkQuery`) every second. Extra joins get a 40 s pairing lead — a
fresh device transport needs about 20–25 s for its first dial. Two runs,
seeds 1005 and
1006 (`OHYA_FRESH_SAMPLES=1000 OHYA_FRESH_DEVICES=3
OHYA_FRESH_DEVICE_MIB=192 OHYA_FRESH_QUERIES_EVERY=1s
OHYA_FRESH_PAIR_LEAD=40s OHYA_FRESH_SEED=<seed>`, same test).

| Metric | Run A (seed 1005) | Run B (seed 1006) |
|---|---|---|
| Freshness lag p50 | 1.204 s | 1.216 s |
| Freshness lag p95 | 2.206 s | 2.222 s |
| Freshness lag p99 | 2.516 s | 2.673 s |
| Freshness lag max | 3.071 s | 3.080 s |
| Visible / timeouts / outstanding | 1000 / 0 / 0 | 1000 / 0 / 0 |
| Marker query duration p50 / p95 / max | 1.8 / 15.4 / 171.5 ms | 2.1 / 14.6 / 190.5 ms |
| Extra devices uploaded / outstanding at drain | 288.4 + 282.2 MB / 0 | 288.4 + 282.2 MB / 0 |
| Hub events at drain | 168,002 | ~168 k |
| Loaded FTS-selective p95 (max) | 4 ms (5) | 4 ms (5) |
| Loaded FTS-wide p95 (max) | 111 ms (116) | 110 ms (130) |
| Loaded token totals p95 (max) | 38 ms (42) | 38 ms (44) |
| Loaded recent sessions p95 (max) | 3 ms (4) | 3 ms (4) |
| Loaded session range p95 (max) | 7 ms (8) | 7 ms (9) |
| Loaded annotation paging p95 (max) | 2 ms (3) | 2 ms (3) |
| Loaded query errors / deadline timeouts | 0 / 0 (n=181) | 0 / 0 (n=184) |
| Hub idle RSS / CPU | 66 MiB / 0.02 s | 66 MiB / 0.02 s |
| Hub peak RSS | 152 MiB | 156 MiB |
| Hub CPU (whole run) | 72.35 s | 72.08 s |
| Uploader peaks (join / join2 / join3 RSS) | 63 / 81 / 79 MiB | 61 / 80 / 76 MiB |
| Hub database size | 1312 MiB | 1312 MiB |
| Peak WAL size | 27 MiB | 27 MiB |

Three devices drained 570 MB into the hub at roughly 2 MB/s aggregate while
freshness stayed near the idle distribution (p99 2.5–2.7 s against 2.06 s
idle): the marker session is one small source among many, and its batches
interleave with the large ones. The concurrent search workload answered every
query inside the 5 s deadline with p95 at 111 ms for the wide BM25 match over
168 k events; the marker poller itself saw p95 15 ms with a 171–190 ms max
when a commit storm held the write lock. No timeouts.

### Workload 4: initial import, replay, restart

Fresh hub, fresh device importing the T069 import fixture (191 files,
40,020 events, 137.0 MiB of records at real sizes, all three agents) through
`ohya join`, then a clean device restart and a clean hub restart.
`make workload-import` runs `OHYA_WORKLOAD_IMPORT=1 go test -tags sqlite_fts5
-run TestWorkloadImport -v ./cmd/ohya`; the test generates the import
fixture and `make check` skips it. Three runs; visibility of restart markers is observed on the
events table through a read-only connection (the sql-tool path adds about
2 ms, see the freshness workloads).

| Metric | Run A | Run B | Run C |
|---|---|---|---|
| Time-to-memory (join start to last event, 500 ms poll) | 24.576 s | 7m26.173 s | 4m14.925 s |
| Import rate | 5.57 MiB/s | 0.31 MiB/s | 0.54 MiB/s |
| Hub peak RSS / CPU | 91 MiB / 10.08 s | 93 MiB / 12.19 s | 89 MiB / 11.02 s |
| Uploader peak RSS / CPU | 73 MiB / 1.60 s | 76 MiB / 3.29 s | 73 MiB / 2.05 s |
| Hub database size after import | 275 MiB | 277 MiB | 276 MiB |
| Peak WAL size | 14 MiB | 12 MiB | 11 MiB |
| Device restart, recovery to visibility | 6.636 s | 20.149 s | 14.595 s |
| Hub restart, recovery to visibility | no recovery ≤ 3m | no recovery ≤ 3m | no recovery ≤ 3m |

The hub-restart rows record the pre-fix state (T070, 2026-11-15). The T075
repair, verified by `TestHubRestartReconnect` (about 31 s per restart cycle)
and by a post-fix workload-4 run (36.2 s with the full 191-source fixture,
same idempotent final count), closes the gap.

- **Time-to-memory swings with disk contention**, as every fsync-bound number
  in this document does: the same fixture imported in 24.6 s when the shared
  disk was quiet (5.57 MiB/s) and in 4–7.5 minutes under tenant load. CPU
  stays 10–15 s in every run — the path waits on fsync, not compute. The
  proposal budget (10 minutes for a 3 GB corpus) extrapolates to 9–165
  minutes at these rates: it holds only on a quiet disk.
- **Replay is idempotent**: after both restarts the hub holds exactly 40,020
  events plus the delivered restart markers (40,021 when the hub-restart
  marker never landed); no duplicates, no losses. The device-restart pass
  re-probes all 191 sources and delivers one appended record in 6.6–20.1 s.
- **Hub restart exposed a recovery regression** (consistent across every run,
  2026-11-15): a device whose sync connection was established when the hub
  process stopped never re-uploaded — its dials timed out at the 60 s deadline
  in a backoff loop for at least three minutes. A device that had not yet
  exchanged with the hub connected to the restarted hub in about 20 s, and
  restarting only the join process reconnected it in about 25 s while the
  restarted hub stayed healthy. Root cause (T075): the device node's control
  connection to the coordination plane never re-polls after the plane
  restarts inside the hub process, and the node's cached peer endpoints stop
  matching the restarted hub. Fixed in the transport layer of that stack
  ([ADR 0006](adr/0006-shared-device-transport.md)): the owner discards and
  rebuilds its node when a dial fails while the coordination plane answers.
  `TestHubRestartReconnect` (two stop/restart cycles with an established
  join, 16-record fixture) recovers in 30.7–31.2 s per cycle, the
  post-fix workload-4 run recovers in 36.2 s with the full fixture, and the
  regression reproduced as "never within 2 minutes" before the fix. The
  whole mechanism — the shared node and its coordination plane — left the
  tree with ADR 0011; the Tailcat address transport covers the same
  restart case by re-pinging the relay and replacing its client, and
  `TestHubRestartReconnect` still guards it. Separately,
  the restarted hub intermittently died with `panic: ipnlocal: watchdog
  timeout` in tailscale.com v1.104.4 (1 of 3 manual restarts during T070);
  not reproduced across 10 further stop/restart cycles after the fix —
  that panic sat in the deleted coordination stack and cannot recur on the
  address transport.

### Query latency at one million events

`BenchmarkQuery` seeded from the T069 query fixture under
`OHYA_BENCH_FIXTURE=query` (seed 7, the canonical fixture: 969,004 events,
4,149 sources, 746.4 MiB of records); `TestQueryFixturePercentiles` reports
the percentiles the benchmark mean cannot (150 samples per pattern after 10
warmup, none timed out):

```sh
OHYA_BENCH_FIXTURE=query go test -tags sqlite_fts5 -run TestQueryFixturePercentiles \
    -bench BenchmarkQuery -benchtime 20x -benchmem -v ./internal/memory
```

| Pattern | p50 | p95 | p99 | max | ns/op (bench mean, 20x) |
|---|---|---|---|---|---|
| FTS selective term, ranked, LIMIT 10 | 2 ms | 2 ms | 2 ms | 2 ms | 2.16 ms |
| FTS wide term, ranked, LIMIT 10 | 190 ms | 193 ms | 193 ms | 201 ms | 192.3 ms |
| Session token totals (all 1,901 sessions) | 8 ms | 10 ms | 13 ms | 20 ms | 8.80 ms |
| Recent sessions (indexed, LIMIT 20) | < 1 ms | < 1 ms | < 1 ms | < 1 ms | 78 µs |
| One session's event range (LIMIT 500) | 1 ms | 1 ms | 1 ms | 2 ms | 0.61 ms |
| Annotation paging (NOT EXISTS, LIMIT 100) | < 1 ms | < 1 ms | 1 ms | 1 ms | 130 µs |

Seeding the fixture hub (generation plus 4,149 source ingests) dominates the
run at roughly five minutes; queries themselves answer in seconds of wall
time. The wide BM25 match is the only pattern above the proposed 100 ms p95
budget, and it is the honest number for this fixture: the compact fixture
divides every record's text by eight, so the wide term matches about one
eighth of the corpus. A real-corpus hub at one million full-size events
carries roughly eight times the postings and would land near 1.5 s per wide
match — the same 0.5–1 ms per 1,000 matching events scaling already recorded
for the smaller hubs. Selective search, listings, aggregation and paging stay
at milliseconds and are flat in volume.

### Guardrail verdicts against the proposed thresholds

The perf plan's Phase 0 thresholds were hypotheses to validate; the matrix
results:

| Proposed threshold | Measured | Verdict |
|---|---|---|
| Freshness p95 < 2 s, steady local tailnet | 1.945–1.999 s (W1, 2×1,000 samples) | Pass, ~50 ms margin; the 2 s upload interval consumes the budget |
| Time-to-memory < 10 min for a 3 GB corpus | 24.6–447 s for 137 MiB (W4, 3 runs) → 9–165 min extrapolated | Pass on a quiet disk, fails under disk contention |
| Query p95 < 100 ms at one million events | 193 ms wide / ≤ 10 ms everything else | Fails for the wide BM25 term; every other pattern passes |
| Hub idle RSS < 150 MB | 65–66 MiB (every workload) | Pass |

Missed targets carry direct Phase 1 evidence: freshness is bounded by the
2 s upload pass interval (the plan's "polling and discovery" candidate), and
wide-query latency is bounded by BM25 postings volume (the plan's "FTS5
merge policy" and "settled queries" candidates). Selecting an optimization
stays a separate decision on this recorded baseline; the hub-restart
recovery regression above was a correctness fault and is fixed (T075). That
decision is recorded next.

## Budgets, thresholds, and the Phase 1 selection

Decided 2026-11-15 (T072) per the performance plan's Phase 0 steps 6 and 7,
on the T070 and T071 baselines above. This section is the standing decision
record: which acceptance thresholds hold, which budgets any change must
respect, which optimization Phase 1 may test, and where performance checks
run (`make check`; the optional GitHub workflow runs the same target).

### Threshold verdicts

The plan proposed four thresholds as hypotheses to validate or replace
against measured data:

| Proposed threshold | Verdict | Decision |
|---|---|---|
| Freshness lag p95 < 2 s, steady, local tailnet | Kept, with a companion | Measured 1.945–1.999 s (W1, two 1,000-sample runs). The margin, 1–55 ms, sits within the 2.8% spread between the two runs: the target is met because the distribution sits just under the 2 s upload interval, not with room to spare. Companion target added: p99 < 2.5 s (measured 2.058–2.070 s, about 17% margin). Both hold at the shipped 2 s interval. |
| Time-to-memory < 10 min for a 3 GB corpus | Replaced | An unconditional wall ceiling either fails on today's code under tenant disk load or sits above the worst observed load and catches nothing. Replacement: wall < 10 min per 3 GiB on a quiet disk (measured 24.6 s for 137 MiB, 9.2 min extrapolated) and, unconditionally, CPU < 8 min per 3 GiB for hub plus device (measured 4.4–5.8 min). |
| Query p95 < 100 ms at one million events | Replaced | Failed for the wide BM25 term: 193 ms on the 969,004-event fixture, about 1.5 s projected for full-size records. Every other pattern measured at or below 13 ms p99. Replacement: p95 ≤ 100 ms for selective search, listings, aggregation, and paging; p95 ≤ 250 ms for a wide ranked match on the compact one-million fixture. The 5 s sql-tool deadline stays the absolute bound, and larger hubs are budgeted by the scaling rate below. |
| Hub idle RSS < 150 MB | Kept | Measured 65–66 MiB in every workload (2.3x margin). |

Wide-match scaling: about 1.6 ms p95 per 1,000 matching events. The
fixture's wide term matches about one eighth of 969,004 events (about
121,000 rows) at 193 ms p95. Budget a larger corpus as this rate times the
expected match count.

The 2 s upload interval consumes the freshness budget: steady p50 is about
half the interval and p95 is the interval itself. The write path behind it
has an order of magnitude of headroom — a pass that ingests one turn costs
about 0.13 s, one live commit 5–33 ms, and the hub spent 2.31 s of CPU over
a 200 s window. Decision: if freshness ever needs margin, change the
interval, not the target. The mission is near-real-time memory; a relaxed
target would certify latency the stack does not need to deliver. Nothing
changes yet: steady freshness passes, the interval is a shipped default,
and a default change is a product decision, not a Phase 1 code experiment.

### Budgets and allowed variation

A change accepted in Phase 2 must hold every budget, and a delta counts
only beyond the allowed variation. Variation is the observed spread between
same-configuration runs on the reference machine. Fsync-bound wall times
are excluded: they swing up to 18x with tenant load and never decide an
optimization without a same-disk-state comparison.

Peak memory:

| Budget | Ceiling | Measured basis | Allowed variation |
|---|---|---|---|
| Hub idle RSS | 150 MiB | 65–66 MiB, every workload | ±10% |
| Hub peak RSS, any matrix workload | 192 MiB | 152–156 MiB (W3); 89–93 MiB import; 133–140 MiB backlog | ±15% (observed run spread within 3%) |
| Uploader peak RSS | 128 MiB | 59–95 MiB across workloads | ±15% |

Disk growth:

| Budget | Ceiling | Measured basis | Allowed variation |
|---|---|---|---|
| Hub database size | ≤ 2.5x source-record bytes | 2.02–2.42x from 137 MiB to 1.3 GiB imports | ±5% on the same corpus; the multiplier moves with the record-size mix across corpora |
| Peak WAL, sustained mixed read and write | ≤ 64 MiB | 27–32 MiB (W2, W3); import-only 4–14 MiB | ±50% (checkpoint completion races reader snapshots) |

A `VACUUM INTO` backup needs about the same space again, temporarily.

Loaded query (workload 3 shape: three devices uploading about 2 MB/s
aggregate while the six-pattern search workload runs):

| Budget | Ceiling | Measured | Allowed variation |
|---|---|---|---|
| Timeouts against the 5 s deadline | 0 | 0 in 181 and 184 queries | none; any timeout is a failure |
| FTS selective p95 | ≤ 10 ms | 4 ms | ±25% |
| FTS wide p95 (168k events) | ≤ 160 ms | 110–111 ms | ±25% |
| Session token totals p95 | ≤ 60 ms | 38 ms | ±25% |
| Recent sessions p95 | ≤ 10 ms | 3 ms | ±25% |
| Session range p95 | ≤ 15 ms | 7 ms | ±25% |
| Annotation paging p95 | ≤ 5 ms | 2 ms | ±25% |

### Phase 1 selection: none

No Phase 1 candidate is selected. After the verdicts above, no measured
workload misses its target or budget, and the plan's rule is to select a
candidate only when its measured cost dominates a workload that misses.
The two failures behind the replaced thresholds, and why no candidate meets
the plan's evidence trigger:

- Wide BM25 above the proposed 100 ms. The cost is BM25 scoring over the
  matching postings at a flat per-match rate; it is not index
  fragmentation, not a costly filter, and not response encoding. Triggers
  measured false: FTS5 merge policy requires index maintenance to dominate
  writes, and maintenance is 14–36% of import wall against 65–86%
  durable-sync wait; settled queries require a measured costly filter, and
  every loaded pattern outside wide FTS answered at or below 38 ms p95;
  query encoding requires encoding to dominate a bounded response, and
  marker round trips run 1.4 ms p50. The re-scoped budget absorbs the cost,
  and the 5 s deadline bounds the worst case.
- Time-to-memory under disk contention. Durable-commit fsync wait dominates
  at 65–86%, and it is the shipped durability choice, not an accident. The
  code-addressable slice is small: one register commit per source (19.1 s
  at 439 sources) and device-side checkpoint durability, about two fsyncs
  per acknowledged source (75.5 s, 19% of the 10x wall). Amortizing both
  recovers roughly a quarter of a wall that misses by 9–16x, and hub batch
  commits are per source by wire contract, so a lone device's batches
  cannot merge without a protocol change. On a quiet disk the workload
  already passes. Batch sizing therefore has no miss it can close.
- Steady freshness passes. Its dominant cost is the 2 s interval, a
  configuration default; the decision above owns that tradeoff.
- Group commit has no population: the uploader waits for its own
  acknowledgment before the next batch, and workload 3 measured at most
  three concurrent devices.
- Transport compression requires transfer time to dominate a measured
  path. On the direct path it does not — freshness is interval-bound and
  import is fsync-bound — and the relay leg is unmeasured (blocked backlog
  task T065).

Backlog task T073 therefore closes empty per its own contract. The first
candidates on fresh evidence, strongest measured trigger first: batch
sizing, if the thin quiet-disk time-to-memory margin (8%) erodes — the
register and checkpoint amortization above is
already measured; the upload interval, if a freshness target is missed or
tightened; an FTS5 merge comparison, if the wide-match budget is tightened.
Each needs a new miss and a fresh measurement, per the plan's Phase 2.

### Freshness test placement

- The smoke stays separate from statistical comparison. `TestFreshnessSmoke`
  with its default 100 samples is the smoke: pass or fail, with no latency
  threshold asserted, because shared runners swing fsync-bound numbers
  several-fold and a 100-sample run is a stack check, not percentile
  evidence (the measurement contract above).
- The smoke runs in `make check` on local Linux and in the optional
  GitHub Linux check. The suite runs without `-short`.
  Re-measured at this revision (2026-11-15, reference machine, raw log
  under `perf/t072/`): 50.4 s, lag p50 1.125 s, p95 2.062 s, p99 2.094 s,
  229 poll queries with 0 errors, hub idle RSS 65 MiB. The smoke's p95
  reads above 2 s because a 100-sample phase draw moves p95 by more than
  the 1,000-sample margin — one more reason it asserts no threshold.
- The order-of-magnitude guards stay in `make check`
  (`TestIngestPerformanceFloor`, `TestRetrievalPerformanceCeiling`). The
  ingest guard's ceiling carries an explicit contention allowance (decided
  in T078; see "Regression guards") so parallel package load and
  shared-disk tenants do not flake it; serializing the package in CI was
  considered and rejected there.
- Run the 1,000-sample matrix on the local reference machine. It takes
  about an hour. Use the same hardware for both commits when comparing
  benchmark results.
- One placement hardening lands with this decision: the child-process suite
  in `cmd/ohya` measured 229.1 s for the whole package on the reference
  machine, while `go test`'s default per-binary timeout is 10 minutes. A
  shared runner at 2–4x reference speed reaches that ceiling while the
  stack's first dials cost 20–25 s each, so the check target now passes an
  explicit `-timeout 20m` to `go test`.

## Phase 2 acceptance: nothing to accept or discard

Decided 2026-11-15 (T074) per the performance plan's Phase 2. T072 selected
no Phase 1 candidate, and T073 closed empty per its own contract: no
optimization was implemented, so there is no change to accept or discard.
This section records that verdict and the evidence behind it.

The rejected experiments are the selection record above ("Phase 1
selection: none"): every candidate's measured trigger read false, and no
workload misses its re-scoped target or budget. Between the T070 baseline
tree and this verdict, production code changed only in the T075
hub-restart transport fix — a correctness
fault the first matrix exposed — plus test harness and documentation
changes. T073 added no migration (the schema stays at 006) and touched no
synchronization or authorization model, so the TLA+ specifications are
unchanged and needed no new TLC run. Phase 2 step 1 still ran, as a
confirmation that the budgets set from the T070 numbers describe the
shipped tree: the matrix repeated on the same reference machine, the same
deterministic fixtures, the same knobs and protocol, fresh seeds
(2001–2006), same direct local-tailnet path.

### Repeated matrix, 2026-11-15, integrated HEAD

Raw logs under `perf/t074/` (gitignored); copies in the task artifact
directory. Two runs per workload, as in T070. Every run passed with 1,000
of 1,000 markers visible, zero poll errors, zero query timeouts, and zero
outstanding marker records at drain.

Workload 1, steady appends:

| Metric | T070 (seeds 1001/1002) | T074 (seeds 2001/2002) |
|---|---|---|
| Freshness lag p50 | 1.079 / 1.061 s | 1.105 / 1.041 s |
| Freshness lag p95 | 1.945 / 1.999 s | 2.014 / 1.971 s |
| Freshness lag p99 | 2.058 / 2.070 s | 2.111 / 2.041 s |
| Marker query p50 / p95 / max | 1.38–1.39 / 1.76–1.79 / ≤ 2.94 ms | 1.39–1.44 / 1.80–1.86 / ≤ 3.02 ms |
| Hub idle RSS | 65 MiB | 65–66 MiB |
| Hub peak RSS / CPU | 70–72 MiB / 2.31 s | 71–72 MiB / 2.32–2.35 s |
| Uploader peak RSS | 59 MiB | 59 MiB |
| Peak WAL | 3 MiB | 3–4 MiB |

The p95 pair straddles the 2 s line exactly as T070's pair did (1.945 and
1.999 then, 2.014 and 1.971 now): the distribution sits at the 2 s upload
interval, and a 1,000-sample draw moves p95 by more than the distance to
the target. The companion p99 < 2.5 s holds in every run (2.041–2.111 s).

Workload 2, live appends during a 1.5 MB/s backlog on a second source:

| Metric | T070 (seeds 1003/1004) | T074 (seeds 2003/2004) |
|---|---|---|
| Freshness lag p50 | 1.830 / 1.868 s | 2.032 / 1.865 s |
| Freshness lag p95 | 3.827 / 3.785 s | 4.060 / 3.864 s |
| Freshness lag p99 | 4.401 / 4.174 s | 4.627 / 4.439 s |
| Backlog acknowledged / outstanding at drain | 293.4–294.2 / 5.1–6.0 MB | 294.6–295.7 / 5.9–7.7 MB |
| Hub events at drain | 1.042–1.044 M | 1.046–1.050 M |
| Hub peak RSS / CPU | 133–140 MiB / 87.5–88.4 s | 138 MiB / 89.2–89.7 s |
| Uploader peak RSS | 90–95 MiB | 91–92 MiB |
| Database / peak WAL | 910 MiB / 30–32 MiB | 911–920 MiB / 33 and 48 MiB |

Workload 3, three devices uploading while the fixed search workload runs:

| Metric | T070 (seeds 1005/1006) | T074 (seeds 2005/2006) |
|---|---|---|
| Freshness lag p50 | 1.204 / 1.216 s | 1.233 / 1.257 s |
| Freshness lag p99 | 2.516 / 2.673 s | 2.688 / 2.709 s |
| Marker query p95 / max | 14.6–15.4 / 171–191 ms | 14.8–15.1 / 189–194 ms |
| Extra devices outstanding at drain | 0 / 0 | 0 / 20.7 MB (one device still draining) |
| Loaded FTS selective p95 | 4 ms | 3–4 ms |
| Loaded FTS wide p95 (max) | 110–111 ms (116–130) | 104 / 114 ms (119 / 126) |
| Loaded token totals p95 | 38 ms | 37 / 40 ms |
| Loaded recent / range / annotation p95 | 3 / 7 / 2 ms | 3 / 7–8 / 2 ms |
| Loaded query errors / timeouts | 0 / 0 | 0 / 0 (n = 181, 183) |
| Hub peak RSS / CPU | 152–156 MiB / ~72 s | 148–154 MiB / 69.5–72.6 s |
| Uploader peaks (join / join2 / join3) | 61–63 / 80–81 / 76–79 MiB | 62 / 78–80 / 78–79 MiB |
| Database / peak WAL | 1312 MiB / 27 MiB | 1262 and 1312 MiB / 61 and 65 MiB |

Workload 4, initial import, replay, restart (fresh hub and device, import
fixture):

| Metric | T070 (3 runs) | T074 (2 runs) |
|---|---|---|
| Time-to-memory | 24.6–447 s | 40.6 / 50.7 s |
| Import rate | 0.31–5.57 MiB/s | 3.37 / 2.70 MiB/s |
| Hub peak RSS / CPU | 89–93 MiB / 10.1–12.2 s | 91–92 MiB / 10.1 s |
| Uploader peak RSS / CPU | 73–76 MiB / 1.6–3.3 s | 74 MiB / 1.6 s |
| Hub CPU plus device CPU | 11.7–15.5 s | 11.7 s (both runs) |
| Database after import | 275–277 MiB | 275 / 277 MiB (2.0x input) |
| Peak WAL | 11–14 MiB | 11–12 MiB |
| Device restart, recovery to visibility | 6.6–20.1 s | 6.9 / 9.1 s |
| Hub restart, recovery to visibility | no recovery ≤ 3 m (pre-fix) | 36.2 s (both runs) |
| Final event count | 40,020–40,021, idempotent | 40,022, idempotent |

The hub-restart rows match the post-T075 state: both runs recovered in
36.2 s against the pre-fix "never within three minutes". The W4 wall times
landed mid-band of the recorded fsync swing, so the quiet-disk budget does
not apply to them; the unconditional CPU budget holds at about 4.4 minutes
per 3 GiB extrapolated (11.7 s per 137.0 MiB), against the 8-minute
ceiling.

### Budget check at the integrated HEAD

| Budget (T072) | T074 measured | Verdict |
|---|---|---|
| Freshness p95 < 2 s, steady | 1.971 / 2.014 s | At the line, within the recorded 2.8% run spread; p99 < 2.5 s holds everywhere |
| Hub idle RSS ≤ 150 MiB | 65–66 MiB | Pass |
| Hub peak RSS ≤ 192 MiB | 138–154 MiB | Pass |
| Uploader peak RSS ≤ 128 MiB | 59–92 MiB | Pass |
| Database ≤ 2.5x source bytes | 2.0x (W4), 2.4x (W3) | Pass |
| Peak WAL ≤ 64 MiB, mixed read and write | 33–65 MiB | One run read 65 MiB — 1.6% over the ceiling, inside the ±50% allowed variation |
| Loaded FTS wide p95 ≤ 160 ms | 104 / 114 ms | Pass |
| All other loaded patterns | at or under 40 ms p95 | Pass |
| Loaded timeouts | 0 in 364 queries | Pass |
| Import CPU < 8 min per 3 GiB (hub + device) | ~4.4 min extrapolated | Pass |

One observation to keep with the budgets: the mixed-read/write WAL
high-water mark read 33–65 MiB across this campaign against the 27–32 MiB
T070 basis. Three of four runs sit below the 64 MiB ceiling and the fourth
exceeded it by 1 MiB. The high-water mark moves with the race between
auto-checkpoints and reader snapshots, so the T070 basis reads as a low
draw, not a regression. Plan WAL headroom for tens of MiB; nothing here
changes the ceiling or the planning guidance.

### Relay caveat

Every number in this document, including the repetition above, was
measured on the direct local-tailnet path. Direct-path results do not
establish relay performance (performance plan, Phase 2). After backlog
task T065 provides the two-host relay environment, repeat all four matrix
workloads on the relay path: steady freshness (the p95 < 2 s target has no
relay measurement behind it), the backlog drain, multi-device upload with
loaded queries, and initial-import time-to-memory. ADR 0002 measured the
forced-relay leg at 1.8–2.1x direct latency at kilobyte payloads and about
4x at 1 MiB, so the freshness and time-to-memory budgets may need a
relay-specific restatement on that evidence.

### No successor candidate

No measured target is unmet, so Phase 2 selects no new candidate. The
reopening triggers recorded above stand: batch sizing if the thin
quiet-disk time-to-memory margin erodes, the upload interval if a
freshness target is missed or tightened, an FTS5 merge comparison if the
wide-match budget is tightened. Each needs a fresh miss, a fresh
measurement, and a new task per the plan — optimization chains inside one
task are out of scope by contract.

## Ingestion

Benchmarks: `internal/events` (`make bench`), end-to-end run of
`bin/ohya ingest --once` over 461 files (200 main sessions plus subagent
transcripts, 138.7 MiB, 43,626 events).

The `internal/events` benchmarks use corpora of `OHYA_BENCH_MIB` MiB
(default 32). Sessions are about 2 MiB (the verified real mean is 2.3 MB per
main session). Claude Code and Codex sessions have a mean of two
quarter-size subagent files; Pi has one file per session. The benchmarks
batch like `cmd/ohya`: 8 MiB reads, one transaction per batch, and
`store.SourceState` before each parse past offset 0. A record larger than
the batch bound extends the read.

- `BenchmarkIngestCorpus` measures a first import. Each iteration opens a
  fresh database, so the rate includes `store.Open` and its migrations.
- `BenchmarkIngestCorpusCodex`, `BenchmarkIngestCorpusPi`, and
  `BenchmarkIngestCorpusMix` measure the same first import over Codex
  rollouts, Pi sessions, and the mixed-agent T069 fixture shape, so every
  agent format has a full write-path benchmark (T071).
- `BenchmarkParseCorpus`, `BenchmarkParseCorpusCodex`, and
  `BenchmarkParseCorpusPi` measure the parser alone. The gap to
  `BenchmarkIngestCorpus` is the cost of the write path.
- `BenchmarkIngestReplay` measures a fully repeated batch below the
  committed cursor. This is the cost of a retry after a lost
  acknowledgment and of the uploader's cursor probe.
- `BenchmarkIngestAppend` measures eight records (about one turn) appended
  above a committed prefix of 1,024 records from a 16 MiB session file.
  When the file runs out of append windows, the benchmark opens a fresh
  database with only the committed prefix, so it can serve any `b.N`.

| Path | Result | Notes |
|---|---|---|
| First import, full path | 4–8 MB/s sustained | Store-level benchmark; single-run spread across disk states, 4.42 MB/s at 128 MiB, up to 19 MB/s with a hot page cache |
| First import, end to end | 56 s wall, 12 s CPU, 138.7 MiB | 2.5 MB/s wall on the contended reference disk; CPU is 21% of wall — the path waits on fsync |
| Parser alone (no database) | Claude Code 127–132 MB/s, Codex 173–178 MB/s, Pi 156–159 MB/s | Stable across runs; CPU-bound; `BenchmarkParseCorpus*` over per-agent corpora from one text distribution |
| Idempotent replay validation | 1.0–1.2 GB/s | A fully repeated 2 MiB batch costs about 2 ms: retry after a lost acknowledgment is cheap |
| One live append (8 records, one commit) | 5–33 ms | fsync at FULL synchronous dominates; spread measured across runs |
| No-op polling pass, 461 sources | 0.02 s | Discovery, stat and fingerprint checks per poll |
| Pass that ingests one 2-record turn | 0.13 s | Near-real-time within the default 2 s poll interval plus about 0.1 s of commit |

CPU profile of the ingest benchmark (5 runs, `perf/ingest-cpu.prof`): 67% of
CPU samples sit inside `runtime.cgocall` — SQLite executing inserts and
commits in C — and 8–15% in `encoding/json` decoding; `store.Ingest`
accumulates 64% cumulative. CPU samples cover only about a quarter of wall
time: the process waits on fsync, not on Go code. No ohya-level Go function
is hot, so no Go-side optimization is justified; the levers are durability
settings and batch size, which are deliberate design choices, not accidents.

Extrapolation: a history the size of the verified real corpus (about 2 GB)
imports in 4–13 minutes wall (about 2 minutes CPU) on comparable hardware.
Ingestion work is linear in bytes: the per-byte rate is flat from 4 MiB to
128 MiB corpora within measurement noise.

## Purge and concurrent ingestion

Measured on 2026-11-27 on an eight-vCPU Linux virtual machine. A disposable
1.40 GiB database held 600,000 synthetic events across 1,200 sources. Each
trial used a fresh copy, one competing local ingest, and a loopback uploader
receiving 100 records per second during purge.

| Events purged | Purge duration | Local ingest success | Upload caught up after commit |
| ---: | ---: | ---: | ---: |
| 50,000 | 2.77 s | 2.85 s | 0.99 s |
| 200,000 | 8.09 s | 8.07 s | 4.15 s |
| 400,000 | 23.30 s | 23.14 s | 16.20 s |

Migration 011 indexes non-null `events.duplicate_of`. Before it, a
50,000-event trial was still running after 89 seconds. SQLite scanned the
events table to check the foreign key on event deletion. The index also
supports the purge update that detaches duplicate references.

At the normal 60-second request timeout, each uploader stayed connected
and acknowledged every pending byte. The local ingest needed three busy
retries in the 400,000-event run. When two large trials shared the disk,
the repeat with the default timeout took 66.01 s and caught up 44.05 s
after commit. Budget for a write pause during large purges. These timings
depend on disk speed, database size, and event mix.

## Idle ingestion cost

Measured 2026-11-16 (plan 004 S2): an ingest daemon holding a fully
acknowledged corpus still read ~13 MB/s on the production hub (about 5,250
sources, notes-archive-2026-12-16.md) — one 4 KiB fingerprint window and one `RegisterSource`
transaction per source per pass, nearly all served from the page cache. The
cost was CPU, not disk.

Change: the watcher skips the fingerprint read while a source's platform
identity, size, and modification time match the previous poll, and the
ingestor calls `RegisterSource` only for sources it has not registered at
that path in this process (new, replaced, or moved sources, and every
source once after a restart).

Measurement: `genfixture` corpus of 600 sessions at 128 KiB plus subagents
(1,482 files, 122 MiB, 42,276 events) on the reference machine, imported
once, then `ohya ingest` at the shipped 2 s interval. `/proc/<pid>/io` was
sampled over one 60 s steady-state window that starts after the first pass.
Raw samples under `perf/t101/` (gitignored).

| Metric | Before | After |
|---|---|---|
| `rchar` per 60 s window | 176,038,235 B (2.9 MB/s) | 330 B |
| Read syscalls per window | 43,008 | 30 |
| Storage `read_bytes` per window | 0 | 0 |

The before figure is one fingerprint window per source per pass: 1,482 ×
4 KiB is about 5.9 MB per pass, and the 60 s window holds just under 30
aligned passes (sources with stopped tails verify windows shorter than
4 KiB), which is the measured 176 MB. The after figure is measurement
noise. A process restart still re-verifies one fingerprint window per
source and re-registers each source once — the first pass after a restart
costs what one pass always cost. Detection of replacement, truncation, and
in-place rewrites that move the modification time is unchanged (the
existing watcher tests pin it); an in-place rewrite that restores the exact
size and modification time stays invisible until a restart, the edge
already recorded in notes-archive-2026-12-16.md.

## Ingestion stage attribution

Measured 2026-11-15 (T071) per the performance plan's Phase 0 steps 3 to 5:
profile `BenchmarkIngestCorpus` and its per-agent siblings at the current
fixture scale (1x = the 32 MiB benchmark default) and at ten times that scale,
attribute elapsed time to stages, and verify how much of it is durable-commit
wait. All raw evidence is under `perf/t071/` (gitignored): benchmark outputs
`bench-*.txt`, CPU profiles `cpu-*.prof` plus `test-bin`, stage logs
`stage-*.txt`, per-call sync traces `strace-1x.txt` and `strace-10x.txt` with
the summarizer `strace-report.py`, CLI runs `cli-*.txt`, and the driver scripts
`run-bench.sh`, `run-stages.sh`, `run-cli.sh`. Same reference machine and
shared-disk caveat as every fsync-bound number above.

### Method

Three instruments, each answering what the previous one cannot:

- **Benchmarks with CPU profiles.** `BenchmarkIngestCorpus`,
  `...Codex`, `...Pi`, and `...Mix` at `OHYA_BENCH_MIB=32` and `=320`,
  `-benchtime 1x`, one CPU profile per invocation. The profile covers the
  whole test process, so fixture generation (5–15% of samples) is separated
  by function attribution, not by the timer.
- **Stage harness.** `TestIngestStageAttribution`
  (`internal/events/ingest_stage_test.go`, scaled by `OHYA_STAGE_MIB`) replays
  the exact benchmark loop with wall timers around each stage: `store.Open`
  (migrations included), `RegisterSource`, `SourceState` reads, `Parse`, and
  `store.Ingest` (writer wait, commit included). It also samples WAL size
  every 50 ms and runs three controlled diagnostics on throwaway databases,
  each verified by reading the pragma or catalog back:
  `sync-off` (`PRAGMA synchronous=OFF` — removes durability syncs),
  `fts-off` (drops `events_fts_insert` — removes all FTS index maintenance),
  and `no-checkpoint` (`PRAGMA wal_autocheckpoint=0` — removes checkpoint
  work from the commit path). Every database still opens through
  `store.Open`, which verifies WAL and `synchronous=FULL`; a diagnostic
  then changes its pragma or drops its trigger on the throwaway copy only,
  so production durability settings are untouched. The harness runs in
  every test run, at 4 MiB by default. At every scale it asserts that
  each run consumes the whole corpus, stores each parsed event, and keeps
  its stage timers inside its wall time, and that each diagnostic reads
  back its setting and does the work of the baseline. `make ingest-stages`
  runs it at 32 MiB (`STAGE_MIB`), the scale of the 1x columns below,
  where two rates also have floors: parse at 10 MiB/s and the `sync-off`
  import at 2 MiB/s.
- **Platform tracing.** `strace -f -y -T -e trace=fsync,fdatasync,...` around
  `ohya ingest --once` over the T069 import fixture at 1x (137.0 MiB,
  191 files, 40,020 events) and 10x (1,344.2 MiB, 1,852 files, 391,931
  events): every sync call with its duration and target file.

Stages the plan names that this benchmark cannot contain: **transport** (the
corpus is in memory; the device-to-hub leg belongs to the T070 freshness
matrix) and **polling wait** (`--once` and the benchmark run no poller; the
daemon interval is a fixed sleep measured by T070). **Discovery** is measured
separately below through the CLI's no-op pass.

### Elapsed time and rate at 1x and 10x

`-benchtime 1x`, so ns/op is one full first import. Two samples exist for
three of the 10x rows (a filter quirk ran the set twice — see notes-archive-2026-12-16.md);
the spread is the disk, not the code.

| Benchmark | 1x elapsed | 1x rate | 10x elapsed | 10x rate |
|---|---|---|---|---|
| `BenchmarkIngestCorpus` (claude-code) | 6.79 s | 4.2 MB/s | 48.1 s | 6.3 MB/s |
| `BenchmarkIngestCorpusCodex` | 6.74 / 6.29 s | 5.7 / 6.1 MB/s | 67.1 / 63.4 s | 5.7 / 6.1 MB/s |
| `BenchmarkIngestCorpusPi` | 6.42 / 4.59 s | 5.3 / 7.4 MB/s | 48.3 / 91.3 s | 7.0 / 3.7 MB/s |
| `BenchmarkIngestCorpusMix` | 6.79 / 5.29 s | 5.2 / 6.7 MB/s | 57.4 / 82.6 s | 5.8 / 4.0 MB/s |

The rate band is the same at 32 MiB and 320 MiB (3.7–7.4 MB/s): ingestion is
linear in bytes at these scales; no term grows superlinearly. CPU stays a
minority of wall everywhere — 18–31% of elapsed in every profiled run — so
most elapsed time is off-CPU wait, quantified next.

CPU profiles (`perf/t071/cpu-*.prof`, share of all process samples): at 1x
6.83 s CPU over 29.3 s wall (23%), at 10x 67.3 s over 232.6 s (29%) for the
four-benchmark invocations; per-agent 10x invocations show the same shape
(codex 26%, pi 18%, mix 19%). `store.Ingest` accumulates 60–64% of samples,
`events.Parse` 14–15% (`encoding/json` decode 11–13% inside it), and
`runtime.cgocall` (SQLite executing SQL in C) is 55–65% flat. This extends
the earlier 32 MiB finding to 320 MiB and to every agent format: no ohya Go
function is hot at either scale.

### Stage attribution

Staged harness (`perf/t071/stage-*.txt`). Baseline rows are wall seconds for
the whole import after `store.Open`; repeat spread at 1x was 3.84–4.23 s
(claude, 3 runs) and 4.46–5.32 s (mix, 2 runs). MiB/s figures use actual
corpus bytes (the `OHYA_STAGE_MIB` knob is nominal).

| Stage | claude 1x | codex 1x | pi 1x | mix 1x | claude 10x | mix 10x |
|---|---|---|---|---|---|---|
| Corpus (bytes / files / commits) | 27.3 / 24 / 48 | 36.3 / 34 / 68 | 32.3 / 16 / 32 | 34.0 / 49 / 98 | 288.0 / 251 / 502 | 316.7 / 439 / 878 |
| open+migrate | 0.17–0.22 s | 0.27 s | 0.26 s | 0.20–0.22 s | 0.27 s | 0.79 s |
| register (one commit per source) | 0.63–0.71 s | 1.05 s | 0.79 s | 0.99–1.31 s | 7.70 s | 19.09 s |
| SourceState reads | < 0.01 s | < 0.01 s | < 0.01 s | < 0.01 s | < 0.01 s | < 0.01 s |
| parse | 0.24–0.26 s (106–114 MiB/s) | 0.26 s (142) | 0.23 s (140) | 0.24–0.28 s (121–139) | 2.58 s (112) | 2.56 s (124) |
| ingest writer (commit inside) | 2.97–3.27 s | 3.51 s | 3.31 s | 3.22–3.77 s | 37.14 s | 70.57 s |
| baseline wall total | 3.84–4.23 s | 4.81 s | 4.33 s | 4.46–5.32 s | 47.42 s | 92.23 s |
| diagnostic `sync-off` wall | 1.18 s | 1.11 s | 1.18 s | 1.22 s | 13.36 s | 12.69 s |
| **durable-sync wait** | **2.66–3.05 s (65–72%)** | **3.70 s (77%)** | **3.15 s (73%)** | **3.24–4.10 s (73–77%)** | **34.06 s (72%)** | **79.54 s (86%)** |
| diagnostic `fts-off` wall (FTS share) | 2.72 s (1.1–1.5 s) | 3.40 s (1.4 s) | 3.31 s (1.0 s) | 4.14 s (0.3–1.2 s) | 76.48 s (n/a, see below) | 79.59 s (12.6 s) |
| diagnostic `no-checkpoint` wall (checkpoint share) | 3.13 s (0.7–1.1 s) | 3.82 s (1.0 s) | 2.86 s (1.5 s) | 4.23 s (0.2–1.1 s) | 57.96 s (n/a) | 83.07 s (9.2 s) |
| WAL peak (default / no-checkpoint) | 9.1 / 78.5 MiB | — / — | — / — | 7.1 / 86.6 MiB | 25.6 / 941.1 MiB | 12.6 / 863.2 MiB |
| database after close | 65.6 MiB | — | — | 67.9 MiB | 685.4 MiB | 630.1 MiB |

Reading of the decomposition (coherent runs; the claude 10x diagnostic triple
sat in a tenant-load swing where `fts-off` ran slower than baseline, so its
deltas are void — the mix 10x triple in the same campaign stayed coherent and
carries the 10x decomposition):

- **Durable-commit wait dominates.** With the shipped configuration (single
  writer, WAL, `synchronous=FULL`), removing durability syncs collapses the
  import to 1.1–1.2 s at 1x and 12.7–13.4 s at 10x: 65–86% of baseline wall
  is sync wait. Splitting it, commit-only wait (no-checkpoint minus sync-off)
  is 1.7–3.0 s at 1x and 70.4 s at 10x-mix; checkpoint work is 0.7–1.5 s at
  1x and 9.2 s at 10x-mix. Everything that is not durability — parse, insert,
  session aggregation, cursor updates — costs 1.1–1.2 s per 27–36 MiB at 1x
  and about 12.7 s per 317 MiB at 10x, and scales linearly.
- **Register commits are visible as their own stage.** One registration is
  one transaction with one durable commit; at 439 sources it costs 19.1 s
  (43 ms per fsync) against 0.04 s with syncs off. A first import pays one
  register commit per file before its batch commits.
- **Parsing is a stable, minor stage.** 106–147 MiB/s in every run and every
  agent, matching the parser benchmarks; about 6% of baseline wall.
- **State reads are free.** The `SourceState` lookup before each parse past
  offset 0 never exceeded 10 ms per import at either scale.

### FTS5 index maintenance, isolated experimentally

Dropping the `events_fts_insert` trigger in a throwaway database (verified:
zero trigger rows) removes all FTS maintenance from the write path:

| Run | baseline wall | fts-off wall | FTS share of wall | DB size baseline / fts-off |
|---|---|---|---|---|
| claude 1x | 3.84–4.23 s | 2.72 s | 1.1–1.5 s (29–36%) | 65.6 / 60.0 MiB (index 8.5%) |
| codex 1x | 4.81 s | 3.40 s | 1.4 s (29%) | — |
| pi 1x | 4.33 s | 3.31 s | 1.0 s (24%) | — |
| mix 1x | 4.46–5.32 s | 4.14 s | 0.3–1.2 s (7–22%) | 67.9 / 63.1 MiB (index 7.1%) |
| mix 10x | 92.23 s | 79.59 s | 12.6 s (14%) | 630.1 / 588.8 MiB (index 6.6%) |

The share includes the sync volume the trigger induces, not just CPU: with
the trigger gone, each commit writes fewer WAL pages, so the fsync per commit
shortens. The FTS5 index itself is 6.6–8.5% of database size. This is a
diagnostic attribution, not an optimization proposal: the write path indexes
on insert so search works at all times (the agentsview drop-and-rebuild
import trick is recorded in notes-archive-2026-12-16.md as a bulk-import idea only).

### Checkpoint activity

Auto-checkpoint (default 1000 pages) bounds the WAL to 6.8–25.6 MiB during
import; disabling it (`no-checkpoint`) lets the WAL grow to 78.5–86.6 MiB at
1x and 863–941 MiB at 10x — 2.7–3.3x corpus size, matching the database
multiplier — while removing 0.7–1.5 s (1x) and 9.2 s (10x-mix) of wall.
Checkpoint cost is real but second-order next to commit syncs.

### Synchronization syscalls, counted and timed

`strace` on the end-to-end CLI import (per-call durations in
`perf/t071/strace-*.txt`, summarized by target file). One commit does NOT
equal one fsync:

| Target | 1x calls | 1x total | p50 / p95 | 10x calls | 10x total | p50 / p95 |
|---|---|---|---|---|---|---|
| `hub.db-wal` (commit + checkpoint WAL syncs) | 541 | 11.75 s | 19.7 / 52.2 ms | 5,154 | 125.8 s | 20.0 / 63.9 ms |
| `hub.db` (checkpoint main-db syncs) | 77 | 5.13 s | 65.8 / 103.6 ms | 731 | 59.3 s | 70.7 / 162.6 ms |
| state files (durablefile temp + directory) | 372 | 6.82 s | 18.9 / 30.6 ms | 3,504 | 75.5 s | 20.4 / 39.6 ms |
| total | 995 | 23.79 s | | 9,394 | 260.8 s | |

Expected commits: 382 at 1x (191 register + 191 batch; every fixture file is
one batch) and 3,704 at 10x. Measured WAL syncs are 541 and 5,154 — about 1.4
per commit — because each auto-checkpoint adds roughly two WAL syncs plus one
main-db sync: 3,704 + 2×731 = 5,166 predicted against 5,154 measured at 10x.
The state-file syncs are `internal/durablefile`: every acknowledged source
rewrites `sources/<agent>.json` through temp-file, fsync, rename, and a
directory fsync — about two syncs per acknowledged file, 75.5 s (19% of
wall) at 10x. Device-side cursor durability is therefore a first-cost
component of end-to-end import, distinct from hub commit wait.

End-to-end CLI walls for the same runs: 1x 56.5 s (8.7 s CPU, RSS 64 MiB,
database 277.9 MiB = 2.03x input); 10x 393.3 s (99.2 s CPU, RSS 72 MiB,
database 2,720.6 MiB = 2.02x input). A second, fully-indexed pass over the
same trees (all cursors at end) costs **0.02 s at 191 files and 0.09 s at
1,852 files** — discovery, stat, fingerprint, and state reads together are
noise next to any commit.

### Instrumentation overhead and unresolved attribution

- Stage timers add four `time.Now` calls per batch (about 100 per run at 1x)
  plus a 50 ms WAL sampler: structurally microseconds. The staged baseline
  walls (3.84–4.23 s) and benchmark walls (4.6–6.8 s) for the same corpus
  differ by more than the timers can explain; that gap is disk-state
  variance between runs, bounded above by the repeat spread. `strace` added
  4% wall at 1x and inflated CPU (user+sys 8.7 s to 19.7 s) at equal counts;
  the 10x straced wall (648 s) also absorbed a contended window, so its
  wall — not its counts or durations — is the inflated number. CPU profiling
  did not move the rate band outside disk noise.
- Not resolvable without new code: the split of writer wait into begin,
  per-statement insert, session-delta update, cursor update, and COMMIT
  inside one transaction (the SQLite driver exposes no commit or trace
  callback); statement-level attribution inside the C library (CPU samples
  land in `runtime.cgocall`); and FTS trigger CPU versus its induced sync
  volume inside a single run (only the combined effect is measured).
- The `register` stage and the state-file syncs are attributed above, but
  the two register commits per source (register plus first batch) share one
  fsync each; the harness counts them as separate commits because they are
  separate transactions.

## Queries

Benchmarks: `internal/mcpserver` over the seeded hub, plus one probe through
the real `ohya mcp` stdio tool (JSON-RPC round trip included) against the
335 MiB end-to-end hub with 43,626 events. The limits of the `sql` tool
at the measurement applied: 5 s deadline, 500 rows, 256 KiB output. The
default of `ohya mcp` is 44 KiB since commit `fd61ec4` (`--max-bytes`
overrides it); the benchmark uses the engine default of
`internal/memory`, which stays 256 KiB.

| Query pattern | 32 MiB hub | 128 MiB hub | 335 MiB hub, real stdio |
|---|---|---|---|
| FTS selective term (rare word, ranked, LIMIT 10) | 0.11 ms | 0.16 ms | 0.6 ms |
| FTS wide term (common word, ranked, LIMIT 10) | 4.9 ms | 20.9 ms | 25.3 ms |
| Session token totals (GROUP BY over all sessions) | 0.27 ms | 1.1 ms | 4.1 ms |
| Recent sessions (indexed ORDER BY, LIMIT 20) | 0.05 ms | 0.06 ms | 0.7 ms |
| One session's event range (LIMIT 500) | 1.5 ms | 1.2 ms | — |
| Annotation paging (NOT EXISTS, LIMIT 100) | 0.10 ms | 0.10 ms | — |

Every measured pattern answers at least two orders of magnitude inside the
5 s deadline. Selective search, indexed listings and paging are flat in
corpus volume. Wide full-text matches scale with the number of matching
postings — about 0.5–1 ms per 1,000 matching events at this scale — so a
10x larger hub keeps wide matches in the hundreds of milliseconds.

### Recall query deadline (T104, plan 003 R2)

One pattern broke that table in production: `events` joined to `sessions`
filtered on `cwd` with `ORDER BY e.time_ms DESC LIMIT 5` — the "newest
events of this project" recall. On 2026-11-15 23:32 local, one such call
timed out at 5,027 ms and a near-identical sibling took 3,991 ms (verified
in the hub transcripts through `ohya usage` evidence shapes; the call
timestamp falls inside the recovery-copy iowait storm recorded for
2026-11-16 in notes-archive-2026-12-16.md, which saturated this disk for 8.5 hours).

`EXPLAIN QUERY PLAN` (engine, bundled SQLite 3.54.1) shows why the shape is
deadline-fragile even though the plan is indexed:

```text
SCAN s
SEARCH e USING INDEX events_session_time (session_id=?)
USE TEMP B-TREE FOR ORDER BY
```

The join streams every matching `events` row into the sort before the
LIMIT applies — one table row read per project event. Warm, that is cheap
(about 16 ns per row); cold, it is one page read per row. The recipe
selects the newest IDs in a subquery first, which sorts on the covering
index without touching `events` rows, then fetches only the rows it
returns:

```sql
SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.cwd = '/home/agent/project'
  ORDER BY ev.time_ms DESC LIMIT 5)
ORDER BY e.time_ms DESC;
```

```text
SEARCH ev USING COVERING INDEX events_session_time (session_id=?)
SEARCH e USING INTEGER PRIMARY KEY (rowid=?)
```

The recipe is published in the `sql` tool description and in DB.md
("Project recall example"); `TestProjectEventsRecipePlan` pins the
covering-index plan and `TestProjectEventsRecipeEquivalence` pins that it
returns the same rows as the plain join.

Measured with the T092 usage records (per-call `total_ms` from the engine's
usage sink; the report path was verified end to end: 5 recipe calls through
`ohya mcp` stdio appear in `ohya usage` with p50/p95 latency). Fixture:
compact three-agent mix, scale 2.8, seed 7 (`perf/recallduration`), 3.88 M
events in 16,638 sessions, 6.7 GiB — above the live hub anchor (2.69 M
events, 7,276 sessions, 16.3 GB); largest cwd group 493,571 events, about
30x the incident cwd's 8,914. One cold run (page cache evicted with
`posix_fadvise`, order-sensitive) plus 40 warm runs per shape, engine
deadline 5 s:

| Shape (largest cwd, 493,571 matching events) | cold | p50 | p95 | timeouts |
|---|---|---|---|---|
| Plain join over `events` | 2,374 ms | 8.0 ms | 8.6 ms | 0 |
| Plain join over `events_settled` | 298 ms | 8.2 ms | 8.7 ms | 0 |
| Recipe (covering subquery) | 100 ms | 3.6 ms | 4.0 ms | 0 |
| Time-bounded join (7-day cutoff) | 243 ms | 5.2 ms | 6.0 ms | 0 |

The median cwd group (483,076 events) lands within the same bands. Cold on
the live hub itself, read-only through the engine at the incident cwd
(8,914 matching events): plain join 1,080 ms first run against 218 ms for
the recipe — a query that eats a fifth of the deadline on an idle disk
crosses it under the documented storm.

Rejected alternative — a new index `events(time_ms DESC, id)`, measured on
the fixture (`perf/recallduration -mode index`): build 82 s, +70.5 MiB
(about 1.6% of database size; roughly 260 MiB extrapolated to the live
hub). The planner flips to `SCAN e USING INDEX events_time_id` plus a
sessions lookup per row: an active project answers in 75 ms cold, but a
cwd whose events are old or absent scans the whole index backward — a
no-match cwd timed out at 5,004 ms on 20 of 20 runs. The index trades the
fetch-every-matching-row failure for a scan-every-newer-row failure and
costs storage on every hub; the recipe dominates both cases with the
existing index, so no schema change was made. A view cannot fix the shape:
views take no parameters and flatten into the same plan.

Follow-up evidence rides on the plan 002 baseline (T099): once the live
hub runs a build with the usage recorder (T113), `ohya usage` can confirm
on real calls that the recipe adoption removes the timeout tail.

## Database size

The end-to-end hub holds 138.7 MiB of source records as 351.6 MB (2.42x
input). The multiplier is structural: every record stores its original JSON
verbatim, the normalized searchable text, compact metadata, and the FTS5
index over that text. Plan about 2.5x the transcript volume for the hub
database, plus the same again temporarily for a `VACUUM INTO` backup.

During sustained import the write-ahead log stays bounded by SQLite's
automatic checkpoint: about 4–6 MiB observed, cycling as checkpoints keep
up. A clean process stop checkpoints and removes the WAL.

## Release binary size

Measured 2026-11-16 (T123) on the reference machine, linux/amd64, Go
1.27.3, with the `scripts/package.sh` build flags
(`CGO_ENABLED=1 go build -tags sqlite_fts5 -trimpath -buildvcs=true
-ldflags "-X github.com/nibzard/ohya/internal/buildinfo.ReleaseVersion=…"`
— the injected symbol moved from `main.releaseVersion` to
`internal/buildinfo` on 2026-11-20, which changes no bytes of the binary),
stripping nothing:

| Build | Bytes | MiB |
|---|---|---|
| With the embedded Headscale stack (before T123) | 72,148,584 | 68.8 |
| Tailcat address transport only (after T123) | 49,350,600 | 47.1 |

Removing `internal/control`, the tsnet adapter, and `cmd/tailcat-spike`
(ADR 0011, "What is removed") cut 22,797,984 bytes, 31.6%. The remaining
transport code — `tailscale.com` plus `github.com/tailscale/tailcat` —
still dominates the binary over ohya's own code.

## Memory

The import streams bounded batches, so memory does not grow with corpus
size: peak resident set size of the full 138.7 MiB end-to-end import was
27.7 MB (about 28 MB including the SQLite page cache). The in-process bound
is one 8 MiB batch plus at most one record at the 1 MiB record limit
(32 MiB since commit `25a832d`).
Benchmark allocations through parse plus commit run about 7.3 bytes of
garbage per input byte. Query memory per call is bounded by the row and
byte limits (500 rows; 256 KiB at the measurement, 44 KiB by default on
`ohya mcp` since commit `fd61ec4`); observed allocations per call are
9–320 KB depending on row width.

## Regression guards

Two tests fail `make check` on order-of-magnitude regressions; their
ceilings sit far above the measured times so machine-speed drift does not
flake them:

- `TestIngestPerformanceFloor` (`internal/events`): a 24 MiB import through
  the full path must finish inside 120 s. Quiet-disk runs measure 1.3-3 s.
  The ceiling carries a contention allowance, widened from 30 s in T078
  (2026-11-15) after one failure at 31.2 s during a full parallel
  `go test ./...` on the shared reference machine while the sibling
  packages (store, hubsync, mcpserver, registry) ran their SQLite suites;
  the same test passed in 1.24 s with the package alone. The 120 s value
  is anchored on the measured import-rate swing above: at the worst
  observed tenant rate (0.31 MiB/s) the 24 MiB corpus takes about 77 s,
  and 120 s covers that with margin. Serializing the package in CI
  (`-p 1` or a separate job) was rejected: it slows every check run, and
  it cannot prevent the same failure when the contention comes from other
  tenants of the shared reference disk rather than sibling test packages.
  The widened ceiling still catches the regressions the guard exists for:
  per-record durability (6,794 events at about 43 ms per fsync is about
  290 s) and any superlinear write path land far above it. If a loaded run
  ever exceeds the ceiling, raise it with that evidence, as with any other
  allowed variation.
- `TestRetrievalPerformanceCeiling` (`internal/memory`): wide FTS search,
  token totals and annotation paging over a seeded hub must each answer
  inside 2 s (measured under 10 ms; the engine's 5 s deadline is the hard
  bound agents experience).

## Tracking across commits

A single `make bench` run cannot be compared by eye: the fsync-bound
numbers swing several-fold between runs (see above), so any regression
smaller than that spread is invisible. Cross-commit comparison is routine
instead:

```sh
git checkout main && make bench-save          # baseline, COUNT=10 runs per benchmark
git checkout mybranch && make bench-save      # candidate
make bench-diff BASE=perf/bench-<main>.txt NEW=perf/bench-<branch>.txt
```

- `make bench-save` repeats every benchmark `COUNT` times and writes the
  raw run to `OUT`, which defaults to `perf/bench-<commit>.txt`. The
  default of 10 leaves margin over benchstat's minimums (6 samples for a
  confidence interval, 4 to test a difference). Generated output stays
  under `perf/` (gitignored), like profiles.
- `make bench-diff` prints the benchstat table: per-benchmark medians,
  the delta between the two runs, and whether that delta is statistically
  distinguishable from run-to-run noise. Install benchstat as a pinned
  tool, not a project dependency:

  ```sh
  go install golang.org/x/perf/cmd/benchstat@v0.0.0-20261009192801-be2c69fb417e
  ```

Run both measurements in the same local development environment.
Use the same hardware, filesystem, and benchmark settings. Shared disk
contention moves the filesystem-bound ingestion rows substantially.
Keep the raw files with any reported comparison.

## Live-hub trend

Recurring tracking of the production hub (v0.2.0 instrumentation),
separate from the matrix baselines above: those measure fixed workloads
on controlled fixtures; this section measures what the deployed hub
does each day. The first rows below were captured on 2026-11-17.

Mechanics:

- `perf/livehub -mode capture` reads every instance's `history.jsonl`
  and `usage.jsonl` under the state directory's `observe/` tree and
  appends new records to per-UTC-day `<state>/perf/captures-YYYY-MM-DD.jsonl`
  files. A cron entry on
  the hub VM runs capture and then report every 15 minutes; that cadence
  beats both retention windows (24 h of history samples, eight retained
  terminated instances per role).
- `perf/livehub -mode report` aggregates the daily logs per UTC day:
  histogram-delta p50/p95 for ingest pass duration, SQLite transaction
  duration, and instrumentation publish duration (all bucket estimates,
  as in `ohya metrics`), plus exact per-call percentiles for sql tool
  latency from usage records. It writes the standing report to
  `<state>/perf/report.md`; `-docs <path>` refreshes the rows below
  inside a checkout. Daily capture files older than 35 UTC days are
  removed without rewriting retained days (a legacy monolithic
  `captures.jsonl` is split into daily files once and removed); the
  committed rows are the permanent record.

Comparison rules, each with its source:

- sql timeouts: the round-8 loaded-query budget allows zero timeouts
  against the 5 s deadline; any timeout is a regression.
- sql p95: screened against the 250 ms round-8 wide-match budget. Live
  calls are an agent-driven mix, not the fixed matrix patterns, so this
  is a screening threshold, not a matrix verdict.
- Peak WAL: the 64 MiB round-8 ceiling with its 50% allowed variation.
  The matrix basis is sustained mixed read and write at 168 k to 1 M
  events; the live hub held 2.7 M events in a 16 GiB database under
  continuous ingest on 2026-11-17, so treat an exceedance as a signal
  to check checkpoint behavior, not as a matrix failure.
- RSS by role: the round-8 ceilings (serve 192 MiB, join 128 MiB). The
  ingest daemon has no round-8 budget because the matrix has no ingest
  role; its value is context.
- Ingest pass duration and SQLite transaction duration have no round-8
  budget. Context band from T070/T071: a no-op pass costs 0.02 s at 461
  sources, a one-turn pass 0.13 s, a live commit 5–33 ms, a register
  commit about 43 ms. Regression rule: a day whose p95 exceeds twice
  the deployment's recorded daily minimum for that metric is stated as
  a regression.
- The hub `serve` process predates v0.2.0 and publishes no observe
  data. Until the operator restarts it onto an instrumented build
  (backlog T126), hub-side metrics are absent and each day states that
  gap.

<!-- livehub:rows:begin -->

| Date | Coverage | Ingest pass p50/p95 ms (n) | SQLite txn p50/p95 ms (n) | Publish p50/p95 ms (n) | sql p50/p95 ms (n; timeouts) | Peak WAL MiB | Max RSS MiB (role) | Verdict |
|---|---|---|---|---|---|---|---|---|
| 2026-11-17 | ingest 1, mcp 11, 646 samples | 76.5 / 121 (n 14330) | 8.05 / 46.7 (n 1636) | 0.30 / 0.48 (n 4018) | 302 / 993 (n 9; 0) | 160.5 | ingest 99.6, mcp 38.4 | regression |

- 2026-11-17: watch: sql p95 993 ms above the 250 ms round-8 wide-match screening budget (agent-driven mix, not the fixed matrix patterns; n 9)
- 2026-11-17: regression: peak WAL 160.5 MiB beyond the 64 MiB ceiling plus the 50% allowed variation (T070/T074 spread 27-65 MiB)
- 2026-11-17: note: no serve instance published history this day; hub-side metrics absent until the hub process runs an instrumented build

<!-- livehub:rows:end -->

## Instrumentation overhead baseline (T097, plan 001 milestone 6)

Measured 2026-11-19 on the reference machine above, Go 1.27.3, against
the budgets in plans/001-runtime-observability.md ("Cost and retention
budgets"). The instrumentation under test is everything the observability
milestones put on the hot paths: the recorder (T090/T091), the snapshot
publisher and history sampler (T093), the structured logs (T096), and —
added by plans/002 on the same paths — one usage record per `sql` and
`annotate` call (T092).

### Method

Three paired vehicles, each running the identical workload with
observation on and off. All raw samples are published; nothing below is
a cherry-picked run. Raw outputs live under `perf/t097/` (gitignored).

1. In-process benchmarks with the real recorder injected:
   `OHYA_BENCH_OBSERVE=off|metrics|on go test -tags sqlite_fts5 -run '^$'
   -bench . -benchmem -count 6 ./internal/events ./internal/memory`. The `on`
   side opens the benchmark hub with `store.WithObserver(recorder)` and
   the query engine with `Observer` and `Usage` set — exactly what
   `ohya serve` and `ohya mcp` run. The `metrics` side sets the observer
   only (no usage writer), which separates the plan 001 recorder cost
   from the plan 002 usage record. The `off` side is the historical
   benchmark. benchstat compares the raw files.
2. End-to-end daemon pairs: `go run ./perf/observeoverhead` runs the
   built binary as continuous `ohya ingest` daemons over a 24 MiB fixgen
   corpus (seed 7) plus two stop fixtures — a malformed complete record
   and a record over the 1 MiB limit — six paired repetitions, the on/off
   order alternating between repetitions so disk-state drift hits both
   sides. Each side imports to completion, idles 75 s (past several
   snapshot intervals and at least one history sample), answers 20
   `status --json` and 20 `ohya version` invocations against the live
   daemon, and stops on SIGTERM. It records import wall, steady RSS
   (1 s /proc sampling), process write bytes, telemetry tree size, and
   the final event count.
3. Live stack pairs: `TestFreshnessSmoke` (serve, join, and remote mcp
   children on the local Tailcat path) with `OHYA_FRESH_OBSERVE=off`
   versus the default `on`, five pairs at one seed per pair, plus three
   pairs under contention (1.5 MiB/s backlog on a second source plus a
   fixed-query session). Every child in a run carries the same mode.

Timing methodology: all wall clocks are monotonic `time.Since`; the
daemon pairs interleave sides inside one window; the benchmark pairing
runs whole files per side (see the caveat on the 4 MiB row below).

### Budget verdicts

| Budget (plans/001) | Measurement | Verdict |
|---|---|---|
| Median wall-time/throughput overhead <=3% | Daemon import wall, median over 6 interleaved pairs: +0.0% (four pairs identical at 10 ms resolution; both nonzero deltas are off-side disk spikes). Bench sec/op for ingest rows is fsync-bound and cannot resolve it (below) | pass |
| Allocation increase <=5% | Ingest benchmarks: allocs/op geomean +0.03%, B/op +0.11% (n=6). Query path: see the attribution below — the plan 002 usage record exceeds 5% on microbenchmarks with tiny baselines | pass on ingest; documented exception on queries |
| Steady added RSS <=16 MiB per daemon | Median on-minus-off over 6 daemon pairs: +0.2 MiB (range −0.6 to +1.2 MiB); live-stack serve/join peaks identical at 42/38 MiB in every pair | pass |
| No disk I/O per successful Event or query from instrumentation | Recorder is in-memory (code and tests); daemon idle writes 36 KiB per 75 s on versus 0 off — the 10 s snapshot cadence, nothing per event. The plan 002 usage record writes one queued row per query (below) | pass for plan 001 families; plan 002 addition quantified |
| `status --json` cached read p95 <=100 ms (startup excluded) | CLI end-to-end p95 across on-runs 8.6 ms (range 6.0–8.6), including process startup; the `ohya version` baseline in the same windows is 4.9–7.8 ms, so the cached read itself is single-digit milliseconds | pass |
| Retained telemetry ceiling 24 MiB logs + 16 MiB history + 256 KiB snapshot | 8 KiB across 3 files per instance after a full run; the caps are enforced by rotation and truncation tests (see below) | pass |
| A diagnostics failure cannot block a domain operation | Producer calls never block and write failures are counted, not propagated (tests below) | pass (structural) |

### In-process benchmark deltas (benchstat, n=6 per side)

Ingestion (`internal/events`): allocations are the decisive, noise-free
signal — allocs/op +0.02% to +0.06% and B/op +0.0% to +0.11% on every
corpus benchmark (claude-code, codex, pi, mix; the full table is in
`perf/t097/benchstat.txt`). The recorder adds nothing measurable to the
write path because it emits per batch, per pass, and per transaction,
not per record. Wall time on these rows is fsync-bound: the 4 MiB
claude-code row diverged +587% between the two whole-file runs, and an
interleaved re-probe (alternating single counts, `perf/t097/interleave-4mib.log`)
gave per-pair deltas of −13% to +70% with a median of +4% — the same
side swings ±30% against itself between adjacent runs, so the row
resolves disk state, not instrumentation. The interleaved daemon pairs
above carry the ingest wall verdict.

Queries (`internal/mcpserver`, the `sql` tool engine), three-way:

| Pattern | sec/op off | +metrics | +metrics+usage | allocs/op off | +metrics | +metrics+usage |
|---|---|---|---|---|---|---|
| FTS-selective | 110.5µ | +9.3% | +12.1% | 236 | +48 | +62 |
| FTS-wide | 4.750m | ~ | ~ | 236 | +48 | +62 |
| session-token-totals | 271.7µ | +3.9% | ~ | 349 | +19 | +29 |
| recent-sessions | 55.07µ | +2.4% | +18.8% | 358 | +16 | +25 |
| session-event-range | 1.480m | ~ | +6.2% | 6,859 | +20 | +32 |
| annotation-paging | 98.59µ | +2.2% | +9.5% | 666 | +18 | +28 |

(`~` means benchstat found no statistically distinguishable difference;
percentages are vs the off side; B/op tracks allocs — FTS rows +1.9 KiB
at metrics-only, +3.9 KiB with usage.)

Attribution and decision, per the plan's rule that a crossed threshold
is investigated, not silently raised:

- The plan 001 recorder alone (metrics column) costs about +10 µs and
  +1.9 KiB per query. On realistic result shapes (session-event-range,
  1,480 µs and 6,859 allocs before instrumentation) that is +0.3% to
  +0.5% — inside every budget. It exceeds 5%/20% only on the two FTS
  microbenchmarks, whose uninstrumented baseline is 236 allocs and
  8.6 KiB: a fixed per-call cost is percent-large against a near-empty
  query.
- The plan 002 usage record adds the rest (about +14 allocs, +2 KiB,
  and the usage writer's background JSON encode). It fires once per
  `sql`/`annotate` call through a 256-deep async queue with no fsync —
  accepted deliberately when plans/002 and ADR 0010 scoped per-call
  usage recording; the absolute cost is four orders of magnitude inside
  the 5 s query deadline.
- Decision: keep both as delivered. The percentage budgets hold on the
  workloads they were written for (daemon-scale import, append,
  freshness — all above); the microbenchmark percentages are an artifact
  of tiny baselines, and cutting them would mean removing the per-call
  usage record or the traced authorizer that feeds it, both of which are
  the feature. Reopen only if a real workload shows query overhead
  mattering: the levers are sampling the usage record or a cheaper
  trace, and the three-way knob (`OHYA_BENCH_OBSERVE=metrics`) exists to
  re-measure the split after any such change.
- Update, 2026-11-24: the engine now builds the trace for each `sql` call,
  also when it has no observer, no event sink, and no usage sink. The
  error of a query that exceeds its deadline names its cause, and the cause
  comes from the trace (`queryError` in internal/mcpserver/query.go). On
  the same fixed workload, an engine without those sinks now measures 12 to
  44 more allocations and at most 2.1 KiB more per query than the "off"
  column (300 iterations per benchmark). The time differences were within
  noise. The other columns of the table were not measured again. They
  built the trace before, and the trace gained one set of table names.
- A regression guard pins the hot-path allocation contract:
  `TestRecorderHotPathAllocations` (internal/observe) fails if a
  pass-shaped Add/Observe/Set call set allocates more than 6 times
  (measured: 4 — two per labeled call from label rendering; unlabeled
  calls allocate nothing).

### End-to-end daemon pairs (perf/observeoverhead, 6 reps)

All samples (full file `perf/t097/daemon-pairs.md`):

| rep | on: import s / RSS MiB / idle writes | off: import s / RSS MiB / idle writes | wall Δ% | RSS Δ MiB |
|---|---|---|---|---|
| 1 | 1.61 / 44.2 / 36 KiB | 1.61 / 43.0 / 0 | +0.1 | +1.2 |
| 2 | 1.61 / 44.1 / 36 KiB | 2.01 / 43.5 / 0 | −20.0 | +0.5 |
| 3 | 1.61 / 44.3 / 36 KiB | 1.61 / 44.1 / 0 | +0.1 | +0.2 |
| 4 | 1.61 / 44.0 / 36 KiB | 1.61 / 44.3 / 0 | +0.0 | −0.3 |
| 5 | 2.62 / 42.5 / 36 KiB | 4.22 / 43.0 / 0 | −38.0 | −0.6 |
| 6 | 1.61 / 43.4 / 36 KiB | 1.61 / 42.9 / 0 | +0.0 | +0.5 |

Both sides reached exactly 6,797 events in every repetition (the two
stop fixtures hold three ingestible records; the rest of their lines
must never appear, and never did). Idle CPU 0.05–0.07 s per 75 s window
on both sides. `status --json` exited 0 or 3 (3 is the degraded-verdict
code: these daemons legitimately contain stopped sources) at 6.0–8.6 ms
p95 CLI end-to-end. The on side retained 8 KiB of telemetry in 3 files
and wrote 36 KiB per 75 s idle — snapshot cadence only. The on side's
`events.jsonl` holds the `source_stopped` entries (two per fixture:
first detection plus the confirming pass; quiet afterwards, matching
the skip-reread rule), proving failure-path telemetry fires without
changing the stops themselves.

### Live stack pairs (TestFreshnessSmoke, local direct path)

Steady configuration (5 pairs, same seed per pair, 100 appends each;
every run: 0 errors, 0 timeouts, 100/100 visible):

| seed | on: lag p50/p95 | off: lag p50/p95 | on: serve/join peak RSS | off: serve/join peak RSS |
|---|---|---|---|---|
| 4101 | 1.069 s / 2.027 s | 1.100 s / 2.036 s | 42 / 38 MiB | 42 / 38 MiB |
| 4102 | 1.077 s / 2.049 s | 1.172 s / 2.098 s | 42 / 38 MiB | 42 / 38 MiB |
| 4103 | 1.222 s / 2.156 s | 1.168 s / 2.084 s | 42 / 38 MiB | 42 / 37 MiB |
| 4104 | 1.043 s / 2.021 s | 1.079 s / 2.047 s | 42 / 38 MiB | 42 / 38 MiB |
| 4105 | 1.109 s / 1.975 s | 1.061 s / 2.039 s | 43 / 38 MiB | 42 / 38 MiB |

Medians: p50 1.077 s on versus 1.079 s off; p95 2.027 s on versus
2.047 s off — the same distribution, sitting just under the 2 s upload
interval exactly as the T070 matrix recorded without instrumentation.

Contention configuration (3 pairs; 1.5 MiB/s second-source backlog plus
a fixed-query session):

| seed | on: lag p50/p95 | off: lag p50/p95 | note |
|---|---|---|---|
| 4201 | 1.469 s / 2.889 s | 1.473 s / 2.893 s | identical |
| 4202 | 1.516 s / 2.925 s | 1.711 s / 3.940 s | on side faster |
| 4203 | 6.541 s / 12.528 s | 1.743 s / 3.565 s | on side slower — see attribution |

The seed-4203 pair is the one crossed threshold, investigated rather
than discarded: the on run ended with 14.9 MiB of backlog outstanding
against 6.9 MiB in its off twin (written 37.8 versus 39.2 MiB), so its
uploader spent the window draining rather than idle. Its loaded queries
were faster than the off twin's (FTS-wide p95 49 ms versus 73 ms) and
it had zero errors and zero timeouts — the hub was not slower; the
workload simply progressed differently. Backlog-drain luck, not
telemetry, owns that row; a fresh pair would need to control drain
state to claim otherwise, which is a workload-harness question, not an
instrumentation one.

### Scenario coverage (plan milestone 6 verification list)

| Scenario | Vehicle | Result |
|---|---|---|
| Synthetic live append | Freshness pairs above | On/off distributions identical (medians 1.077 s vs 1.079 s p50) |
| Bulk import | Daemon pairs + ingest benchmarks | Median wall +0.0%; allocs +0.03% |
| Selective/wide query | Three-way query benchmarks | Deltas and decision above |
| Offline replay (duplicate batches) | `BenchmarkIngestReplay` pair | allocs +0.06%, B/op +0.00%; wall −8.5% (fsync noise; replay inserts nothing) |
| Hub restart | `TestHubRestartReconnect` (make check; children default observation on) | Exercised with telemetry on; recovery behavior unchanged (36.2 s in T074, same test) — no paired cost claim, the scenario is event-driven |
| Contention | Contention pairs above | No consistent delta; the seed-4203 attribution above |
| Parse stop | Daemon stop fixture (malformed record) | Identical stop offsets and event counts on/off; `source_stopped` log entries on the on side only, as designed |
| Oversized record | Daemon stop fixture (record over `--max-record-bytes`) | Same |

Structural guarantees behind the numbers, each pinned by an existing
test: producers never block and drops are counted
(`TestLogWriterDropsWhenQueueIsFull`); write failures are recorded and
survived (`TestPublisherRecordsOwnGaugesAndSurvivesWriteFailures`,
`TestUsageWriterCountsWriteFailures`); the stderr fallback is bounded
and rate limited (`TestLogWriterStderrFallbackIsBoundedAndRateLimited`);
the snapshot truncates at 256 KiB keeping counters
(`TestPublisherSnapshotBoundTruncatesDetailsAndKeepsCounters`); history
prunes at 16 MiB and 24 h
(`TestPublisherHistoryAppendsPerIntervalAndPrunesByBytes`); logs rotate
at 8 MiB plus two files (`TestLogWriterRotatesAtBoundAndKeepsBoundedFiles`).

### Gaps

- Relay path: every live-stack pair ran on the direct local path (same
  host, local DERP relay). Repeating the pairs over a forced-relay or
  cross-host path stays open — the same explicit gap the T070/T074
  matrix carries. The knobs (`OHYA_FRESH_OBSERVE`, `--observe off`)
  make that a run away whenever a second host exists.
- macOS: unmeasured (no darwin machine available to this task). The
  harness and knobs are platform-neutral; the recorder hot path has no
  platform-specific code.
- The `ohya mcp` stdio process is short-lived and was not paired
  end-to-end; its per-query cost is the engine benchmark above plus one
  process start, and `status` reads cover the cached-data path it
  publishes.
- The plan's optional follow-ons are deliberately not delivered and stay
  independently reviewable: `ohya diagnose --storage` (page and dbstat
  analysis) and bounded launch-time profiling (`--cpu-profile`). The
  basic overhead passed, which is the precondition the plan set for
  starting them.

## Compressed backfill (T146)

ADR 0014 shipped negotiated zstd batch compression for the device-to-hub
upload path, starting at encoder level 3, and deferred three questions to
measurement: what the compression actually buys on the wire, which encoder
level to keep, and whether a shared dictionary is worth its logistics. This
section answers them, measured 2026-11-20 on the reference machine above,
Go 1.27.3, `github.com/klauspost/compress` v1.20.0. Raw outputs live under
`perf/t146/` (gitignored). The baseline to beat is the measured first join
of the MacBook: 4.46 GB of raw records over a relay-only path at
3.1–3.3 Mbit/s, about three hours (notes-archive-2026-12-16.md, Tailcat spike, 2026-11-16).

### Method

Four vehicles, all on deterministic corpora or read-only real data:

1. **Codec benchmarks** (`make bench`, new rows in `internal/hubsync`):
   `BenchmarkBatchWritePlain`, `BenchmarkBatchEncode/speed=*`, and
   `BenchmarkBatchDecode` run the real frame writer and the real production
   encoder options (CRC on, cap-limited decode) over every file of the
   import mix fixture as one batch per file — exactly the batch shape the
   uploader sends, because a batch is one source's pending bytes capped at
   64 MiB and fixture files are file-sized. They are part of
   `make bench-save`, so benchstat tracks them across commits like the
   other rows.
2. **Real-record ratios** (`go run -tags sqlite_fts5 ./perf/uploadbench
   -mode dict -db ~/.ohya/hub.db`): reads a systematic sample of sessions
   (every Nth by id, 1.08 GB of raw records across the three agents) from
   the deployed hub read-only, rebuilds the wire record section of each
   session (the 12-byte offset/length framing plus JSON the `zbatch`
   payload carries), and measures ratios, encode and decode speed per
   encoder level, and a dictionary trained with `zstd --train` on the
   disjoint half of the files. The dictionary never leaves the machine.
3. **Local tailnet drain** (`OHYA_BENCH_UPLOAD=1 go test -tags sqlite_fts5
   ./cmd/ohya -run TestUploadBackfillBench`): the real child-process
   stack — `ohya serve` with a local DERP relay and a joined `ohya join`,
   direct transport path — drains the import mix fixture (137.0 MiB,
   191 files, 40,020 events)
   twice, once compressed and once with `OHYA_UPLOAD_COMPRESSION=off`
   forcing plain frames against the same capable hub. Each side gets a
   fresh hub database and device state; the same corpus feeds both. Wall
   time runs from join start to the last event landing; device and hub CPU
   come from `/proc/<pid>/stat` of the two children; wire and payload bytes
   come from the `upload_wire_bytes` and `upload_payload_bytes` counters in
   the join process's final observe snapshot. `OHYA_BENCH_UPLOAD_SCALE`
   (a float fraction of the observed corpus, default the 1/32 import
   fixture) grows the corpus.
4. **Relay-shaped drain** (`go run -tags sqlite_fts5 ./perf/uploadbench
   -mode relay -root <import fixture>`): the same uploader and hubsync
   endpoint in process, with the three agent connections sharing one
   shaped uplink — a token bucket at 3.1 Mbit/s plus 65 ms one-way delay
   per write (130 ms RTT, the middle of the measured relay range). This
   models the relay bottleneck without a second host: over the real relay
   the sync protocol sees exactly such a rate-limited connection, while
   the hub commit path (4–20 MiB/s even under contention) keeps up with
   the shaped link the same way the real hub did.

### Ratios on real record distributions

| Source | claude-code | codex | pi | Byte-weighted |
|---|---|---|---|---|
| Import mix fixture, drain (`upload_wire_bytes`/`upload_payload_bytes`) | — | — | — | 5.96x |
| Import mix fixture, per-file sections at level 3 | 4.38x | 7.51x | 3.76x | 5.98x |
| Real hub records, systematic session sample at level 3 | 5.83x | 4.25x | 4.08x | 4.91x |

The fixture overstates the real ratio: its skewed synthetic word
distribution and repeated JSON envelopes (Codex especially) compress better
than real transcripts. The real-record number is the one to plan with:
**about 4.9x** on the deployed hub's record mix. It sits consistently
between the plan 004 S3 offline anchors (1 MiB blocks 3.3–3.8x, whole
sessions 5.8x): a wire batch is a whole file, so it lands between the two,
weighted by file size. One caveat cuts both ways: the real sample compresses
per SESSION, and a Codex thread spans several rollout files, so the sample
sees a little cross-file redundancy that per-file wire batches cannot.

### Drain throughput

Local tailnet path (direct, child processes; import fixture, 137.0 MiB
payload; `OHYA_UPLOAD_COMPRESSION=off` for the plain side):

| Side | Wall | Payload rate | Wire bytes | Device CPU s/GiB | Hub CPU s/GiB |
|---|---|---|---|---|---|
| Compressed | 27.6 s | 4.96 MiB/s | 24.1 MB (5.96x) | 10.3 | 65.9 |
| Plain | 75.8 s | 1.81 MiB/s | 144.1 MB (1.003x) | 14.6 | 75.1 |

Two facts fall out. First, on this host the plain drain is bounded by the
transport itself (about 1.9 MB/s through the tailcat stack), not by the
hub, so compression lifts the local first join 2.7x as well — the
compressed drain runs at the hub's fsync-bound commit rate instead, which
is the same 4–20 MiB/s band the ingestion measurements report. Second,
compression makes **both ends cheaper in CPU**: the device spends 10.3
versus 14.6 s/GiB and the hub 65.9 versus 75.1, because zstd encode and
decode cost less than pushing six times the bytes through transport
encryption, SQLite parsing, and the write path.

The same A/B at 8x volume (`OHYA_BENCH_UPLOAD_SCALE=0.25`: 1,049 MiB of
records, 1,475 files, 312,945 events) reproduces every figure —
compressed 4m02s at 4.44 MiB/s (5.93x wire, 10.5 and 67.4 s CPU per GiB),
plain 11m01s at 1.62 MiB/s (19.4 and 77.1) — so the fixture numbers above
are not small-corpus artifacts, and the compressed advantage holds at
2.7x with the startup costs amortized.

Relay-shaped path (shared 3.1 Mbit/s uplink, 130 ms RTT, in-process
endpoint, import fixture):

| Side | Wall | Effective uplink | Extrapolated 4.46 GB first join |
|---|---|---|---|
| Compressed | 1m28s | 2.19 Mbit/s of wire | 48 min at the 5.96x fixture ratio |
| Plain | 6m46s | 2.84 Mbit/s | 3.7 h |

The effective uplink sits below the nominal 3.1 Mbit/s because each
per-source exchange also pays the RTT (registration, probe, then one batch
per file; one batch in flight per source) — the same overhead class a real
relay join pays, where it amortizes to a few percent because the same
shaping carries hours of traffic. The model is therefore slightly
conservative: its plain extrapolation (3.7 h) sits above the measured
baseline (about 3 h), which validates the model against reality.

**Verdict against the baseline:** at the same link speed, the 4.46 GB first
join over the relay drops from the measured ~3 hours to roughly
**45–60 minutes** — 48 minutes at the fixture ratio, about 55 minutes at
the real-record 4.9x ratio, against the model's conservative 3.7-hour plain
figure and the measured 3-hour one. That is a **3.5–4.6x** improvement,
with device and hub CPU both lower than plain transfer, not higher.

### Encoder level: keep 3

klauspost/compress exposes four speed classes; `EncoderLevelFromZstd` maps
levels 1–2 to fastest, 3–5 to default (the shipped level 3), 6–9 to
better, and 10+ to best. Byte-weighted over the real-record sample:

| Level | Real-sample ratio | Wire bytes vs level 3 | Encode speed (claude/codex) |
|---|---|---|---|
| fastest (1) | 4.39x | +12.0% | 328/410 MB/s |
| default (3, shipped) | 4.91x | — | 300/284 MB/s |
| better (7) | 5.27x | −6.8% | 173/170 MB/s |
| best (11) | 5.56x | −11.6% | 44/41 MB/s |

The decision rule: leave the library's default speed class only for a
material, real-basis gain, because the level applies to every upload on
every device, including the steady-state freshness path where compression
buys nothing. The `better` class buys 6.8% for 1.7x the encode cost — not
material. The `best` class buys 11.6%, but that figure rests on
per-SESSION sections whose cross-file matching a per-file wire batch
cannot see (the caveat above), so it is an upper bound; the honest wire
expectation is near or below 10%, the absolute saving is minutes on a
once-per-device join, and it costs 7x the encode work on every device.
Level 3 stays. Decode runs at 0.5–1.0 GB/s per goroutine regardless of
level, so the hub side was never the constraint. Reopen trigger: a real
drain on a file-shaped corpus showing more than 10% sustained wire savings
on a link-bound path where those bytes matter (for example a metered
relay).

### Shared dictionary: rejected

The evaluation trained a 110 KiB dictionary per agent with `zstd --train`
on the disjoint half of the files and measured level-3 wire bytes on the
other half:

| Source | claude-code | codex | pi |
|---|---|---|---|
| Real hub records (systematic sample) | 5.3% additional reduction | 2.3% | 5.0% |
| Import mix fixture | 1.3% | 3.3% | — |
| Real records, files under 128 KiB only | 54.9% (n=7) | 26.6% (n=63) | 5.9% (n=66) |

The adoption threshold was more than 25% additional reduction. On the
byte-weighted backfill the dictionary buys 2.3–5.3% — an order below the
bar — because a wire batch is a whole file (mean 1.2 MiB) whose window
already captures the intra-file redundancy a dictionary would supply.
Small files do gain 26–55%, confirming the theory, but they hold a sliver
of backfill bytes, and a dictionary costs exactly the hub-side versioning
and pairing logistics ADR 0014 named (per-agent dictionaries shipped to
every device before its first compressed batch, versioned with the
protocol). Decision: **do not implement**; revisit only if a future
workload makes small-batch wire bytes dominant (for example metered
steady-state links), with the small-file numbers above as the ceiling.

### Local codec regression checks

The codec benchmarks run with `make bench` and `make bench-save`. Compare
encode and decode throughput and compression ratio across commits on the
same host. Drain measurements also depend on the filesystem and link
settings. Use the workload procedure above to compare those.

### Gaps

- No real second host or real DERP relay was available; the relay shape is
  a modeled constrained link validated by the plain extrapolation matching
  the measured three-hour baseline. The relay-shaped drain ran on the
  import fixture (137 MiB); the 8x large corpus ran on the local path,
  whose bottleneck is not the link.
- The deployed hub and the MacBook device both predate the compression
  change, so `upload_wire_bytes` on a real production drain is still to
  collect once the operator upgrades both ends (the counter exists for
  exactly that); until then the real-record ratios above are the best
  available wire estimate.
- The real-record sample is the hub VM's own corpus (systematic sample,
  1.08 GB); the MacBook's 4.46 GB corpus compresses in the same class per
  the plan 004 S3 per-device analysis, but a joined-sample measurement
  from that device would tighten the extrapolation.



- All fsync-sensitive numbers (import rate, append latency) vary several-fold
  with disk contention; treat the ranges, not the midpoints, as the limit.
- Measurements cover one machine. End-to-end ingestion was first benchmarked
  on the Claude Code format (the largest verified corpus); T071 added full
  write-path benchmarks for Codex, Pi, and the mixed fixture
  (`BenchmarkIngestCorpusCodex`, `...Pi`, `...Mix`) at 1x and 10x scale, with
  the same conclusion: the write path behind the parser is shared and
  fsync-bound (65–86% durable-sync wait in every attribution run), so
  per-agent differences sit inside the disk swing. Parser-only rates stay
  `BenchmarkParseCorpus*`: Claude Code 127–132, Codex 173–178, Pi 156–159
  MB/s — the same order, JSON decode dominating.
- Query latency is measured warm (page cache hot). A cold hub on a slow disk
  pays storage reads on first access; the 5 s deadline absorbs that at these
  volumes.
- Cross-commit benchmark comparisons use `make bench-save` on both
  commits and `make bench-diff` in the same local environment.
