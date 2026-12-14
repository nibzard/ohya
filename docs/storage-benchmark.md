# Benchmark compressed Event readers

Run from the checkout on a hub.

```sh
make build
./bin/ohya store benchmark --ranges 2
```

The command opens the hub read-only. Use `--db PATH` for another hub.
It takes one sample and builds eight disposable SQLite databases in memory,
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

The compressed layouts store integer references and a flag for non-null
text. A private SQLite function reads blocks on the same connection.
Each load checks the SHA-256 digest of the decoded bytes. The reader keeps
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
SQLite pages remain in memory. Timings include scanning and hashing results.
`MedianUS` and `P95US` are microseconds. `Rows`, `Blocks`, `DecodedBytes`
and `Parsed` are totals across the 20 runs. `DatabaseBytes` counts all
allocated scratch pages. `BuildMS` excludes sampling and verification.

These are exploratory measurements. The control reproduces the Event
storage and lookup patterns of the hub. It omits unrelated tables, the
secondary language index, live ingestion, disk reads, authorization,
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
Test disk-backed reads and address repeated snippet decoding before a
migration decision.
