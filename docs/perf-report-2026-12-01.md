# ohya Performance & Perceived-Performance Report (2026-12-01)

Note of 2026-12-06: commit `f0661b0` moved `internal/mcpserver/query.go` to `internal/memory/query.go`. The links of this report point to the new paths.

Code-verified findings against `HEAD` (`1493814`), evaluated against [MANIFESTO.md](../MANIFESTO.md) and [performance.md](../docs/performance.md).

---

## High-Impact Perceived Performance Improvements

### 1. macOS Menu Bar App: Serial Subprocess Waterfalls, Uncancelled Searches & Remote Cold Dials

> **Status (2026-12-02): mostly done (`perf/macos-app`, merged 2026-12-02).** Popover-open and startup fetches run concurrently; the `--remote` hub fetch runs apart from the local status and no longer sets the status error; a new Recall search cancels the previous one and terminates its process; the search field shows progress over existing results; previews are cached until the popover closes. PR #1 removes the 180 s setup and update deadline. Not changed: `ObserveWatcher` sees only instance directories under `observe/` (snapshots are written one level deeper, every 10 s), and `refreshStatus` already coalesces bursts, so a debounce has nothing to save. Deferred: streaming `ohya setup` progress to the app.
- **Where:** [AppModel.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/State/AppModel.swift#L162-L200), [AppModel.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/State/AppModel.swift#L377-L510), [RecallView.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/Views/RecallView.swift#L35-L44), [ObserveWatcher.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/State/ObserveWatcher.swift#L26-L28), [OhyaRunner.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBarCore/OhyaRunner.swift#L176-L244)
- **What happens today:**
  - **Popover open waterfall:** `setPopoverVisible(true)` awaits `refreshStatus()` (up to 18 s on `--remote`), then `refreshSecondaryIfStale()` (which runs `usage`, `doctor`, and `purge` sequentially), and only then starts `refreshRecall()` or `refreshDevices()`. `refreshAll()` runs 7 CLI subprocesses strictly one after another.
  - **Stale/frozen Recall UX:** When `searchHits` or `recentSessions` is already non-empty and the user types a new query or changes the agent filter, `RecallView` hides the spinner (`if model.isLoadingRecall && displayedIsEmpty`), giving zero visual feedback while the new query runs.
  - **Uncancelled subprocesses:** `refreshRecall()` drops stale responses via `recallGeneration`, but never terminates the previous `Process`, so fast typing spawns overlapping `ohya search` processes (and overlapping Tailcat dials in remote mode).
  - **No preview caching:** `toggleSessionPreview` re-runs `ohya show` every time a row is re-expanded.
  - **Un-debounced directory watcher:** `ObserveWatcher` spawns `ohya status --json` on every write/rename inside `observe/`, even while the popover is closed.
  - **Silent upgrade progress & short timeout:** `installBundledUpdate` / `runSetup` show only `"Updating…"` with a hardcoded `180s` timeout (below recorded recovery-copy + migration durations on large hubs) even though `ohya setup` already reports progress on stderr.
- **Improvements:**
  - Run independent status/secondary/tab fetches concurrently (`async let` / `TaskGroup`), prioritizing the active tab first; keep `--remote` status refresh off the critical path of local status display.
  - Add a subtle inline loading indicator in the search capsule when `isLoadingRecall` is true over existing results, cancel in-flight `Process` tasks via `Task.withTaskCancellationHandler`, and cache `ShowData` per session ID for the popover session.
  - Debounce `ObserveWatcher` callbacks (e.g. 500 ms–1 s) and skip background refreshes while the popover is hidden (relying on the 60 s poll loop).
  - Stream setup stderr progress lines to the UI and raise/remove the 180 s timeout for schema-migrating updates.

### 2. Remote Recall & MCP First-Call Latency (Cold Tailcat Dial + 20 ms `ConnAlive` Stall + Extra `Ping`)

> **Status (2026-12-01): partly done in [PR #3](https://github.com/nibzard/ohya/pull/3).** A warm `RemoteSession` (used in the last minute) skips the 20 ms alive probe. Kept on purpose: the `Ping` before each dial, which notes-archive-2026-12-16.md records as the hub-restart recovery fix (over 2 min down to about 4 s); it costs one round trip only when a new connection opens. Deferred: MCP startup warming, combined `show --remote` queries, and a shared transport for `Ohya.app`.
- **Where:** [mcp.go](../cmd/ohya/mcp.go#L127-L157), [recall.go](../cmd/ohya/recall.go#L305-L321), [recall.go](../cmd/ohya/recall.go#L462-L502), [client.go](../internal/hubsync/client.go#L45-L87), [session.go](../internal/hubsync/session.go#L173-L180), [address.go](../internal/transport/address/address.go#L273-L281)
- **What happens today:**
  - **Hidden 20 ms penalty on every remote call:** `hubsync.ConnAlive` tries `conn.(syscall.Conn)` and falls back to `br.Peek(1)` with `aliveProbeTimeout = 20ms`. Because Tailcat runs userspace netstack wrapped in `deviceConn` (neither implements `syscall.Conn`), **every single remote `sql`/`annotate` MCP call** and every uploader poll pays a 20 ms sleep.
  - **Extra RTT on every dial:** `address.Device.Dial` unconditionally calls `slot.client.Ping(dialCtx)` before `DialTCPPort`, adding a full network RTT (65–265 ms over DERP) even when the client is already warm.
  - **Cold first MCP call:** `ohya mcp --remote` does not warm its `address.Device` on startup; the agent's very first `sql` tool call pays the full DERP + WireGuard cold handshake.
  - **Double round trip on `ohya show --remote`:** `runShowCommand` runs `showSessionQuery` and `showEventsQuery` as two sequential remote queries instead of combining them or running concurrently.
  - **One-shot remote CLI cold starts:** Every `ohya search/sessions/show/sql --remote` (including every search keystroke batch from `Ohya.app` in remote mode) bootstraps a brand-new Tailcat node and runs up to a 1 s `node.Drain` on exit.
- **Improvements:**
  - In `RemoteSession.call`, skip the 20 ms `ConnAlive` probe when `time.Since(s.lastUsed)` is recent (the retry path at [session.go](../internal/hubsync/session.go#L186-L198) already reconnects and retries once on transport failure).
  - In `address.Device.Dial`, skip `Ping` once `d.started` is true (or dial TCP directly and fall back to retiring the slot on failure).
  - In `ohya mcp --remote`, consider warming only the Tailcat transport (e.g., background `Ping` without opening a hub sync slot) so the first `sql` call skips DERP/WireGuard bootstrap without consuming a hub connection slot.
  - For `Ohya.app` in remote mode, a persistent local proxy or reusing one `ohya mcp --remote` stdio child for Recall queries would turn multi-second remote searches into sub-100 ms queries.

### 3. Long-Running CLI Commands Lack Progress Feedback (`secrets scan`, `rederive`, `setup` Compression)

> **Status (2026-12-02): implemented.** [PR #4](https://github.com/nibzard/ohya/pull/4) added progress to setup and secrets scanning. `ohya rederive` now reports stages and cumulative event counts on stderr.
- **Where:** [secrets.go](../cmd/ohya/secrets.go#L120-L169), [engine.go](../internal/setup/engine.go#L473-L480), [rederive.go](../internal/store/rederive.go#L276-L353)
- **Before these changes:**
  - `ohya secrets scan` takes 12–53 minutes on the live ~20 GiB hub ([notes archive](../notes-archive-2026-12-16.md#L327-L329)) and prints nothing until completion (one remote run was abandoned after 35 minutes, [notes archive](../notes-archive-2026-12-16.md#L205-L210)).
  - `ohya setup` prints decile progress during `store.Backup`, then prints `"compressing recovery point…"` and goes completely silent during zstd compression + full decompression verification of a 20 GiB file.
  - `ohya rederive` similarly has no stderr progress reporting while rewriting millions of rows and rebuilding FTS5 + CJK indexes.
- **Improvements:** Emit periodic progress on stderr for `secrets scan`, `rederive`, and `compressRecoveryCopy`. Keep stdout available for machine-readable output with `--json`.

### 4. `ohya join` Startup Latency (Synchronous Probe + Duplicate Full Tree Walk)

> **Status (2026-12-01): not changed, no measured cost.** When the hub is reachable, the path report takes well under a second and warms the WireGuard handshake that the uploaders need anyway. The 30 s worst case happens only when the hub is unreachable, and then no upload can happen either. Measure the startup on a real device before changing it.
- **Where:** [join.go](../cmd/ohya/join.go#L178-L239)
- **What happens today:**
  - Before starting any uploaders, `runJoin` synchronously runs `reportJoinTransport` (up to 30 s) and `reportJoinBacklog` (which walks every agent directory *without* a `discoveryCache`, parses every `sources/<agent>.json`, and `os.Stat`s every file). Immediately after, each uploader parses `sources/<agent>.json`, walks every directory, and stats every file a second time.
  - Additionally, in [uploader.go](../internal/uploader/uploader.go#L179) / [uploader.go](../internal/uploader/uploader.go#L262), `workspacesDue` starts `true`, so even uninstalled agents with `len(outcomes) == 0` open a hub connection, authenticate, negotiate capabilities, and send a `Workspaces` RPC on pass 1.
- **Improvements:** Run `reportJoinTransport` asynchronously (or reuse the first uploader's path info), compute initial backlog from the uploaders' first poll instead of a separate uncached walk, and skip the initial `workspacesDue` connect when an agent has zero watched sources.

---

## High-Impact Actual Performance & Resource Improvements

### 5. Secret Redaction & Scanning Fast-Path (`ohya secrets scan` & MCP Egress)

> **Status (2026-12-01): done in [PR #2](https://github.com/nibzard/ohya/pull/2).** Per-pattern anchors, a `0xE2` byte scan for invisible runes, and an `InjectionFlags` word prefilter. `Redact` is 3.1x and `InjectionFlags` 9.4x faster on the testdata corpus. Not done: a rewrite-free `Count` (it must count what the sequential redaction counts, and its allocations come from the result map), and scan workers (deferred until a live-hub measurement).
- **Where:** [secrets.go](../internal/secrets/secrets.go#L42-L130), [query.go](../internal/memory/query.go#L276-L292), [secrets.go](../cmd/ohya/secrets.go#L120-L169)
- **What happens today:**
  - `anchors` contains `"="`. Because almost every JSONL transcript record contains `=` (code, URLs, base64, markdown), `anchored(s)` returns `true` for nearly 100% of records, forcing `apply()` to run **all 9 Go `regexp` scans** (including multiline `private-key-block` and the heavy `env-assignment` pattern) over 11.5+ GiB of text.
  - `secrets.Count(s)` calls `apply()` which allocates and builds a brand-new redacted string via `strings.Builder` on every match, then throws the string away.
  - `secrets.InjectionFlags(s)` runs a case-insensitive regex (`(?i)\b(?:ignore|disregard|forget)...`) with **no literal/substring pre-check** on every string cell returned by every `sql` query (38% of calls read `raw_json`).
  - `scanSecrets` runs single-threaded on 500-row pages.
- **Improvements:**
  - Attach per-pattern literal anchors to each `Pattern` in `table` (e.g., `"AKIA"`/`"ASIA"`, `"ghp_"`/`"github_pat_"`, `"sk-ant-"`, `"sk-"`, `"xox"`, `"AIza"`, `"PRIVATE KEY"`, `invisibleRunes`; and for `env-assignment`, scan for `=` preceded by `KEY`/`TOKEN`/`SECRET`/`PASS` or one of the 9 exact suffixes before running the regex). This alone should skip 8–9 regexes on >99% of records and cut `ohya secrets scan` by an order of magnitude.
  - Separate `Count` from string rewriting (just count `FindAllStringIndex` matches without building replacement strings).
  - Add a cheap case-insensitive ASCII pre-check for `InjectionFlags` (e.g., check for `"ignore"`, `"disregard"`, or `"forget"` before invoking `injectionRE`).
  - Parallelize `secrets.Count` across worker goroutines in `scanSecrets` (feeding pages from one reader into `runtime.GOMAXPROCS(0)` workers).

### 6. Checkpoint Write Amplification (25.1 GB/day on Hub SSD)

> **Status (2026-12-02): done (`perf/checkpoint-coalescing`, merged 2026-12-02).** Acknowledgments are saved at most once a minute and on shutdown; registrations and rewinds are saved at once. `tla/Sync.tla` now models the in-memory cursor, the save, and the crash rollback; TLC passes all three Sync configurations, and a mutation that saves the sent cursor is caught. A rollback sends no bytes again, because ingest reconciles with the store cursor and the uploader with the probed hub cursor. On 2026-12-05 the deployed ingest process wrote 2.97 GB over 24 hours (1,735 saves), compared with 25.1 GB in the earlier observation. Ingest activity differed between windows. Cost: `SyncLiveness` takes about 11 min instead of 68 s. Not done: the per-chunk prefix re-hash in `ReadPending`/`Acknowledge`.
- **Where:** [state.go](../internal/watch/state.go#L101-L115), [watch.go](../internal/watch/watch.go#L386-L398)
- **What happens today:**
  - Every poll pass (default 2 s) that advances even one active session marshals *all* sources for that agent into a ~2.2 MiB JSON file, writes a temp file, `fsync`s it, renames it, and `fsync`s the directory. [notes archive](../notes-archive-2026-12-16.md#L190-L193) measured **25.1 GB/day** (11,449 full saves) on the hub alone.
  - Also during multi-chunk ingestion ([ingest.go](../cmd/ohya/ingest.go#L640-L665), [watch.go](../internal/watch/watch.go#L444-L554)), `ReadPending` opens, fstats, and SHA-256 hashes the 4 KiB prefix, and then `Acknowledge` re-opens the file, re-verifies the old 4 KiB prefix, and hashes the new 4 KiB tail—even though the caller already holds the verified bytes in memory.
- **Improvements:**
  - Use a tiny append-only checkpoint delta log (or SQLite/per-source/sharded checkpoints, or compact periodically when the delta log exceeds a threshold) so steady-state 2 s cursor advances append ~200 bytes instead of rewriting 2.2 MiB (cutting write volume by ~10,000x while preserving crash safety—remembering that the hub cursor is authoritative and losing a local ack only triggers idempotent replay).
  - Alternatively (lowest-complexity option): split checkpoints into active vs. compacted files or coalesce `Flush()` on a short timer (e.g., every 10–30 s for cursor advances while still flushing immediately on new source registration or shutdown), trading at most a few seconds of idempotent replay on crash for a 5–15x drop in SSD wear and fsync overhead.

### 7. SQLite Write-Path & Page-Cache Overhead (`store.Ingest`, `store.ReDerive`, `store.Open`)

> **Status (2026-12-01): partly done in [PR #7](https://github.com/nibzard/ohya/pull/7).** Prepared statements and one session upsert per session in `Ingest` and `ReDerive` (ingest 28 to 30% faster on tmpfs, 11% fewer allocations), and an ASCII early return in `CJKBigrams` (89% faster on ASCII). Deferred: `PRAGMA cache_size` and `temp_store`, which need RSS measurement against the memory budgets.
- **Where:** [ingest.go](../internal/store/ingest.go#L592-L668), [rederive.go](../internal/store/rederive.go#L378-L448), [store.go](../internal/store/store.go#L254-L270), [cjk.go](../internal/store/cjk.go#L37-L62)
- **What happens today:**
  - **No prepared statements in hot loops:** Both `insertEvents` (`store.Ingest`) and `rewriteEvent` (`store.ReDerive`) call `tx.ExecContext` / `tx.QueryRowContext` directly inside the per-event loop (up to 65,536 events/batch in `Ingest`, millions in `ReDerive`), triggering `sqlite3_prepare_v2` + `sqlite3_finalize` over CGO 2–4 times per event.
  - **Redundant session upserts:** Both loops execute `INSERT INTO sessions ... ON CONFLICT (id) DO NOTHING` on **every single event**, even though nearly all events in a batch share 1 (at most 2) `session_id`s. Tracking `ensuredSessions := map[string]bool{}` per batch/source eliminates >99% of those statements.
  - **Default 2 MiB SQLite page cache on a 20 GiB DB:** Neither writer nor reader connections configure `PRAGMA cache_size` (defaults to `-2000` = 2 MiB) or `PRAGMA temp_store = MEMORY`, causing heavy B-tree page churn during FTS5/BM25 queries, `Ingest` commits, and `ReDerive`. (Needs RSS benchmarking against the 150 MiB idle / 192 MiB peak RSS budgets in [performance.md](../docs/performance.md#L547-L551); e.g. `-16000` to `-32000` for writer / `-8000` per reader.)
  - **`CJKBigrams` runs rune decoding on every ASCII character:** Called by the `events_cjk_insert` SQLite trigger on every inserted event with non-empty `text`, [CJKBigrams](../internal/store/cjk.go#L37-L62) decodes UTF-8 runes and invokes `flush()` on every ASCII character. Adding a tight byte scan (`for i := 0; i < len(text); i++ { if text[i] >= 0x80 { ... } }`) returns `""` immediately for >99% of English/code events, and writing bigrams directly into a single `strings.Builder` removes per-bigram slice/string allocations when CJK is present.

### 8. Query Plan Bottlenecks (`ohya sessions`, `ohya usage`, `ohya mcp` Row Sizing)

> **Status (2026-12-01): partly done in [PR #5](https://github.com/nibzard/ohya/pull/5).** `ohya sessions` walks the recency indexes, and migration 015 adds `sessions(agent, last_event_at_ms DESC)` (live hub: 7 ms down to under 1 ms). Rejected with evidence: the `metadata` prefilter in `ohya usage` (no gain, because `metadata` is stored after `raw_json`; 0.46 to 0.50 s either way), and the double `json.Marshal` (below 1% of CPU in a `BenchmarkQuery` profile).
- **Where:** [recall.go](../cmd/ohya/recall.go#L596-L608), [usage.go](../cmd/ohya/usage.go#L571-L589), [usage.go](../cmd/ohya/usage.go#L741-L753), [query.go](../internal/memory/query.go#L220-L245)
- **What happens today:**
  - **`ohya sessions` defeats its indexes:** `sessionsQuery` orders by `COALESCE(s.last_event_at_ms, s.started_at_ms, 0) DESC, s.id DESC`, which prevents SQLite from using `sessions_recent(last_event_at_ms DESC)` or `sessions_repo_recent(repo, last_event_at_ms DESC)`, forcing a full scan + temp B-tree sort of `sessions` on every call (including every Recall tab open in `Ohya.app`). Ordering by `s.last_event_at_ms DESC` (or indexing the expression / splitting null-timestamp fallback) makes it O(limit).
  - **`ohya usage` reads `raw_json` overflow pages unnecessarily:**
    - `collectCodexCalls` evaluates 5 `json_extract(e.raw_json, ...)` predicates on every `event_msg` event in every Codex session in the window, even though `e.metadata` already stores `payloadType` ([codex/parser.go](../internal/codex/parser.go#L168)). Filtering `json_extract(e.metadata, '$.payloadType') IN ('item_completed', 'mcp_tool_call_end')` first avoids touching `raw_json` overflow pages for all other `event_msg` rows.
    - `collectAvailability` evaluates `json_extract(e.raw_json, '$.attachment.type')` on every `attachment` row, even though `e.metadata` already stores `attachmentType` ([claudecode/parser.go](../internal/claudecode/parser.go#L245)).
    - `Ohya.app` runs `ohya usage --since 24h --json` every 60 s when the popover is open solely to display `max(usage.transcript.calls, usage.server.records)`.
  - **Double JSON marshaling in `memory.Engine.query`:** [query.go](../internal/memory/query.go#L233-L244) calls `json.Marshal(row)` per row solely to measure `len(encoded)` and discards the bytes, then marshals the full `Result` again for MCP/wire output; `scanRawRow` also allocates fresh `values` and `targets` slices on every row instead of reusing `targets`.

### 9. Hub Sync Memory & CPU Overhead (`Endpoint.normalize`, `registry.Authorize`)

> **Status (2026-12-01): partly done in [PR #6](https://github.com/nibzard/ohya/pull/6).** `normalize` reuses one line buffer (11 to 12% fewer bytes allocated, no time change). Not changed: the `registry.Authorize` read pool (no measured contention).
- **Where:** [endpoint.go](../internal/hubsync/endpoint.go#L339-L346), [endpoint.go](../internal/hubsync/endpoint.go#L716-L746), [registry.go](../internal/registry/registry.go#L318-L331)
- **What happens today:**
  - **Per-record copy + parse overhead in `Endpoint.normalize`:** For every record in an uploaded batch (up to 65,536 records / 64 MiB), `normalize` allocates a brand-new `line := make([]byte, 0, len(r.JSON)+1)` copy and calls `events.Parse` one record at a time (allocating a 1-element slice per record). Reusing one scratch `[]byte` buffer across the loop (or passing single-record parsing directly without copying into a newline-terminated buffer) avoids duplicating up to 64 MiB per batch on the hub heap.
  - **Per-frame `registry.db` SQLite query on single writer conn:** `Endpoint.serveConn` calls `e.authz.Authorize(ctx, deviceID)` on every frame, which hits `registry.DB.writer` (`SetMaxOpenConns(1)`). Under multi-device concurrent uploads/queries, all connections serialize on `registry.db`'s single SQLite connection for every frame. Using a read-only pool on `registry.db` (or reading from an in-memory map updated alongside `WatchRevocations` + checking DB on miss, if acceptable under `Auth.tla`—note `Auth.tla` requires checking revocation on every request, so a read-only SQLite pool preserves exact semantics with zero serialization behind writes/RecordSync).

### 10. Recovery Point Disk I/O Amplification & Backup Pacing (`ohya setup`)

> **Status (2026-12-01): not changed; part of the premise is wrong.** `io.Copy` calls the zstd `Encoder.ReadFrom` and `Decoder.WriteTo`, so the 32 KiB copy buffer is never used. The 1 ms yield after every 128 pages adds about 35 s to the 11 min 43 s copy of a 17 GB hub (about 5%), and the yield is there to give the live hub room. Progress during compression is in PR #4.
- **Where:** [engine.go](../internal/setup/engine.go#L465-L481), [engine.go](../internal/setup/engine.go#L560-L623), [backup.go](../internal/store/backup.go#L16-L18), [backup.go](../internal/store/backup.go#L140-L166)
- **What happens today:**
  - Creating one compressed recovery point for a 20 GiB `hub.db` performs **~48 GiB of disk I/O**: writes 20 GiB uncompressed `hub.db` + `fsync`, reads 20 GiB back through `io.Copy` (32 KiB default buffer -> ~655k read calls) to write 4 GiB `hub.db.zst` + `fsync`, reads 4 GiB back and decompresses all 20 GiB to `io.Discard` to verify byte count, then deletes the 20 GiB file.
  - `store.Backup` yields `1 ms` every 128 pages (`40,960` steps on 20 GiB = **≥41 s of pure sleep** plus 40,960 `time.NewTimer` allocations), without adapting step size or yield based on whether the backup hit contention.
- **Improvements:**
  - Use a larger copy buffer (`io.CopyBuffer` with 1 MiB) and enable zstd concurrency (`zstd.WithEncoderConcurrency`) / `SpeedFastest` or `SpeedDefault` benchmarked against compression ratio (note `hub.db` compressed 5.2x in [notes archive](../notes-archive-2026-12-16.md#L241)).
  - Use a reusable `time.Timer` in `copyPages` and increase `backupStepPages` (e.g., 512–1024 pages, yielding primarily when busy or every few MiB).
  - Verify whether `verifyCompressed` can rely on zstd's built-in frame CRC check + streaming read buffer (or skip full re-decompression if `zstd.WithEncoderCRC(true)` is verified by reading blocks, though keeping integrity verification is good—just report progress and use a 1 MiB buffer).

---

## Suggested Priority Order (Impact vs. Complexity)

| Priority | Item | Effort | Expected Gain |
|---|---|---|---|
| **1** | Per-pattern anchors + no-rewrite `Count` + `InjectionFlags` pre-check in [secrets.go](../internal/secrets/secrets.go) + stderr progress & workers in [cmd/ohya/secrets.go](../cmd/ohya/secrets.go) | Small | 5–20x faster `ohya secrets scan` (50 min → minutes); faster MCP `raw_json` queries |
| **2** | macOS app concurrency + cancel stale searches + inline loading indicator + debounce `ObserveWatcher` ([AppModel.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/State/AppModel.swift), [RecallView.swift](../macos/OhyaMenuBar/Sources/OhyaMenuBar/Views/RecallView.swift)) | Small–Med | Immediate snappiness on popover open & typing; lower idle CPU/battery |
| **3** | Remove 20 ms `ConnAlive` stall on warm Tailcat conns ([client.go](../internal/hubsync/client.go), [session.go](../internal/hubsync/session.go)) & skip redundant `Ping` on warm `Device.Dial` ([address.go](../internal/transport/address/address.go)) | Small | −20 ms on every remote MCP call; −1 RTT on reconnects |
| **4** | Prepared statements + deduplicated session upsert in `store.Ingest` & `store.ReDerive` + ASCII fast-path in `CJKBigrams` ([ingest.go](../internal/store/ingest.go), [rederive.go](../internal/store/rederive.go), [cjk.go](../internal/store/cjk.go)) | Small | Lower ingest/rederive CPU and CGO overhead |
| **5** | Fix index usage in `sessionsQuery` ([recall.go](../cmd/ohya/recall.go)) & `e.metadata` pre-filter in `ohya usage` ([usage.go](../cmd/ohya/usage.go)) | Small | O(limit) `ohya sessions`; much lighter `ohya usage` & macOS 60 s poll |
| **6** | Checkpoint write amplification ([state.go](../internal/watch/state.go), [watch.go](../internal/watch/watch.go)) | Medium | Cuts ~25 GB/day SSD write amplification by 10–10,000x |
| **7** | Scratch buffer in `Endpoint.normalize` ([endpoint.go](../internal/hubsync/endpoint.go)) + benchmark SQLite `cache_size` ([store.go](../internal/store/store.go)) | Small | Lower hub GC/RSS spikes during large batch uploads and faster cold/warm FTS queries |
| **8** | Warm/shared remote transport for macOS Recall & `ohya mcp --remote` + `ohya setup` streaming progress & larger copy buffers | Medium | Eliminates multi-second cold Tailcat dials on remote searches and first MCP tool call |

Per [MANIFESTO.md](../MANIFESTO.md#L150) (*"Benchmark before optimizing"*), items 1, 3, 4, 5, and 7 can each be validated cleanly with existing Go benchmarks (`make bench`, `BenchmarkQuery`, `BenchmarkIngestCorpusMix`) plus a targeted microbenchmark for `secrets.Redact`/`Count`/`InjectionFlags` and `store.CJKBigrams`.
