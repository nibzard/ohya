# Implementation plans

| Plan | Priority | Dependencies | Status |
| --- | --- | --- | --- |
| [001: Runtime observability](001-runtime-observability.md) | P1 | None; six ordered milestones inside the spec | IMPLEMENTED — milestones 1–6 done (including `ohya status --remote` and `Auth.tla` `ReadDiagnostics`) |
| [002: Usage and friction instrumentation](002-usage-instrumentation.md) | P1 | 001 milestones 1–3 | IN DELIVERY — usage record, `ohya usage`, ADR 0010, remote client record done (T092, T094, T095, T108); baseline (T099) open |
| [003: Recall tool improvements](003-recall-tool-improvements.md) | P2 | 002 baseline (R1 is independent) | IN DELIVERY — R1, R2, R5 done (T103, T104, T107); R3 (T105) and R4 (T106) open |
| [004: Storage efficiency](004-storage-efficiency.md) | P2 cheap items; rest deferred | S1–S3 none; D1–D3 need the 002 acceptance gate | S1–S3 done. Reader benchmark covers memory, disk and synthetic writes. T099 still gates D1–D3. |
| [005: macOS menu bar app](005-macos-menubar.md) | P2 | M5.2 needs Apple Developer ID signing on macOS | IN DELIVERY — v0.8.6 includes the verified universal disk image. Clean-account first launch, signing, notarization, and cask publication remain open. |
| [006: Pull-path recall upgrades](006-pull-path-recall-upgrades.md) | P2 | None | IMPLEMENTED — the recall benchmark (F1f) and optional menu bar handoff (R1d) remain open. |
| [007: SQL tool error reduction](007-sql-tool-error-reduction.md) | P1 | None | ACCEPTANCE MISSED — SQL errors fell from 83 to 81 and deadlines from 48 to 34. Accuracy stayed at 41 of 42. |
| [008: L1 information scent, chunked re-derivation, and gated search ergonomics](008-l1-scent-and-search-ergonomics.md) | P0 (W1), P1 (W2–W3), P2 (W4) | W3 Step 2 gated on frontier + baseline-build (`2ec951d`) recall-bench | IN DELIVERY — W1, W2, and W4 are on `main` (2026-12-07). The live hub pass (W1) ran from 2026-12-07 23:48 to 2026-12-08 00:10; `ohya doctor --deep` on the live hub waits for free disk, and the benchmark gate (W3 Step 1) waits for the owner. |
| [009: Hosted hub](009-hosted-hub.md) | Proposed | Cost and recovery pilot before launch | IN DELIVERY — Milestones 1–6 implemented across `ohya` (`feat/hosted-hub`) and `ohya-cloud`; Milestone 7 live pilot gates remain for operator |
| [010: CLI-first macOS installation and updates](010-macos-unified-install-and-updates.md) | P2 | None | Accepted — public formula, optional app, and explicit migration approval |
| [011: Offline recall for a device of a remote hub](011-offline-recall.md) | P1 (G1, G2), P2 (G3), P3 (G4) | G3 and G4 need an ADR | Proposed |

Plan 001 was written against `33df75d` on 2026-11-15. Implement local collection before remote aggregates; measure overhead before optimizing product behavior. Its milestones 1–4 shipped on 2026-11-16 and 2026-11-17.

Order of work (2026-11-16): instrumentation first (001 milestones 1–4 and 6, then 002), then cheap storage items (004 S1–S3) in parallel, then tool improvements (003) guided by usage data. Larger storage changes (004 D1–D3) wait for the 002 acceptance gate. Plan 002 keeps a field classification so anonymized, opt-in telemetry can be added later; no exporter is planned now.
