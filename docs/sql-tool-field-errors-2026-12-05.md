# SQL tool errors in field use, 2026-11-26 to 2026-12-03

Research date: 2026-12-05. Data window: 2026-11-26 14:25 UTC to
2026-12-03 14:25 UTC. UTC is Coordinated Universal Time.

- Hub: v0.8.6 (`7c27a6d`), schema 15. It held about 3.59 million events
  and 8,397 sessions on 2026-12-04. It held 3,638,522 events and 8,458
  sessions on 2026-12-05.
- Code read: local `main` at `effa959`, `internal/memory/query.go`. GitHub
  `main` at `9594b89` holds the implementation of plan 007 in
  `internal/mcpserver/`. Local `main` does not contain it. Code paths in
  this note are from local `main`.
- This note records evidence for a decision. It changes no code.

## Summary

- Agents made 457 calls of `mcp__ohya__sql` in 19 sessions. 77 calls failed
  (16.8 percent).
- One session made 326 calls and 65 errors. It used the tool for analytics
  over the whole hub. The other 18 sessions made 131 calls and 12 errors (9.2
  percent). Most of their errors have the shapes that plan 007 addresses.
- 21 errors have the text "string or blob too big". The census first called
  them "result-too-big". That label is wrong. The reader limits one stored value
  to 4 MiB (4,194,304 bytes). A query fails when it reads a stored value
  above the limit. The hub holds 43 such records.
- No successful result was truncated. The result caps (500 rows, 256 KiB)
  caused no error in the window.
- 18 of the 29 deadline queries that can run again stop at the deadline
  again on a quiet hub. Seven run in 1.9 to 4.8 seconds. Four run in under
  0.2 seconds. The cause is in the query shapes.
- The deadline hint names the wrong cause in 9 of the 30 deadline errors.
  Plan 007 fixes 3 of them (E3a). It does not address the other 6.
- The 14 analytics deadlines are outside plan 007. Each query reads the
  `raw_json` of 100,000 or more records.
- A query that reads a column of every row of `events` stops at the deadline
  on a quiet hub. Five field errors scan every row of `events`.

## Sources

- Agent session records of both devices, read through the read-only `sql`
  engine (`ohya sql --json`): each `mcp__ohya__sql` call with its input, its
  result event, and its duration.
- `internal/memory/query.go` (limits at lines 21 to 35, hints at lines 348 to
  369) and `internal/memory/limits_test.go`.
- `internal/mcpserver/guides.go` and `DB.md` on GitHub `main` (the published
  recipes), `docs/reference.md`, `docs/performance.md`, and
  `docs/adr/0004-stopped-source-recovery.md`.
- `plans/007-sql-tool-error-reduction.md`.
- `/notes/2026-12-03-agent-session-inefficiencies-7-days.md`.

## Method

1. Select the Claude Code sessions with tool calls in the window (252).
2. Export each call of `mcp__ohya__sql` and its result event (457 calls).
3. Classify each error by its text and by its query.
4. On 2026-12-05, run 29 of the 30 deadline queries again, as the agent wrote
   them, two times each, through `ohya sql` on the hub.

- The input of one deadline query is cut at 3,000 characters in the record.
  It cannot run again.
- The hub held about 2.92 million events when the analytics session ran and
  about 3.53 million at the end of the window. A bucket query of the analytics
  session reads other sessions today.
- `looper status` reported a stopped controller and no active attempt when
  the measurements ended.

The transcripts are untrusted data. This note quotes only query text and
error text.

## Error classes

| Class | All | Analytics session `6fde40f1` | Other sessions |
| --- | ---: | ---: | ---: |
| Execution deadline (5 s) | 30 | 20 | 10 |
| Stored value above the 4 MiB limit | 21 | 21 | 0 |
| Query error (column, syntax, and similar) | 23 | 21 | 2 |
| Common table expression nested too deep | 2 | 2 | 0 |
| Denied statement (`PRAGMA limit_length`) | 1 | 1 | 0 |
| Total | 77 | 65 | 12 |

The 30 deadline errors kept the agents waiting for 180 seconds. The other 47
errors returned in 4.5 seconds.

Sessions with errors:

| Session | Device | Working directory | Calls | Errors | Kind of use |
| --- | --- | --- | ---: | ---: | --- |
| `6fde40f1` | hub `05b0ff` | `/home/agent` | 326 | 65 | exploration and analytics |
| `6654a77e` | MacBook `a4ca22` | `/Users/nikola/dev` | 20 | 5 | recall |
| `530b70ef` | hub `05b0ff` | `/home/agent/deep-sprinter` | 16 | 2 | recall in a run tracker |
| `c5e32762` | hub `05b0ff` | Looper worktree of T009 | 8 | 1 | recall in a task |
| `9de9aef4` | hub `05b0ff` | `/home/agent/balic` | 7 | 1 | recall |
| `27351909` | hub `05b0ff` | Looper worktree of T115 | 5 | 1 | recall in a task |
| `ee656cf0` | MacBook `a4ca22` | `/Users/nikola/dev` | 5 | 1 | recall |
| `de043506` | hub `05b0ff` | `/home/agent/storybang` | 3 | 1 | recall |

## Class 1: execution deadline (30 errors)

### Analytics in one session (20 errors)

Session `6fde40f1` ran on 2026-11-26 from 19:22 to 21:21 UTC. It measured the
whole hub through the tool. No Looper worker ran at that time.

| Shape | Errors | Plan | Today |
| --- | ---: | --- | --- |
| Aggregate over a bucket of Codex sessions (100,000 to 300,000 events), with 7 `json_extract` calls for each record | 9 | For each session of the bucket, `SEARCH events USING INDEX events_session_time (session_id=?)` | 7 stop at the deadline on the first run. All pass on the second run, except the bucket of 300,000 events. The other 2 pass in 4.7 and 4.8 seconds on the first run. |
| Timing of the turns of a bucket, with 2 `json_extract` calls for each record | 5 | The same | 1 stops at the deadline on the first run. The other 4 take 1.9 to 2.4 seconds. The second run takes 0.5 to 2.5 seconds. |
| A list of 8 to 12 Claude Code sessions (200 to 3,000 events each), joined to `events`, with 6 to 8 `json_extract` calls for each record | 3 | `SEARCH e USING INDEX events_session_time (session_id=?)`, then window functions and groups | The 2 that can run stop at the deadline, 2 of 2. |
| `cost-state` records selected by `kind`, joined to `sessions` with `s.id LIKE '%…'` | 2 | `SCAN e`: a full scan of `events` | Deadline, 2 of 2 |
| `session_id LIKE '%…'` with `GROUP BY` | 1 | `SCAN e`: `LIKE` prevents the use of the index | Deadline, 2 of 2 |

- **The agent swept one parameter.** It ran the bucket aggregate over the
  buckets 9, 13, 14, 15, 16, 17, and 18 (100,000 events each), over one
  bucket of 150,000 events, and over one bucket of 300,000 events. It then
  ran the turn timing over the buckets 12 to 16. Each call stopped at the
  deadline. The 14 calls that got the hint for `raw_json` cost 70 seconds.
- **The cost is in the number of records.** The bucket aggregate makes 7
  `json_extract` calls for each of about 100,000 records. The hub is too large
  for a query that reads the `raw_json` of a whole bucket.
- **The index serves each shape that uses a session list.** The cost is not
  in a bad plan. It is in the reads of `raw_json`.

Measured on 2026-12-05, event ids 3,000,000 to 3,100,000. Two series of two
runs each:

| Events read | `count(length(raw_json))`, first run | Second run | `count(json_extract(raw_json, '$.type'))` |
| --- | ---: | ---: | ---: |
| 10,000 | 273 ms, 469 ms | 39 to 40 ms | 70 to 77 ms |
| 25,000 | 506 ms, 846 ms | 76 to 83 ms | 159 to 161 ms |
| 50,000 | 791 ms, 1,323 ms | 144 to 146 ms | 308 to 330 ms |
| 100,000 | 3,297 ms, 3,947 ms | 292 to 314 ms | 597 to 601 ms |

One read of the `raw_json` of 100,000 events is near the deadline on a cold
cache.

### A full scan of `events` stops at the deadline

Five queries that read a column of every row of `events` stopped at the
deadline on 2026-12-05, two runs each. One of them was `SELECT count(*) FROM
events WHERE kind = 'cost-state'`. `SELECT count(*) FROM events` without a
column took 3,852 ms on the first run and 47 ms on the second run. There is
no index on `kind`.

Five field errors scan every row. The two `cost-state` queries and the query
with `session_id LIKE` scan the table. The two queries with `LIKE` on
`events.text` (events 2973821 and 2993211) scan the table or its index.

### Recall in six sessions (10 errors)

Each row is one query, as the agent wrote it. "Today" is the result of two
runs on 2026-12-05 through `ohya sql` on the hub.

| Event | Session | Shape | Path in the field | Today |
| --- | --- | --- | --- | --- |
| 2963997 | `530b70ef` | `MATCH 'looper'`, then `ORDER BY e.time_ms DESC` outside the subquery | local | deadline, 2 of 2 |
| 2973821 | `530b70ef` | `LIKE` on `events.text` with a time filter | local | deadline, 2 of 2 |
| 2993211 | `c5e32762` | `LIKE` on `events.text`, joined to `sessions` | local | deadline, 2 of 2 |
| 3104261 | `de043506` | `MATCH` with four common terms in `OR`, joined to `sessions` | local | deadline once, 4.49 s once |
| 3338474 | `6654a77e` | `MATCH` with wide terms, joined to `sessions`, `ORDER BY e.time_ms DESC LIMIT 40` | remote | deadline, 2 of 2 |
| 3338526 | `6654a77e` | The same terms, `GROUP BY s.id ORDER BY n DESC LIMIT 25` | remote | 2.40 s, then 209 ms |
| 3338567 | `6654a77e` | `ORDER BY events_fts.rank LIMIT 30`; `researcher` has 99,486 hits | remote | 122 ms, 115 ms |
| 3338597 | `6654a77e` | Four rare terms (322 hits), `LIMIT 30` | remote | 25 ms, 23 ms |
| 3338757 | `6654a77e` | `sessions` in a date range, `ORDER BY started_at_ms` | remote | 78 ms, 19 ms |
| 3411416 | `ee656cf0` | `sessions` with a full-text subquery, `ORDER BY s.last_event_at_ms` | remote | 106 ms, 24 ms |

- **Five queries fail again today.** The plans show a sort after the
  full-text scan (events 2963997 and 3338474), a full scan of `events` or of
  its index for `LIKE` (events 2973821 and 2993211), and a full-text scan
  with `OR` terms and a join to `sessions` (event 3104261). These are the
  shapes of plan 007.
- **Six errors carry the prefix `hubsync: rejected`.** Sessions `6654a77e`
  and `ee656cf0` ran on the MacBook and queried the hub through the remote
  path. Five errors occurred in 2 minutes 16 seconds on 2026-12-01, from
  17:29:00 to 17:31:16 UTC.
- **The Looper ran before 9 of the 10 errors.** It produced 5 to 40
  responses in the 5 minutes before each. No Looper worker ran before event
  3411416.
- **Four of the remote queries are fast today.** Events 3338567, 3338597,
  3338757, and 3411416 run in under 0.2 seconds. Their shape does not explain
  the deadline. The two devices produced 69 to 85 model responses in the 5
  minutes before each of the six remote errors, and 46 to 57 of them on the
  hub. The hub produced 33 to 48 before the four local errors. So the load
  alone does not explain the four errors. The other candidate is a wait on
  the remote path. The field records hold no phase timings of the server, so
  they cannot separate the two (plan 007, E4 step 2).
- **One call reported the deadline after 32.6 seconds.** Event 3338757 is a
  scan of `sessions` for a date range. It runs in 19 ms today.

### What the hints say

The hint for `raw_json` says: "select the event ids first with events_fts
MATCH or session_id =, then read raw_json for those ids only". The hint for
`LIKE` says: "LIKE on a large table reads every row: filter session_id with =
and search text with events_fts MATCH".

| Hint | Errors | Names the real cause | Does not name the cause |
| --- | ---: | --- | --- |
| `raw_json` | 17 | 14 (the analytics queries) | 3 on `events_settled` |
| `LIKE` | 9 | 3 | 6 with a `LIKE` on `sessions` |
| Generic ("narrow the query") | 4 | 1 (event 3338526) | 3 light queries |

- **The `raw_json` hint is wrong on `events_settled`.** The view selects
  `raw_json`, so the authorizer reports that column for every query on the
  view. Events 2963997, 3104261, and 3411416 got this hint. Plan 007 (E3a)
  fixes this.
- **The `LIKE` hint is wrong when `LIKE` reads a column of `sessions`.**
  `deadlineHint()` returns this hint when the query has a `LIKE` and reads
  `events` (`query.go:362`). The authorizer reports the columns that a query
  reads, not the operands of `LIKE`. In the 6 wrong cases the cost is
  elsewhere:
  - `json_extract` over the `raw_json` of 8 to 12 sessions (events 2914861,
    2914875, 2915137). The `LIKE` is on `sessions.cwd` or
    `sessions.first_prompt`.
  - A full scan of `events` for `kind = 'cost-state'` (events 2915594,
    2915600). The `LIKE` is on `sessions.id`.
  - A sort after a full-text match (event 3338474). The `LIKE` is on
    `sessions.cwd`.
- **The hint gives no size.** The `raw_json` hint tells the agent to select
  the ids first. It does not say how many records one call can read. The
  agent of session `6fde40f1` changed the bucket and called again, 14 times.

## Class 2: a stored value above the reader limit (21 errors)

### Cause

`query.go:195` sets `SQLITE_LIMIT_LENGTH` for each query:

```go
sqliteConn.SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, max(e.options.MaxOutputBytes*2, minSQLiteLimitLength))
```

`minSQLiteLimitLength` is 4 MiB (`query.go:30`). The limit bounds the memory
of one value. `limits_test.go` pins it with a large `zeroblob` and a string
that doubles 25 times. Only the reader connections set the limit. The writer
connection has the default limit of SQLite.

The limit also applies to values that the hub already stores. Ingest keeps
records up to 32 MiB (`DefaultMaxRecordBytes`, ADR 0004, amendment of
2026-11-15). So the hub stores records that the `sql` tool cannot read.

Before commit `9d04425`, when a query read such a value, SQLite stopped
the whole query with `SQLITE_TOOBIG`. The text was "query failed: string
or blob too big". The error named no limit, no column, and no event. No
hint was attached. The commit added the hint (candidate A below): the
error now names the limit and the remedies.

### Evidence

- `SELECT length(raw_json) FROM events WHERE id = 1503835` fails with this
  error. `json_valid(raw_json)` on the same id fails in the same way.
  `typeof(raw_json)` returns `text`, because it does not read the value. The
  other columns of the event read without a problem.
- Event 1503835 is a Codex `event_msg` record of 2026-09-16 18:13:09 UTC.
  Its source file is `rollout-2026-09-16T17-52-40-01a0ab59-….jsonl` with 601
  lines. Line 322 has 4,324,710 bytes (4,321,127 characters, 4.12 MiB). It is
  the only line above 1 MiB.
- A probe of all event ids on 2026-12-05 (ids up to 3,637,289) found 43
  values of `raw_json` above 4 MiB, in 13 sources. No value of `text` or
  `metadata` is above the limit.

| Agent | Device | Sources | Records | Kinds |
| --- | --- | ---: | ---: | --- |
| Codex | hub `05b0ff` | 2 | 4 | `response_item` 3, `event_msg` 1 |
| Codex | MacBook `a4ca22` | 10 | 37 | `response_item` 35, `compacted` 2 |
| Claude Code | hub `05b0ff` | 1 | 2 | `user` 1, `api-request-blob` 1 |

The Codex records are from 2026-06-01 to 2026-11-05. The Claude Code records
are from 2026-11-27.

### What the agent met

Session `6fde40f1` met the error 21 times while it measured Codex sessions.
It had no way to learn the size of one record:

| Shape | Errors |
| --- | ---: |
| Aggregate over a bucket of Codex sessions | 5 |
| Count and ranking of record sizes in a bucket, with `length(raw_json)` | 5 |
| Bisection over the ids of one session | 6 |
| Direct probes of one event (`length`, `json_valid`, `json_extract`) | 5 |

The agent guessed a limit. Its count queries used `length(e.raw_json) >
5000000`. It then sent `PRAGMA limit_length`. The hub denied it, because
`limit_length` is not on the list of allowed pragmas.

The agent then narrowed the range step by step: the records of the bucket by
size, another bucket, a range of the cumulative count, the ids of one
session (6 calls), and direct probes of one event (5 calls). It found event
1503835.

### The published recipe for oversized records

The garbage audit playbook publishes this recipe
(`internal/mcpserver/guides.go:95` on GitHub `main`, `DB.md:925`):

```sql
SELECT e.id, e.session_id, e.kind, e.role, e.tool_name, length(e.raw_json) AS bytes
FROM events e WHERE e.source_id = 'src-3' AND length(e.raw_json) > 65536
ORDER BY bytes DESC;
```

The recipe exists to find large records. It fails with "string or blob too
big" on a source that holds a record above 4 MiB, because the sort must
evaluate `length` for every row. Verified on 2026-12-05 with the source of
event 1503835. The same cause applies to the other 12 sources.

### What was not documented

Before commit `9d04425`, `docs/reference.md` documented the deadline, the
500 rows, the 256 KiB, and the truncation, and not the limit of 4 MiB for
one value. The commit added the limit to `docs/reference.md`; the
document now names the limit, its cause, and the remedies
(`octet_length(raw_json)`, `substr(text, 1, 4000)`).

## Class 3: query errors (23 errors)

| Error | Count | Cause in the field |
| --- | ---: | --- |
| `no such column` in large queries of `6fde40f1` | 16 | In 11, a common table expression did not pass a column that a later step used (`x.id`, `text`, `kind`, `event_count`, `cum`, `device_id`). Two of the 11 have an input that is cut at 3,000 characters. In 4, the query used an alias outside of its scope or before its definition (`mx`, `w.sid`, `c.t`, `nt`). In 1, the name exists in no table (`e.length_probe`). |
| `no such column: family` | 1 | A full-text term with a hyphen: `MATCH '… OR Balic-family-tree'`. FTS5 reads `family` as a column name. Session `9de9aef4`. |
| `fts5: syntax error near "."` | 1 | `MATCH 'learnings.md AND (…)'`. The term needs double quotes. Session `27351909`. |
| `near "XOR": syntax error` | 1 | A stray fragment (`s XOR 1`) in a `WHERE` clause. |
| `misuse of aggregate function count()` | 1 | `count()` inside `avg()`. |
| `misuse of window function lag()` | 1 | `lag()` inside `avg()`. |
| `malformed JSON` | 1 | `json_extract` on a command text that the query cut. |
| `ambiguous column name: model` | 1 | Two sources with a column `model`, used without a table name. |

- Plan 007 (E2) adds a hint for the two errors with a full-text term.
- Plan 007 (E1) names the table of a real column. That direction does not
  help the 11 errors of the first row, because the query already reads that
  table. The fix is to pass the column through the common table expression.
- The six errors of the last six rows returned in 16 to 36 ms. The agent
  removed the error at the next call in each case.

## Class 4: nesting and a denied statement (3 errors)

- "VIEWs and/or subqueries nested too deep" (2): two large queries of
  session `6fde40f1` with many common table expressions and subqueries. Their
  recorded inputs are cut at 3,000 characters. Through the tool, a chain of
  64 common table expressions fails with the same text, and a chain of 63
  passes. A flat list of 200 common table expressions passes, and 200 nested
  subqueries in `FROM` pass.
- `PRAGMA limit_length` (1): denied. See class 2.

## Successful calls

- 380 calls succeeded. Latency: p50 79 ms, p90 2.62 s, p99 4.69 s (p50, p90,
  and p99 are the 50th, 90th, and 99th percentiles). 47 calls took 2 to 5
  seconds.
- 0 of the 380 results had `truncated: true`. The largest result had 24,637
  characters (p50 617, p90 4,499). The cap of 256 KiB was never near.
- 61 percent of all calls read `raw_json`, and 34 percent used `LIKE`. Most
  calls are from the analytics session.

## Paging shapes: plans and timings

Plan 007 (E3b step 3) asks for the `EXPLAIN QUERY PLAN` of a paging recipe.
The census note records this shape: `session_id IN (…) AND time_ms >= … ORDER
BY id LIMIT n`.

Measured on 2026-12-05: 500 rows with a 400 character excerpt. Shapes A, E,
and G read the 60 Claude Code sessions with the most events in the window
(293,915 events). Shape B reads one session with 50,152 events (`530b70ef`).
Each shape ran in two series on 2026-12-05.

| Shape | Plan | First run | Next runs |
| --- | --- | ---: | ---: |
| A. `session_id IN (…) AND time_ms >= ? ORDER BY id LIMIT 500` | `SEARCH e USING INDEX events_session_time (session_id=? AND time_ms>?)`, then `USE TEMP B-TREE FOR ORDER BY` | 198 ms, 942 ms | 49 to 61 ms |
| B. One session, `ORDER BY id LIMIT 500` | `SEARCH e USING INDEX events_session_time (session_id=?)`, then `USE TEMP B-TREE FOR ORDER BY` | 54 ms, 186 ms | 21 to 28 ms |
| E. The filter of A with `ORDER BY session_id, time_ms, id` | `SEARCH e USING INDEX events_session_time (session_id=? AND time_ms>?)`, no sort | 17 ms | 17 to 28 ms |
| G. Recipe of GitHub `main`: ids from `events_settled`, `ORDER BY ev.id LIMIT 500`, then the rows by id | `SEARCH e USING INTEGER PRIMARY KEY (rowid=?)`. In the list subquery: `SEARCH s USING INDEX sqlite_autoindex_sessions_1 (id=?)`, `SEARCH e USING COVERING INDEX events_session_time (session_id=?)`, `USE TEMP B-TREE FOR ORDER BY` | 521 ms, 1,333 ms | 52 to 67 ms |

- The index `events_session_time` is `(session_id, time_ms, id)`. A sort by
  `id` alone needs the temporary B-tree. SQLite reads every matching row
  into it before the first result.
- All shapes are far inside the deadline on a quiet hub. The census note
  records that shape A hit the deadline on 2026-12-03 (event 3532890, the
  export script of the census). The hub produced 65 to 101 main-thread
  responses in the 5 minutes before each of the five deadline errors of that
  session. It produced 19 in the 5 minutes before the measurement of
  2026-12-05. The load is one candidate for the difference, not a proof.
  No agent query of this shape failed in the window.
- Shape G sorts inside the subquery. The sort is narrow (index columns
  only), because the view joins `sessions`. The outer query reads only 500
  rows. So the claim of the recipe holds: it avoids a sort of wide rows.

## Relation to plan 007

Plan 007 has its evidence from a bench of 42 runs. The field data of the week
agrees with it for recall, and adds classes that it does not address. One
query can be in more than one row.

| Class in the field | Plan 007 |
| --- | --- |
| Full-text sort outside the subquery (events 2963997, 3338474) | E3b: bounded recipes and a sort hint |
| Wide full-text match joined to `sessions` (events 3104261, 3338526) | E3b, in part |
| Full-text term with punctuation or a hyphen (2) | E2: term hints |
| Wrong `raw_json` hint on `events_settled` (3) | E3a |
| `LIKE` hint for a `LIKE` that reads `sessions` (6) | Not addressed |
| `LIKE` on `events.text` or on `events.session_id` (3) | Existing hint, and the recipes |
| Full scan of `events` for `kind = 'cost-state'` (2) | Not addressed. E3b step 4 asks for a captured plan first. |
| `no such column` where a common table expression did not pass a column (11) | E1 gives a direction that does not help |
| Analytics that read `raw_json` of 100,000 or more records (14) | Not addressed |
| Stored value above the 4 MiB limit (21) | Not addressed. The plan text called these "result-too-big" errors until 2026-12-05. |
| Four light queries that stopped at the deadline on the remote path | Not addressed. E4 step 2 (phase timings) can show the cause. |

One correction was made to the plan text on 2026-12-05, in its section
"Result size":

- The 21 errors are length-limit errors, not result-size errors. No result
  was truncated in the window.

The field data outside the analytics session has 131 calls in 18 sessions.

## Candidate changes

The follow-up implemented A and E and changed the hint order for G.
The original measurements remain the baseline.

### A. Name the cause of the "too big" error

Implemented. The hint names the configured SQLite length limit and covers
stored values, computed values, and encoded rows.

When SQLite returns `SQLITE_TOOBIG`, return an error that names the limit and
the remedy. For example: "a stored value is above the 4 MiB limit of the sql
tool; the tool cannot read it. Select the other columns of that row."

- Cost: a few lines in `queryError`, one test, and one paragraph in
  `docs/reference.md`.
- Limit: the error cannot name the event. SQLite does not report the row. The
  agent of session `6fde40f1` would still need a bisection.

### B. Store the length of each record

The published recipe now uses `octet_length(raw_json)`. A stored
length column would only be relevant if future workloads need an index
on the length.

- Then `ORDER BY <length column> DESC` works, and the published recipe for
  oversized records is valid again. An agent can list the records above 4 MiB
  with one query and exclude them.
- Cost: a migration, a backfill of about 3.6 million rows on the writer
  connection, a note in `DB.md`, and a small cost at ingest.
- The backfill reads every `raw_json` value. It must not run inside the
  migration transaction. Measure the time on a copy first.
- This is a storage design decision. The gate of plan 002 for the decisions
  of plan 004 asks for at least 200 `sql()` calls from both Claude Code and
  Codex over at least 2 weeks before such a decision.

### C. Raise the limit of the reader to the ingest bound

With a limit of 32 MiB, the reader can read each stored record. The output
cap then stops the row, because `rawRowExceedsLimit` runs before the row is
encoded.

- Not recommended without a measurement. Four concurrent queries can then
  hold 32 MiB in each value. The budget for the resident memory of the hub
  is 192 MiB. The measured peak is 152 to 156 MiB (`docs/performance.md:539`).
- The limit also bounds the results of expressions, such as the string that
  doubles 25 times in `limits_test.go`.

### D. Add a size to the `raw_json` hint

The hint says to select the ids first and then to read `raw_json` for those
ids. Add: "read `raw_json` for about 10,000 events or fewer in one call".
The measurement above supports the number. This can stop a sweep like the 14
calls of session `6fde40f1` after the first error.

### E. Correct the published recipe for oversized records

Implemented with `octet_length(e.raw_json)`, which reads the stored byte
count from column metadata. The revised query returned all seven records
above 64 KiB for the source of event 1503835. The first result was that
event at 4,324,710 bytes. The byte limit and schema stay the same.

### F. Capture phase timings and measure again

- Follow E4 step 2 of plan 007. The phase timings can show whether the four
  light queries waited for a reader or ran slowly.
- Find the cause of the one call that reported the 5 second deadline after
  32.6 seconds.

### G. Make the `LIKE` hint depend on the column of the `LIKE`

- The engine now checks for direct `raw_json` reads and full-text joins
  before offering the general `LIKE` hint. The general hint describes
  which search pattern to use for event text. It does not infer which
  column is the operand of `LIKE`.
- Evidence: 6 of the 9 field errors with this hint have a `LIKE` that reads
  `sessions`.
- The authorizer does not report the operands of `LIKE`. A correct rule needs
  a design. Two candidates:
  1. Return the `raw_json` hint first when the query reads `events.raw_json`.
     This corrects 3 of the 6 errors. It gives a wrong hint to the 2
     `cost-state` errors, as today.
  2. Return the `LIKE` hint only when the plan has a full scan of `events`.
     This needs the plan of the query before its execution.

### H. Give a way to select rare kinds

- Evidence: 2 errors filtered on `kind = 'cost-state'` and read every row.
- Options: an index on `kind` (a migration and an ingest cost), or a hint
  that says that `kind` has no index. Measure the ingest cost before a
  decision.

## Tests to add with the changes

- With A: a query that reads a value above the limit returns the new error
  text, and the text names the limit.
- With B: a test that the length column equals `length(raw_json)` after
  ingest, also for a record above 4 MiB. A test that the published recipe
  returns rows on a source with such a record.
- With D: a deadline on a query that reads `events.raw_json` returns the
  hint with the size.
- With G: a deadline on a query with a `LIKE` on `sessions` and a read of
  `events.raw_json` returns the `raw_json` hint.

## Open questions

- Did the four light queries wait for a reader connection or for the remote
  path, or did they run slowly under load? The phase timings can answer this.
- Why did one call report the deadline after 32.6 seconds?
- How many stored records above 4 MiB arrive each week? The 43 records are
  from June to November 2026.
- Does the `api-request-blob` kind of the Claude Code parser produce values
  above 4 MiB often? One source holds one such record.
- Does a filter on `kind` justify an index? Is `cost-state` rare enough?
- Which limit does SQLite apply to a chain of common table expressions? The
  text of the error names views and subqueries, and 64 chained expressions
  are enough to raise it through the tool.
