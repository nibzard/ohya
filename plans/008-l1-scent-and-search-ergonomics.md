# Plan 008 — L1 information scent, chunked re-derivation, and gated search ergonomics

Written 2026-12-06 against `main` `0d362ae` (v0.8.6+, schema 15).

Status: in delivery (2026-12-08).

| Workstream | State on 2026-12-08 |
| --- | --- |
| W1 | On `main`. The rehearsal on a full copy passed the gate: 456.9 MiB of extra disk at peak, and `ohya doctor --deep` exited 0 with one warning (the state directory of the rehearsal holds no device identity). The live hub pass ran from 2026-12-07 23:48 to 2026-12-08 00:10 with the build of the rehearsal, `4acd23e`: 2,911,911 events in 21 min 49 s, and a second pass found nothing stale. `ohya doctor --deep` on the live hub waits for free disk. The record and the steps are in [Release operations](../docs/release-operations.md#live-pass-of-the-re-derive). |
| W2 | On `main`: migration 016 and the guidance of [ADR 0009](../docs/adr/0009-workspace-repository-observations.md). A build from `main` applies migration 016 when it opens a schema 15 hub with a writer. Writers of v0.8.6 then cannot open that hub. |
| W3 | Step 1 is not run. It spends API budget and waits for approval. Step 2 waits for Step 1. The baseline build is `2ec951d`: the tool text of `0d362ae` plus W1. That build can record the hub parser counts in `manifest.json`; `0d362ae` cannot. |
| W4 | On `main`. |

Provenance: synthesis of Arjun Kumar's *The bitter lesson for agent memory*
(Hatchery, 2026-12-02), Plan 007 acceptance traces
(`recall-runs/20261205T094839Z-plan007-acceptance`), the field-error study
(`docs/sql-tool-field-errors-2026-12-05.md`), and read-only hub and SQLite
experiments run on 2026-12-06.

## Evidence (measured 2026-12-06)

### 1. Live hub state and disk headroom (`~/.ohya/hub.db`)

- `hub.db` is 26,193,072,128 bytes (~26.2 GB) on `/`, which has 49G free
  (75% used).
- The database holds **3,707,836 events** across **8,515 sessions** (7,556
  real sessions and 959 `ohya-synthetic:` companion rows).

### 2. Stale parser output blocking L1 information scent

Querying `sources` joined to `events` via `events_source_parser_version` shows
most historical sources still sit below current parser output versions:

| Agent | Sources | Min parser version | Max parser version | Stale sources | Effect on L1 scent |
| --- | ---: | ---: | ---: | ---: | --- |
| `codex` | 5,635 | 4 | 5 | 5,627 at v4 (8 at v5) | **3,251 of 5,191 real Codex sessions (62.6%)** have an empty `first_prompt` |
| `claude-code` | 4,590 | 2 | 3 | 3,649 at v2 (941 at v3) | Older duplicate/request-log text rows remain uncollapsed |
| `antigravity` | 143 | 1 | 1 | 0 | — |
| `pi` | 132 | 3 | 3 | 0 | — |
| `opencode` | 42 | 1 | 1 | 0 | — |

`store.ReDeriveWithProgress` (`internal/store/rederive.go`) currently rebuilds
all stale agents, clears and rebuilds all of `events_fts` (`delete-all` + full
insert), and drops/rebuilds all of `event_cjk` and `events_cjk_fts` inside one
transaction. `ReDeriveSpace.Check()` (`internal/store/space.go`) requires
`2 * (size + size/10 + 64 MiB)` (~57.8 GB on the current 26.2 GB hub), and the
Dec 5 rehearsal needed ~75.8 GB peak with workspace (`notes-archive-2026-12-16.md`), exceeding the
49G currently free on `/`.

### 3. Synthetic session noise and duplicated settle logic

- **959 of 8,515 sessions (11.3%)** have `native_id LIKE 'ohya-synthetic:%'`
  with NULL `cwd`, `repo`, and `first_prompt`.
- Those synthetic rows remain visible in `sessions` and `events_settled`,
  diluting session counts and default session listings.
- `cmd/ohya/recall.go` (`settledWindowClause`) duplicates the 10-minute settle
  rule from `internal/store/migrations/006_events_settled_view.sql` outside
  SQLite (noted in the Dec 5 separation-of-concerns audit).

### 4. NULL `sessions.repo` breakdown

**3,062 of 7,556 real sessions (40.5%)** have `repo IS NULL`:

| Bucket | Real sessions with `repo IS NULL` | Breakdown |
| --- | ---: | --- |
| Ephemeral `~/.looper/` worktrees | 1,186 | 1,092 `claude-code`, 94 `codex` |
| Home or `/tmp` (`~`, `/tmp`, `/`) | 786 | 596 `codex`, 132 `claude-code`, 25 `antigravity`, 24 `pi`, 9 `opencode` |
| Missing `cwd` | 3 | 3 `antigravity` |
| Other directories | 1,087 | Local repos without an `origin` remote or deleted paths (`workspaces` holds 1,677 NULL vs. 603 resolved rows) |

Because `MemoryInstructions` (`internal/mcpserver/server.go`) steers agents to
scope project history by `sessions.repo`, NULL rows cause false empty results
when an agent does not fall back to `cwd` or a time window.

### 5. Plan 007 traces, arm comparisons, and field-use errors

- **Live 3.6M-event arm comparison (`20261204T0015Z`, `glm-5.4`, 42 trials each):**
  `ohya` scored 41/42 (1 timeout, 6,442 s total wall), `raw` scored 34/42 (6
  timeouts, 12,186 s), and `atuin` scored 29/42 (12 timeouts, 10,874 s).
- **Plan 007 acceptance run (`recall-runs/20261205T094839Z-plan007-acceptance`, `glm-5.4`, 42 trials):**
  Accuracy held at 41/42. In the trace files (`stream.jsonl`), 42 runs issued 695
  `sql` calls: 300 FTS calls (43.2%, of which 237 combined `MATCH` with
  `ORDER BY time_ms`), 105 `sessions`-only queries (15.1%), 46 `events` `LIKE`
  queries (6.6%), 33 single-session reads (4.7%), and 211 other queries (30.4%).
  Report totals (`report.md` / `plans/007-sql-tool-error-reduction.md`): 81 SQL
  errors, 34 deadlines (18 `LIKE + ORDER BY`, 13 `MATCH + ORDER BY`, 3 other),
  and at least 19 FTS term errors (`l1-spec-distinction`, `deep-sprinter`,
  `double-counted`, `Ctrl-C`, `batch.py`, `t113-second-interrupt`). Trace
  counts also show repeat errors within the same run after seeing a hint: 13
  deadline repeats, 7 FTS term repeats, 3 bad-column repeats, and 3 `snippet()`
  index repeats.
- **Field-use context (`docs/sql-tool-field-errors-2026-12-05.md`):** 65 of 77
  errors (including all 21 `SQLITE_TOOBIG` errors and 14 `raw_json` bucket
  timeouts) came from one whole-hub analytics session (`6fde40f1`). The other 18
  recall sessions had 12 errors in 131 calls (9.2%), and 4 of 10 recall
  deadlines were `--remote` queries that run in <0.2 s locally (one failed
  after 32.6 s).

### 6. SQLite FTS5 sort-cost experiment (`/dev/shm`, 2026-12-06)

Tested on 60,000 synthetic events with ~8 KiB `raw_json` each (496.6 MB DB,
30,000 FTS hits for `'reservation'`):

| Query / index shape | Elapsed (RAM) | Plan & finding |
| --- | ---: | --- |
| Baseline: `WHERE e.id IN (SELECT rowid FROM events_fts WHERE MATCH ...) ORDER BY e.time_ms DESC LIMIT 40` | 35.9 ms | Reads every matched `events` row before `TEMP B-TREE` sort |
| `events_fts(text, time_ms UNINDEXED, content='events')` with `ORDER BY time_ms DESC LIMIT 40` | 42.1 ms | **Disproved:** external-content FTS5 still fetches the full `events` row to read `time_ms` |
| Secondary covering index `events(id, time_ms)` on the baseline query | 36.5 ms | **Disproved:** SQLite still chooses `INTEGER PRIMARY KEY` when the outer `SELECT` reads `e.text`; only an explicit double-nested covering subquery drops it to 9.7 ms |
| Bounded inner subquery: `ORDER BY rowid DESC LIMIT 200` | 0.3 ms | 120x faster in RAM; avoids touching wide rows past the inner bound |

## Goal

Keep L2 lossless and SQLite-owned while:

1. Unblocking hub `ohya rederive` within existing disk headroom so L1 metadata
   (`first_prompt`, parser v3/v5 rows) is complete.
2. Removing synthetic-session noise and duplicated settle-window logic from
   default recall.
3. Gating any MCP tool-surface expansion on a baseline-build +
   frontier-model `recall-bench` run.
4. Separating remote transport stalls from hub SQL execution deadlines.

## Non-goals

- No `events_fts` `time_ms UNINDEXED` migration (disproved by measurement).
- No `events(id, time_ms)` secondary index (disproved on natural queries).
- No further reactive SQL error hints until the baseline build and a frontier
  model are measured.
- No dreaming or background LLM summarization daemon, no embeddings, no L0
  prompt auto-injection, and no DuckDB/ClickHouse replacement for the hub
  store (`brainstorm.md` O10).

## Workstreams

### W1 — Chunked, resumable, diff-only `ohya rederive` (P0)

Files: `internal/store/rederive.go`, `internal/store/space.go`,
`internal/store/rederive_test.go`, `cmd/ohya/rederive.go`, `DB.md`,
`docs/release-operations.md`.

1. **Select only stale sources:** for each agent with
   `min(parser_version) < p.OutputVersion` (using `events_source_parser_version`),
   select the stale `sources` rather than clearing and rewriting already-current
   sources.
2. **Group into connected session components:** partition stale sources by the
   `sessions` they touch so all sources sharing any `session_id` stay in one
   chunk (preserving cross-file Codex replay deduplication and `sessions`
   aggregates). If a parser upgrade reassigns an event to a `session_id` outside
   the chunk, expand the chunk to include that session's sources before
   committing.
3. **Pack components into bounded transactions:** commit chunks of bounded
   size (e.g., ~10,000 events or 64 sources per chunk). Inside each chunk
   transaction:
   - Reset replay originals (`duplicate_of`) and clear `session_token_usage`
     only for the chunk's sessions.
   - Read old `text` alongside `(id, source_offset, raw_json)` and rewrite events
     with `parser_version = p.OutputVersion`.
   - Maintain `events_fts` and `event_cjk` (whose triggers maintain
     `events_cjk_fts`) incrementally **only when `oldText != newText`**, skipping
     index writes for events whose extracted text is unchanged.
   - Finalize affected `sessions` rows and drop any emptied sessions in the
     chunk.
   - Commit and run `PRAGMA wal_checkpoint(TRUNCATE)` (reporting `busy != 0`
     cleanly without failing committed progress).
4. **Update space preflight (`internal/store/space.go`):** replace the
   `2 * full DB size` requirement in `MeasureReDeriveSpace` /
   `ReDeriveSpace.Check()` with bounded chunk WAL + temp-file headroom.
5. **Crash-resumability:** every committed chunk leaves complete session
   components consistent across `events`, `sessions`, `session_token_usage`,
   `events_fts`, `event_cjk`, and `events_cjk_fts` at `parser_version =
   p.OutputVersion`; re-running `ohya rederive` skips already-current components.

Tests & acceptance:
- Unit and crash-recovery tests: interrupt mid-pass, re-run, and assert
  byte-for-byte identical derived state and FTS/CJK index integrity against a
  single-transaction rebuild and `doctor --deep`.
- Rehearsal on a recovery copy confirming peak extra disk <512 MiB (down from
  75.8 GB) and clean `ohya doctor --deep`.
- Live hub execution: run `ohya rederive` on `~/.ohya/hub.db` to advance all
  stale Claude Code and Codex sources and to fill the empty Codex
  `first_prompt` rows. The owner approved the pass, and it ran from 23:48
  on 2026-12-07 to 00:10 on 2026-12-08 with the build of the rehearsal,
  `4acd23e`. The installed v0.8.6 has the single-transaction pass, and a
  build from `main` applies migration 016 when it opens the live hub with a
  writer, so the pass used neither. It re-derived 2,911,911 events, and a
  second pass found nothing stale. Codex sessions with a NULL `first_prompt`
  fell from 3,652 at 23:43 to 1,241 at 00:13. The full copy left the same
  1,241. The steps and the record are in
  [Live pass of the re-derive](../docs/release-operations.md#live-pass-of-the-re-derive).
  `ohya doctor --deep` on the live hub waits for free disk.

### W2 — Clean L1 session surface (`sessions_settled` view + ADR 0009 guidance) (P1)

Files: `internal/store/migrations/016_sessions_settled_view.sql`,
`internal/store/migrate_released_test.go`, `internal/mcpserver/slim.go`,
`internal/mcpserver/server.go`, `internal/setup/skill.go`, `cmd/ohya/recall.go`,
`DB.md`, `docs/adr/0009-workspace-repository-observations.md`.

1. **Migration 016 (`sessions_settled`):** create a `sessions_settled` view
   that enforces the 10-minute settle rule (`last_event_at_ms IS NULL OR
   last_event_at_ms <= (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000`)
   and excludes `native_id NOT LIKE 'ohya-synthetic:%'`. Evaluate filtering
   `ohya-synthetic:` from `events_settled` as well (keeping base `sessions` and
   `events` untouched for diagnostics and audits).
2. **Adopt `sessions_settled` across recall surfaces:** update MCP recipes,
   skill text, and `cmd/ohya/recall.go` (`ohya sessions`) to query
   `sessions_settled`, keeping a fallback to `settledWindowClause` when
   `--remote` queries a hub below schema 16. This closes the duplicated-rule
   candidate from the separation-of-concerns audit (`notes-archive-2026-12-16.md`).
3. **ADR 0009 clarification:** document that ephemeral worktrees, home/`/tmp`
   sessions, and local repos without an `origin` remote legitimately leave
   `sessions.repo IS NULL`; keep recipes explicitly pairing `repo = ...` with
   `cwd` and time-window fallback; defer any heuristic repo inference unless
   provably pure from stored inputs.

Tests & acceptance:
- `internal/store/migrate_released_test.go` passes from every released schema.
- `TestPublishedRecipesRunVerbatim` passes.
- `cmd/ohya/recall_test.go` covers `--remote` compatibility against schema 15.

### W3 — Gate experiment (baseline build + frontier model + `--slim-schema`) and `search` tool decision (P1)

#### Step 1: Benchmark gate (run before any tool-surface code changes)

1. Re-run `cmd/recall-bench` on the 7 live questions
   (`recall-runs/20261205T094839Z-plan007-acceptance/questions-used.json`) with
   `glm-5.4` on the baseline build (`2ec951d`) to measure whether the bounded
   `FTS → LIKE` recipe eliminates the 18 `LIKE + ORDER BY` deadlines. Record
   hub parser state (before/after W1 `rederive`) in `manifest.json`.
2. Run the same 7 questions (3–6 repeats) on a frontier model across both `ohya`
   (full schema) and `ohya-slim` (`--slim-schema`), capturing server phase
   timings and SQL error breakdowns.

#### Step 2: Decision gate

- **Branch A — Keep 2 MCP tools (`sql` + `annotate`):** if the frontier model
  achieves **<5% SQL error rate** and **≤1 deadline** across the 7 questions, do
  not add a `search` MCP tool. Adopt `--slim-schema` if accuracy matches at
  lower total cost.
- **Branch B — Add one thin read-only `search` MCP tool:** if even the frontier
  model hits **≥10% SQL error rate** or **≥5 deadlines** driven by FTS5
  punctuation quoting and `MATCH ... ORDER BY time_ms`, write an ADR amending
  the 2-tool commitment (`MANIFESTO.md`) and add one thin read-only
  `search(query, repo?, agent?, order='relevance'|'recent', limit?)` MCP tool in
  `internal/mcpserver` backed by `internal/memory`. It must safely quote
  punctuation terms, run bounded inner-subquery `ORDER BY rowid DESC LIMIT` for
  `recent` and `ORDER BY rank LIMIT` for `relevance`, route CJK terms to
  `events_cjk_fts`, and share the exact authorizer, row/byte bounds, usage
  tracking, and egress redaction of `sql`. Re-run `cmd/recall-bench` to verify
  error and wall-time reduction.

### W4 — Separate remote transport stalls from SQL execution deadlines (P2, independent)

Files: `internal/hubsync/remote.go`, `internal/hubsync/session.go`,
`internal/memory/observer.go`, `cmd/ohya/recall.go`.

1. Distinguish client-side dial, reconnect, and Tailcat transport timeouts from
   hub-side `memory.ErrDeadline` in returned errors and remote usage records so
   a multi-second transport stall (such as the observed 32.6 s `--remote`
   failure) is never reported to agents or usage logs as a 5 s SQL deadline.
2. Add fault-injection tests on `hubsync.RemoteSession` verifying distinct error
   classification for transport stall vs. hub SQL deadline.

## Sequence and verification

| Order | Workstream | Priority | Gate |
| --- | --- | --- | --- |
| 1 | W1 (chunked `ohya rederive` + live hub pass) | P0 | Rehearsal passes `doctor --deep` with <512 MiB peak extra disk |
| 2 | W3 Step 1 (baseline build + frontier + `--slim-schema` bench) | P1 | Clean manifest recording hub event/session/parser counts |
| 3 | W2 (`sessions_settled` migration 016 + ADR 0009 guidance) | P1 | `migrate_released_test.go` + `TestPublishedRecipesRunVerbatim` |
| 4 | W3 Step 2 (Branch A or Branch B) | P1 | Triggered strictly by W3 Step 1 thresholds |
| 5 | W4 (remote transport timeout classification) | P2 | `hubsync` fault-injection tests |

Verification across all code changes: `gofmt` on changed Go files, `make check`
(with the required `sqlite_fts5` build tag), `ohya doctor --deep` on rehearsal
copies, and `cmd/recall-bench` reports stored under `recall-runs/`.

## Risks

- **Multi-source session reassignment during chunked `ohya rederive`:**
  mitigated by connected-component expansion and an equivalence test comparing
  chunked rebuild against single-transaction rebuild.
- **WAL checkpoint blocked by concurrent readers during `ohya rederive`:**
  mitigated by running the live pass in a quiet window. The pass stops with
  `write_ahead_log_blocked` when a reader keeps the log at 2 GiB.
- **Benchmark drift across W1 and W3:** mitigated by pinning parser/session
  counts in each run's `manifest.json` and running the baseline-build
  comparisons on the
  same hub state.
