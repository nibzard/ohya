# Three recall experiments on 2026-12-20

**Use the existing project filter first.** On this sample it found 21
more final replies in the top ten. Adding vectors after that gained
two more on balance. Keep global search for uncertain or cross-project
requests. Use follow-up searches when a result gives a new clue.
This run does not justify adding a persistent vector index.

See the [aggregate results](recall-results.csv) and the
[intervention plan](recall-intervention.md). Each results row counts hits
for one method and target. The `at_10` column counts target Events in the
first ten results. The `session_at_10` column counts matches to the target
Session. Columns ending in `_2048` use the same token budget.

## What counts as a hit

I tested retrieval on a local packed hub. A hit means that the target
Event appeared in the results. It does not establish that the agent
answered correctly. A different Event may also contain a good answer.

The replay used 100 earlier requests from 100 Sessions. Of those, 24
contained question marks. The rest were mostly instructions. I kept
requests out of the index and used the first eligible assistant reply
as the original target. Forty-five replies started with language like
"I'll" or "Let me". I therefore checked the last assistant message before
the next user turn or the end of the Session. In 77 cases, the original
record explicitly marked this message as `final_answer` or `end_turn`.
It differed from the first target in 61 cases. I report this subset
separately because it better represents the end of the work. I chose
this check after inspecting the first results.

## 1. Does a larger query budget help?

I tried two different ways to spend the budget.

**Guided search on the live hub.** I used ten questions with evidence
markers from the [curated set](../questions/recall-bench-curated.json)
and the existing local `recall-runs/live-prompts/questions.json`. I
excluded the count question, which needs a different scoring rule. I
used the [existing grading fields](../cmd/recall-bench/questions.go)
but required one excerpt to contain both an evidence marker and the
answer strings. I wrote searches, inspected results, and tried new terms
or changed where the excerpt started. Each call returned up to ten
excerpts of 1,600 characters each.

| Maximum calls per question | Calls across ten questions | Matching excerpts found for |
| ---: | ---: | ---: |
| 1 | 10 | 4 questions |
| 5 | 38 | 7 questions |
| 20 | 83 | 9 questions |

I stopped early on some questions. The remaining case asked which
project owned a task. A separate join to `sessions.repo` resolved it.
A different case needed the part of a long record near a filename.
Returning the first 1,600 characters hid the evidence.

I had seen the answer keys. These are guided checks of what the hub
can return. The early runs surfaced copies of benchmark questions and
excluded one original upload. I replayed the fixed queries with cutoffs
before November 21 for the curated set and before December 3 for the
local set, in UTC. The final run returned 778 rows with no query errors.
No model generated or graded independent answers.

**Automated feedback on the sample.** Each extra search looked for a
term from earlier hits. The procedure weighted uncommon terms that
recurred in the first five results of each search. It saw no target
identifiers. The table counts a target seen anywhere in the returned
rows. The comparison uses the same maximum number of rows.

| Search calls | Rows per call | First reply out of 100 | Final reply out of 77 | One deeper search for final reply |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 45 | 26 | 26 |
| 5 | 5 | 48 | 28 | 30 |
| 20 | 5 | 53 | 34 | 42 |

Twenty calls consumed a median of 10,791 message tokens, including
repeated hits. One call for five rows consumed 506. At a fixed depth of
ten, fusing the ranks from 1, 5 and 20 calls retrieved 28, 23 and 20
final replies respectively. More automated searches amplified earlier
mistakes. This feedback rule is only one possible search strategy.

## 2. How much neighboring text helps?

Each method had 2,048 WordPiece tokens for whole message excerpts. The
count excludes query text, identifiers, and formatting. I used the
same ranked list and filled the budget with hits or with nearby assistant
messages from each hit's Session. The window counts retained messages,
so it can skip tools, user messages and unsampled Events. The interleaved
method takes one message from each of the top five windows in turn.
The random control samples up to ten other positions per hit.

| Selection | First reply / 100 | Final reply / 77 | Final reply / 77 with project |
| --- | ---: | ---: | ---: |
| Hits only | 49 | 30 | 54 |
| Up to five on each side | 55 | 33 | 53 |
| Up to twenty on each side | 50 | 36 | 48 |
| Interleave five windows | 55 | 36 | 54 |
| Random positions in the same Session | 45 | 31 | 51 |

The interleaving rule approximates selective reading. No agent chose the
windows individually. When the project was known, adding a wide window
displaced more useful matches than it recovered.

## 3. Do flat vectors improve retrieval?

I compared full-text search, exact vector search and rank fusion. The
table counts targets in the first ten hits. Project scope means the
request's repository or working directory was known at query time.

| Method | First reply / 100 | Final reply / 77 | Final reply at rank one / 77 |
| --- | ---: | ---: | ---: |
| Keywords | 48 | 28 | 14 |
| Vectors | 51 | 31 | 9 |
| Combined | 57 | 33 | 15 |
| Project keywords | 70 | 49 | 21 |
| Project vectors | 71 | 42 | 15 |
| Project combined | 71 | 51 | 25 |

The project filter added 21 final replies to keyword search and lost
none. The estimated gain was 27 percentage points, with an approximate
95% interval of +18 to +38 points. This test assumes the target is in
the current project. It cannot measure losses on cross-project tasks.

Combining the methods within a project added four final replies and lost
two. The interval for the difference was −4 to +9 points. Excluding
single-session projects and requests repeated verbatim in indexed text
left 70 final replies. Project keywords found 45 and the combination
found 46. On the 27 requests with more than 1,000 candidate messages in
their project, both methods found 13.

Without project scope, the combination gained seven final replies and
lost two. The interval was −1 to +14 points. The larger gain on first
replies may reflect progress messages that echo the request. The test
did not judge whether other matches also answered the question.

### Cost on this host

- Encoding and writing 100,000 messages took 19 minutes 30 seconds on
  a shared machine. Each vector contained 384 32-bit floats. The flat
  file used 153.6 MB, excluding the model, text and identifiers. The
  scratch full-text index used 16.24 MB, excluding its content table.
- After warmup, the median vector query took 12.1 ms including
  encoding and scanning. The 95th percentile was 21.2 ms. The keyword
  query took 28.7 ms and 51.3 ms respectively, including term selection.
  These local timings exclude network, response generation and reading
  compressed payloads. They do not predict full-hub latency.
- The highest observed final-reply count under the 2,048-token cap was
  59 of 77 for project fusion with interleaved windows. Project keyword
  hits alone found 54. This was an exploratory comparison of many
  combinations.

## How to interpret the sample

- The read-only [store reader](../internal/store/store.go) sampled 31
  ranges of 50,000 Event IDs. Range numbers started at 93 and advanced
  by 37 modulo 110. This is a sample from one machine. Its results may
  differ on other workloads.
- I took the first 100,000 distinct assistant messages of at least 80
  characters with no tool name or duplicate reference. The reader took
  up to 4,000 characters, then kept the first 126 WordPiece tokens per
  message. Both indexes used identical excerpts in the same order. The
  cap affected about 55% of messages. The sample covers 1,166 Sessions.
- I paired user requests with the first eligible reply within 149 Event
  IDs, using one request per Session. I filtered for short English
  questions and instructions, excluded tool results using the source
  record type and used seed 20261220. A user request identifies its own
  project from the Session repository, falling back to the working
  directory. I used that information only in the project comparisons.
  This test assumes that the answer belongs to the same project.
- I used up to ten distinct terms, preferring rare terms in the literal
  vocabulary, and joined them with OR. The scratch SQLite index uses
  [the hub's Porter tokenizer](../internal/store/migrations/012_fts_porter.sql)
  and its default BM25 ranking. I reran the keyword tests after finding
  that the first index used SQLite's default tokenizer. On final replies
  the default tokenizer scored 25 globally and 44 with project scope.
- For the vector test, I ran the
  [quantized MiniLM model](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2/blob/main/onnx/model_quint8_avx2.onnx)
  on the local CPU. I mean-pooled the token vectors, normalized them,
  and scored all 100,000 messages per query by dot product. The hybrid
  method summed reciprocal ranks using 1 / (60 + rank) over the first
  100 results from each method.
- I used 10,000 paired bootstrap resamples for approximate 95% intervals.
  They describe variation over requests and do not account for shared
  projects or the exploratory comparisons. I used Z.ai to critique the
  design, with no tool access or transcript samples.
- The host also ran other workloads. During the run a background packing
  batch hit its deadline. The next pass packed 894 Events, including
  the Event cited in the error. The logs do not establish the cause.

## Open question

How often does an agent resolve a real task from these results when
it has no answer key and only the project information available at
the time of the request? A useful follow-up would grade correct answers
and citations on unseen questions, including cross-project questions.
