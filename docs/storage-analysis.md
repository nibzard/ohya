# Measure storage on a hub

Run the experiment on the hub with the current source checkout.

```sh
go run -tags sqlite_fts5 ./cmd/ohya store analyze --deep --repo .
```

The command opens `~/.ohya/hub.db` read-only. Use `--db PATH` for another
hub. It emits aggregate JSON and builds scratch tables in memory. It does
not migrate the hub or change retention. The report contains no transcript
excerpts, file paths, commands or content hashes.

Use `--ranges 10` for a smaller trial. The default is 200. The maximum is
400. Each range contains up to 500 Events. Allow extra memory for compression
and the Go heap beyond the 768 MiB scratch database limit. The limit can
stop a large run. Reduce the number of ranges if that happens.

## Sampling and scope

The command divides positive Event IDs into equal intervals up to the
initial maximum ID. It reads the middle 500 IDs of each interval in order.
Missing IDs stay missing. Each interval has its own read transaction.
Concurrent purges and rederivation can affect later intervals.
The same range count can yield different samples after ingestion.

The optional `--repo` enumerates up to one million local Git blobs with
`git cat-file`. It selects the repository for comparison. It does not
filter the hub sample. The analyzer compares Git object IDs for complete
candidate byte strings, including whitespace. It takes the file content or
standard output from Claude Code when available. Otherwise it uses Event
text. Partial reads and wrapped output can miss a match. No path or command
from a transcript is executed.

## Read the report

All size fields count bytes. Each block ends at a range boundary or after
a record takes the length-prefixed raw stream to 2 MiB. A record larger
than 16 MiB stops the run. All candidates use the same boundaries and
Zstandard settings.

- `RawZstd` measures original records. `JointZstd` adds nullable text
  and metadata. `RawDecodeNs` measures total in-memory decompression time
  in nanoseconds. Every raw frame must decode to its input.
- `TemplateZstd` separates JSON syntax and repeated keys from literal
  values. Each block pays for its own templates. `TemplateCheckNs`
  measures reconstruction checks against the original bytes.
- `DeltaZstd` includes the base Event ID and length of each payload.
  The analyzer correlates common Claude Code and Codex calls with results
  within each range. It matches paths or exact commands by repository,
  falling back to working directory or Session. It caches up to 64 MiB
  of raw bases across ranges and skips bases over 1 MiB. It copies matching
  runs from 32-byte boundaries in the base and limits chains to four links.
  `DeltaCheckNs` measures checks against available bases. It excludes
  loading an entire chain. `CopiedRawBytes` measures reuse before compression.
- `Search` compares two optimized SQLite FTS5 indexes with the same Porter
  tokenizer. One includes every nonempty text. The other indexes the first
  occurrence of each SHA-256 digest and stores an occurrence table for
  repeats. Token totals come from FTS5 document sizes. Cross-session,
  cross-agent and cross-device bytes compare repeats with the first
  occurrence and can overlap. These measurements do not establish that
  ranking or snippets stay equivalent.
- `HighEntropyBytes` counts records of at least 4096 bytes with byte
  entropy of at least 5.9 bits per byte. `HighEntropyZstd` and
  `OpaqueZstdByGroup` compress those records individually. These are
  diagnostics, not a lower bound. `EncryptedZstd` compresses Codex
  encrypted content separately by block. The categories overlap.

## Compare physical sizes

The analyzer builds a SQLite Event directory with integer references,
timestamps, source offsets, parser versions, block locations and lookup
indexes. It measures allocated pages for each block layout using blobs
of the measured sizes plus 33 bytes for a format tag and digest per block.

| Field | Blocks | Search |
|---|---|---|
| `PlainBytes` | Compressed originals | All occurrences |
| `JointBytes` | Compressed originals, text and metadata | All occurrences |
| `SimulatedBytes` | Smallest of raw, template or delta per block | Smaller of both indexes including repeat references |

All three totals include the directory. They exclude Session and Source
tables, dictionary mappings, annotations, usage tables, secondary language
indexes, the write-ahead log, backups and migration space. The raw-only
layouts assume that a reader can regenerate derived fields. The experiment
does not measure parser cost or implement those readers. Treat the results
as comparisons of the main storage components. Do not promise a final
database size from the sample.

## Results on December 14, 2026

The schema 16 hub occupied 31.89 GiB. Both runs compared against 5,001
Git blobs in the ohya checkout. The samples used different range centers.
Sizes below use decimal megabytes. Values above the directory row measure
payloads. The final three rows include SQLite pages and indexes.

| Measurement | 100,000 Events | 200,000 Events |
|---|---:|---:|
| Original JSON | 464.32 | 791.20 |
| Compressed originals | 120.30 | 187.71 |
| Templates | 120.22 | 187.54 |
| Deltas | 118.04 | 186.24 |
| Best per block | 117.74 | 185.68 |
| Compressed originals, text and metadata | 129.21 | 205.13 |
| Event directory with indexes | 8.60 | 17.18 |
| Full search index | 33.80 | 63.98 |
| Unique text index with references | 33.11 | 62.05 |
| Plain layout | 163.05 | 269.50 |
| Joint layout | 171.98 | 286.90 |
| Best per block with smaller search index | 159.80 | 265.54 |

The extra encodings and search deduplication saved 1.99% and 1.47%
over the plain layout. On the larger sample, 1,652 file results and
5,256 command results had a previous base. They shared 37.28 MB of
raw spans. Deltas saved only 1.47 MB after compression. Git matched
174 of 3,736 recognized file results, totaling 1.42 MB before compression.
The checkout covers only one project. The hub contains many projects.

Of 28,710,795 tokens, 880,726 came from exact repeated documents.
The extra occurrence table cost 98,304 bytes. Full-text search quality
and lookup costs remain untested. The larger run decoded 557 ordinary
frames in 587 ms, about 1.05 ms per frame in memory. That excludes
storage reads, parsing and query execution.

Scaling by 5.13 million Events gives 6.44 to 7.79 GiB for the plain
layout and 6.35 to 7.64 GiB for the more complex layout. The smaller
sample overrepresents large records. These projections omit the other
tables listed above. They show sensitivity to sampling, not confidence
intervals. A tenfold reduction requires 3.19 GiB for the entire database.

Start with ordinary compressed blocks and a compact Event directory.
Measure end-to-end search, recovery, purge and rederivation with both
plain and joint layouts before choosing how to store derived fields.

## Follow-up on long encoded values

A separate two-pass experiment used the same Event IDs and block boundaries.
This experiment is outside the command. It counted maximal runs of at least
1,024 bytes from the standard and URL-safe Base64 alphabets, excluding
padding. This detects candidate strings without assuming what they encode.

The second pass replaced only repeated runs with a marker and a variable-length
integer. It kept the original bytes of each repeated value in a separately
compressed SQLite row with a unique SHA-256 index. It verified each affected
record byte for byte after looking up and decompressing the values.
The directory and full search index stayed unchanged.

| Measurement | 100,000 Events | 200,000 Events |
|---|---:|---:|
| Distinct shared values | 193 | 223 |
| Occurrences | 475 | 521 |
| Records reconstructed | 250 | 292 |
| Block pages after substitution, MB | 98.00 | 143.95 |
| Shared values and lookup index, MB | 16.92 | 29.09 |
| Total including directory and search, MB | 157.32 | 254.20 |
| Savings over plain layout | 3.51% | 5.68% |

This saved more than templates, deltas and search deduplication together.
Do not add the percentages. The experiments can reuse the same bytes.
The two-pass method knows which values recur. An incremental writer lacks
that information. Test a bounded packing pass on more hubs before taking
on shared ownership, purge and recovery costs.
