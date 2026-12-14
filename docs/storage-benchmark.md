# Benchmark compressed Event readers

> **Current status (December 14, 2026):** Keep the hub schema unchanged. Across
> the 22-layout suite and `internal/memory` compatibility suite, Plan 004 D1's
> single-hub technical proof is complete: `joint-64KiB-direct` (`2.87×`–`3.08×`
> allocated, `3.08×`–`3.31×` occupied) eliminated the `events` view-join tax
> (`events-by-session` `1.220 ms` vs. `1.221 ms` control), out-performed
> `split-64KiB-direct-inline` on size (`41.36` vs. `46.87 MiB`), and remained
> valid when a hub sample contained historical `parser_version` rows that
> rejected all non-joint `split` layouts. Read compatibility (`events_settled`,
> `events_fts` + `events_cjk_fts`, `memory.Engine` authorization, decode-byte
> budgets, redaction, and single-snapshot WAL isolation) passes in
> `TestMemoryEngineCompatibility`; remaining D1 gates are external (Plan 002
> T099 Codex calls and two additional hubs). See the [inline-text & parser-version
> comparison](#inline-text-and-read-compatibility-on-december-14-2026) below.

Run from the checkout on a hub.

```sh
make build
./bin/ohya store benchmark --ranges 2
```

The command opens the hub read-only. Use `--db PATH` for another hub.
It takes one sample and builds 22 disposable SQLite databases in memory by default,
one at a time. It prints aggregate JSON. It never runs SQL from transcripts
or exposes the experimental readers through the live SQL tool.

Optional flags control repeated trials, subsets, disk tests and usage weighting:

- `--rounds N` (1 to 10, default 1) repeats the sample across randomized layout
  orders. `--seed N` (default 1) sets the shuffle seed; round 1 keeps `current`
  first to record control digests, and later rounds shuffle all layouts.
- `--layouts LIST` runs a comma-separated subset of layouts (always including
  `current`).
- `--disk DIR` writes scratch databases under a private temporary directory
  inside `DIR` (requires 2 GiB free) and runs cold, warm and concurrent-writer
  passes.
- `--usage WINDOW` (such as `30d`) and optional `--until RFC3339` (requires
  `--usage`) compute call-weighted and Session-weighted latency mixes from
  observed `sql` tool calls in that window.

Start small on a busy machine. The default is eight ranges. The maximum
is 40. Each range covers up to 500 Event IDs using the
[analyzer's sampling method](storage-analysis.md#sampling-and-scope).
The command stops if the main sampled fields exceed 128 MiB in total
or a raw record exceeds 16 MiB. The scratch database limit is 512 MiB.
Allow additional memory for the sample, indexes under construction,
compression and query results.

## What the experiment measures

- `current` keeps the sampled Event fields in ordinary rows with text
  Session and Source IDs. All layouts include lookup indexes, a small
  Session and Source catalog, a synthetic marker for the first sampled
  Event in each Session and an external-content FTS5 search index.
- `raw` stores original records. The reader runs the installed parser
  for text and metadata on demand. A stale parser version or mismatched
  derived field rejects any non-joint compressed layout (`raw`, `split` or
  `split-*-factored`) and omits its timings.
- `joint` stores raw records, nullable text and metadata together.
  All block layouts (`raw`, `joint`, `split` and `split-*-factored`) use
  their configured size target (16, 64, 256 or 1,024 KiB). A block stops at
  a Source or Session change, a gap in IDs or 500 records. A large record
  can occupy its own frame.
- `record-dictionary` compresses each joint record separately with the
  first 64 KiB of sampled raw bytes as a shared Zstandard dictionary.
  The scratch database includes the dictionary. This is a sample prefix,
  not a trained dictionary.
- `split` compresses text separately for each Event. It stores original
  records in blocks of 16, 64, 256 or 1,024 KiB. For each size, the
  `-no-dict` variant omits the dictionary from both types of frames.
  The other variant uses the same prefix dictionary for both.
  Snippets decode only the text frame. Metadata still needs the parser.
  The block counter includes text frames. `TextFrames` counts that subset.
- `split-64KiB-factored` and `split-256KiB-factored` reuse the text frame
  to reconstruct originals. Neither uses a dictionary. For text of at
  least 64 bytes, the writer looks for its exact quoted JSON encoding
  with HTML escaping disabled. If found, it replaces the first match
  with an insertion offset and a SHA-256 digest of the original record.
  All other records keep their original bytes. The reader reinserts
  the quoted string by decoding the text frame (incrementing `Blocks`
  and `TextFrames`), verifies the digest before returning the record,
  and caches the restored `raw_json` in the single-block cache. Direct
  `text` reads via `bench_text` keep a one-Event cache (`textID`) so a query
  that tests and projects `text` on the same row (such as `conversation`)
  decodes that text frame once instead of twice; `restore()` calls the uncached
  decoder directly. Factoring makes the text frame essential for recovery of
  matching records.
- `joint-64KiB-direct`, `split-64KiB-direct`, `split-64KiB-direct-inline` and
  `split-64KiB-direct-factored` store text `session_id` and `source_id`
  directly in `directory` so the `events` view reads `directory` without
  `JOIN sessions` or `JOIN sources` (passing empty strings for `agent`,
  `native`, and `path` on `raw_json` / joint reads, and using scalar lookups
  only when non-joint `metadata` needs the parser). `split-64KiB-direct` and
  `split-64KiB-direct-factored` store compressed text frames in a separate
  `event_texts(id INTEGER PRIMARY KEY, frame BLOB)` table, whereas
  `split-64KiB-direct-inline` stores `packed` blobs inline on `directory`.

`BlockFrameBytes` and `TextFrameBytes` count compressed payload bytes
before synthetic writes. `DictionaryBytes` counts the shared prefix once.
Zero values are omitted. These counters exclude indexes, checksums and
SQLite page overhead. Use `DatabaseBytes` (allocated) and `OccupiedBytes`
(`DatabaseBytes - Pages.Free`) to compare total space.

`Pages` reports bytes before synthetic writes. A transaction measures
how many pages each table and its indexes release in the disposable
database. It rolls back before verification. `Search` includes the full
search index. `Blocks` includes archive frames and checksums. `Texts`
(omitted when zero) includes the out-of-line `event_texts` table on split
`-direct` layouts. `Events` includes the Event table or directory, its
indexes and any inline text frames. `Free` counts reusable pages.
`FreeBeforeOptimizeBytes` measures the freelist immediately before
`INSERT INTO events_fts(events_fts) VALUES('optimize')`, isolating the
~4.13–4.16 MiB of freelist pages left by FTS5 segment merges during index
optimization. `Other` includes the schema, catalog, markers and any
dictionary. Together all `Pages` buckets equal `DatabaseBytes`.

Integer-keyed compressed layouts store integer references in `directory`;
`-direct` layouts store text `session_id` and `source_id` directly. Only the
split layouts use a nullable text frame (inline on `directory` or out-of-line
in `event_texts`) in place of a flag for non-null text.
A private SQLite function reads blocks on the same connection.
Each archive block load checks the SHA-256 digest of the decoded bytes. The reader keeps
one decoded block, any fields already parsed from it, and the last decoded
`bench_text` Event ID. The benchmark
checks every reconstructed Event against its input before timing queries.

The workload covers `sessions` table recency lookups, `events-by-session`
grouping across `events`, a marker join, a timeline, single raw and metadata
lookups, a conversation, JSON analytics over up to 500 IDs and ranked search
with snippets. The
marker tests the join pattern without copying annotations. Search rotates
through five fixed terms. The benchmark checks ordered result digests
against the control and requires zero block loads for directory queries.

Each workload runs 20 pairs of prepared statements. `empty` starts with
the decoded block cache cleared. `repeat` immediately repeats the query.
SQLite has a separate page cache. Timings include scanning and hashing results.
`MedianUS` and `P95US` are microseconds; `SamplesUS` retains the sorted
20 trial latencies for each run. `Rows`, `Blocks`, `TextFrames`, `DecodedBytes`
and `Parsed` are totals across the 20 runs. `DatabaseBytes` counts all
allocated scratch pages. `BuildMS` excludes sampling and verification.
Top-level report fields also record `Environment` (Git revision, dirty flag,
Go version, OS/arch, SQLite version, Zstandard `SpeedBetterCompression`,
storage pragmas, CPU/GOMAXPROCS and Go memory limit), `Agents`, `WithText`,
`Factored`, `AnalyticsVisits`, `AnalyticsMatches`, and (when `--usage` is
passed) `UsageWindow`, per-agent `Usage` mixes, and `Pooled` latencies
across rounds and weighted mixes.

These are exploratory measurements. The control reproduces the Event
storage and lookup patterns of the hub. It omits unrelated tables, the
secondary language index, live ingestion, authorization,
redaction and transport. No migration decision follows from this test.

## First hub run on December 14, 2026

The 40-range run sampled 20,000 Events from 98 Sessions and 114 Sources.
It read 71,767,491 bytes of original records. Every layout reproduced all
20,000 Events and the same ordered query results. Directory queries decoded
zero blocks. The command took 29.5 seconds and used 525 MiB of peak
resident memory on this Linux hub.

The table reports allocated mebibytes (MiB) and median milliseconds with
the decoded block cache initially empty. Raw and joint sizes are in
kibibytes (KiB). The `Search` column reports the `search` workload
(`ORDER BY rank, rowid LIMIT 8` with snippets).

| Layout | MiB | Record | Conversation | Analytics | Search (`search`) |
|---|---:|---:|---:|---:|---:|
| Current | 123.68 | 0.009 | 0.045 | 1.735 | 3.978 |
| Raw 64 | 32.30 | 0.144 | 0.634 | 7.661 | 10.796 |
| Joint 64 | 35.54 | 0.138 | 0.479 | 8.138 | 8.528 |
| Raw 256 | 29.00 | 0.340 | 0.677 | 6.790 | 16.052 |
| Joint 256 | 31.64 | 0.357 | 0.414 | 7.685 | 13.659 |
| Raw 1,024 | 27.60 | 0.475 | 0.993 | 7.219 | 25.435 |
| Joint 1,024 | 29.54 | 0.599 | 0.569 | 7.816 | 27.062 |
| Record dictionary | 43.62 | 0.060 | 0.376 | 13.898 | 5.528 |

The smallest layout cost 22% (`4.48×`) of the control's space. Its 95th percentile
search time increased from 9.25 to 39.57 ms. A second sample of 10,000
Events gave a smaller size advantage of 3.83× for that layout. These
results do not satisfy the latency criterion in [plan 004](../plans/004-storage-efficiency.md).
See the disk measurements below for the cost of snippet decoding. Defer a
migration decision.

## Rank before generating snippets

The command also compares two search queries. Both order by rank and
Event ID and return up to eight hits. The second query, `search-ranked`,
materializes the winning IDs and scores first. It then generates snippets
only for those IDs. The benchmark requires identical IDs, scores, order
and snippets. It does not change `ohya search`, which uses a different
query with Session joins and optional filters.

A fresh 40-range sample had 20,000 Events from 99 Sessions and 118 Sources.
All readers passed the checks. The table compares median milliseconds
with an empty decoder cache. Load counts cover 20 searches for 160 hits.

| Layout | Size vs. control | Direct snippets | Rank first | Block loads before / after |
|---|---:|---:|---:|---:|
| `current` | 100.0% | 5.196 | 1.877 | 0 / 0 |
| `raw-64KiB` | 26.3% | 11.891 | 3.155 | 732 / 152 |
| `joint-64KiB` | 28.8% | 8.691 | 2.642 | 792 / 160 |
| `raw-256KiB` | 23.7% | 16.970 | 4.319 | 520 / 152 |
| `joint-256KiB` | 25.7% | 15.819 | 4.322 | 600 / 152 |
| `raw-1024KiB` | 22.7% | 25.309 | 6.994 | 368 / 136 |
| `joint-1024KiB` | 24.2% | 28.825 | 7.255 | 436 / 140 |
| `record-dictionary` | 35.6% | 7.085 | 2.228 | 1136 / 160 |

For the raw 256 KiB layout, ranking first cut parser calls from 1,136
to 160. Search still took longer than the control with the same query.
The 95th percentile was 7.73 ms versus 4.32 ms. Bulk analytics also took
longer. The median was 7.47 ms versus 1.66 ms.

A separate trial kept up to 32 previous blocks with 4 MiB of payloads
in addition to the current block. The extra cache did not reduce first
search loads on that sample. The benchmark retains the single-block
reader. Compare query shapes before increasing the memory budget.

### Scope of the search improvement

A separate experiment used the ordering in [the CLI](../cmd/ohya/recall.go),
which orders by rank alone. It included Session and Event joins, 20 hits
and 200-character excerpts. It omitted repository output and filters.
The direct query already parsed only the 400 returned hits across 20
searches with raw blocks. Materializing winners did not reduce block
reads on any layout. For raw 256 KiB blocks, both versions loaded 380
blocks. The direct query took 10.74 ms at the median versus 12.10 ms
with materialization. Keep the existing CLI query. Test the actual
ordering and filters before applying the technique to another workload.

## Disk experiment on December 14, 2026

Use a trusted local directory with at least 2 GiB free. Each layout
writes transcript data under a new private subdirectory. The command
removes it on return, including cancellation. A crash or forced stop can
leave a copy behind.

```sh
./bin/ohya store benchmark --ranges 40 --disk "$HOME"
```

SQLite uses a write-ahead log, full synchronization, an 8 MiB page cache,
`wal_autocheckpoint=0` and no memory mapping. Originally each pass pinned a single
read snapshot across all workloads; the current implementation pins one
snapshot per workload, appends four batches per synthetic Session (including
batches over 1 MiB) with a `PRAGMA wal_checkpoint(PASSIVE)` attempt after each
commit (`PassiveCheckpoints`, `DeferredCheckpoints`, `MaxCheckpointedFrames`),
and verifies the newest committed Event on a fresh snapshot (`TailReadUS`).

1. `Cold` releases SQLite cache pages once before the pass. On Linux,
   `CacheAdvice` records a successful request to evict the scratch file
   from the operating system cache. Pages may remain cached. Linux
   `IO` reports process counters from `/proc/self/io` when available.
2. `Warm` repeats the trace without requesting eviction.
3. `Concurrent` starts a writer for each workload. It commits four batches
   of 16 synthetic OpenCode Events on a second connection. The writer
   can finish before the queries do. Pass time includes waiting for both.
   Batch time includes compression, indexing and commit. Parsing occurs
   before timing.

After the final checkpoint, the benchmark verifies every Event and counts new
search hits. `PeakObservedBytes` includes the database, log and shared
memory after build, after writes and after checkpoint. It can miss
temporary peaks between measurements.

The table uses the first query of each pair (`empty`). Read volume
covers the entire cold pass. Search uses `search-cli`, the rank-only
query described above. All timings below come from the concurrent pass.
The 95th percentile (p95) uses only 20 samples per query.

All nine layouts reproduced 20,000 Events from 107 Sessions and
122 Sources. Each verified 20,640 Events after 40 commits.

| Layout | Database MiB | Cold read MiB | Search (`search-cli`) median / p95 ms | Batch median / p95 ms | Analytics median ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| current | 120.89 | 61.5 | 3.17 / 7.86 | 15.33 / 18.81 | 2.29 |
| raw-64KiB | 31.39 | 15.6 | 6.42 / 11.37 | 5.32 / 43.59 | 7.57 |
| joint-64KiB | 34.48 | 17.2 | 5.23 / 9.78 | 33.02 / 41.85 | 9.46 |
| raw-256KiB | 28.32 | 15.4 | 10.80 / 14.87 | 36.12 / 57.76 | 6.94 |
| joint-256KiB | 30.69 | 17.1 | 9.55 / 13.97 | 10.36 / 37.59 | 9.38 |
| raw-1024KiB | 26.90 | 15.5 | 23.59 / 25.91 | 34.54 / 51.16 | 6.76 |
| joint-1024KiB | 28.71 | 16.5 | 24.75 / 27.95 | 39.10 / 59.28 | 7.84 |
| record-dictionary | 42.43 | 20.9 | 3.83 / 8.68 | 34.55 / 46.62 | 13.93 |
| split-1024KiB | 34.63 | 21.3 | 3.44 / 8.13 | 20.55 / 25.15 | 7.21 |

The split layout used 71% less space than the control. Its search p95
rose 3.4%. Reading a single original record cost 2.15 ms at p95 versus
0.054 ms for the control. Analytics took over three times as long at
the median. The next experiment should test smaller raw blocks with
separate text and measure how often a query needs the original record.

Do not infer sustained write throughput from these timings. Other tests
ran on this host during the comparison. The control batch median was
4.42 ms in an earlier pilot and 15.33 ms here. Repeat on an idle device
with a representative stream of writes before choosing a layout.

## Block size and dictionary experiment on December 14, 2026

The same disk command sampled 20,000 Events from 108 Sessions and
122 Sources. All 16 layouts passed verification before and after 640
synthetic writes. The project tests started after this run. The same
host serves other work. Each layout ran once in a fixed order.

These are concurrent timings with an empty decoded block cache; search uses
`search-cli`. The control stores ordinary rows. Zeroes in the frame columns
mean the layout has no frames of that type. Joint blocks include text, and the
frame columns report compressed payload bytes (`BlockFrameBytes` and
`TextFrameBytes`, excluding checksums and SQLite page overhead).

| Layout | Total MiB | Block frames MiB | Text frames MiB | Search (`search-cli`) p95 ms | Record p95 ms | Analytics median ms | Batch p95 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| current | 122.72 | 0.00 | 0.00 | 8.95 | 0.039 | 1.96 | 6.49 |
| raw-64KiB | 33.45 | 20.25 | 0.00 | 12.30 | 0.199 | 6.72 | 6.23 |
| joint-64KiB | 36.48 | 22.99 | 0.00 | 10.76 | 0.238 | 7.87 | 7.19 |
| raw-256KiB | 30.46 | 17.73 | 0.00 | 14.19 | 0.494 | 7.49 | 6.75 |
| joint-256KiB | 32.77 | 20.00 | 0.00 | 13.27 | 0.465 | 7.74 | 5.96 |
| raw-1024KiB | 29.22 | 16.61 | 0.00 | 29.80 | 1.546 | 6.86 | 6.48 |
| joint-1024KiB | 31.00 | 18.39 | 0.00 | 29.06 | 1.561 | 7.49 | 5.44 |
| record-dictionary | 44.61 | 28.19 | 0.00 | 9.54 | 0.098 | 13.80 | 6.71 |
| split-16KiB-no-dict | 47.11 | 24.03 | 6.97 | 9.65 | 0.130 | 8.15 | 6.76 |
| split-16KiB | 45.84 | 22.91 | 6.77 | 8.90 | 0.139 | 8.82 | 7.97 |
| split-64KiB-no-dict | 41.54 | 20.25 | 6.97 | 10.37 | 0.224 | 6.75 | 6.54 |
| split-64KiB | 40.67 | 19.63 | 6.77 | 9.35 | 0.248 | 8.26 | 6.59 |
| split-256KiB-no-dict | 38.54 | 17.73 | 6.97 | 8.92 | 0.723 | 6.87 | 6.70 |
| split-256KiB | 37.90 | 17.30 | 6.77 | 9.51 | 0.605 | 7.51 | 5.18 |
| split-1024KiB-no-dict | 37.31 | 16.61 | 6.97 | 9.08 | 1.604 | 7.03 | 5.64 |
| split-1024KiB | 36.75 | 16.23 | 6.77 | 9.03 | 1.855 | 7.43 | 6.43 |

At 1,024 KiB without a dictionary, separate text reduced search p95
from 29.80 to 9.08 ms. It added 8.09 MiB. The prefix dictionary then
saved 0.56 MiB. Across all four sizes, it saved 1.5% to 2.7% of the
database. The text frames alone fell from 6.97 to 6.77 MiB.

Use 64 KiB without a dictionary as a starting point for further tests
of random reads. Compared with 1,024 KiB without a dictionary, it cost
4.23 MiB and cut record p95 from 1.604 to 0.224 ms. The control took
0.039 ms. Analytics still took over three times as long as the control.
Measure actual query frequencies and repeat on other hubs before choosing.

A tenfold reduction (an exploratory stretch target from the initial hub
review, stricter than Plan 004's 2× minimum and 4× hub target) in this
sample requires 12.27 MiB in total. The smallest compressed originals
alone took 16.23 MiB (`split-1024KiB`). In the smallest database
(`raw-1024KiB`), everything outside the raw frames (`29.22 - 16.61`)
took 12.61 MiB, which included ~4.13 MiB of FTS5-optimize freelist pages.
Further changes to block size alone are unlikely to reach that target.
Measure index and directory pages separately and test on larger samples
before extrapolating to the whole hub.

## Reusing exact text on December 14, 2026

This disk run sampled 20,000 Events from 106 Sessions and 117 Sources.
All 18 layouts reconstructed the sample and verified 20,640 Events
after 40 synthetic commits. Search results matched the control.
The table shows allocated MiB before the writes and concurrent query
times with an empty decoded block cache (seven selected layouts of the
18; search uses `search-cli`). Each query ran 20 times.
The layouts ran once in a fixed order.

| Layout | Total | Search | Events | Blocks | Free | Other | Search (`search-cli`) p95 ms | Record p95 ms | Analytics median ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| current | 122.22 | 6.31 | 111.70 | 0.00 | 4.13 | 0.08 | 11.66 | 0.034 | 2.17 |
| joint-64KiB | 36.32 | 6.31 | 1.80 | 24.00 | 4.13 | 0.08 | 14.00 | 0.211 | 9.04 |
| raw-1024KiB | 29.11 | 6.31 | 1.80 | 16.79 | 4.13 | 0.08 | 30.53 | 1.543 | 7.55 |
| split-64KiB-no-dict | 41.48 | 6.31 | 10.06 | 20.89 | 4.13 | 0.08 | 11.67 | 0.333 | 7.87 |
| split-256KiB-no-dict | 38.51 | 6.31 | 10.05 | 17.93 | 4.13 | 0.08 | 13.41 | 0.495 | 7.78 |
| split-64KiB-factored | 38.39 | 6.31 | 10.06 | 17.80 | 4.13 | 0.08 | 11.68 | 0.220 | 8.84 |
| split-256KiB-factored | 36.19 | 6.31 | 10.06 | 15.61 | 4.13 | 0.08 | 12.28 | 0.528 | 8.79 |

Compare each factored layout with the same block size without a dictionary.
At 64 KiB, reusing text saved 3.09 MiB (7.4%). At 256 KiB, it saved
2.32 MiB (6.0%). It left the search index and text frames intact.
The 64 KiB variant reduced cold reads from 65.11 MiB for the control
to 23.29 MiB. Its batch p95 was 6.57 ms versus 6.60 ms for the control.

The 64 KiB variant is a candidate for interactive search. Its search
p95 was within 1% of the control in this single 20-sample run.
Original-record p95 was 6.5 times higher. The 20 analytics queries
decoded 2,150 extra text frames to restore originals. Moving to 256 KiB
saved another 2.20 MiB and more than doubled original-record p95. Both
variants miss the [Plan 004](../plans/004-storage-efficiency.md) gates
on original-record/analytics latency (over the 20% p95 threshold when
more than 20% of calls read raw records) and the 4× hub size target.

Reusable pages accounted for 4.13 MiB in every layout. Excluding them
from both sides, the control used 118.09 MiB and the smallest layout
used 24.98 MiB. The latter spent 16.79 MiB on original records, 6.31 MiB
on search and 1.80 MiB on the directory. Even removing search entirely
would miss the exploratory tenfold reduction. Keep search intact.

A future experiment should measure repeated reads of the same Session
with a bounded cache of reconstructed records. Compare cold reads,
repeat reads and peak memory separately. Before any migration, test
recovery when a text frame is missing or damaged. A factored archive
cannot regenerate that frame from the remaining original bytes.

## Five-round randomized disk run on December 14, 2026

```sh
./bin/ohya store benchmark --ranges 40 --disk "$DIR" --usage 30d --until 2026-12-14T09:18:11Z --rounds 5 --seed 14 --layouts split-64KiB-factored,split-64KiB-no-dict,raw-1024KiB
```

- **Environment:** revision `580fd62` (dirty), Go `go1.27.3`, `linux/amd64`,
  SQLite `3.54.1`, 8 CPUs (`GOMAXPROCS=8`), Zstandard `SpeedBetterCompression`,
  `WAL, synchronous=FULL, cache_size=-8192, mmap_size=0, wal_autocheckpoint=0, passive checkpoints`.
- **Sample & factoring hit rate:** 20,000 Events (`claude-code`: 8,206;
  `codex`: 11,794) from 129 Sessions and 148 Sources totaling 77,069,287 raw
  bytes. Non-null text appeared on 9,736 Events, and `factor()` matched
  4,670 (`48.0%` of text-bearing Events; `23.4%` of all Events). Across the 20
  analytics range queries, 10,000 row visits triggered 2,439 extra text-frame
  decodes (`24.4%`).
- **Usage mix (30 days ending `2026-12-14T09:18:11Z`):** 1,614 SQL calls
  total, 1,470 matched (`91.1%`) across 98 Sessions (`claude-code`: 1,485
  calls / 1,345 matched / 85 Sessions; `codex`: 129 calls / 125 matched /
  13 Sessions). Call counts: `analytics` 435, `sessions` 358, `search-cli`
  258, `conversation` 242, `metadata` 68, `marker` 51, `record` 49,
  `timeline` 9. Session-weighted totals: `sessions` 40.41, `conversation`
  24.94, `search-cli` 19.27, `analytics` 4.42, `marker` 4.25, `metadata`
  2.77, `timeline` 1.46, `record` 0.48.

### Storage and write behavior

Page breakdowns and database sizes were identical across all five rounds.
Cold reads, WAL/peak sizes, commit latencies and tail-read latencies report
medians across the five rounds (200 commits total per layout, max batch
`1.11 MiB` / `1,163,120 B`). All 40 passive checkpoints per round reported
deferred frames during the pinned workload read transactions and
checkpointed prior frames between workloads. Every round verified all
20,000 sampled Events and 20,640 post-write Events.

| Layout | Alloc MiB | Occ MiB | Free (pre-opt) MiB | Search MiB | Events MiB | Blocks MiB | Other MiB | Cold read MiB | WAL / Peak MiB | Commit med / p95 ms | Tail read med / p95 ms | Max chk frames |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `current` | 129.59 | 125.43 | 4.16 (0.00) | 6.92 | 118.42 | 0.00 | 0.09 | 69.44 | 11.73 / 144.31 | 4.69 / 7.45 | 0.096 / 0.407 | 2,486 |
| `raw-1024KiB` | 31.16 (`4.16×`) | 27.00 (`4.65×`) | 4.16 (0.61) | 6.92 | 1.81 | 18.18 | 0.09 | 16.71 | 3.06 / 34.28 | 4.70 / 8.04 | 0.370 / 0.728 | 698 |
| `split-64KiB-no-dict` | 45.73 (`2.83×`) | 41.57 (`3.02×`) | 4.16 (0.00) | 6.92 | 11.03 | 23.54 | 0.09 | 28.97 | 3.17 / 49.00 | 4.62 / 8.01 | 0.268 / 0.837 | 721 |
| `split-64KiB-factored` | 41.89 (`3.09×`) | 37.73 (`3.32×`) | 4.16 (0.27) | 6.92 | 11.03 | 19.69 | 0.09 | 25.49 | 3.20 / 45.18 | 4.76 / 10.32 | 0.254 / 0.892 | 727 |

Confirming the freelist mechanism: `current` and `split-64KiB-no-dict` had
`0.00 MiB` free pages immediately before `events_fts` `optimize`, and every
layout reached `4.16 MiB` afterward. `split-64KiB-factored` saved `3.84 MiB`
(`8.4%` allocated, `9.2%` occupied) over `split-64KiB-no-dict` and cut
cold read volume by `63.3%` vs. `current`.

### Pooled latencies across all workloads (`concurrent/empty`, 100 samples each)

Values are `median / p95` milliseconds pooled across the five rounds with
the decoded block cache initially empty during concurrent synthetic writes:

| Workload | `current` | `raw-1024KiB` | `split-64KiB-no-dict` | `split-64KiB-factored` |
| --- | ---: | ---: | ---: | ---: |
| `sessions` | 1.222 / 1.561 | 5.674 / 6.004 | 6.372 / 8.328 | 6.523 / 9.542 |
| `marker` | 0.046 / 0.083 | 0.063 / 0.093 | 0.063 / 0.110 | 0.064 / 0.103 |
| `timeline` | 0.067 / 0.106 | 0.099 / 0.180 | 0.074 / 0.125 | 0.075 / 0.130 |
| `record` | 0.009 / 0.076 | 0.310 / 1.585 | 0.142 / 0.263 | 0.149 / 0.245 |
| `conversation` | 0.094 / 0.197 | 1.079 / 2.072 | 0.248 / 0.465 | 0.251 / 0.628 |
| `metadata` | 0.010 / 0.037 | 0.384 / 1.560 | 0.172 / 0.323 | 0.180 / 0.354 |
| `analytics` | 2.778 / 5.325 | 8.192 / 15.151 | 8.927 / 17.337 | 11.258 / 21.890 |
| `search-cli` | 4.234 / 7.164 | 18.166 / 28.172 | 4.512 / 7.373 | 4.563 / 7.452 |
| `search` | 5.655 / 9.654 | 24.371 / 35.646 | 6.314 / 11.380 | 6.317 / 10.920 |
| `search-ranked` | 2.567 / 4.111 | 8.127 / 14.305 | 2.734 / 4.428 | 2.687 / 4.336 |
| `all/calls` | 1.291 / 5.944 | 5.690 / 20.307 | 5.994 / 14.100 | 6.176 / 15.515 |
| `all/sessions` | 1.211 / 5.930 | 5.630 / 21.020 | 5.974 / 8.328 | 5.953 / 9.542 |
| `claude-code/calls` | 1.305 / 5.930 | 5.699 / 19.562 | 6.010 / 14.702 | 6.218 / 16.460 |
| `claude-code/sessions` | 1.211 / 5.930 | 5.638 / 21.020 | 5.983 / 8.505 | 5.999 / 9.573 |
| `codex/calls` | 1.224 / 6.523 | 5.678 / 26.522 | 5.075 / 7.513 | 5.853 / 8.078 |
| `codex/sessions` | 1.197 / 5.930 | 5.587 / 22.027 | 4.482 / 7.216 | 4.480 / 8.046 |

- **Cold and repeat-cache contrasts:** On `cold/empty`, the smaller footprints
  improved `timeline` p95 (`1.485` ms on `current` vs. `0.075–0.138` ms),
  `conversation` p95 (`1.812` ms vs. `0.386–0.489` ms on `split-64KiB-*`),
  and `search-cli` p95 (`12.291` ms vs. `9.877–10.432` ms on `split-64KiB-*`).
  On `concurrent/repeat`, the single-block cache brought `split-64KiB-factored`
  `record` median from `0.149` down to `0.037 ms` and `metadata` from `0.180`
  down to `0.039 ms`, while `conversation` (`0.225 ms`) and `analytics`
  (`11.104 ms`) remained near their empty-cache medians because `bench_text`
  is uncached and analytics spans 500 IDs across multiple blocks and text frames.
- **`events` view-join tax on `sessions`:** `sessions`
  (`SELECT session_id, max(time_ms) FROM events GROUP BY session_id ...`)
  jumped from `1.222 / 1.561 ms` on `current` (`SCAN events USING COVERING INDEX timeline`)
  to `5.674 / 6.004 ms` on `raw-1024KiB` and `6.372–6.523 / 8.328–9.542 ms`
  on `split-64KiB-*`. Because `events` is a view joining `directory` with
  `sessions` and `sources`, SQLite executes `SCAN d` across the full
  `directory` table (`11.03 MiB` with inline `packed` text frames in `split`
  vs. `1.81 MiB` in `raw`), performs 20,000 primary-key lookups into `sources`
  and `sessions`, and builds temporary B-trees for `GROUP BY` and `ORDER BY`.
  In addition, `queryWorkload()` maps real `FROM sessions` queries (358 calls,
  40.41 weighted sessions) to this `events`-grouping workload, inflating the
  `sessions`-weighted latency penalty compared with real `sessions`-table
  lookups.

### Next steps

1. Separate `sessions`-table lookups from `events` grouping in the benchmark
   workloads and usage classifier, and investigate eliminating the `sources`
   join / covering-scan penalty on directory queries.
2. Test recovery when a text frame is missing or damaged before considering
   any factored layout (`split-*-factored` cannot regenerate a lost text
   frame from the remaining original bytes).
3. Recheck Plan 002's [T099 acceptance gate](../plans/002-usage-instrumentation.md#acceptance-gate-for-plan-004-decisions)
   (129 of 200 required Codex SQL calls in this 30-day window) before making
   a Plan 004 D1 decision.

## Join-free direct IDs and out-of-line text on December 14, 2026

This run tested the workload split (`sessions` vs. `events-by-session`), the
1-row `bench_text` cache, and the three join-free `-direct` layouts against
the prior candidates across five randomized rounds:

```sh
./bin/ohya store benchmark --ranges 40 --disk "$DIR" --usage 30d --until 2026-12-14T09:18:11Z --rounds 5 --seed 14 --layouts raw-1024KiB,joint-64KiB-direct,split-64KiB-no-dict,split-64KiB-direct,split-64KiB-direct-factored
```

- **Environment:** revision `d90f1f5` (dirty), Go `go1.27.3`, `linux/amd64`,
  SQLite `3.54.1`, 8 CPUs (`GOMAXPROCS=8`), Zstandard `SpeedBetterCompression`,
  `WAL, synchronous=FULL, cache_size=-8192, mmap_size=0, wal_autocheckpoint=0, passive checkpoints`.
- **Sample & factoring hit rate:** 20,000 Events (`codex`: 11,865;
  `claude-code`: 8,020; `pi`: 101; `antigravity`: 14) from 218 Sessions and
  219 Sources totaling 69,688,338 raw bytes. Non-null text appeared on 9,901
  Events, and `factor()` matched 4,829 (`48.8%` of text-bearing Events;
  `24.1%` of all Events). Across the 20 analytics range queries, 10,000 row
  visits triggered 2,672 extra text-frame decodes (`26.7%`).
- **Usage mix (30 days ending `2026-12-14T09:18:11Z`):** 1,614 SQL calls
  total, 1,542 matched (`95.5%`) across 99 Sessions (`claude-code`: 1,485
  calls / 1,417 matched / 86 Sessions; `codex`: 129 calls / 125 matched /
  13 Sessions). Call counts: `analytics` 435, `sessions` 287, `search-cli`
  258, `conversation` 242, `events-by-session` 147, `metadata` 68, `marker`
  51, `record` 49, `timeline` 5. Session-weighted totals: `sessions` 38.42,
  `conversation` 24.81, `search-cli` 18.93, `analytics` 4.21, `marker` 4.16,
  `events-by-session` 3.91, `metadata` 2.70, `timeline` 1.39, `record` 0.47.

### Storage and write behavior

All six layouts verified 20,000 sampled Events before writes and 20,704 Events
after 44 commits per round (max batch `1.11 MiB` / `1,163,120 B`; all 44
passive checkpoints deferred during pinned workload transactions and
checkpointed prior frames between workloads). Every layout had `0.00 MiB` free
pages before `events_fts` `optimize` and `4.13 MiB` afterward. `current` and
`split-64KiB-direct` varied by one SQLite page (`4 KiB`) across rounds; all
other layouts had identical page counts in all five rounds. Cold reads, WAL,
peak, commit and tail-read figures are medians across the five rounds.

| Layout | Alloc MiB | Occ MiB | Search MiB | Events MiB | Texts MiB | Blocks MiB | Other MiB | Cold read MiB | WAL / Peak MiB | Commit med / p95 ms | Tail read med / p95 ms | Max chk frames |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `current` | 117.06 | 112.93 | 5.95 | 106.82 | 0.00 | 0.00 | 0.16 | 67.01 | 12.56 / 134.32 | 4.37 / 7.17 | 0.095 / 0.431 | 3,011 |
| `raw-1024KiB` | 29.36 (`3.99×`) | 25.23 (`4.48×`) | 5.95 | 1.86 | 0.00 | 17.26 | 0.16 | 18.66 (`-72.2%`) | 3.38 / 32.80 | 4.88 / 12.88 | 0.345 / 0.613 | 763 |
| `joint-64KiB-direct` | 40.80 (`2.87×`) | 36.68 (`3.08×`) | 5.95 | 6.79 | 0.00 | 23.77 | 0.16 | 25.53 (`-61.9%`) | 4.17 / 45.07 | 4.63 / 7.53 | 0.221 / 0.600 | 941 |
| `split-64KiB-no-dict` | 41.12 (`2.85×`) | 37.00 (`3.05×`) | 5.95 | 9.96 | 0.00 | 20.93 | 0.16 | 28.70 (`-57.2%`) | 3.49 / 44.70 | 4.71 / 8.50 | 0.300 / 0.698 | 792 |
| `split-64KiB-direct` | 46.02 (`2.54×`) | 41.89 (`2.70×`) | 5.95 | 6.79 | 8.06 | 20.93 | 0.16 | 25.38 (`-62.1%`) | 4.42 / 50.54 | 5.01 / 8.19 | 0.222 / 0.598 | 999 |
| `split-64KiB-direct-factored` | 42.82 (`2.73×`) | 38.70 (`2.92×`) | 5.95 | 6.79 | 8.06 | 17.73 | 0.16 | 25.13 (`-62.5%`) | 4.46 / 47.37 | 5.06 / 10.57 | 0.293 / 0.684 | 1,006 |

Comparing `split-64KiB-no-dict` with `split-64KiB-direct` separates the cost of
direct text IDs and out-of-line `event_texts`: direct `TEXT` IDs plus a
compact `directory` without inline `packed` blobs used `6.79 MiB` (`Events`),
but adding the separate `event_texts` primary-key B-tree added `8.06 MiB`
(`Texts`), making `split-64KiB-direct` (`46.02 MiB`) `4.90 MiB` larger than
`split-64KiB-no-dict` (`41.12 MiB`) and larger than `joint-64KiB-direct`
(`40.80 MiB`).

### Pooled latencies across all workloads (`concurrent/empty`, 100 samples each)

Values are `median / p95` milliseconds pooled across the five rounds with
the decoded block cache initially empty during concurrent synthetic writes:

| Workload | `current` | `raw-1024KiB` | `joint-64KiB-direct` | `split-64KiB-no-dict` | `split-64KiB-direct` | `split-64KiB-direct-factored` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `sessions` | 0.015 / 0.047 | 0.015 / 0.028 | 0.015 / 0.047 | 0.015 / 0.026 | 0.015 / 0.029 | 0.015 / 0.027 |
| `events-by-session` | 1.221 / 1.344 | 5.824 / 6.376 | 1.220 / 1.379 | 6.359 / 9.155 | 1.224 / 1.364 | 1.221 / 1.490 |
| `marker` | 0.037 / 0.093 | 0.050 / 0.085 | 0.048 / 0.094 | 0.053 / 0.100 | 0.057 / 0.104 | 0.063 / 0.135 |
| `timeline` | 0.058 / 0.076 | 0.065 / 0.083 | 0.059 / 0.124 | 0.070 / 0.124 | 0.063 / 0.083 | 0.067 / 0.092 |
| `record` | 0.009 / 0.034 | 0.252 / 1.712 | 0.110 / 0.168 | 0.141 / 0.208 | 0.115 / 0.188 | 0.107 / 0.166 |
| `conversation` | 0.060 / 0.135 | 0.805 / 2.095 | 0.321 / 0.697 | 0.169 / 0.265 | 0.170 / 0.294 | 0.184 / 0.340 |
| `metadata` | 0.008 / 0.024 | 0.264 / 1.772 | 0.108 / 0.151 | 0.176 / 0.295 | 0.136 / 0.233 | 0.131 / 0.220 |
| `analytics` | 2.298 / 6.119 | 7.356 / 25.703 | 8.914 / 28.122 | 7.776 / 27.605 | 7.553 / 26.357 | 10.403 / 28.376 |
| `search-cli` | 4.004 / 6.463 | 16.736 / 28.765 | 5.958 / 8.802 | 4.326 / 6.935 | 4.318 / 6.911 | 4.291 / 6.834 |
| `search` | 5.051 / 8.777 | 25.017 / 34.302 | 9.493 / 14.732 | 5.783 / 10.070 | 5.794 / 10.069 | 5.757 / 9.798 |
| `search-ranked` | 2.555 / 4.268 | 6.736 / 14.689 | 3.351 / 5.177 | 2.688 / 4.438 | 2.674 / 4.426 | 2.685 / 4.418 |
| `all/calls` | 1.207 / 6.119 | 4.832 / 25.703 | 1.218 / 11.977 | 2.493 / 10.676 | 1.223 / 10.448 | 1.220 / 13.503 |
| `all/sessions` | 0.048 / 4.879 | 0.263 / 18.755 | 0.143 / 8.489 | 0.111 / 6.832 | 0.108 / 6.779 | 0.122 / 6.814 |
| `claude-code/calls` | 1.211 / 5.960 | 4.870 / 25.495 | 1.227 / 12.456 | 2.894 / 11.190 | 1.230 / 10.541 | 1.227 / 13.766 |
| `claude-code/sessions` | 0.048 / 4.879 | 0.261 / 18.755 | 0.141 / 8.584 | 0.101 / 6.839 | 0.104 / 6.790 | 0.119 / 6.823 |
| `codex/calls` | 0.053 / 6.332 | 0.641 / 28.202 | 0.249 / 8.494 | 0.159 / 6.767 | 0.152 / 6.777 | 0.160 / 6.755 |
| `codex/sessions` | 0.047 / 4.817 | 0.281 / 18.539 | 0.146 / 7.745 | 0.138 / 6.515 | 0.130 / 5.493 | 0.138 / 6.073 |

### What this run established

1. **Separating `sessions` fixed the weighted latency distortion:** Real
   `sessions` table queries ran in `0.015 ms` median across every layout.
   Once `events-by-session` (`147` calls, `3.91` weighted sessions) was
   separated from `sessions` (`287` calls, `38.42` weighted sessions),
   `all/sessions` median on `current` dropped from `1.211` to `0.048 ms`
   (`0.108–0.143 ms` on the `-direct` layouts).
2. **Direct IDs eliminated the `events` view-join tax:** Removing
   `JOIN sessions` and `JOIN sources` from the `events` view restored
   covering-index scans on `timeline(session_id, time_ms, id)`, dropping
   `events-by-session` from `5.824–6.359 ms` down to `1.220–1.224 ms`
   (matching `current` at `1.221 ms`) and bringing `all/calls` median to
   `1.218–1.223 ms` (`current` `1.207 ms`).
3. **One-row `bench_text` caching halved `conversation` text decodes:** All
   three `split-64KiB-*` layouts decoded `200` text frames for `200`
   returned `conversation` rows (`240,597` decoded bytes in Round 1) rather
   than `2×` per row, cutting `split-64KiB-no-dict` `conversation` to
   `0.169 / 0.265 ms` (and `0.147 / 0.382 ms` on `cold/empty`, faster than
   `current`'s `0.244 / 2.255 ms` cold p95).
4. **Cold and repeat-cache contrasts:** On `cold/empty`, `raw-1024KiB` and
   `split-64KiB-no-dict` (which keep inline `directory` columns compact and
   have no `event_texts` or `joint` lookup) gave the fastest `timeline` p95
   (`0.064–0.069 ms` vs. `1.296 ms` on `current`). On `concurrent/repeat`,
   the single-block cache reduced `joint-64KiB-direct` and `split-64KiB-direct*`
   `record` median to `0.009 ms` and `metadata` to `0.007–0.010 ms` (matching
   `current` at `0.005 ms`).
5. **Recovery asymmetry is verified by test:** `TestSplitTextRecoveryDifference`
   in [factor_test.go](../internal/storeanalysis/factor_test.go) verifies
   that corrupting or deleting an `event_texts` row leaves `raw_json` exact
   and `text` re-derivable on `split-64KiB-direct`, whereas
   `split-64KiB-direct-factored` fails `raw_json` reads on both corruption
   and deletion. Because `split-64KiB-direct-factored` (`42.82 MiB`) also
   remained larger than `joint-64KiB-direct` (`40.80 MiB`) and
   `split-64KiB-no-dict` (`41.12 MiB`), factoring does not earn its
   recovery risk.

### Next steps toward Plan 004 D1

1. Run `split-64KiB-direct-inline` against `joint-64KiB-direct` and prove
   `internal/memory` read compatibility, authorization isolation, and
   statement/decode budgets (completed below).
2. Run on two additional hubs and wait for Plan 002's
   [T099 acceptance gate](../plans/002-usage-instrumentation.md#acceptance-gate-for-plan-004-decisions)
   (129 of 200 required Codex SQL calls in the 30-day window) before making
   a Plan 004 D1 decision.

## Inline text and read compatibility on December 14, 2026

### Five-round inline-`packed` comparison

```sh
./bin/ohya store benchmark --ranges 40 --disk "$DIR" --usage 30d --until 2026-12-14T09:18:11Z --rounds 5 --seed 14 --layouts joint-64KiB-direct,split-64KiB-no-dict,split-64KiB-direct,split-64KiB-direct-inline
```

- **Environment & sample:** revision `2ea7258` (dirty), Go `go1.27.3`,
  `linux/amd64`, SQLite `3.54.1`, 8 CPUs, `75,993,539` raw bytes across
  20,000 Events (`codex`: 12,087; `claude-code`: 7,834; `antigravity`: 63;
  `pi`: 16) from 151 Sessions and 159 Sources.
- **Mixed `parser_version` rejection:** As the live hub ingested newer
  records, the 40-range sample shifted onto older rows whose stored
  `parser_version` predates the current parsers (`claudecode.OutputVersion = 4`,
  `codex.OutputVersion = 6`; hub `ohya rederive` is still pending). All three
  non-joint `split` layouts were rejected after build (`"raw parser did not
  reproduce stored fields"`), while `joint-64KiB-direct` verified all 20,000
  sampled Events and 20,704 post-write Events across all five rounds (allocated
  `41.36 MiB` / `3.08×`, occupied `37.22 MiB` / `3.31×`, cold reads `-66.6%`
  to `23.98 MiB`, `all/calls` median `1.373 ms` vs. `1.201 ms` control).
- **Space verdict on `split-64KiB-direct-inline`:** Pre-verification page
  accounting shows inline `packed` with direct `TEXT` IDs did not save space
  over out-of-line `event_texts` (`46.87 MiB` vs. `46.78 MiB`), and cost
  `5.51 MiB` more than `joint-64KiB-direct` (`41.36 MiB`):

| Layout | Alloc MiB | Occ MiB | Search MiB | Events MiB | Texts MiB | Blocks MiB | Free MiB | Other MiB | Status |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| `current` | 127.24 | 123.10 | 6.34 | 116.64 | 0.00 | 0.00 | 4.14 | 0.12 | Verified (5 rounds) |
| `joint-64KiB-direct` | 41.36 (`3.08×`) | 37.22 (`3.31×`) | 6.34 | 6.82 | 0.00 | 23.95 | 4.14 | 0.12 | Verified (5 rounds) |
| `split-64KiB-no-dict` | 41.78 | 37.64 | 6.34 | 10.21 | 0.00 | 20.96 | 4.14 | 0.12 | Rejected (stale parser) |
| `split-64KiB-direct` | 46.78 | 42.64 | 6.34 | 6.81 | 8.41 | 20.96 | 4.14 | 0.12 | Rejected (stale parser) |
| `split-64KiB-direct-inline` | 46.87 | 42.73 | 6.34 | 15.30 | 0.00 | 20.96 | 4.14 | 0.12 | Rejected (stale parser) |

An 8-range in-memory check on `split-64KiB-direct-inline` (`29,380,608` vs.
`11,800,576` bytes) hit the same historical parser-version rejection. Because
`joint-64KiB-direct` stores `raw_json`, `text`, and `metadata` together, it
survives mixed `parser_version` history without a pre-pack `rederive` or
retaining legacy parsers, while using less space than both split `-direct`
layouts.

### Read compatibility, authorization, and decode-budget proof

`TestMemoryEngineCompatibility` ([compat_test.go](../internal/storeanalysis/compat_test.go))
and `TestDeniedIdentifiers` ([statement_test.go](../internal/memory/statement_test.go))
verify Plan 004 D1's read-compatibility, authorization, and budget rules
against the live [query engine](../internal/memory/query.go) for both
`joint-64KiB-direct` and `split-64KiB-direct-inline`:

1. **Authorization boundary (`go-sqlite3` authorizer limit):** Because
   `github.com/mattn/go-sqlite3`'s `RegisterAuthorizer` exposes `(op, arg1, arg2, arg3)`
   without SQLite's fourth `triggerOrView` parameter, table/function denial
   inside the SQLite authorizer cannot distinguish `SELECT * FROM blocks`
   from expansion of the `events` view. `memory.Options.DenyIdentifiers`
   enforces lexical identifier checks (`CheckDeniedIdentifiers` in
   [statement.go](../internal/memory/statement.go)) over unquoted, `"..."`,
   `` `...` ``, and `[...]` identifiers while skipping comments and string
   literals, and `Engine.authorize` blocks `SQLITE_PRAGMA` targets matching
   `DenyIdentifiers` (covering `PRAGMA table_info(blocks)`,
   `PRAGMA table_info('blocks')`, and `SELECT * FROM pragma_table_info('blocks')`).
   Queries containing string literals like `LIKE '%blocks%'` or
   `json_extract(metadata, '$.blocks')` continue to work.
2. **Logical equivalence, settled views, FTS/CJK, and redaction:** Queries over
   `events`, `events_settled`, `sessions_settled`, `event_annotations JOIN events`,
   `events_fts` (`snippet()`, `rank`), and `events_cjk_fts` (`cjk_bigrams()`)
   run through `memory.Engine.Query` (including `readStatementPlan` in
   [plan.go](../internal/memory/plan.go)) and return results identical to
   `current` with secret redaction intact (`AKIA...` redacted via
   `secrets.Marker`).
3. **Zero-block directory queries & per-statement decode budgets:** `sessions`,
   `events-by-session`, `timeline`, and `marker` decode `0` blocks through
   `memory.Engine.Query`. Setting `blockReader.decodeBudget = 1` triggers
   `ErrDecodeBudget` on `SELECT raw_json FROM events LIMIT 1` while
   directory-only queries still succeed (`0` blocks).
4. **Single-snapshot WAL isolation:** On a disk-backed WAL
   `split-64KiB-direct-inline` database, an open reader transaction sees its
   pinned snapshot (`count(*)` and `raw_json` consistent) even after a second
   writer connection commits a new Event and block.

Plan 004 D1's single-hub technical proof is complete. Remaining gates before
any D1 decision are external: collecting the remaining Codex SQL calls for
Plan 002 T099 (`129 / 200` observed) and repeating the benchmark on two
additional hubs.
