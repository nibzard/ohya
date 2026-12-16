# Storage efficiency

Status: in delivery. S1 (T100), S2 (T101), and S3 (T102) are implemented,
delivered 2026-11-16 to 2026-11-17. D1 (T110), D2 (T111), and D3 (T112)
remain open, deferred until the plan 002 acceptance gate. Priority P2 for
the cheap items, deferred for the rest. Planned against `d237c54`,
2026-11-16. Full analysis and sources: [`brainstorm.md`](../brainstorm.md).

## Outcome

The hub stays safe to migrate on slow disks, idle ingestion costs little
CPU and I/O, and the storage design for original records is chosen from
measured agent usage, not guesses.

## Evidence

- Hub 16.3 GB for 9.85 GB of raw transcripts; `events` holds 14.9 GB.
- Per-row zstd: 2.4x; with a dictionary: 3.1x; 1 MB session blocks:
  4.1x; whole session: 5.8x. 32.9% of raw bytes repeat earlier large
  strings.
- A setup recovery copy of 13.1 GB took 8.5 h and made the VM
  unresponsive (`notes-archive-2026-12-16.md`, migration recovery copy cost).
- Idle ingestion still reads ~13 MB/s from the page cache: a fingerprint
  read and a `RegisterSource` call for every source on every pass.
- `github.com/klauspost/compress` (zstd) is already in the module graph.

## Do now: cheap and quick

### S1. Size-aware setup recovery point

`internal/setup/engine.go`, `recoveryPoint`, copies the whole database
before a schema change.

1. Before copying, check free space on the target filesystem. Refuse with
   a clear remedy if free space is below the database size plus a margin.
2. Report the database size and progress during the copy.
3. Document the expected cost per GB in `docs/release-operations.md`.
4. Test: insufficient space refuses without changing anything; progress
   lines appear; an interrupted copy leaves no partial recovery point
   that pruning would keep.

### S2. Skip per-pass work for unchanged sources

1. In `internal/watch` `Poll`, skip the fingerprint read when a source's
   identity, size, and modification time match the last pass.
2. In `cmd/ohya/ingest.go` `poll`, call `RegisterSource` only for new
   sources or when path, device, or agent changes.
3. Keep replacement and truncation detection exact. Prove it with the
   existing replacement, truncation, and in-place repair tests.
4. Measure idle reads with `/proc/<pid>/io` before and after; record the
   result in `docs/performance.md`.

### S3. Offline storage analyses

Answer the remaining open questions in `brainstorm.md` with read-only
analysis scripts. Keep scripts and results in `perf/` and the summary in
`NOTES.md`. Never copy transcript content into the repository.

1. Share of the FTS index by event kind and tool output.
2. Duplication and compression ratios per device (VM and MacBook data).
3. Decode cost of `klauspost/compress` zstd per 64 KB and 1 MB block on
   this VM, with and without a dictionary.

## Proposed implementation sequence, 2026-12-14

The [offline reader benchmark](../docs/storage-benchmark.md) now compares
22 layouts in memory or on disk across repeated randomized rounds,
concurrent synthetic multi-batch writes (over 1 MiB per batch), passive
checkpoints, tail reads on fresh snapshots, and usage-weighted latency
estimates; read compatibility (`events`/`events_settled`, `events_fts` +
`events_cjk_fts`, `memory.Engine` `DenyIdentifiers` authorization,
statement/decode budgets, redaction, and single-snapshot WAL isolation)
is verified in `internal/storeanalysis/compat_test.go`, the D2 packing
state machine is modeled and TLC-verified in `tla/ArchivePacking.tla`, and
the opt-in D2 archive storage engine and CLI tooling are implemented and verified
across all 5 agent fixtures ([ADR 0027](../docs/adr/0027-opt-in-archive-block-storage.md);
`internal/store/payload.go`, `internal/store/archive_codec.go`,
`internal/store/archive_schema.go`, `internal/store/archive_pack.go`,
`internal/store/archive_migrate.go`, `internal/memory/query.go`,
`internal/events/archive_e2e_test.go`, and `cmd/ohya/store_archive.go`
supporting `ohya store rebuild|verify|export-plain|pack`). Default hubs remain
unchanged on schema 19 until the external D1 gates (T099 and two more hubs)
support a live pilot cutover. Use one Go binary and one hub-owned SQLite
database.

The [storage experiment](../docs/storage-analysis.md) projects 6.44 to
7.79 GiB for compressed originals, a compact Event directory and search
on this 31.89 GiB hub. That excludes other tables and operational space.
Templates, deltas and search deduplication together saved another 1.47%
to 1.99%. Start with independent Zstandard blocks. Keep a plain layout
as the control for all later experiments.

### Prepare the workload before D1

1. Reuse `ohya store analyze --deep` for estimates. Keep the current
   schema as the benchmark control. Record the revision, data distribution,
   SQLite settings, memory limit and device class for each comparison.
2. Build reviewed, parameterized queries from observed patterns. Include
   Session discovery, Event timelines, snippets, exact lookups, annotations,
   JSON filters and bulk analytics. Use synthetic data in tests. Never
   replay untrusted logged SQL or record prompts, paths or query literals.
3. Run identical cases against each layout with cold and warm caches,
   alone and during ingestion. Compare ordered results where order is
   defined, search ranking, redaction, deadlines, memory, CPU time, bytes
   read, decompressed blocks and disk use including indexes and temporary
   space. Report the median and 95th percentile by workload and agent.
4. Report both call-weighted and Session-weighted results. In the 30 days
   ending December 14, 484 of 1,614 calls named `raw_json`. Three Sessions
   accounted for 409. Explicit mentions are a proxy for physical reads.
   Keep the heavy queries in a separate benchmark as well as the full mix.

The [plan 002 baseline](002-usage-instrumentation.md#acceptance-gate-for-plan-004-decisions)
requires 200 SQL calls per agent over at least two weeks. The December 14
report had 1,485 Claude Code calls and 129 Codex calls. Recheck T099 and
record its full baseline before accepting a design. Do not generate calls
to fill the gap.

### D1. Choose the storage design for original records

**T110.** Build a disposable SQLite database from fixtures and an explicitly
selected local corpus. Keep the input read-only. Compare these candidates
under identical queries and limits.

| Layout | Stored payload | Question |
|---|---|---|
| Current | Existing Event rows | What does each operation cost today? |
| Raw blocks | Original bytes and a compact directory | Can a versioned parser reproduce derived fields at acceptable cost? |
| Joint blocks | Originals, text and metadata together | Does faster retrieval justify the extra bytes? |
| Per-record compression | Independent records with a versioned dictionary | Does random access justify the larger footprint? |
| Reuse exact text | Original bytes around a reference to the text frame | Does the space saving justify slower reconstruction and a recovery dependency? |
| Separate text | Raw blocks and one text frame per Event | What does independent snippet access cost? |

Test 256 KiB and 1 MiB blocks first. Close each block on record boundaries
within one Source and Session. Preserve order and use separate bounded
frames for oversized records. Keep active tails directly readable. Measure
wasted space from short Sessions. Include the cost of retaining codecs,
parser versions and dictionaries needed to read the oldest retained data.

The directory maps stable Event IDs to a block and slot or a live row.
It retains Session, Source, source offset, ordinal, duplicate identity,
timestamp, kind, role, tool and parser version. Store a format version,
lengths and a checksum with each block. Preserve nulls and original bytes.
Do not require other blocks, Git or a paired Device to decode a record.

**Prove read compatibility first.** Prototype the existing `events` and
`events_settled` interfaces in the benchmark database. Resolve fields only
on demand. A directory-only query must decode zero blocks. Test both
full-text indexes, external content reads, snippets and search ranking.
Check [query authorization](../internal/memory/query.go) and statement
budgets. Internal block tables and decoding functions must stay inaccessible
to arbitrary SQL. Bound decoded bytes and cache memory per statement.
A query must see one SQLite snapshot. Avoid a second connection that can
observe a different generation. Reject a design that breaks these rules.

Write an architecture decision record with results from three real hubs.
Retain the original stop rules. Require at least 2× smaller databases on
all three. If more than 20% of calls read raw records, reject a rise over
20% in 95th percentile latency. Treat the observed 30% mention rate as a
reason to run this test. Require identical logical results and no new
timeouts in controlled repeat runs. Target 4× on this hub. Report actual
full database sizes separately from the sample projections.

### D2. Implement the chosen design

**T111.** Keep ingestion and Acknowledgments on the existing durable commit
path. Packing can stop indefinitely without blocking ingestion. S1 and the
D1 decision are prerequisites for rollout.

1. Model packing, retries, concurrent reads, purge, rederivation, restart
   and rollback in TLA+ (`tla/ArchivePacking.tla` written and TLC-verified
   2026-12-14 against `ArchivePacking.cfg` and `ArchivePackingLiveness.cfg`).
   Every retained Event has exactly one visible representation per snapshot.
   Packing never advances a Cursor, resurrects a purge or alters an
   Acknowledgment.
2. Centralize payload reads in `internal/store` (`internal/store/payload.go`
   implemented and verified 2026-12-14 in `internal/store/payload_test.go`
   and `internal/events/payload_fixtures_test.go`). Covers retry comparisons,
   duplicate detection, raw scans, point reads and full scans for export,
   rederivation, search, backup and restore across all 5 agent fixtures.
3. Build a candidate outside the write transaction (`internal/store/archive_pack.go`
   and `EncodeArchiveBlock` in `internal/store/archive_codec.go` implemented
   2026-12-14). Decodes and compares every slot byte for byte, then rechecks
   identities, content and parser versions in one short writer transaction,
   publishing `event_blocks`, switching `event_records` locations and retiring
   inline payloads together while discarding stale work.
4. Keep purge and rederivation atomic at their existing boundaries
   (`internal/store/purge.go`, `internal/store/rederive.go`, `GCArchiveBlocks`,
   and cache generation invalidation; tested across corruption, fuzzing in
   `FuzzDecodeArchiveBlock`, concurrent ingest/purge/rederive, pinned WAL
   snapshots and backup recovery).
5. Rehearse a compact rebuild on separate storage (`CompactRebuildArchive`
   and `ArchiveSpaceReport` in `internal/store/archive_migrate.go`). Checks
   destination and backup free space before staging (`ErrArchiveSpace`),
   measures source/backup/destination/peak WAL sizes, rebuilds search
   indexes, and refuses publication if integrity, FK, or equivalence checks
   fail.
6. Pilot on one opted-in hub using `VerifyArchiveEquivalence` (comparing
   counts, SHA-256 digests, Cursors, annotations, purged sources, queries,
   foreign keys, and `FTSIndexConsistent`) and `KeepBackupPath`. Live hub
   cutover stays gated on external D1 completion (T099 and two more hubs).
7. Disabling packing (`SetPackingEnabled(false)`), live unpack (`UnpackArchiveToLive`),
   and rollback export (`ExportUnpackedArchive`) leave existing blocks
   readable, preserve newer acknowledged commits and purges, and export
   verified plain schema-19 databases back with `VerifyArchiveEquivalence`.

### D3. Optimize from measured workload

**T112.** Introduce one adjustable parameter at a time after D2. Start
with block size and compression level using the same decoder. Delay
automatic index creation and shared objects until simpler measures fail.

1. Collect local aggregate counters for query families, block reads,
   decoded bytes, cache hits, latency and resource pressure. Do not store
   raw SQL, arguments or arbitrary JSON paths. Keep instrumentation optional.
2. Run a report-only comparison on a bounded sample. Choose candidates
   on one time window and evaluate on a later window. Include rewrite cost
   and the cost of undoing a change. Prefer the current layout on a tie.
3. Propose a change only if two evaluation windows show at least 10% less
   physical storage or 20% lower 95th percentile latency in the target
   workload. Reject over 5% regression in any other tested workload or
   ingestion, any correctness change or any resource limit violation.
   These are proposed tuning thresholds, separate from the D1 stop rules.
4. After an operator reviews the reports, test opt-in repacking on a small
   batch. Limit CPU time, bytes rewritten and transaction duration. Yield
   to ingestion and stop under disk or memory pressure. Verify the result,
   record the reason and impose a cooldown before another rewrite. Disable
   tuning on regression. Keep the fixed layout available indefinitely.

Test caching before new projections. Check fields already exposed by the
parsers, including Codex payload type and Claude Code sidechain indicators.
Do not conflate an absent flag with false. Benchmark analytics separately
before adding permanent columns for a few high-volume Sessions.

The [encoded-value trial](../docs/storage-analysis.md#follow-up-on-long-encoded-values)
saved 3.51% to 5.68% with a two-pass algorithm. Defer shared ownership.
Keep full search coverage. Transport compression remains separate under
[ADR 0014](../docs/adr/0014-zstd-compressed-batch-upload.md).

## Rejected

See the negative list in `brainstorm.md`: LLM-based compression, lossy
summaries instead of originals, dropping Codex `event_msg` or
`encrypted_content`, external columnar formats as the store, and `VACUUM`.
