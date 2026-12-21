# Ohya through the lens of the Bitter Lesson

Research review, 2026-12-21. The measurements below come from earlier
Ohya experiments. The proposed experiments have yet to run.

**What would we build differently if computation became 100 times cheaper
and the available history grew 100 times larger?**

In [The Bitter Lesson](https://www.cs.utexas.edu/~eunsol/courses/data/bitter_lesson.pdf),
Rich Sutton argues that general methods that exploit more computation
tend to outperform methods that encode human knowledge about a problem.
He identifies search and learning as two ways to exploit that computation.

For Ohya, the question is how much more a capable agent can learn from
the same history when it can afford to investigate further.

## 1. Which problems should Ohya solve itself?

Several attractive features would encode our current understanding of
memory. Before making them permanent, test how well an agent can perform
the same work on demand.

| Proposed capability | Alternative to test |
|---|---|
| Decision extraction | Reconstruct a decision when the task requires it. |
| Automatic handoffs | Investigate the previous state of work and check the current files. |
| Knowledge graphs | Discover relationships through search. |
| Importance scores | Determine importance from the current task. |
| Staleness detection | Compare historical evidence with current conditions. |
| Duplicate mistake detection | Search for analogous failures before acting. |
| Automatic categorization | Let future models classify the original evidence differently. |
| Hierarchical summaries | Keep the original evidence available at low cost. |
| Specialized retrieval rules | Let agents experiment with search strategies. |

The risk is that our assumptions about memory expire sooner than the
infrastructure we build around them.

## 2. What Ohya already gets right

The [architecture](../ARCHITECTURE.md) preserves original transcript
records and normalizes them deterministically. Agents can use read-only
SQL and full-text search across devices. Ingestion requires neither
embeddings nor a model to classify each Event. Different agents can
interpret the same local history.

A transcript recorded today could become more valuable in three years.
A future model might recognize evidence that today's models miss.
**The intelligence interpreting memory can improve without rewriting
the memory.**

## 3. What the search experiments tell us

The [guided search experiment](recall-experiments.md) used ten questions.
The investigator inspected results, changed search terms, and adjusted
where excerpts started. Some searches stopped early.

| Maximum calls per question | Total calls | Questions with matching evidence |
|---:|---:|---:|
| 1 | 10 | 4 of 10 |
| 5 | 38 | 7 of 10 |
| 20 | 83 | 9 of 10 |

A separate join to `sessions.repo` resolved the remaining question about
project ownership. This small, manually guided experiment measured evidence
discovery. It leaves autonomous search and task correctness untested.

**Some retrieval failures might reflect the search budget.** An agent can
inspect evidence, form a hypothesis, identify a gap, and search again.
Once it has enough evidence, it can verify the answer. Faster inference,
parallel work, and lower costs could improve this process while the
database stays largely unchanged.

## 4. Which constraints have we implicitly accepted?

### Retrieval must succeed in one or two calls

Latency, inference cost, and context limits favor a good first page.
What happens when an agent can afford 100 searches per task, 1,000 per
investigation, or 20 independent investigators? What can it discover
during 30 minutes of background work or a review of every related Session?

The cost of exploring the next thousand results may eventually matter
more than the quality of the first ten.

### The system must predict relevance

An insignificant build error from six months ago could become the key
evidence in tomorrow's investigation. Relevance depends on a future task
we cannot yet describe. Measure how well we can recover that error when
the task arrives.

### Memory must fit in the context window

An agent can query subsets, compute aggregates, compare Sessions, test
hypotheses, and follow references back to original evidence. It can use
the database as an external workspace while keeping only the current
question and intermediate results in context.

### Every record must be interpreted on arrival

Summaries, embeddings, classifications, and links incur a cost for each
new record. Deferring interpretation until a task needs it lets the agent
use the best model available at that time. Measure the additional query
latency against the work saved at ingestion.

### We must design the optimal memory strategy

We choose which fields to search, when to consult history, and how to
assemble context. Can agents discover better strategies through experience
and measurable feedback?

## 5. Learning from experience

Ohya captures objectives, tool calls, failed hypotheses, user corrections,
implementation attempts, tests, reviews, and sometimes later regressions.
Those records could help evaluate how agents work.

| Question | Potential feedback |
|---|---|
| When should an agent search history? | Change in task completion with recall. |
| Which search should it run next? | Discovery of useful evidence. |
| When should it stop? | Additional benefit per unit of cost. |
| Which evidence should it trust? | Subsequent verification and corrections. |
| How much context should it retrieve? | Correctness at different token budgets. |
| Which approaches should it avoid? | Repeated failures under comparable conditions. |

Start with competing instructions, generated search strategies, and
automated evaluation. Select strategies on measured outcomes and test
them on unseen projects. This requires no foundation model training.

## 6. How does memory scale?

The [storage study](storage-roofline.md) asks how much history fits on a
hub. The next question is how much that history improves task performance.

Write the relationship as `Q = f(H, C, M, T)`. Here, `Q` is task success
rate, `H` is available history, `C` is computation spent investigating it,
`M` is model capability, and `T` is available context. We do not know the
shape of this function.

### Experiment 1. Vary search computation

Keep the model, tasks, and history fixed. Compare a baseline without
memory against budgets of 1, 4, 16, 64, and 256 search calls. Measure
task success, evidence quality, latency, and cost. Record actual calls
and tokens because calls vary in cost. Check for gains, plateaus, and
errors introduced by additional search.

### Experiment 2. Vary available history

Test 1,000, 10,000, 100,000, 1 million, and 5 million Events. Keep the
answer present throughout. How much additional computation maintains
the same quality as the corpus grows?

### Experiment 3. Vary model capability

Give different models the same database, interface, tasks, and computation
budget. Do better models extract more value from unchanged historical data?

### Experiment 4. Vary parallel investigation

Compare one long investigation with several independent investigations
of different hypotheses. Keep total computation approximately equal.
Measure evidence coverage, elapsed time, and incorrect conclusions.

### Experiment 5. Let agents improve their search strategies

Allow agents to revise retrieval instructions across repeated historical
tasks. Compare the resulting strategies with manually written recipes on
unseen tasks and projects.

## 7. What to optimize in the architecture

| Property | Benefit |
|---|---|
| Lossless history | Future models can reinterpret old evidence. |
| Cheap random access | Agents can explore more hypotheses. |
| Low query latency | Longer search sequences become practical. |
| Concurrent reads | Independent investigations can proceed together. |
| Efficient bulk processing | Agents can analyze large populations of Events. |
| Stable Event identity | Readers can verify citations. |
| Temporal queries | Investigators can reconstruct what was knowable at a given time. |
| Reproducible snapshots | Researchers can compare experiments. |
| General query interfaces | Future strategies remain possible. |
| Cheap storage | More experience remains available. |
| Accurate provenance | Readers can distinguish observations from interpretations. |

The [hub cutover](storage-roofline.md) reduced the main database from
37.67 GB to 14.05 GB. If compression increases the cost of exploratory
queries, measure the trade-off. How much useful investigation can we
perform per unit of cost?

## 8. What to defer until we have evidence

- A permanent ontology of coding work or a mandatory knowledge graph.
- A universal definition of memory importance.
- An elaborate consolidation pipeline or a fixed hierarchy of summaries.
- A mandatory embedding model.
- A large collection of task-specific retrieval rules.
- A proprietary representation of agent reasoning.
- A permanent dependency on one model.

Test whether the benefits of each approach persist as computation and
model capability increase.

## 9. Where the Bitter Lesson does not apply

Authentication, authorization, privacy, durability, transactional
correctness, synchronization, data integrity, and provenance require
explicit engineering and verification. Users must control retention
and deletion. A future model cannot recover evidence we failed to
preserve or undo an unauthorized disclosure.

## 10. Three directions for Ohya

| Product direction | Primary investment |
|---|---|
| Search engine for coding Sessions | Retrieval quality |
| Intelligent memory system | Automated interpretation and organization |
| Experience store for increasingly capable agents | Fidelity, accessibility, computation, and feedback |

The third direction offers a potential advantage for a local-first,
model-independent system. As models improve, users may extract more value
from history they already own.

## 11. The next experiment

**How far can an autonomous agent get with the existing Ohya architecture
as its computation budget increases?**

Use the existing hub, search engine, and stored records. Start with the
[two-task pilot](first-principles.md#where-to-resume) to verify the method,
then expand to 100 historical tasks.

1. Restore the repository and restrict history to what was available
   before each task. Exclude the eventual solution.
2. Define the expected outcome and independent checks before each run.
3. Run the same tasks without memory and with increasing search budgets.
4. Verify outcomes and record cost, latency, and supporting evidence.
5. For each failure, identify the earliest stage that explains it.

| Failure stage | Question |
|---|---|
| Recording | Did the information ever exist? |
| Capture | Did Ohya preserve it? |
| Access | Could the agent retrieve it through the interface? |
| Discovery | Did the agent find it? |
| Interpretation | Did the agent understand it? |
| Action | Did the agent act correctly on what it understood? |

Use the distribution of failures to decide where to invest.

**Build a system that becomes more useful when intelligence becomes
cheaper.** Preserve experience faithfully, make it inexpensive to
investigate, and measure outcomes. The missing piece may be the ability
to test how effectively agents use the experience Ohya already holds.
