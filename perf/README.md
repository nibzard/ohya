# Offline analysis scripts

Read-only measurement programs for storage decisions. They open a hub
database with `mode=ro` and never write to it. Each program writes its
results to `perf/t102/` (gitignored, aggregate numbers only) and to
stdout. Scratch databases, sample files, and trained dictionaries stay
in a temporary directory that the program removes at exit.
A result file that cannot be written stops the program with an error.

Never commit an output file, a dictionary, or a sample file. A trained
dictionary contains fragments of transcript content, so it must not
leave the machine it was trained on.

Shared helpers live in `perf/hubdata`.

## Live-hub performance tracking

```sh
go run ./perf/livehub -mode capture -state ~/.ohya
go run ./perf/livehub -mode report -state ~/.ohya
go run ./perf/livehub -mode report -state ~/.ohya -docs docs/performance.md
```

Recurring tracking of the deployed hub (T140; the dated trend rows and
comparison rules live in docs/performance.md, "Live-hub trend"). Unlike
the programs above, `livehub` reads no database: it reads each observe
instance's `history.jsonl` and `usage.jsonl` under the state directory
and appends new records to per-UTC-day `<state>/perf/captures-YYYY-MM-DD.jsonl`
files (capture), then aggregates daily p50/p95 rows, unlinks daily files older
than `-keep-days`, compares them against the round-8 workload-matrix budgets,
and states regressions (report). A legacy monolithic `captures.jsonl` is split
into daily files once on report and removed. On the hub VM a cron entry runs
both modes every 15 minutes and keeps the standing report at
`~/.ohya/perf/report.md`; rebuild the cron binary after checkout changes with:

```sh
go build -o ~/.ohya/perf/bin/livehub ./perf/livehub
```

The capture log, capture state, and reports stay outside the repository
(`<state>/perf/`, mode 0600); anything written under `perf/` in a
checkout is already gitignored.

Two sql calls in one millisecond give two usage records: the capture
state lists the records it already holds at the last millisecond of each
instance, and the log keeps each distinct record once.

## Paired instrumentation-overhead runs

```sh
make build
go run ./perf/observeoverhead -bin bin/ohya -reps 6 -corpus-mib 24 \
    -idle 75s -out perf/t097/daemon-pairs.md
```

Runs continuous `ohya ingest` daemons over a generated corpus plus two
stop fixtures (a malformed record and an oversized one), observation on
and off in alternating order, and reports import wall time, steady RSS,
idle write bytes, retained telemetry, and the `status --json` read
latency against the plan 001 budgets (docs/performance.md,
"Instrumentation overhead baseline"). Each daemon stops before its
sample ends, also when a probe fails. A missing `/proc` reading of the
daemon fails the run instead of reporting zero. The in-process
counterpart is
`OHYA_BENCH_OBSERVE=off|metrics|on` on the benchmark suites, compared
with benchstat. Unlike the programs above, this one starts the real
binary as child processes; it needs no build tag.

## FTS index share by event category

```sh
go run -tags "sqlite_fts5 sqlite_dbstat" ./perf/ftsshare \
  -db ~/.ohya/hub.db -out perf/t102/fts-share.txt
```

Samples every Nth event id (`-sample`, default 20) and inserts the
sampled text into one contentless FTS5 table per event category, plus a
tool-output partition and an all-docs table. Index bytes per category
are the `_data`, `_docsize`, and `_idx` pages after `optimize`,
measured with `dbstat`. The `sqlite_dbstat` build tag is required for
the driver; without it the program fails at the `dbstat` query.

## Duplication and compression ratios per device

```sh
go run -tags sqlite_fts5 ./perf/devratio \
  -db ~/.ohya/hub.db -out perf/t102/device-storage.txt
```

Phase A samples every Nth event id and measures per-row zstd level 3
ratios, the byte share of JSON string values of 256 bytes or more, and
exact-repeat shares per device. Phase B reads whole sessions picked
with probability proportional to their estimated size and measures
duplication over the session stream, 64 KB and 1 MB block ratios, and
per-row and block ratios with a dictionary trained by `zstd --train`
on one half of the picked sessions and measured on the other. The
dictionary is trained through the `zstd` CLI, which must be on `PATH`.

## zstd decode cost per block

```sh
go run -tags sqlite_fts5 ./perf/zstdbench \
  -db ~/.ohya/hub.db -out perf/t102/zstd-decode.txt
```

Builds 64 KB and 1 MB blocks from the largest hub sessions, compresses
them with `klauspost/compress` zstd level 3 with and without a trained
dictionary, verifies a byte-exact round trip, and times repeated
single-goroutine `DecodeAll` calls. Reports MB/s and microseconds per
block. A measure half without a block stops the program with an error.
The library version is the one linked into this module, the
same code the ohya binary carries through `tailscale.com`.

## Compressed upload drain and dictionary evaluation

```sh
go run ./cmd/genfixture -agent mix -fixture import -root /tmp/ohya-import
go run -tags sqlite_fts5 ./perf/uploadbench -mode relay \
  -root /tmp/ohya-import -mbits 3.1 -rtt-ms 130 -out perf/t146/relay-import.txt
go run -tags sqlite_fts5 ./perf/uploadbench -mode dict \
  -root /tmp/ohya-import -out perf/t146/dict-fixture.txt
go run -tags sqlite_fts5 ./perf/uploadbench -mode dict \
  -db ~/.ohya/hub.db -out perf/t146/dict-realhub.txt
```

`relay` drains the fixture through the real uploader and hubsync endpoint
in process, with the three agent connections sharing one shaped uplink
(token bucket plus per-write delay), compressed first and then plain via
`OHYA_UPLOAD_COMPRESSION=off`, each side against a fresh hub database. It
reports wall, payload and wire bytes (the uploader's own counters), the
process CPU total, the per-agent backlog lines from the upload gauges, and
the extrapolation to the measured 4.46 GB first join. `dict` measures the
wire-section compression ratio per encoder speed class with encode and
decode speed, on the fixture or on a systematic sample of a hub database's
sessions (read-only; `-db`), and evaluates a `zstd --train` dictionary
trained on the disjoint half of the files — the T146 level and dictionary
decision data (docs/performance.md, "Compressed backfill"). The dictionary
never leaves the machine it was trained on. The real-device counterpart is
`OHYA_BENCH_UPLOAD=1 go test ./cmd/ohya -run TestUploadBackfillBench`
(child serve and join over the local tailnet path; `OHYA_UPLOAD_COMPRESSION`
selects plain frames, `OHYA_BENCH_UPLOAD_SCALE` grows the corpus).

## Recall query deadline reproduction

```sh
go run -tags sqlite_fts5 ./perf/recallduration -mode build \
  -db <fixture>/hub.db -scale 2.8 -seed 7
go run -tags sqlite_fts5 ./perf/recallduration -mode measure -runs 40 \
  -db <fixture>/hub.db
go run -tags sqlite_fts5 ./perf/recallduration -mode index -runs 20 \
  -db <fixture>/hub.db
```

Reproduces the timed-out `events`-to-`sessions` join on `cwd` from plan
003 R2 on a synthetic hub-scale fixture: the compact three-agent `mix`
corpus at scale 2.8 (seed 7) matches the live hub's event count
(about 2.7 M events; the live hub held 2,691,545 events on
2026-11-17). Build writes the fixture database through the production
parse and ingest path (about 30 minutes on the reference VM; keep it
outside the repository). Measure runs the failing join, the settled
variant, and the covering-subquery recipe through the memory engine
with a usage sink attached, one cold run (the database is evicted from
the page cache with `posix_fadvise`) plus N warm runs per shape, and
reports cold, p50, p95, timeouts, and result bytes per shape from the
usage records, then the `EXPLAIN QUERY PLAN` of each shape. Index
creates `events(time_ms DESC, id)` on the fixture, measures build
time, added pages, the join latency with the index present (including
a no-match cwd worst case), and drops the index again. The fixture is
synthetic; no transcript content exists in it or in any output.
