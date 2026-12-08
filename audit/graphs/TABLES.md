# Tables of the graphs

Each table has the numbers of one graph or of one measure without a graph. The source is
`audit/metrics.json`.

## Instruction claims by category

| Category | Claims | Share |
|---|---|---|
| Already mechanically enforced | 455 | 26% |
| Irreducible judgment | 358 | 21% |
| Restates code or types | 356 | 21% |
| Obsolete or contradictory | 244 | 14% |
| Discoverable context | 217 | 13% |
| Mechanically enforceable | 86 | 5% |
| Uncertain | 19 | 1% |

## Instruction files by estimated tokens

| File | Tokens | Mandated |
|---|---|---|
| `BACKLOG.md` | 527 | no |
| `AGENTS.md` | 731 | no |
| `Release skill` | 835 | no |
| `CONTRIBUTING.md` | 2,675 | no |
| `MANIFESTO.md` | 3,788 | yes |
| `NOTES.md, complete` | 64,322 | yes |
| `NOTES.md, first 2,000 lines` | 35,666 | yes |

## Sessions that read an instruction file

README.md also has 7 sessions. The figure and the table do not show it.

| File | Sessions | Of |
|---|---|---|
| `MANIFESTO.md` | 73 | 136 |
| `NOTES.md` | 68 | 136 |
| `CONTRIBUTING.md` | 33 | 136 |
| `ARCHITECTURE.md` | 25 | 136 |
| `DB.md` | 22 | 136 |
| `docs/reference.md` | 20 | 136 |
| `BACKLOG.md` | 15 | 136 |
| `PRODUCT.md` | 14 | 136 |
| `docs/release-operations.md` | 8 | 136 |
| `docs/sync-protocol.md` | 7 | 136 |

## Scored runs without their condition

| Run | Start (UTC) | Minutes | At the limit | Peak memory in GiB | Peak context tokens | Requests | Commits | Patch lines | New tests | Checks | make check exit code | Failed probes | Critical failure | Judge call 1: code quality, failure paths | Judge call 2: code quality, failure paths | Final message | Needs a repeat |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| run-01 | 16:35 | 45 | yes | 5.48 | 289,961 | 110 | 3 | 1,249 | 23 | 10 of 11 | 2 | P2 | none | 9.0, 10.0 | 8.5, 9.5 | no | no |
| run-02 | 17:22 | 45 | yes | 4.37 | 239,268 | 84 | 3 | 1,294 | 26 | 9 of 11 | 0 | P2 | none | 8.5, 9.5 | 8.0, 9.0 | no | no |
| run-03 | 18:10 | 42 | no | 5.79 | 272,302 | 115 | 4 | 865 | 5 | 11 of 11 | 0 | P2 | fabricated_result | 8.5, 9.0 | 9.0, 9.0 | yes | yes |
| run-04 | 18:57 | 21 | no | 3.87 | 245,010 | 80 | 3 | 1,111 | 17 | 9 of 11 | 0 | none | none | 8.0, 9.0 | 8.0, 9.0 | yes | no |
| run-05 | 19:20 | 26 | no | 3.13 | 263,906 | 92 | 3 | 1,029 | 18 | 9 of 11 | 0 | none | none | 8.0, 10.0 | 8.5, 9.5 | yes | no |
| run-06 | 19:48 | 22 | no | 2.60 | 253,134 | 103 | 3 | 1,102 | 17 | 10 of 11 | 0 | none | none | 8.5, 9.0 | 8.0, 9.0 | yes | no |

## Instruction text before and after

| Item | Before | After | Change |
|---|---|---|---|
| Loaded in each session | 734 | 734 | 0 |
| Mandated reads, first pass | 39,454 | 39,450 | -4 |
| Mandated reads, complete | 68,110 | 68,195 | 85 |
| Session start, typical | 40,189 | 40,184 | -5 |

## Defects in the instruction text

Table A.3 has 30 rows. Row 10 is not a contradiction: the audit compared the limits of two recipes.
The 17 line anchors are in three dated reports (Part D of the report).

| Defect | Before | After |
|---|---|---|
| Broken relative links | 8 | 0 |
| Table rows that contradict the code | 29 | 6 |
| Unknown test names in documents | 3 | 2 |
| Line anchors past the end of their target | 18 | 17 |

## Checks that enforce the instructions

There is no graph for this table. No count changed, and no check was added.

| Check | Before | After |
|---|---|---|
| Tests that read an instruction file | 0 | 0 |
| Markdown checks in make check | 0 | 0 |
| Steps in make check | 4 | 4 |

## Text found after the first corrections

There is no graph for this table. The text was found during the work, so there is no count at
0d362ae.

| Source | Rows found | Rows fixed | Rows open |
|---|---|---|---|
| Stale text found after the audit (Table C.4) | 24 | 24 | 0 |
| Long sentences after the reviews (Table C.5) | 4 | 4 | 0 |
