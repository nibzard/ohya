# 0027: Opt-in archive block storage for hub Events

Status: proposed (implemented opt-in, gated on Plan 004 D1 external checks), 2026-12-14.

## Context

Hub Event payloads (`raw_json`, `text`, `metadata`) dominate hub disk footprint.
In [Plan 004](../../plans/004-storage-efficiency.md) and the
[offline reader benchmark](../storage-benchmark.md), single-hub D1 evaluation
compared 22 layouts on size, query speed, compatibility, and safety under
historical `parser_version` skew:

- `joint-64KiB-direct` (`2.87×`–`3.08×` allocated, `3.08×`–`3.31×` occupied)
  eliminated the `events` view-join tax (`events-by-session` `1.220 ms` vs.
  `1.221 ms` control), beat inline split blobs on size (`41.36` vs. `46.87 MiB`),
  and stayed valid when older rows carried historical `parser_version` values that
  rejected non-joint split/raw layouts.
- Before promoting packed storage to default hubs, Plan 004 requires full Plan
  002 baseline coverage (`T099`: 200 Codex SQL calls) and measurements across two
  more hubs. Meanwhile, the Go implementation, formal model, operator tooling,
  and safety invariants must be complete, tested, and reversible.

## Decision

Keep new and migrated hubs on plain schema 19 by default while providing an
opt-in, dual-layout archive storage subsystem inside `internal/store`, guarded
by `internal/memory` and exposed to operators via `ohya store`.

1. **Dual-layout compatibility (`internal/store/archive_schema.go`, `store.go`):**
   - Archive-enabled hubs replace the plain `events` table with `event_blocks`
     and `event_records` plus an `events` compatibility view (`CASE WHEN block_id
     IS NULL THEN ... ELSE archive_field(block_id, block_slot, col) END`).
   - A `STRICT` table `CHECK` constraint enforces `SingleVisibleRepresentation`:
     every row in `event_records` is either live (`block_id IS NULL`, inline
     payloads present) or packed (`block_id IS NOT NULL`, inline `text`,
     `raw_json`, and `metadata` cleared to `NULL`).
   - All normal reads, `events_settled`, `events_fts` (`content='events'`), and
     `event_cjk` / `events_cjk_fts` continue working through the `events` view,
     while `event_records` triggers update FTS/CJK indexes for live inserts and
     decode packed text via `archive_field` only on deletion.

2. **Self-contained block codec and SQLite UDF (`internal/store/archive_codec.go`):**
   - `EncodeArchiveBlock` frames up to `ArchiveMaxRecordsPerBlock` (500) slots per
     `(Source, Session)` using unsigned varint lengths (`raw_json`, nullable
     `text`, `metadata`), hashes the uncompressed payload with SHA-256,
     compresses with Zstandard (`klauspost/compress/zstd`), and mandatory
     round-trip verifies every encoded slot via `DecodeArchiveBlock` before
     returning.
   - `registerArchiveDecoder` attaches `archive_field` to every `sqlite3_ohya` and
     `sqlite3_ohya_writer` connection with a per-connection single-block cache,
     cache-generation invalidation (`invalidateArchiveCache`) across GC/purge/re-derivation,
     and same-connection queries (`SELECT format_version, payload, sha256 FROM
     event_blocks WHERE id = ?`) so readers always see one consistent WAL
     snapshot.

3. **Centralized payload access (`internal/store/payload.go`):**
   - Retry overlap checks (`scanSourceRawRange`), arrival and re-derivation
     duplicate-candidate lookups (`findOriginal`, `findOriginalBefore` using
     `events_session_ordinal` without temp B-trees), re-derivation pages
     (`readRederivePage`), full scans (`ScanRawEvents`, `ScanEventPayloads`),
     and point lookups (`ReadEventPayload`) all route through `payloadReader`.

4. **Background packing and atomic boundaries (`internal/store/archive_pack.go`):**
   - A writable `ohya serve --auto-pack` runs one worker on an archive
     hub. Packing remains opt-in because queries that decode large
     payloads can exceed statement limits. Each pass samples `event_ids.next_id - 1`
     before a five-minute wait. This bounds the pass even during continuous
     ingestion and avoids trusting transcript timestamps. The worker uses
     `event_records_live` to rediscover work after a restart. No checkpoint,
     schema change, or change to Acknowledgments is necessary.
   - The worker requests at most 16 blocks per batch with a 15-second
     context deadline and waits one second between full batches. Packing
     replaces live payloads and cannot orphan an existing block. Only
     manual packing runs the full cleanup scan. Purge and re-derivation
     retain their own cleanup. Shutdown cancels and joins the worker
     before the database closes.
   - `PackArchive` selects candidates and compresses/verifies blocks on the
     reader pool outside writer transactions, preserving optional live tail
     events (`KeepTailEvents`).
   - `commitPackCandidate` takes one short writer transaction, checks source
     presence and absence from `purged_sources`, rechecks every member's
     identity, offset, `parser_version`, and payload bytes, and discards stale
     candidates cleanly on concurrent packing, purge, or re-derivation.
   - `ApplyPurge`, `ReDerive`, and `GCArchiveBlocks` preserve atomicity,
     unpack overwritten rows cleanly, and reclaim unreferenced
     `event_blocks`. To stop packing, restart `ohya serve` with
     `--auto-pack=false`. Ingestion and reads continue. To return to the plain
     layout, use `ohya store export-plain`.

   - Reader connections expose a temporary `event_sizes` view. The
     decoder returns byte counts for packed fields. Only the fixed
     internal block fetch can read a larger encoded row (up to 65 MiB
     including framing). It restores the caller's SQLite limit before
     returning any field. Check the declared size against the remaining
     decode budget before loading the payload and verify the actual size
     and checksum after decompression.

5. **Read-only SQL hardening (`internal/memory/query.go`, `hints.go`, `usage.go`):**
   - `memory.New` denies `store.ArchiveDeniedIdentifiers` (`event_blocks`,
     `event_records`, `archive_field`) by default across queries and `PRAGMA`s.
   - `ResetArchiveDecodeBudget` bounds decompressed archive bytes per SQL
     statement (`DefaultMaxDecodeBytes = 64 MiB`, returning
     `store.ErrArchiveDecodeBudget` classified under `IsStatementRefusal`).
   - `loadQueryableSchema` excludes denied identifiers from column-hint lookups,
     and `queryTrace` filters internal `event_records`, `event_blocks`, and
     `archive_field` steps so logical usage accounting (`events`,
     `events_settled`, `events_settled.raw_json`) matches schema 19.

6. **Separate-storage rebuild, verification, and rollback (`internal/store/archive_migrate.go`, `cmd/ohya/store_archive.go`):**
   - `CompactRebuildArchive` (`ohya store rebuild`) verifies free space before
     writing (`ErrArchiveSpace`), creates an optional pre-cutover backup, packs
     into a fresh staged SQLite database, rebuilds and optimizes FTS5/CJK indexes,
     records peak WAL/file sizes (`ArchiveSpaceReport`), and verifies full
     equivalence before publication.
   - The copy runs in one transaction, so the write-ahead log and the main
     file each hold it at the peak. The space check asks for two times the
     estimated copy when the source is already packed. A plain source asks
     for its own size, because the packed copy is less than half of it.
   - Rebuild reads each Source and Session in descending Event ID order.
     It writes the newest live Events immediately, then buffers one block
     at a time. A single Event can exceed the target block size. SQLite
     can use temporary disk space to sort the input.
   - Rebuild and plain export share a private staging file in the destination
     directory. Each run creates a unique file with mode `0600`. Publication
     uses a hard link so it fails if the destination already exists. Use a
     filesystem that supports hard links. Give the backup a separate path.
   - `VerifyArchiveEquivalence` (`ohya store verify`) checks canonical SHA-256
     table digests across all user tables (`events`, `sessions`, `sources`,
     `event_annotations`, `purged_sources`, `session_token_usage`, `workspaces`,
     `local_ingest_devices`), `event_ids`, foreign keys, `integrity_check`, and
     `FTSIndexConsistent`.
   - `ExportUnpackedArchive` (`ohya store export-plain`) checks expanded space
     requirements and writes a verified plain schema 19 database preserving
     post-cutover commits, annotations, and purges for safe rollback.
   - `ohya store pack` packs live tails on archive-enabled hubs and refuses
     plain schema 19 databases.

## Formal verification

[ArchivePacking.tla](../../tla/ArchivePacking.tla) models ingestion, retries,
candidate packing, concurrent WAL reader snapshots, purge, versioned
re-derivation, crash restarts, packing toggles, backup restore, and rollback
export, checked exhaustively with TLC (`ArchivePacking.cfg`: `1,178,576` distinct
states; `ArchivePackingLiveness.cfg`: `4,714,304` temporal tableau states) plus
three non-vacuousness mutations.

## Consequences

- Default hub schema (`SchemaVersion` = 19) stays untouched and zero-risk until
  the external Plan 004 D1 gates clear.
- Every hub query path (`sql`, `search`, `sessions`, `secrets scan`, `doctor
  --deep`, `rederive`, `purge`, `ingest`, `backup`) operates uniformly over both
  plain and archive-enabled hubs.
- Adding a future hub table requires updating `archiveSupportTables` in
  `internal/store/archive_migrate.go`; `verifyKnownUserTables` fails closed if
  an unlisted table exists so separate-storage rebuild/export never drops data
  silently.
