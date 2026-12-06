# Agent-facing instructions: audit, ablation, and cleanup

This file is the working record of the instruction audit. I update it as the work moves.
It has four parts: status, the baseline audit, the ablation experiment, and the changes.

- Branch: `audit/agent-instructions`, based on `main` at `0d362ae` (2026-12-05).
- Worktree: `/home/agent/ohya-wt/instruction-audit`.
- Numbers: `audit/metrics.json`. Graphs: `audit/graphs/`.
- Raw experiment runs (not committed): `/home/agent/ohya-ablation-runs/`.

## 1. Status and work log

State: **in progress**. The order of work follows the instruction of the owner:
the ablation runs first, structural changes after it.

| Phase | State | Result |
|---|---|---|
| 0. Read-only audit | done | See Part A. Delivered in the response on 2026-12-06 |
| 1. Worktree, branch, working files | done | This file and `metrics.json` |
| 2. Ablation: tasks, hidden tests, reference solutions, harness | not started | |
| 3. Ablation: pilots | not started | |
| 4. Ablation: 18 scored runs | not started | |
| 5. Ablation: scoring and decision | not started | |
| 6. Corrections of stale text (A1 to A16) | waiting for phase 5 | Not structural, but I hold them until the runs end, so that no load disturbs the runs |
| 7. Structural changes (B, D items) | waiting for phase 5 | Only the changes that the ablation result supports |
| 8. Mechanical checks (C items) | waiting for phase 5 | |
| 9. Metrics, graphs, final report | not started | |

### Work log (newest first)

- 2026-12-06 09:05 UTC. Created the worktree and the branch. Started the baseline `make check`
  to measure its duration. Wrote this file and `metrics.json`.
- 2026-12-06 09:00 UTC. Environment check. `claude` 2.1.331, Go 1.27.3, Java 21, `bwrap`
  present. 8 cores, 11 GB RAM. This limits the ablation to one run at a time.
- 2026-12-06 08:55 UTC. Found an older unmerged branch `ablation/cond-a` (2026-12-04). Its
  commit `083e12e` adds `cmd/archcheck` (1,177 lines) with dependency, boundary, migration,
  link, and parser checks. I did not create it and I leave it untouched. I review it in
  phase 8 before I write any check myself.

### Decisions taken

| Decision | Reason |
|---|---|
| One ablation run at a time | 11 GB RAM in total. Two `make check` runs at the same time risk memory exhaustion and timing failures in the runs |
| No heavy work in the worktree during the runs | The same reason. I only write text during the runs |
| Raw runs live outside the repository | `make check` runs `find . -name '*.go'`. Run copies inside the tree would break the `gofmt` check and `commentcheck` |
| Model `glm-5.4` for each run | The repository's own recall benchmark used this model (plan 007 acceptance) |
| Incidental product bug only reported, not fixed | Outside the scope of this work. See Part D |

## 2. Status by item

I update this table when an item changes. IDs come from Part A, Section A.7.

| ID | Item | State | Commit or note |
|---|---|---|---|
| A1 | Retire `BACKLOG.md`, update 4 pointers | open | |
| A2 | `CONTRIBUTING.md:39` test name | open | |
| A3 | `make check` comment in two places | open | |
| A4 | `docs/performance.md:258` limits | open | |
| A5 | `slim.go:83` "non-duplicate" | open | |
| A6 | `server.go:102-103` column lists | open | |
| A7 | Agent lists without OpenCode | open | |
| A8 | `testdata/README.md` agent directories | open | |
| A9 | `DB.md` five passages | open | |
| A10 | `ARCHITECTURE.md` five passages | open | |
| A11 | `plans/001:26`, `diagnose.go:224-225` | open | |
| A12 | `NOTES.md` resolved bullets | open | |
| A13 | Point-in-time reports to an archive | open | |
| A14 | 8 broken links | open | |
| A15 | CI and pull-request wording | open | |
| A16 | ADR status notes | open | |
| B1 to B8 | Consolidate or shorten | open | |
| C1 to C11 | Mechanical checks | open | |
| D1 to D6 | Move to on-demand documentation | open | |

## 3. Metrics

All numbers are in `audit/metrics.json`. Tokens are bytes ÷ 4. I ran no tokenizer.

| Key | Meaning |
|---|---|
| `baseline.inventory` | Sizes of the instruction files at `0d362ae` |
| `baseline.claims` | Claims by category (1,735 claims from the audit) |
| `baseline.enforcement` | Checks that exist at `0d362ae` |
| `ablation.*` | Protocol constants, per-run results, per-condition means, decision |
| `after.*` | The same measures after the changes |
| `graph.*` | The numbers that each graph shows |

## Part A. Baseline audit (read-only, 2026-12-05 and 2026-12-06)

This part is the state before any change. Line numbers refer to `0d362ae`.

### A.1 Summary

1. The always-loaded rules are cheap. `AGENTS.md` is 2,927 bytes, about 731 tokens. Of its
   25 claims, 9 are judgment rules that no test can replace, and 7 restate enforced behavior.
2. Two mandated reads cause almost all of the context cost. `AGENTS.md:2-3` ask each agent to
   read `MANIFESTO.md` and `NOTES.md`. Together they are 272,443 bytes, about 68k tokens.
   `NOTES.md` is 94% of that.
3. `NOTES.md` breaks its own rule. Its header says "a live file, not an archive"
   (`NOTES.md:13-14`). It is 257,291 bytes and 3,759 lines. Analysts estimate that about 61%
   is prunable and at most 11% is open working knowledge.
4. About half of all instruction claims repeat code or an enforced rule (Table A.2).
5. Code is well enforced. Text is not enforced at all. No test reads `AGENTS.md`,
   `MANIFESTO.md`, `NOTES.md`, `CONTRIBUTING.md`, or the skill. There is no link check and
   no doc-drift test.
6. Text drifts from code. Table A.3 lists 30 rows that I verified at `HEAD`.

### A.2 Claims by category

| Category | Claims | Share |
|---|---|---|
| Already mechanically enforced | 455 | 26% |
| Restates code or types | 356 | 21% |
| Mechanically enforceable | 86 | 5% |
| Discoverable context | 217 | 13% |
| Irreducible judgment | 358 | 21% |
| Obsolete or contradictory | 244 | 14% |
| Uncertain | 19 | 1% |
| Total | 1,735 | 100% |

The labels come from analyst subagents. 705 claims had an independent check: 507 confirmed,
193 partly, 3 refuted, 2 unverifiable. Among the verified "enforced" claims, 32 of 131 belong
in "Restates code or types".

### A.3 Text that contradicts code or other text

All rows are verified at `0d362ae`.

| # | Location | The text says | The code or other text shows | Fixed in |
|---|---|---|---|---|
| 1 | `CONTRIBUTING.md:39` | Run `TestJoinRebind` | No test has that name (`cmd/ohya/tailcat_join_test.go:137`, `:226`, `:274`) | |
| 2 | `CONTRIBUTING.md:13`; `README.md:537` | `make check` runs gofmt, tests, and vet | It also runs `commentcheck` (`Makefile:10`) | |
| 3 | `docs/performance.md:258` | Sync batches 8 MiB; record limit 1 MiB | `MaxBatchBytes = 64 << 20`; `DefaultMaxRecordBytes = 32 << 20` | |
| 4 | `DB.md:243-245` | Restart `ohya join` after a reallow | `TestPurgeReallowResumesRunningUploaderWithoutRestart` | |
| 5 | `DB.md:767`, `:773`, `:819`, `:1005` | Agent `'claude'` | The stored agent is `claude-code` | |
| 6 | `DB.md:999-1001` | `duplicate_of` carries no index | Migration 011 creates `events_duplicate_of` | |
| 7 | `DB.md:195-206` | List of tables | `local_ingest_devices` is missing | |
| 8 | `internal/mcpserver/server.go:102-103` | Column lists | `first_native_id`, `workspace_path`, `parser_version` are missing | |
| 9 | `internal/mcpserver/slim.go:83` | `events_settled` is "non-duplicate" | Migration 006 filters on idle time only | |
| 10 | `slim.go:58`; `skill.go:104`; `DB.md:624` | One recipe | Limits are 1000, 200, and 200 | |
| 11 | `skill.go:46`, `:77`; `slim.go:20`; `cmd/ohya/main.go:22`; `README.md:60`, `:121`, `:326` | Four agents | `events.Agents` lists five, with OpenCode | |
| 12 | `testdata/README.md:7-14` | Three agent directories | Four exist | |
| 13 | `ARCHITECTURE.md:9-10` | "Codex and the Pi agent are next" | Both are implemented (`:268`, `:296`) | |
| 14 | `ARCHITECTURE.md:529-530`, `:546-549`; `MANIFESTO.md:62` | TLC runs "in CI" | CI runs `make check` only, on manual dispatch | |
| 15 | `ARCHITECTURE.md:620-621` | Only the adapter imports the MCP SDK | `internal/setup` imports it in 3 files | |
| 16 | `docs/sync-protocol.md:381-382` | No `caps` offer at all | The offer always has at least two capabilities | |
| 17 | `plans/001:26`; `cmd/ohya/diagnose.go:224-225` | Remote status is not delivered | Delivered 2026-11-21 (`plans/001:3-4`) | |
| 18 | ADR 0013 `:178-180` | `MaxPurges = 0` | `MaxPurges=1` (`tla/SyncLiveness.cfg:5`) | |
| 19 | ADR 0014 `:96-97` | "No flag, no configuration" | `OHYA_UPLOAD_COMPRESSION=off` | |
| 20 | ADR 0017 `:3`, `:155-156` | "proposed"; macOS CI | The app exists; CI has no macOS job | |
| 21 | `NOTES.md:2233` | `make tla` covers Sync and Auth only | It also checks Registration | |
| 22 | `NOTES.md:2234-2236` | Five direct dependencies | Eight (`go.mod:5-14`) | |
| 23 | `NOTES.md:3453-3454` | CI on macOS runs `xcrun swift test` | No macOS job exists | |
| 24 | `NOTES.md:1768-1774` | Milestones 5 and 6 are open | All six are delivered | |
| 25 | `BACKLOG.md` and 4 pointers | A live work order | All items are delivered or closed | |
| 26 | `MANIFESTO.md:203`, `:266` | "Pull request" | 0 of 573 commit subjects name a pull request | |
| 27 | `docs/perf-report-2026-12-01.md:47` | Link `NOTES.md#L163-L168` | The anchor points to unrelated text | |
| 28 | `README.md:234-235` | Deletion after 30 days by default | `NOTES.md:22` marks it unverified | |
| 29 | `docs/reference.md:953-954`, `:995-996`, `:1140-1142` | No release assets; no tap | 19 tags exist; the other document speaks of published downloads | |
| 30 | `CONTRIBUTING.md:178-183` | Table of approved directives | It lacks `internal/setup/pi.go:13` | |

### A.4 `AGENTS.md`, claim by claim

| Line | Claim | Category |
|---|---|---|
| L2 | Always read `MANIFESTO.md` | Context (mandated) |
| L3 | Check `NOTES.md` at the start; record findings; prune | Context (mandated) and judgment |
| L4 | Mission | Judgment |
| L5 | Inspect before editing; nested `AGENTS.md` | Judgment; the nested-file clause is dormant |
| L6 | Architecture summary | Restates code |
| L7 | Domain terms | Restates code and judgment |
| L8 | KISS, DRY, YAGNI | Judgment |
| L9 | No explanatory comments | Enforced |
| L10 | Preserve directives, legal notices, immutable files | Enforced in part |
| L11 | No quick fixes | Judgment |
| L12 | Keep boundaries clear | Enforceable |
| L13 | Preserve transcripts; no LLMs | Enforced in part and judgment |
| L14 | Idempotent sync | Enforced |
| L15 | Handle partial lines, truncation, retries, crashes | Enforced |
| L16 | Treat content and SQL as untrusted | Enforced |
| L17 | Model-check with TLA+/TLC | Enforceable in part and judgment |
| L18 | Add tests; fuzz | Enforced in part and judgment |
| L19 | Run `gofmt` and `make check` | Enforced |
| L20 | Update docs | Enforceable |
| L21 | No new dependencies without evidence | Enforceable in part and judgment |
| L22 | Preserve unrelated edits; never fabricate results | Judgment |
| L23 | Commit continuously | Judgment |
| L24 | No unrelated changes in commits; do not push | Judgment; push is enforceable |

### A.5 Enforcement at the baseline

| Mechanism | Location | Covers | Gap |
|---|---|---|---|
| gofmt | `Makefile:7` | Go formatting | None |
| `go test` | `Makefile:8` | 1,339 test functions; 17 fuzz seeds | FTS5 tests skip silently without the tag |
| `go vet` | `Makefile:9` | Static analysis | None |
| `commentcheck` | `Makefile:10` | Comments in Go files | Go only |
| `make check-race` | `Makefile:12-13` | Race detector | Not in `make check` |
| `make tla` | `Makefile:53-54` | 3 modules, 6 configs | Manual; about 13 minutes |
| CI | `.github/workflows/ci.yml:2` | `make check` | Manual dispatch only |
| Migration checksum | `internal/store/migrate.go:122-128` | Applied migrations | None |
| MCP prompt budgets | `server_test.go:90`; `slim_test.go:35-36` | Prompt size | None |
| Git hooks | None | | |
| Markdown checks | None | | No link check, no lint, no drift test |

### A.6 Context cost at the baseline

| Item | Bytes | Tokens (estimate) |
|---|---|---|
| `CLAUDE.md` + `AGENTS.md` | 2,938 | 734 |
| `MANIFESTO.md` | 15,152 | 3,788 |
| `NOTES.md`, first 2,000 lines | 142,667 | 35,667 |
| `NOTES.md`, full | 257,291 | 64,323 |
| MCP prompt, default | about 7,850 | about 1,963 |

### A.7 Recommendations

Effort: S is one hour or less, M is one day or less, L is more than one day.

| ID | Item | Action | Effort | Risk |
|---|---|---|---|---|
| A1 | `BACKLOG.md` | Retire; update pointers | S | Low |
| A2 | `CONTRIBUTING.md:39` | Use a real test name | S | Low |
| A3 | Two `make check` comments | Add `commentcheck` | S | Low |
| A4 | `docs/performance.md:258` | Correct the limits | S | Low |
| A5 | `slim.go:83` | Remove "non-duplicate" | S | Low |
| A6 | `server.go:102-103` | Add the missing columns | S | Low |
| A7 | Agent lists | Add OpenCode | S | Low |
| A8 | `testdata/README.md` | Add `antigravity/` | S | Low |
| A9 | `DB.md` | Correct five passages | M | Low |
| A10 | `ARCHITECTURE.md` | Correct five passages | S | Low |
| A11 | Plan 001 and the diagnose hint | Update | S | Low |
| A12 | `NOTES.md` | Prune resolved bullets | M | Low |
| A13 | Five point-in-time reports | Move to an archive | S | Low |
| A14 | 8 links | Remove or retarget | S | Low |
| A15 | CI and pull-request wording | Align with one process | S | Low |
| A16 | ADR 0013, 0014, 0017 | Add dated status notes | S | Low |
| B1 | `AGENTS.md` | Four small edits | S | Low |
| B2 | `MANIFESTO.md` | Extract a summary of at most 60 lines | M | Medium |
| B3 | `CONTRIBUTING.md` | Remove four blocks that restate code | S | Low |
| B4 | Skill and release log | Shorten the skill; move the log | S | Low |
| B5 | Reading lists | Keep one list | S | Low |
| B6 | Repeated rules | State each rule once | M | Low |
| B7 | `docs/performance.md` | Split budgets from archive | M | Low |
| B8 | Limits in prose | Generate or test the tables | M | Low |
| C1 | Link check | `cmd/linkcheck` in `make check` | S | Low |
| C2 | Doc check | Test names, migration names, schema version, usage lines | M | Low |
| C3 | Notes lint | Size cap and date rule | S | Low |
| C4 | Directive table, ADR index | Two tests | S | Low |
| C5 | Import boundaries | One test | S | Low |
| C6 | `go.mod` allowlist, PRAGMA scan, FTS5 guard | Three tests | S | Low |
| C7 | Shipped text | Drift test; one recipe source; render limits | M | Low |
| C8 | `commentcheck` for other languages | Extend the checker | M | Low |
| C9 | Numbers in documents | Sync tests or generated tables | M | Medium |
| C10 | Release subcommands | Script for the skill | L | Medium |
| C11 | Pre-push hook | Opt-in hook | S | Low |
| D1 | `MANIFESTO.md` | On demand after B2 | S | Medium |
| D2 | `NOTES.md` history | On demand | M | Medium |
| D3 | Plans | Mark as archival | S | Low |
| D4 | `memory-e2e` notes | Move next to the code | S | Low |
| D5 | Release log | Move to an evidence file | S | Low |
| D6 | MCP description | Slim as default | S | High |

## Part B. Ablation experiment

To be written. The protocol is fixed before the first scored run and lives in
`audit/ablation/PROTOCOL.md`.

## Part C. Changes

To be written. One entry for each commit.

## Part D. Risks, open questions, and incidental findings

### Incidental findings (outside the scope of this work)

- The shipped `sql` tool rejects a query that combines a column alias in the select list
  with a table-qualified column in `GROUP BY`. Example that fails: `SELECT s.agent AS a,
  count(*) AS n FROM sessions GROUP BY s.agent`. The same query without the alias `AS a`
  works. Error text: "no such column: s.agent". Observed on 2026-12-06 against the local hub.
- The old branch `ablation/cond-a` holds an unmerged `cmd/archcheck`. No tracked document
  mentions it.
