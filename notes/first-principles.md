# Ohya from first principles

Research review, 2026-12-20. This report proposes experiments. All measured
values below come from earlier project work. No new experiments were run.

The [storage study](storage-roofline.md) asks how much history fits on a
hub. The next question is how much that history improves a coding task
for a given budget of agent context, time, and computation.

A roofline is the best result possible under stated constraints. A benchmark
with handpicked evidence gives a useful reference point. Better evidence
or a different agent could exceed it.

## Where to resume

1. **Utility.** Measure how much correct historical evidence helps an agent.
2. **Retrieval.** Measure how often Ohya finds that evidence within a token budget.
3. **Execution.** Measure the minimum time and resources to deliver it.

Start with one task where a past decision matters and one where history
should add little. Freeze the repository and history at the start of each
task. Exclude the eventual solution. Record the expected outcome, supporting
Event IDs, and a correctness test before running the comparisons below.
Use this pilot to check the method before drawing conclusions.

## 1. Recall quality

**Which questions can the stored history answer?** Review the original
records and identify acceptable evidence for each question. Include
questions with no answer and questions with several plausible answers.

For each miss, find the first stage where the evidence became unavailable.

1. The agent recorded the information.
2. Ohya ingested the record.
3. The parser preserved the relevant fields.
4. Search included the evidence among its candidates.
5. The evidence ranked within the result budget.
6. The requesting agent interpreted it correctly.

Compare manual review, keyword search, structured queries, and agent-directed
search. Report the fraction of answerable questions with supporting evidence
in the first 1, 5, and 10 results. Count unsupported answers separately.

At review time, [NOTES.md](../NOTES.md#open-defects-and-gaps) reported
at most three candidates per [curated question](../testdata/recall/).
Add a case with more than ten plausible candidates to test ranking.

## 2. Agent effectiveness

**How much does memory improve coding outcomes?** Run each task in fresh
sessions with the same model, tools, time limit, and token budget. Vary
access to historical evidence. Repeat runs and score them blind.

| Condition | Information available |
| --- | --- |
| A | Repository code and tests |
| B | A plus project documentation |
| C | B plus Ohya |
| D | C plus directly supplied, verified historical evidence |

Compare correctness, regressions, repeated mistakes, elapsed time, and
tokens. For correctness, D minus B estimates the benefit with evidence
supplied. C minus B estimates the benefit with ordinary Ohya access.
D minus C estimates the opportunity to improve evidence delivery.
Report variation across runs and tasks. A negative difference matters too.

## 3. Context efficiency

**How little evidence is enough?** Hold the task and model fixed. Compare
snippets, neighboring Events, and Session navigation at each budget.
Count all tool responses, including unsuccessful searches.

| Returned tokens | Test |
| ---: | --- |
| 128 | Identify the relevant Session |
| 512 | Recover the decision |
| 2,048 | Explain the rationale |
| 8,192 | Recover enough context to implement the change |

These are proposed test points. Record the smallest budget that preserves
correctness for each task. Compare with the [recall plan](../plans/003-recall-tool-improvements.md).

## 4. Search latency

**What work must each query perform?** Separate point reads, Session
reads, ranked search, chronological search, and analytics. For each,
estimate the minimum bytes read, computation, and bytes returned.

A lower bound on elapsed time is the largest of the following durations,
assuming the work can overlap and the rates are upper bounds.

- Required disk bytes divided by disk bandwidth.
- Required processor work divided by processor throughput.
- Returned bytes divided by transport bandwidth.

Measure cold and warm caches separately. Count pages, decoded blocks,
matches scored, and rows sorted. Compare median and tail latency with
the bound. [Plan 008](../plans/008-l1-scent-and-search-ergonomics.md)
reports 35.9 ms and 9.7 ms for two query forms. Include the repeated-term
case where [snippet generation](../docs/adr/0026-statement-memory-budget.md)
can dominate a query.

## 5. Freshness

**How soon can another Device find an Event?** Measure from a complete
line written on the source Device to the first successful remote query.
Time detection, upload, commit, and query visibility separately.

With uniform arrivals and exact two-second idle polling, detection waits
are uniform from zero to two seconds. The median is 1 second. The 95th
and 99th percentiles are 1.90 and 1.98 seconds. With constant downstream
delay, only 100 ms remain for the two-second 95th percentile target.
With variable delays, measure the full distribution end to end.

Extend the [freshness test](../cmd/ohya/freshness_test.go) to compare
first arrival after idle, sustained traffic, and offline catch-up across
two Devices. Compare polling and file notifications at equal processor
budgets. See the [freshness targets](../docs/performance.md#freshness).

## 6. Synchronization and replication

**How much work does one new Event require?** Per byte of new transcript,
measure network bytes, disk reads and writes, pages modified, bytes verified,
and processor time. Repeat with a fixed change and increasing hub sizes.

Separate [Batch upload](../docs/sync-protocol.md) from replica refresh.
The [replica checks](../NOTES.md#replica-checks-on-2026-12-16) read the
staged database to verify it. Which checks can scale with changed pages
while still detecting damage to unchanged pages?

## 7. Maintenance

**Which data must each operation touch, and for how long must the hub
stop serving queries?** The [packed hub cutover](../NOTES.md#hub-and-release)
recorded the following downtime.

| Phase | Minutes |
| --- | ---: |
| Copy | 31 |
| Search indexes and checkpoint | 31 |
| Verification | 54 |
| Total | 116 |

Verification took about 47% of downtime. For rebuilds, parser upgrades,
verification, backups, restores, and repacking, measure bytes touched,
peak temporary space, elapsed time, and exclusive access time separately.
Test which phases can use a consistent snapshot while writes continue.

## 8. Resource consumption

**Can idle cost stay constant as history grows?** Vary historical file
count independently of the active write rate. Measure processor time,
memory, wakeups, and disk reads during idle periods, active uploads,
and catch-up. Compare configurations at the same freshness target.
Start with the [observability plan](../plans/001-runtime-observability.md).

## 9. Durability

**Which acknowledged Events survive each failure?** Track a known set
of Events across the original transcript, hub, replica, and backup.
Simulate loss of each copy in an isolated fixture. Include a lost
Acknowledgment and a restore from an older backup. Measure missing and
duplicate Events, recovery time, and how much history depends on retained
source files. Check the [sync contract](../docs/sync-protocol.md).

## 10. Memory growth

**When does more history help, and when does it introduce ambiguity?**
Replay the same questions against progressively larger historical snapshots.
Keep the answer present throughout one series. In another series, add
older history that contains previously missing evidence. Include decisions
that later changed. Measure answerability, ranking, stale answers, token
cost, and task correctness at each size.

Use these results to decide whether to prioritize coverage, ranking,
context selection, or execution speed. Keep the corpus cutoff and task
definitions with each result so future runs can reproduce the comparison.
