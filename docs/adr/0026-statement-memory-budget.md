# 0026: Statement memory budget of the `sql` tool

Status: accepted, 2026-12-13.

## Context

Each paired device and each client of the MCP server sends SQL to the
engine of the `sql` tool (`internal/memory`). The engine bounds a statement
with a deadline of 5 s, 500 rows, 256 KiB of output, 64 KiB of input, and
limits on the expression depth and the number of columns. Before this
decision, one SQLite limit bounded the memory of a statement:
`SQLITE_LIMIT_LENGTH`, at most 4 MiB for one value or one encoded row.

One limit on one value does not bound a statement, because SQLite
multiplies it. The bug audit of 2026-12-11 confirmed the first item (H2):

- A query of 5,509 bytes selects 128 columns of 4 MiB each. One query
  reached 2,314 MiB of resident memory for about 3 s.
- Four queries at once, with values of 1 MiB, reached 2,257 MiB.
- A sort keeps the records of many wide columns in one memory array.
- `json_each` and `json_tree` hold one node for each element of the
  document. A document of two-byte elements of 4 MiB has two million
  elements.
- A full-text pattern that the statement computes from values can reach
  the size of a value.
- `instr`, `replace`, `unhex`, `trim`, and the JSON functions with many
  path arguments need time that grows with the product of the sizes of
  their arguments.

The hub has a budget of 192 MiB of resident memory
(`docs/performance.md`). By extrapolation, four queries at once with
values of 4 MiB need about 9 GiB.

## Decision

### 1. Invariant

For each statement of the `sql` tool, one of the two holds:

- The statement adds at most `statementMemoryBudget` (96 MiB) of memory,
  plus a reserve for its temporary structures (sorters, ephemeral tables,
  and automatic indexes).
- SQLite stops the statement, and the engine returns an error that names
  the cause and a remedy.

The budget covers one statement. `MaxConcurrency` statements can run at
the same time (4 by default).

### 2. The plan sets the limit of each statement

Before the engine runs a statement, it runs `EXPLAIN` on the same
connection and with the same authorizer (`readStatementPlan`). Statements
that start with `EXPLAIN` or `PRAGMA` get no plan. SQLite bounds them.

The plan (`measureStatement` in `plan.go`) reads the program of the
statement and counts what the statement holds in memory at once. The
engine then sets `SQLITE_LIMIT_LENGTH` for the statement:

```
limit = min(ceiling, (96 MiB - reserve) / cost, smallest time cap)
```

- The ceiling is 4 MiB, or two times the output limit when that is larger.
- `cost` is the sum of the costs of Section 3.
- `reserve` is 2000 KiB for each sorter, ephemeral table, and automatic
  index, and more for a sort of wide records (Section 7). The reserve is
  at most 64 MiB. Above it, the plan refuses the statement
  (`ErrTooManyTemporaries`).
- A limit below 64 KiB refuses the statement (`ErrTooManyValues`).

`EXPLAIN` calls the authorizer. The engine resets the usage trace after
the plan and its limit (`trace.reset`), so the trace and the hints
describe the statement and not the plan. A statement that the plan
refuses keeps the reads and the functions of its plan in its usage
record (`TestBudgetRefusalsKeepTheReadsOfThePlan`).

A statement that fails with `SQLITE_TOOBIG` reports the limit of the
statement and the cause that set it.

### 3. The cost of one byte of the limit

The plan counts the wide values that the statement holds at once. Each
item multiplies the cost. The engine divides the budget by the cost.

| Item | Factor | The plan counts |
| --- | --- | --- |
| Wide value | 2 | Each register that a column, a virtual table column, a row, a sorter record, a parameter, a blob, a function result, a concatenation, a copy, an aggregate result, or a record with a wide column writes |
| Aggregate accumulator | 2 | Each `AggStep`, `AggStep1`, `AggInverse`, `AggFinal`, and `AggValue` |
| JSON document | 12 | Each function with a name that starts with `json`, `->`, or `->>` with a wide first argument, and each other virtual table filter with a wide argument |
| Sorter of wide records | 28 | Each `SorterInsert` of a record with a wide column |

The table `largeWriters` lists the opcodes of the first row. A register
is wide when one of them writes it. The analysis repeats until no
register changes. Five rules keep the count near what the statement
holds. Each rule makes a register wide when the plan cannot follow the
value.

1. `Copy`, `Move`, and `SCopy` copy the state of each source register to
   its destination register.
2. The result of a function that returns a number or a short text is not
   wide (`narrowResults`: `length`, `instr`, `json_valid`, `typeof`, and
   so on).
3. The result of a function that returns one of its arguments follows
   each argument (`argumentResults`: `coalesce`, `ifnull`, `nullif`,
   `iif`, `max`, `min`, `if`, `likely`, `unlikely`, `likelihood`).
4. The result of `char()` is wide with a known bound of four bytes for
   each argument. The plan does not count it as a value, and the bound
   sets a cap of Section 4. When another wide writer writes the register
   later, the register loses the bound and counts as a value.
5. A `Column` that reads an ephemeral table, a sorter, or a pseudo cursor
   follows the column of the record that the statement stored there. The
   plan binds the record register of an `Insert`, an `IdxInsert`, or a
   `SorterInsert` to the nearest `MakeRecord` of that register before
   it. The distance is 32 instructions at most, with no jump between
   the two. A number that the program also gives to a table cursor
   follows no record, also not through `OpenDup`.

`TestPlanValuesFollowRegisters` and `TestPlanColumnsOfTemporaryTables`
fix the rules. An earlier model counted each `SCopy` and each result of
a narrow function. The task-run ledger of the MCP guide then got a
limit of 23 KiB for one value, and the reserve of Section 7 refused it.
The ledger now gets 85 KiB for one value, and the earlier task runs
get 169 KiB (Section 14).

The factors come from measurements of the peak of the resident memory on
the development host of 2026-12-12. `TestPlanLimitFollowsTheCostModel`
fixes the model. `TestBudgetHostileShapesStayWithinBudget` runs each
hostile shape in a child process and compares the peak with the budget
(2026-12-13):

| Shape | Peak | Allowed |
| --- | --- | --- |
| Sort of wide records that ends | 11.1 MiB | 112 MiB |
| Sort of wide records that the watchdog stops | 15.5 MiB | 112 MiB |
| Materialized CTE that the watchdog stops | 14.3 MiB | 100 MiB |
| 127 wide columns | 53.2 MiB | 96 MiB |
| JSON documents | 8.4 MiB | 98 MiB |
| Sixteen IN terms, each over a sorted column | 4.2 MiB | 158.5 MiB |

### 4. Time caps

The deadline of 5 s stops each slow statement, but the statement holds a
connection of the pool for the whole time. The plan lowers the limit of a
statement so that one row costs about one second at most. The caps count
bytes, because the time of each function grows with the product of the
sizes of its arguments.

| Function | Budget | Cap for each value | Time at the cap |
| --- | --- | --- | --- |
| `instr`, `replace` | 32 GiB | budget / length of the second argument | 0.8 s |
| `unhex` | 2 GiB | budget / length of the second argument | 1.0 s |
| `trim`, `ltrim`, `rtrim` | 512 MiB | budget / length of the second argument | 0.3 s |
| `json_patch`, `jsonb_patch` | 2 GiB | budget / length of the second argument | 0.1 s |
| `json_extract`, `json_set`, `json_insert`, `json_replace`, `json_remove`, and their `jsonb_` forms | 512 MiB | budget / (path arguments - 1), for three paths or more | 0.7 s |

- The length of the second argument is the length of its literal, or four
  bytes for each argument of a `char()` call. When the plan cannot see
  the length, the cap is the square root of the budget for each value.
- `json_patch` searches the target once for each member of the patch, so
  its time grows with the product of the sizes of its arguments. Two
  arrays of 16,384 zeros take 0.8 s to 2.6 s without the cap. Two
  objects of 5270 members each (46 KB) take 87 ms at the cap of
  46340 bytes (2026-12-13). SQLite checks the
  interrupt flag between two opcodes and not inside a function, so the
  cap is the only bound of the time of one call.
- The time of the JSON functions grows with the number of paths times the
  number of elements before the target. A 4 MiB array of two million
  zeros takes 5.7 s with 999 paths to its last element, and 0.73 s at the
  cap (SQLite 3.54.1, 2026-12-13).
- `highlight()` returns the whole text of an event with marks. A
  statement that calls `highlight()` gets a limit of 64 KiB. If SQLite
  then stops with `SQLITE_TOOBIG`, the error names `highlight()`. If
  SQLite stops with `SQLITE_NOMEM`, the error is `ErrHighlightTooLarge`.

`TestPlanCapsTimeBoundedFunctions`, `TestBudgetNeedleAndUnhexLimits`,
`TestBudgetLimitsFollowTheArgumentCount`, and
`TestBudgetJSONPatchStaysBounded` fix the caps.

### 5. Full-text patterns

FTS5 needs time that grows with about the square of the number of terms of
a pattern. On one document (SQLite 3.54.1, 2026-12-13), a pattern of
distinct terms takes 16 ms at 1600 terms, 78 ms at 6400, 1040 ms at
25600, and 5431 ms at 64000.

- The plan accepts a pattern of at most `maxMatchPatternBytes` (1024)
  bytes, literal or computed. A longer pattern refuses the statement
  (`ErrMatchPatternTooLong`).
- For a pattern that the statement computes, the plan follows the value
  backward through the program: literals, `||`, copies, and
  `cjk_bigrams()`, which triples the length.
- When the plan cannot see the bound, every value of the statement gets a
  cap of 1024 bytes (`computedMatchReason`).
- The walk stops after four million steps. Then the bound is not known.

`TestPlanPatternBound`, `TestPlanPatternFlowMatchesExecutions`,
`TestPlanPatternWalkBudget`, and `TestBudgetFullTextPatternBounds` fix
the rule.

### 6. Statements that the plan refuses

| Condition | Error | Advice in the message |
| --- | --- | --- |
| More than three sorters of wide records, or a reserve above 64 MiB | `ErrTooManyTemporaries` | Split the statement |
| Limit below 64 KiB | `ErrTooManyValues` | Select fewer columns, or compute wide values in the last step |
| `RowSetAdd`, `RowSetRead`, `RowSetTest` | `ErrRowSet` | Write each OR term as a UNION branch, or use IN |
| `Program` | `ErrTriggerProgram` | None |
| Pattern above 1024 bytes | `ErrMatchPatternTooLong` | Use fewer terms |
| An opcode that the tables do not list | `ErrUnknownOpcode` | None |

The engine returns these errors without the prefix `query failed:`. The
usage outcome is `rejected`. The hub answers them with `CodeRejected`
(`docs/sync-protocol.md`).

The authorizer denies `json_group_array()`, `json_group_object()`,
`jsonb_group_array()`, and `jsonb_group_object()`. They keep every input
row in memory until the statement ends, and the plan cannot count that
memory. The denial carries a hint.

### 7. Temporary data and the sorter cache

A sorter and an ephemeral table write their data to a temporary file when
they grow. The deadline bounds the time, but not the disk.

- A statement with at least one ephemeral table, sorter, or automatic
  index runs under a watchdog (`spill.go`). The watchdog has one
  goroutine for the engine, and it runs only while such a statement
  runs. Every 5 ms, it measures the temporary files of the process.
- The budget is 64 MiB for a sort of wide records and 256 MiB for each
  other statement. Above the budget, the watchdog cancels the statement,
  and the engine returns `ErrTooMuchTemporaryData` with advice.
- The watchdog measures the whole process. It reads the size when the
  statement starts and counts the growth from that size. Statements
  that run at the same time share the budget of each, so one statement
  can stop for the data of another. The budget of one statement is not
  a limit of the disk.
- SQLite deletes a temporary file when it creates it. Linux lists the
  deleted files of a process in `/proc/self/fd`, and the watchdog reads
  their sizes there and in the directory. On another system, the
  watchdog sees no file.
- When the watchdog cannot read the files or the directory, the statement
  stops with `ErrTemporaryDataUnknown`. The error is not a refusal. The
  hub answers it with `CodeInternal` (`docs/sync-protocol.md`).
- `store.SQLiteTempDir` selects one private directory for the temporary
  files of the process (`DB.md`). It checks the directory before each
  statement that needs it. When the directory is gone, it creates the
  directory again under the same name. A file in its place moves the
  directory to the next parent.

Each temporary structure keeps a part of its file in memory, up to the
size of the page cache of a reader (2000 KiB). The plan cannot count
that memory, so it reserves 2000 KiB for each sorter, ephemeral table,
and automatic index. A sorter of wide records gets 8 MiB, and a sort of
wide records gets 6 MiB more for the page cache of 8 MiB. The reserve
is at most 64 MiB, two thirds of the budget. A statement of seventeen
IN terms `x IN (SELECT DISTINCT …)` opens 34 structures and the plan
refuses it; sixteen terms pass
(`TestBudgetEveryTemporaryStructureReservesMemory`).

The sorter keeps its records in one memory array. It writes the array to
its file when the array reaches the size of the page cache. A reader has
a page cache of 2 MiB, so a sort of wide records would write a small file
for each record. For a sort of wide records, the engine sets the page
cache to 8 MiB for the statement. After the statement, it sets 2 MiB
again and calls `PRAGMA shrink_memory`. The engine runs these pragmas
without the authorizer.

`TestBudgetTemporaryDataWatchdog`,
`TestBudgetReaderCacheAroundWideSort`,
`TestTemporaryDataBytesCountsUnlinkedFiles`,
`TestSpillWatcherRecoversItsDirectoryAndStopsPolling`, and
`TestBudgetTemporaryDirectoryComesBackAfterRemoval` fix the behavior.

### 8. The heap limit of SQLite

The plan cannot see each allocation of SQLite. `PRAGMA hard_heap_limit`
is the last barrier for the memory that the plan cannot count.

- The first query of the process sets the limit to 1 GiB and reads the
  value back (`confirmSQLiteHeapLimit`). SQLite can only lower the limit.
  A process that reports another value gets `ErrHeapLimitUnavailable`.
- `SQLITE_NOMEM` becomes `ErrSQLiteHeapLimit`, or `ErrHighlightTooLarge`
  when the statement calls `highlight()`.
- A statement that the heap limit stops adds about 480 MiB at most
  (`TestBudgetSQLiteHeapLimitStopsAStatement`).
- A confirmation that ends because the context of the query ended
  returns the error of the context. The limit stays unconfirmed, and the
  next query confirms it
  (`TestBudgetHeapLimitStaysUnconfirmedAfterACanceledCheck`).

### 9. Number of arguments of a function call

`EXPLAIN` prints one `Function` or `PureFunc` opcode for each call of an
SQL function. The opcode names the declared number of arguments, and
-1 for a variadic function. The caps of Section 4 need the number of
arguments of each call, so the plan counts the argument registers:

1. A function with a fixed arity has its declared count.
2. A call without an argument register has zero arguments.
3. For other calls, the plan reads the registers from the first argument
   upward. It accepts each register that the same part of the program
   wrote, and stops at the first register that an earlier instruction
   wrote. The generator writes the arguments of a call in index order.
4. Each set bit below 32 of operand 1 marks a constant argument.
5. When the count reaches 32, the plan also counts the highest register
   that the setup part writes, because the mask has 32 bits only.

The program has two parts. `Init` jumps to the setup part, where SQLite
evaluates constants. The plan makes one pass over each part.

The rule gives the exact count for the 39 statements of
`TestBudgetArgumentCountsOfRealStatements`. It counts too many arguments
in one shape: a call with 32 arguments or more, when the setup part
writes a constant register above the argument registers. The plan then
counts 37 arguments for a call with 34. A count that is too high gives a
cap that is too low, which is safe.

### 10. Cost of the plan

The plan runs before each statement, so its cost is part of each query.

- On the 25 statements of `budgetRecipes` (16 to 1250 instructions), the
  plan takes 15 µs to 1.6 ms (2026-12-13).
- `TestBudgetPlanOfALargeProgram` runs three statements of 32 KiB to
  63 KiB (16,000 to 42,000 instructions) and bounds the time of each plan.
  The plan takes 3.5 ms to 51 ms. The `EXPLAIN` of the same statements
  takes 28 ms to 85 ms.
- The plan makes one pass over the arguments of each call and one record
  for each register through which a coroutine or a subroutine passes
  control. An earlier version made one scan for each transfer. A
  `VALUES` clause of 20,000 rows then took 5.6 s, and 4000 subqueries
  took 2.4 s.
- The walk for a full-text pattern stops after four million steps.

### 11. The text encoding of the database

`store.Open` creates a database in UTF-8 and does not refuse a database in
UTF-16. The memory budget uses the length in bytes of a value. SQLite
holds each value in memory in UTF-8, and `SQLITE_LIMIT_LENGTH` applies to
that form.

- The cost factors of Section 3 count bytes of the UTF-8 form. They hold
  in a database in UTF-16.
- A cap of Section 4 counts the stored bytes. In UTF-16, a document of
  ASCII text has two times the bytes, so the cap is stricter. A document
  of characters of three bytes in UTF-8 has fewer bytes in UTF-16. The
  walk cap can then let 1.5 times the time at most.

`TestOpenCreatesAUTF8Database` and
`TestOpenAcceptsADatabaseInUTF16AndKeepsItsEncoding` fix the behavior.

### 12. Migration 017

The views `events_settled` and `sessions_settled` wrote the cutoff as
`last_event_at_ms IS NULL OR last_event_at_ms <= cutoff`. For a read of a
whole view or of a time window, SQLite planned a multi-index `OR`, which
uses a `RowSet`. Section 6 refuses a `RowSet`, so these reads through the
views would fail. Migration 017 writes the same predicate as
`(last_event_at_ms > cutoff) IS NOT 1`. The plan now passes once over each
table. `DB.md` has the measurements. `ohya recall` writes the same
predicate in its own statements.

### 13. Time and memory inside one opcode

SQLite checks the interrupt flag between two opcodes. The deadline of
5 s ends a statement when the slowest opcode returns. The plan bounds the
functions of Section 4. It cannot bound the auxiliary functions of FTS5,
because their time and memory depend on the text of each event.
Measurements on synthetic events (SQLite 3.54.1, 2026-12-13):

| Statement | Time | Added memory |
| --- | --- | --- |
| `snippet()` with one term on an event of 10,000, 20,000, and 40,000 instances of the term | 2.4 s, 9.5 s, 37 s | 0 |
| `snippet()` with one term on an event of 100,000 instances | 52 s | 0 |
| 512 AND terms on one event of 100,000 instances | 0.13 s | 127 MiB |
| `NEAR()` of 32 terms on that event | 1.4 s | 0 |

The time of `snippet()` grows with about the square of the number of
instances. The plan does not count the memory of the match: the limit of
these statements is the ceiling. The heap limit of 1 GiB is the last
barrier.

The decision is to accept the limit and to document it. A guard in the
plan needs the length of the indexed text of each event, which the plan
cannot see. A limit on the number of rows or on the `LIMIT` refuses
statements that are fast. `highlight()` fails in 80 µs on a long event,
because its limit of 64 KiB applies before it builds the text. The
remedy is in the schema: index only the first N bytes of the text of an
event. That is a decision of the owner (`NOTES.md`), because it needs a
migration, a rebuild of the index, and a product decision on N.

### 14. Limits of the documented statements

The plan sets the limit of each statement of the guides. A user meets
these limits first, so `TestBudgetPlanOfRealStatements` keeps each limit
at 64 KiB or above. `budgetRecipes` in `internal/memory/query_budget_test.go`
names each statement. The ceiling of each statement is 4 MiB
(2026-12-13):
`TestBudgetTaskRunRecipesReadLongCloseOutEvents` reads close-out events
of 48 KB with the task-run statements (2026-12-13).

| Statement | Limit for one value |
| --- | --- |
| Task run ledger | 85 KiB |
| Earlier task runs | 169 KiB |
| Session digest | 234 KiB |
| Model distribution | 728 KiB |
| One hit per session | 853 KiB |
| Tool calls by name | 1.1 MiB |
| Session handoff | 1.3 MiB |
| Sources that stopped syncing | 1.6 MiB |
| Marked garbage | 1.7 MiB |
| Oversized records | 1.9 MiB |
| Handoff check | 2.6 MiB |
| Session token totals | 2.9 MiB |
| Size of a session set | 3.2 MiB |
| Last close-out note | 3.6 MiB |
| The other 11 statements | 4 MiB (the ceiling) |

## Assumptions

1. SQLite is version 3.54.1 (`TestSQLiteVersionReviewed`). The tables of
   `plan.go` agree with the source of that version
   (`TestOpcodeTablesMatchSQLiteSource`).
2. The schema does not change between `EXPLAIN` and the statement. If it
   changes, SQLite prepares the statement again with the same limits. The
   deadline, the heap limit, and the watchdog still apply.
3. A register that no opcode of `largeWriters` writes holds a number,
   NULL, or a literal of the statement. The engine accepts a statement of
   at most 64 KiB, and the limit of a statement is at least 64 KiB. An
   opcode that converts a value in place changes its length by a constant
   number of bytes.
4. `EXPLAIN` prints the whole program. Each call has one opcode, and its
   argument registers are consecutive.
5. The caller of the engine passes one statement (`CheckStatement`).

## Consequences

- The query of the audit gets an error instead of gigabytes of memory.
- The error names the limit of the statement and the cause, so a user can
  narrow the statement.
- Each query pays for `EXPLAIN` and the plan: 15 µs to 1.6 ms on the
  statements of the recipes.
- A statement with OR terms that each use an index is refused. The user
  writes a UNION branch or an IN list.
- A full-text pattern above 1024 bytes is refused.
- A writer from this version applies migration 017.
- The usage outcome of a statement that the plan refuses is `rejected`
  on the hub and on the device.
- A statement with more than sixteen IN terms over a subquery is
  refused.
- A statement that uses temporary structures stops when the temporary
  data of the whole process grows past its budget.

## Alternatives not chosen

- **Check each value before the engine copies the row** (the proposal of
  the audit). `sqlite3_column_bytes` reports a value after SQLite built
  the row. It does not see a sorter, a JSON tree, an accumulator, or a
  computed pattern.
- **One lower limit for all statements.** The hub keeps each original
  record in `events.raw_json`, up to 32 MiB for one record. A low limit
  stops each query that reads a long record.
- **Count the readers of a register.** A count of the wide values that
  live at the same time needs the order of all reads and writes in a
  program with loops, coroutines, and subroutines. The count of the
  writers is an upper bound of that count.
- **Use `ReleaseReg` to end the life of a wide value.** SQLite emits the
  opcode in debug builds only.
- **Stop the walk for a pattern at a jump.** A loop can write the pattern
  register in each pass. The walk must see that writer, so it crosses
  jumps.
- **Write the settled views with `UNION ALL`.** SQLite opened a coroutine
  for each branch. The statement that reads one page of events had 117
  instructions instead of 53 (2026-12-13).
- **Refuse a database in UTF-16.** The caps hold in UTF-16 (Section 11).
- **Refuse a statement with 2000 KiB of reserve for each temporary
  structure only when it sorts wide values.** An ephemeral table keeps
  its page cache in memory in the same way as a sorter. The reserve of
  sixteen IN terms lowers the limit to 252 KiB for one value.
- **A guard in the plan for the time of `snippet()`.** It refuses
  statements that are fast (Section 13).

## Remaining risks

- **Full-text search on the content.** A full-text query that returns the
  text of its matches can read more text than the output limit allows.
  The deadline and the row limit stop it. A generated column
  `search_text` with the first N characters of `text` would close the
  gap. It needs a migration of each stored event.
- **`snippet()` on a dense event.** The statement holds a connection
  after the deadline, for 52 s on an event of 100,000 instances, and
  longer on a larger event (Section 13). A full-text match adds memory
  that the plan does not count: 127 MiB on one dense event with 512
  terms.
- **The watchdog shares one budget.** It measures the process, not the
  statement (Section 7).
- **Without `/proc`, a statement writes temporary data without a
  limit** until the deadline. On Linux, the watchdog stops the statement
  when it cannot read `/proc`.
- **A `UNION` or a sort of more than about three million narrow computed
  rows.** Narrow rows take less space in a temporary file than in memory.
  The heap limit stops the statement.
- **The boundary of 1024 bytes for a computed pattern.** With a cap of
  1024 bytes, a value of exactly 1024 bytes fails through `lower()`,
  `upper()`, and `replace()`, and passes through `CAST`, `||`, and
  `trim()`.
- **A statement with many full-text filters can spend the four million
  steps of the walk.** The plan then treats each pattern as unknown, and
  every value of the statement gets a cap of 1024 bytes.
- **`Cast`, `Affinity`, `MustBeInt`, and `TypeCheck` are opaque for the
  pattern walk.** A constant part that no `Goto` returns to is opaque.
- **The plan reads a program without its order of execution.** A
  register that a statement copies from a wide value on one path and
  from a narrow value on another path counts as wide. A statement with
  many such registers gets a lower limit than it needs. The other
  direction does not occur: when the plan cannot follow a value, the
  register counts as wide.
- **A time window without a filter on a session, a repository, or a
  device costs more with migration 017** (`DB.md`).
- **The effect on the budget of 192 MiB of the hub is not measured.**
  Four statements that each hold 53 MiB can run at the same time.
- **The resident memory of the process stays high after a large sort.**
  The engine returns the page cache to 2 MiB, but the allocator of the
  process can keep the memory that the sort used.
- **`PRAGMA shrink_memory` has no effect that a test can see.** The
  restore of the page cache sets the value that `PRAGMA cache_size`
  reports.
- **The watchdog works on Linux only**, because it reads `/proc`.

## Procedure for a driver upgrade

1. Set the new version of `github.com/mattn/go-sqlite3` in `go.mod`.
2. Run `TestSQLiteVersionReviewed`. It fails. Do not change
   `reviewedSQLiteVersion` before step 4.
3. Run `TestOpcodeTablesMatchSQLiteSource`. It reads the amalgamation of
   the new version and reports each difference with the tables of
   `plan.go`. For each difference, read the case of the opcode in the
   interpreter: the registers that it writes and the way that it moves
   control.
4. Set `reviewedSQLiteVersion` to the new version.
5. Run `TestBudgetArgumentCountsOfRealStatements` and
   `TestBudgetPlanOfRealStatements`. Each statement must pass without a
   refusal.
6. Measure the time at each cap of Section 4 and the peaks of Section 3.
   Adjust the budgets.
7. Measure the time of FTS5 for a pattern of distinct terms with 1600,
   6400, 25600, and 64000 terms.
8. Run `make check` and `make check-race`.
