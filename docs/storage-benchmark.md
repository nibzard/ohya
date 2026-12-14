# Benchmark compressed Event readers

Run from the checkout on a hub.

```sh
make build
./bin/ohya store benchmark --ranges 2
```

The command opens the hub read-only. Use `--db PATH` for another hub.
It takes one sample and builds 18 disposable SQLite databases in memory by default,
one at a time. It prints aggregate JSON. It never runs SQL from transcripts
or exposes the experimental readers through the live SQL tool.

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
  derived field rejects this layout and omits its timings.
- `joint` stores raw records, nullable text and metadata together.
  Both block layouts use 64, 256 and 1,024 KiB targets. A block stops at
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
  the quoted string and verifies the digest before returning the record.
  This makes the text frame essential for recovery of matching records.

`BlockFrameBytes` and `TextFrameBytes` count compressed payload bytes
before synthetic writes. `DictionaryBytes` counts the shared prefix once.
Zero values are omitted. These counters exclude indexes, checksums and
SQLite page overhead. Use `DatabaseBytes` to compare total space.

`Pages` reports bytes before synthetic writes. A transaction measures
how many pages each table and its indexes release in the disposable
database. It rolls back before verification. `Search` includes the full
search index. `Blocks` includes archive frames and checksums. `Events`
includes the Event table or directory, its indexes and any separate
text frames. `Free` counts reusable pages. `Other` includes the schema,
catalog, markers and any dictionary. Together they equal `DatabaseBytes`.

All compressed layouts store integer references. Only the split layouts
use a nullable text frame in place of a flag for non-null text.
A private SQLite function reads blocks on the same connection.
Each archive block load checks the SHA-256 digest of the decoded bytes. The reader keeps
one decoded block and any fields already parsed from it. The benchmark
checks every reconstructed Event against its input before timing queries.

The workload covers Session discovery by grouping sampled Events, a
marker join, a timeline, single raw and metadata lookups, a conversation,
JSON analytics over up to 500 IDs and ranked search with snippets. The
marker tests the join pattern without copying annotations. Search rotates
through five fixed terms. The benchmark checks ordered result digests
against the control and requires zero block loads for directory queries.

Each workload runs 20 pairs of prepared statements. `empty` starts with
the decoded block cache cleared. `repeat` immediately repeats the query.
SQLite has a separate page cache. Timings include scanning and hashing results.
`MedianUS` and `P95US` are microseconds. `Rows`, `Blocks`, `DecodedBytes`
and `Parsed` are totals across the 20 runs. `DatabaseBytes` counts all
allocated scratch pages. `BuildMS` excludes sampling and verification.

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
kibibytes (KiB). The search column includes ranking and snippets.

| Layout | MiB | Record | Conversation | Analytics | Search |
|---|---:|---:|---:|---:|---:|
| Current | 123.68 | 0.009 | 0.045 | 1.735 | 3.978 |
| Raw 64 | 32.30 | 0.144 | 0.634 | 7.661 | 10.796 |
| Joint 64 | 35.54 | 0.138 | 0.479 | 8.138 | 8.528 |
| Raw 256 | 29.00 | 0.340 | 0.677 | 6.790 | 16.052 |
| Joint 256 | 31.64 | 0.357 | 0.414 | 7.685 | 13.659 |
| Raw 1,024 | 27.60 | 0.475 | 0.993 | 7.219 | 25.435 |
| Joint 1,024 | 29.54 | 0.599 | 0.569 | 7.816 | 27.062 |
| Record dictionary | 43.62 | 0.060 | 0.376 | 13.898 | 5.528 |

The smallest layout cost 22% of the control's space. Its 95th percentile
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

SQLite uses a write-ahead log, full synchronization, an 8 MiB page cache
and no memory mapping. Each pass pins a read snapshot.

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

After the checkpoint, the benchmark verifies every Event and counts new
search hits. `PeakObservedBytes` includes the database, log and shared
memory after build, after writes and after checkpoint. It can miss
temporary peaks between measurements.

The table uses the first query of each pair (`empty`). Read volume
covers the entire cold pass. Search uses `search-cli`, the rank-only
query described above. All timings below come from the concurrent pass.
The 95th percentile (p95) uses only 20 samples per query.

All nine layouts reproduced 20,000 Events from 107 Sessions and
122 Sources. Each verified 20,640 Events after 40 commits.

| Layout | Database MiB | Cold read MiB | Search median / p95 ms | Batch median / p95 ms | Analytics median ms |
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

These are concurrent timings with an empty decoded block cache.
The control stores ordinary rows. Zeroes in the frame columns mean
the layout has no frames of that type. Joint blocks include text.

| Layout | Total MiB | Blocks MiB | Text MiB | Search p95 ms | Record p95 ms | Analytics median ms | Batch p95 ms |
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

A tenfold reduction in this sample requires 12.27 MiB in total.
The smallest compressed originals alone took 16.23 MiB. In the smallest
database, everything outside the raw frames took 12.61 MiB. Further
changes to block size alone are unlikely to reach that target. Measure
index and directory pages separately and test on larger samples before
extrapolating to the whole hub.

## Reusing exact text on December 14, 2026

This disk run sampled 20,000 Events from 106 Sessions and 117 Sources.
All 18 layouts reconstructed the sample and verified 20,640 Events
after 40 synthetic commits. Search results matched the control.
The table shows allocated MiB before the writes and concurrent query
times with an empty decoded block cache. Each query ran 20 times.
The layouts ran once in a fixed order.

| Layout | Total | Search | Events | Blocks | Free | Other | Search p95 ms | Record p95 ms | Analytics median ms |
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
p95 was within 1% of the control in this run. Original-record p95 was
6.5 times higher. The 20 analytics queries decoded 2,150 extra text
frames to restore originals. Moving to 256 KiB saved another 2.20 MiB
and more than doubled original-record p95. Both variants miss the
[performance gate](../plans/004-storage-efficiency.md).

Reusable pages accounted for 4.13 MiB in every layout. Excluding them
from both sides, the control used 118.09 MiB and the smallest layout
used 24.98 MiB. The latter spent 16.79 MiB on original records, 6.31 MiB
on search and 1.80 MiB on the directory. Even removing search entirely
would miss a tenfold reduction. Keep search intact.

A future experiment should measure repeated reads of the same Session
with a bounded cache of reconstructed records. Compare cold reads,
repeat reads and peak memory separately. Before any migration, test
recovery when a text frame is missing or damaged. A factored archive
cannot regenerate that frame from the remaining original bytes.
