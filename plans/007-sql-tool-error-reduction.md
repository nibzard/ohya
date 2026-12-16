# Plan 007 — Reduce SQL tool failures for agents

Written 2026-12-04. Revised 2026-12-04 after a review of the run traces.

Status (2026-12-05): the five workstreams are integrated in `afe2655`.
The book-location question accepts the original upload and copied file.
Regrading the baseline gives 41 correct answers out of 42. The matched
acceptance run finished and missed the error and wall-time targets.

On the merged binary, a 60,000-hit fixture measured a median of 72.2 ms
with the outside sort and 0.4 ms with the bounded recent-hit recipe.

Baseline run: `recall-runs/20261204T0015Z-ohya` (local, not committed).

- Harness: `bf3371a` with uncommitted changes (see E4).
- Server: `ohya` v0.8.6 (`7c27a6d`), schema 15.
- Model: `glm-5.4`. Arm: ohya only. 7 questions × 6 repeats = 42 runs,
  run in sequence, 10-minute timeout.
- Hub: the live `~/.ohya/hub.db`, about 3.59 million events and 8,397
  sessions at the time of the run.

## Evidence

Each error below is matched to the query that caused it in the run's
`stream.jsonl` files. The run had 83 errors in 42 runs, about 2 per run.

| Class | Count | Notes |
| --- | --- | --- |
| Execution deadline (5 s) | 48 | 31 have FTS `MATCH` in the query |
| FTS term errors | 16 | 8 `syntax error near "/"`; 8 reported as `no such column` |
| Bad column or alias | 14 | see E1 |
| `snippet()` column index out of range | 4 | `snippet(events_fts, 5, ...)` |
| `no such function: strfmt` | 1 | not in scope |

The hardest question (`l2-interrupt-bug`) averaged 36 calls and 22 errors
over six runs. It also had the only ohya timeout.

### Deadline errors

The main shape is an FTS lookup that sorts outside the FTS subquery:

```sql
SELECT e.id, substr(e.text, 1, 400) FROM events e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'reservation')
ORDER BY e.time_ms DESC LIMIT 40
```

The query plan has no full scan:

```text
SEARCH e USING INTEGER PRIMARY KEY (rowid=?)
LIST SUBQUERY 1
  SCAN events_fts VIRTUAL TABLE INDEX 0:M1
USE TEMP B-TREE FOR ORDER BY
```

The cost comes from the sort. SQLite reads one `events` row for each FTS hit
before it can apply `LIMIT`. Measured on the hub with the `sqlite3` CLI
(2026-12-04, cold page cache unless noted):

| FTS term | Hits | Sort outside subquery | `ORDER BY rowid DESC LIMIT 40` inside | `ORDER BY rank LIMIT 40` inside |
| --- | --- | --- | --- | --- |
| `T113` | 3,227 | 0.01 s | — | — |
| `reservation` | 26,472 | 9.40 s | — | — |
| `deep` | 92,724 | 22.67 s | 0.00 s | 1.52 s |
| `the` | — | stopped after more than 80 s | 0.00 s | 1.49 s |

A second `reservation AND (...)` query with 18,862 hits took 0.12 s with a
warm cache. Page-cache state changes timings by about two orders of
magnitude.

Other deadline shapes: `LIKE` on `events.text` (17), joins of `sessions` to
`events_settled` filtered on `s.repo` (7), and one `count()`.

The existing deadline hint misfires on `events_settled`. The view selects
`e.raw_json` (`internal/store/migrations/006_events_settled_view.sql`), so
the authorizer reports a `raw_json` read for every query on the view.
`deadlineHint()` then returns `hintRawJSON`, even for a plain `count(*)`.
Seven errors got this wrong hint.

The 2026-12-03 census in `notes-archive-2026-12-16.md` records a second shape: paging `events`
with `session_id IN (...) AND time_ms >= ... ORDER BY id LIMIT n` picks
`events_session_time` and a temporary B-tree sort, and hits the deadline.

### FTS term errors

FTS5 reports some punctuation errors as column errors. Verified with the
`sqlite3` CLI:

| `MATCH` argument | Error |
| --- | --- |
| `'auth/refresh'` | `fts5: syntax error near "/"` |
| `'a.b'` | `fts5: syntax error near "."` |
| `'auth-refresh'` | `no such column: refresh` |
| `'foo:bar'` | `no such column: foo` |
| `'"auth/refresh"'` | matches |

In the run, `MATCH 'deep-sprinter'` produced `no such column: sprinter` six
times. `twice-counted` and `run-tlc` produced the other two.

### Bad column or alias errors

| Name | Count | Cause |
| --- | --- | --- |
| `first_event_at_ms`, `s.first_event_at_ms` | 4 | guessed name; the real column is `sessions.started_at_ms` |
| `e.device_id`, `e.first_prompt` | 4 | real columns of `sessions`, not `events` |
| `e.text`, `session_id` | 2 | column of `events` used in a query on `sessions` only |
| `s.id` | 1 | alias `s` not defined in `FROM` |
| `events_fts` | 1 | `events_fts MATCH` without `events_fts` in `FROM` |
| `pos` | 2 | recursive CTE written without `FROM p` |

### Gaps in the evidence

- The run has no server usage records (`usage.jsonl` phase timings) for
  the 42 agent runs. Only the resolver's 16 records exist. So the run cannot
  show whether a deadline came from query work or from waiting for a reader.
- The hub is live. FTS hit counts grow between runs, and the cost of the
  main deadline shape grows with them.

### Result size

In this run, ohya returned about as many result bytes as the raw arm
(4.2 MB against 4.3 MB). Result size is not a lever for this bench. Outside
the bench, the 2026-12-03 census in `notes-archive-2026-12-16.md` shows 21 errors with the
text `string or blob too big` in 7 days. They are not result-size errors:
the reader limits one stored value to 4 MiB, and each of these queries read
a stored value above the limit. No result was truncated. This plan does
not address them. `docs/sql-tool-field-errors-2026-12-05.md` has the
evidence for them and for the deadline shapes of the field.

## Goal

Cut SQL errors per run, and deadline errors in particular, on the same
question set. Keep the answers correct. Add no new MCP tools, no model
calls, and no new dependencies.

## Non-goals

- No automatic rewriting of agent SQL. The tool reports errors and hints;
  it does not change query meaning.
- No new output caps. The existing 256 KiB cap stays.
- No changes to the read-only authorizer or the deadline value.
- No SQL parser for `FROM` and `JOIN` clauses.
- No hints for alias mistakes (`s.id`, `pos`) or unknown functions.

## Workstreams

### E4 — Harness fixes before the re-measure

The harness restricts built-in tools per arm, skips the canary preflight
for live questions, and supports the `atuin` arm. It saves server usage
records with deadline phase timings and records hub event and session
counts in the manifest. The local `l3-book-location` question has two
valid paths with evidence markers. The acceptance run uses the live hub,
one arm at a time, and the same model as the baseline.

### E2 — FTS term hints (`internal/mcpserver/query.go`)

When the query uses `MATCH` and the error is either:

- `fts5: syntax error near "<c>"`, or
- `no such column: <name>` where `<name>` appears inside a `MATCH` string
  literal,

append one line that names the failing term and its quoted form. For
example: `FTS term deep-sprinter: write MATCH '"deep-sprinter"'; FTS5 reads
- and : as operators`. Do not change the match semantics.

The `no such column` branch must take precedence over E1.

Tests:

- Regression tests for `/`, `.`, `-`, and `:` in terms, with the real error
  text of each case as listed in the evidence.
- A test that a real bad column next to a `MATCH` clause still gets the E1
  hint.
- A fuzz target for the term extractor on random punctuation and quoting.
  It checks for no panic and that the original SQLite text stays in the
  error.

### E3a — Correct the `events_settled` deadline hint

Make `deadlineHint()` treat a `raw_json` read that comes only from the
`events_settled` projection as no `raw_json` read. Choose the mechanism from
what the authorizer reports for view columns. Do not match on query text.

Test: a deadline on `SELECT count(*) FROM events_settled ...` gets the count
hint, not `hintRawJSON`.

### E3b — Bounded FTS recipe and sort hint

1. Change the FTS recipes in `internal/setup/skill.go`,
   `internal/mcpserver/slim.go`, and `DB.md` to apply the `LIMIT` inside the
   FTS subquery:

   ```sql
   SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time,
          substr(e.text, 1, 400) AS excerpt
   FROM events_settled e
   WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'reservation'
                  ORDER BY rowid DESC LIMIT 200)
   ORDER BY e.time_ms DESC LIMIT 40;
   ```

   `rowid` follows ingest order, not `time_ms`. Events from a device that
   syncs late can be out of order. The recipe text must say that the
   subquery returns the newest ingested hits, and the outer `ORDER BY
   time_ms` sorts only that bounded set. Keep the `ORDER BY rank` recipe for
   relevance.
2. Add a deadline hint for queries that read `events_fts` and sort or join
   `events` outside the FTS subquery: "sort inside the FTS subquery: `ORDER
   BY rowid DESC LIMIT n` or `ORDER BY rank LIMIT n`".
3. Add a recipe for paging one or more sessions by `id` that avoids the
   temporary B-tree shape in the `notes-archive-2026-12-16.md` census. Capture its `EXPLAIN
   QUERY PLAN` first.
4. Add an index only if a captured plan shows a full scan on a hot filter.
   An index cannot fix the main deadline shape, because its cost is the
   per-hit row read. Each new index needs a migration, a schema note in
   `DB.md`, an ADR (architecture decision record) entry, and an ingest-time
   measurement.

Tests:

- A recipe test that each published FTS recipe puts a `LIMIT` inside the
  `events_fts` subquery or orders by `rank`. A query-plan test cannot catch
  this shape, because its plan has no full scan.
- A perf test with `perf/recallduration` on a fixture with many hits for
  one term (at least 50,000). The bounded recipe must finish well under the
  deadline. Measure before and after.
- A test for the new hint branch.

### E1 — Actionable column errors (`internal/mcpserver/query.go`)

When SQLite reports `no such column: X` and E2 does not apply, look up the
unqualified name of `X` across the queryable schema with `pragma_table_info`
(tables and views that the read-only authorizer permits). Then append one
line:

- If the name exists in other tables, name them. For example:
  `device_id is a column of sessions; join sessions s ON s.id = e.session_id`.
- Otherwise, name the closest column by edit distance, if one is close. For
  example: `first_event_at_ms: did you mean sessions.started_at_ms?`

Also add a one-line hint for `snippet()` and `highlight()` column-index
errors: `events_fts has one column; use index 0`.

Tests:

- A table-driven test for each name in the evidence table that has a real
  column to name. The hint must name that column and its table.
- A test that alias mistakes (`s.id` without alias `s`) give no misleading
  hint.
- A fuzz target that feeds random identifiers. It checks for no panic and
  that the original SQLite text stays in the error.

## Acceptance

Run the ohya arm on the same seven questions, six repeats, one arm at a
time, with the same model and a 10-minute timeout. Use the live hub for
both runs and record its event and session counts. Compare with run
`20261204T0015Z-ohya`.

- SQL errors per run fall by at least 50%.
- Deadline errors fall by at least 50%.
- FTS term errors fall to at most 2.
- Correct answers do not fall below the regraded baseline of 41 out of 42.
- Median wall time does not rise on any question.
- Each remaining deadline has phase timings from the server usage records.

Report the numbers in the run's `report.md`, including runs that fail.

### December 5 result

The `glm-5.4` run `20261205T094839Z-plan007-acceptance` finished all
42 trials with the merged binary. It used the live hub, which had
3.64 to 3.65 million events and 8,460 to 8,465 sessions during the run.
The benchmark resumed after provider rate limits. Eight completed trials
included a provider retry, compared with one in the baseline.

| Criterion | Regraded baseline | Acceptance run | Result |
| --- | ---: | ---: | --- |
| SQL errors | 83 | 81 | Missed |
| SQL deadlines | 48 | 34 | Missed |
| Full-text search term errors | 16 | At least 19 | Missed |
| Correct answers | 41 of 42 | 41 of 42 | Met |
| Questions with higher median wall time | — | 4 of 7 | Missed |
| Deadlines with phase timings | — | 34 of 34 | Met |

At least 19 errors received the full-text search term hint. All 34
deadline timings were spent mainly waiting for the first row. Of those
queries, 18 combined `LIKE` and `ORDER BY` without `MATCH`, and 13
combined `MATCH` and `ORDER BY`. The next change should address how
agents choose and bound the queries. Measure retries and query shapes
before adding more error hints.

### Follow-up query replay

All 18 original `LIKE` and `ORDER BY` queries hit the five-second
deadline again. The rewrites used whole-word full-text anchors and a
1,000-row candidate limit, then kept the original substring filters.
They took 48 to 1,804 ms with a median of 384 ms. Sixteen returned rows.
Five returned the exact event cited in the corresponding benchmark
answer. A second replay scoped the original queries to each answer's
known session. All 18 finished, and nine returned the cited event.
That second replay supplied a session that a live agent would need to
discover first.

The default recipe now shows both parts of the search. Use full-text
search to bound discovery, then verify the exact text. If evidence is
missing, narrow to a likely session and time range before trying the
substring filter again. The replay measured query behavior without
running another model benchmark.

## Order

1. E4, so the measurement is clean and has phase timings.
2. E2, because E1 depends on its precedence rule.
3. E3a, a small fix to an existing hint.
4. E3b, the largest expected effect on deadlines.
5. E1.

Measure after steps 3, 4, and 5.

## Risks

- Hints add tokens to every error. Keep each hint to one line.
- `rowid` order is not time order. A bounded recipe can miss an older event
  that a late sync inserted with a high `rowid`, or a newer event with a
  low one. Tell agents to widen the inner `LIMIT` or use `rank` when the
  order matters.
- An index adds write cost on sync. Measure ingest time before merging one.
- Benchmark noise: six repeats for each question can miss small changes.
  Treat differences under one correct answer as noise. Page-cache state
  changes query time by up to two orders of magnitude, so do not compare
  single timings.

## Documentation and tests

Each workstream needs parser or SQLite tests as the repo rules require, and
a fuzz target for the risky parsing. Update `DB.md`, the skill text, the
slim recipes, and the reference docs in the same change as the behavior.
Add an ADR only if E3b adds an index.
