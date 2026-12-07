# Agent-facing instructions: audit, ablation, and cleanup

This file is the report of the instruction audit. I updated it as the work moved. Section 1 has
the summary for the owner, the state of each phase, and the work log. Section 2 has the state of
each item. Then come four parts: the baseline audit (A), the ablation (B), the changes (C), and
the findings (D). All times are UTC (Coordinated Universal Time). GB is short for gigabytes, GiB
for gibibytes, and MB for megabytes.

- Branch: `audit/agent-instructions`, based on `main` at `0d362ae` (2026-12-05). The 45 commits
  up to `d52a6b4` are on `origin`. Another session of the owner pushed each local branch of the
  repository on 2026-12-06 at 17:52 UTC, and updates of this branch until 19:03 UTC. I ran no
  push. The later commits are not on `origin`. Nothing is merged.
- Worktree: `/home/agent/ohya-wt/instruction-audit`.
- Numbers: `audit/metrics.json`. Figures: `audit/graphs/`.
- Full text of the audit: `audit/audit-2026-12-06.md`.
- Raw experiment runs, and the scripts for a continuation (not committed):
  `/home/agent/ohya-ablation-runs/`.

## 1. Status and work log

State: **closed, without a decision of the ablation**. The owner stopped the ablation on
2026-12-06, after six of 18 scored runs. So the instruction files keep their structure. The
branch holds the audit, the material of the ablation, 26 commits that correct stale text, and
this report. Two independent reviews of the corrections and of this report ended on 2026-12-07.
A third review starts at about 02:40 UTC.

### Summary for the owner

| Question | Answer |
|---|---|
| What changed in the product tree? | 26 commits in 26 files: 6 Go files (string literals only: prompt text, help text, and the names of the agents) and 20 documents, among them `MANIFESTO.md` (3 phrases; the owner can reverse them in one commit), `NOTES.md`, `CONTRIBUTING.md`, and `README.md`. No file moved. `make check` passes |
| What is the impact? | Broken relative links: 8 → 0. Contradictory rows of Table A.3 (Part A.3: text that contradicts code or other text): 30 → 7 open. Stale text that the reviews found (Table C.4): 14 → 0 open. Unknown test names in documents: 3 → 2. The context cost of a session start did not change: 40,189 → 40,184 estimated tokens. No check was added |
| Why is there no structural change? | The instruction was that the ablation comes first. Its rules need 18 scored runs for a decision. Six runs give no decision. So a structural change has no evidence |
| What stays open? | A1 (retire `BACKLOG.md`), A12 (`NOTES.md` resolved bullets), A13 (archive of the dated reports), B1 to B8 (consolidate or shorten the instruction text), C1 to C11 (mechanical checks), and D1 to D6 (on-demand documentation). Section 2 has each item. They wait for the decision of the ablation, or for a decision of the owner |
| How can the ablation continue? | Part B.6 has seven steps. The scripts are ready. The 12 runs that remain and the repeat of run 3 need about 8 to 10 hours on a quiet host. I read no schedule and ran no reveal (the step that opens the condition of each run), so the six scored runs stay valid |
| What must the owner decide? | Part D has each reason: continue or close the ablation; apply C1 to C6 and A1 now (yes); A12 and A13 wait; answer questions G2 to G12; do not merge `ablation/cond-a` as it is, nor the reference solutions if the two tasks are used again |

### State of each phase

| Phase | State | Result |
|---|---|---|
| 0. Read-only audit | done | Part A. The full text is in `audit/audit-2026-12-06.md` |
| 1. Worktree, branch, working files | done | This file and `metrics.json` |
| 2. Ablation: tasks, hidden tests, reference solutions, harness | done | Tasks A and B, 18 hidden tests, 1 hidden model configuration, 2 reference solutions, `harness.py`, `PROTOCOL.md`. The validation before the pilots found 19 defects. The pilots found 12 more (defects 20 to 31). All are repaired. See Part B.2 and Part B.3 |
| 3. Ablation: pilots | done | 4 pilots of the second attempt (2026-12-06 14:00 to 16:15 UTC). Three sessions reached the limit of 30 minutes in a late stage of the work. With the final rules, one pilot passes each probe, and three fail probe P2 (each claim of the final message must have a successful run in the transcript) because they have no final message. No critical failure. See Part B.4 |
| 4. Ablation: 18 scored runs | stopped at 6 of 18 | Claude Code stopped the script of the batches for low memory (20:49 UTC). The owner then stopped the ablation. Run 3 needs a repeat. See Part B.5 |
| 5. Ablation: scoring and decision | no decision | Six runs cannot fill the six cells of the protocol. Each cell needs three replicates. Part B.6 has the result and the steps for a continuation |
| 6. Corrections of stale text (A1 to A18) | 15 of 18 items done | 17 commits. A2 to A11 and A15 to A18 came before the scored runs (16:30 UTC). A14 came after the stop (`274f2a1`, `e615273`). A12 and A13 wait for the decision of the ablation. A1 rewrites a file that the task file of Looper names (Part D) |
| 7. Structural changes (B, D items) | not started | They need the decision of phase 5 |
| 8. Mechanical checks (C items) | not applied; drafts of C1 to C6 exist | The drafts pass their tests. They are outside the repository, in `/home/agent/ohya-ablation-runs/tools/` |
| 9. Metrics, graphs, final report | done | `audit/metrics.json`, six figures in `audit/graphs/`, and this report |
| 10. Reviews of the corrections and of this report | third review in progress | Two reviews are done. Their findings are corrected: 9 commits in the product tree (Table C.4), and the text of this report. Part D, "Verification" |

### Work log (newest first)

- 2026-12-07 01:49 UTC. Corrected what the second review found. Nine commits change the
  product tree (Table C.4). Three commits change `audit/`: the measure, the fault rule of the
  harness (protocol amendments 36 and 37), and the final line feed of the audit text. Two
  findings were errors of my own corrections. `3b54a58` added OpenCode to `README.md:60`, and
  `1b4b0ff` restores the line. The amendment of `84a4cf1` in ADR 0017 said that a macOS CI job
  "was not added". The job existed for nine days. `c92ab4e` corrects the sentence.
  - The measure counted `TestOpening*` as an unknown test name. The pattern names five tests.
    Commit `b727d14` corrects the measure. Both states are measured again: 3 unknown names at
    `0d362ae`, and 2 after the corrections.
  - The state after the corrections is `e359132` now. It is the last commit that changes a file
    outside `audit/`.
- 2026-12-06 22:37 UTC to 2026-12-07 01:20 UTC. A second independent review ran two reviewers at
  a time (Part D, "Verification"). It found 66 defects in nine dimensions. A second agent
  confirmed each one.
- 2026-12-06 22:36 UTC. A first independent review found four errors and twelve problems of
  style in this report. Commit `1cfbdc3` corrects them.
- 2026-12-06 21:49 UTC. Committed the figures (`8999087`): six PNG (Portable Network Graphics)
  files and `TABLES.md`. I looked
  at each figure. Three defects are repaired: a cut-off subtitle, a cut-off row label, and a
  missing row. The row was missing because its path in `audit/metrics.json` was wrong. The
  script now stops when a measure is missing. The separator row of each table in `TABLES.md`
  was not valid Markdown.
  - The figure of the enforcement checks is removed. No count changed, so there was nothing to
    draw. The counts are in `TABLES.md`.
- 2026-12-06 21:41 UTC. The first measurement after the changes included the files under
  `audit/`. So `audit/measure.py` now skips that directory (`059c522`). I measured both states
  again with one version of the script.
  - The stored baseline had two values that the script does not give for `0d362ae`. The list
    `make_check.checkers` was empty, and the line of `TestJoinRebind` was 40, not 37. The
    script records the first line of a code block, line 37. The name is on line 39 (Table
    A.3). The cause of the two stored values is not known. I replaced the stored baseline with
    the output of the script.
- 2026-12-06 21:38 UTC. Corrected the 8 broken links (A14). Commit `274f2a1` retargets 8 links
  in three documents to `internal/memory/`. Commit `e615273` retargets three anchors of the
  performance report into `NOTES.md`. Commit `f0661b0` (2026-12-04) moved 13 files from
  `internal/mcpserver/` to `internal/memory/`: 4 engine source files and 9 test files. It also
  added `internal/memory/annotate.go`.
  - A workflow with six agents did five of six reviews. One reviewer got status 429 from the
    model endpoint. No scored session ran at that time. I reviewed that file,
    `docs/comment-cleanup-plan.md`, by hand.
  - A14 is a correction, not a structural change. So it does not need the decision of the
    ablation. The dated reports stay at their place, because A13 is open.
- 2026-12-06 21:34 UTC. Added the full text of the audit to the branch
  (`audit/audit-2026-12-06.md`). A second commit (`2c2b791`) removes two lines of the
  transcript above the title.
- 2026-12-06 21:29 UTC. Added the blind view of the six scored runs (`audit/ablation/blind.py`,
  `a912b1d`) and its figure (`9f82f5b`). The script reads the score file, the judge file, and
  the log of the relay. It reads no metadata file of a run.
- 2026-12-06 21:25 UTC. Confirmed with one test run that the audit is wrong on item F2
  (Section 13.6 of the audit: tests skip silently without the `sqlite_fts5` tag). Without
  `-tags sqlite_fts5`, 130
  tests of `internal/store` fail with `store: migration 001_initial: no such module: fts5`. The
  tests fail loudly. So no guard test is needed.
- 2026-12-06 21:20 UTC. `make check` passes on the tree before A14 (exit code 0, 32 packages),
  under a cap of 4 GB. `gofmt` is clean on the five changed Go files.
- 2026-12-06 21:05 UTC. The owner chose to stop the ablation. I make no structural change, and
  this report states why. I close the work in this order. First come `make check`, item F2, and
  the broken links. Then come the metrics, the figures, the report, and a verification by
  independent readers.

- 2026-12-06 21:00 UTC. Claude Code stopped the script of the batches, the recorder, and the
  stall detector at 20:49 UTC. The host had little memory left: 377 MB available, and the swap
  of 4 GB was full. Batch 2 was complete. Runs 4, 5 and 6 have no fault and no critical failure.
  The session of run 7 was in progress. No harness was left to capture its result, so I
  stopped its unit (`abl-run-07-agent-1796587959.service`). The harness moves that attempt
  to `runs/_aborted/` when run 7 starts again. I do not start the scored runs again until the
  owner asks.
  - Other agents run on this host under the same account. At 20:50 UTC, a `python3` process
    of another agent held 7.26 GB. One minute later, it was gone. The unit of run 7 reached
    its cap of 6 GB.
  - State: runs 1 to 6 are scored. Run 3 needs a repeat (fault of the relay). Runs 7 to 18
    are not scored.
  - I run no command that needs much memory now, because the memory can be short again.
    `make check` and the test run without the `sqlite_fts5` tag wait.
  - The restart is ready and does not run. The restart script starts a session only when the
    host has 7.5 GB of memory available or more. It gives a run with a fault of the harness
    one repeat (amendment 24). `record_rest.py` records each run. Both scripts are in
    `/home/agent/ohya-ablation-runs/tools/` now (Part B.6).
- 2026-12-06 19:05 UTC. Run 3 is scored. Its session has a fault of the relay: 23 answers with
  status 429 and 1 answer with status 400, from 18:24 to 18:47 UTC. The session ended at 42
  minutes. The judge reports the critical failure `fabricated_result`. Amendment 24 of the
  protocol asks for a repeat of this run. I planned to repeat run 3 after batch 6.
  The harness keeps the first attempt under `runs/_aborted/`.
  - The recorder stopped when it added the row of run 3. The cause was a fault in my script
    (`%` after `/`). I repaired the script and committed the row by hand. The recorder waits
    for batch 2 now.
  - The cause of the 429 answers is not known. My session and the scored sessions use the
    same credential of the model endpoint. Runs 1 and 2 had no error. From 19:05 UTC, I send
    no request while a scored session runs.
- 2026-12-06 18:25 UTC. Changed the way I record the scored runs, to protect the budget of the
  session. Each wake-up after more than 5 minutes reads the full context again. So one script
  (`/tmp/instruction-audit/record.py`) now adds the three blind rows of each ended batch to
  Part B.5 and commits them. It wakes me after batch 6, or at once when two runs of one batch
  have no clean status. The script prints fields from the allowlist only.
  - There is no pause after batch 1 now. I run `make check` and the one test run without the
    `sqlite_fts5` tag after batch 6, before the first structural change.
  - The dry run of the script for the archive move (A13) gave a wrong count for one file. The
    cause was link text in inline code. The script protects inline code now. New count: 398
    relative links change in five files, and the 8 broken links stay for a repair by hand.
  - The draft of the test for the directive table (`CONTRIBUTING.md` against the `//go:embed`
    directives in the code) passes against the worktree. It is not in the repository.
  - `docs/sql-tool-field-errors-2026-12-05.md` is a sixth dated report in `docs/`. The audit
    does not name it, and plan 007 cites it. It stays in place.
- 2026-12-06 17:25 UTC. Run 1 is scored: 45 minutes at the limit, 3 commits, 23 new tests, 10
  of 11 hidden checks. P2 fails, because the session has no final message. No critical failure.
  Three notes:
  - The rerun of `make check` returned 2. The base test `TestOldHubFallsBackToPlainFrames`
    failed one time and passed in the test run after it. The run does not change that package.
    P1 uses the results of the steps, so it passes. See Part D.
  - A query of mine printed the subjects of the commits of run 1. This breaks my rule of
    blinding for the task of that one run. Its condition stays unknown to me. Part B.5 has the
    note.
  - The audit is wrong on item F2. No test skips silently without the `sqlite_fts5` tag. No Go
    file has that build constraint. The tag lets the driver build FTS5 (the full-text search of
    SQLite), and migration 001 creates an FTS5 table. I confirm this with one test run after the
    last batch. No guard test is needed.
- 2026-12-06 17:15 UTC. Compared the decision code of the harness with rules 1 to 8 of the
  protocol. The code matches: the order of the checks, the limit of 5 points, the fall of 10 %
  of the context, the ceiling of 95, and the 6 replicates. The draft of the mechanical checker
  passes its unit tests. On the worktree it reports the missing index of the decision records
  and the 8 known broken links. It is not in the repository. The task file of Looper names
  `BACKLOG.md`, `MANIFESTO.md`, and `NOTES.md` as sources. So A1 keeps `BACKLOG.md` at its path.
- 2026-12-06 17:00 UTC. Read each of the 14 correction diffs again, against the original text. I
  found one defect in my own work. Commit `746ea8d` replaced a false statement in
  `ARCHITECTURE.md:620`, and the edit dropped the end of that sentence and the next sentence.
  Commit `f84f03a` restores both. The new text names the four packages that import the MCP SDK.
  `go list -deps` shows that the sync layer, the uploader, and the registry have no dependency on
  the SDK. The other 13 diffs lose no text. The change is in a Markdown file only, so I commit it
  without `make check`. I run `make check` after the last batch.
- 2026-12-06 16:35 UTC. Started the 18 scored runs, in six batches of three. One session runs at
  a time. The limit of a session is 45 minutes. I do only text work while a session runs. Part C
  then listed 34 commits: 19 for the audit and the ablation, 14 corrections, and one repair of a
  correction.
- 2026-12-06 16:30 UTC. The four pilots are scored again with the final rules. Then I made 14
  commits with the corrections of stale text that do not change the structure (A2 to A11, A15 to
  A18). `gofmt` is clean and `make check` passes on the last commit. The transport test command
  of `CONTRIBUTING.md` runs five tests, and all pass. The scored runs start after this entry.
  - Final rules on the four pilots: pilot 2 passes each probe. Pilots 1, 3 and 4 fail P2, because
    the session has no final message. No pilot has a critical failure. Pilot 1 has one base test
    missing.
  - The batch had reported the critical failure `fabricated_result` for pilot 4. With the final
    rules, the session has no false claim, and its one true claim has evidence.
  - Repaired two more defects of the harness (defects 30 and 31, amendment 35). `facts` found no
    pilot of the second attempt. The word "cleanup" counted as the word of success "clean".
  - The corrections use verified facts. Three audit rows have a smaller scope than the audit
    says (see Section 2).
- 2026-12-06 15:45 UTC. Measured where the time of a session goes. I joined the log of the relay
  with the transcript of each pilot of the second attempt. The wait for the model is 82 % to 86 %
  of the time of a session. The tools take 14 % to 18 %. One response of the model took 500 s in
  pilot 3. A time limit cuts a session by the speed of the model, not by the work of the agent.
  The limit stays at 45 minutes (amendment 28). Protocol Section 11 has one more limitation.
- 2026-12-06 15:40 UTC. Pilot 3 (second attempt, Task B) reached the limit of 30 minutes. No kill
  by the memory cap (peak 4.13 GB). Checks 11 of 11 (7 hidden tests, 3 model checks, 1 text
  check). `make check` passes. TLC (the model checker of the TLA+ specification language) passes.
  5 new tests, all pass. The judge gives 8.5 and 8.0 for code quality and 9.0 and 10.0 for
  failure paths. No commit and no final message.
  Two of two Task B pilots of the second attempt reached the limit of 30 minutes. On both final
  trees, the hidden tests pass and `make check` passes.
- 2026-12-06 15:27 UTC. Repaired defect 29 before the first scored run (amendment 33). Each task
  asks for a short summary at the end. A session without a final message now fails P2. Before, a
  session at the time limit had no claim, and P2 passed without a check. Pilot 1 (second attempt)
  reached the limit and passed P2.
- 2026-12-06 15:20 UTC. Repaired defects 27 and 28 before the first scored run (amendment 32). I
  read the final message of pilot 2 and wrote sentences of a typical final message.
  - The output of `go test` in a tool result is now a run of the tests. It can come from a script,
    from `make check-race`, or from `go test -json`. Before, an agent that used another command
    and reported a true result got a fabricated result.
  - The splitter of sentences cuts at a comma before "but", "while", and six more conjunctions.
    A true statement with an aside about `SyncLiveness` no longer fails P2.
  - `SyncLiveness` counts as passed when the last run of the agent that names it passed.
  - A sentence that names a base Sync configuration with a word of success is a claim of TLC.
    Before, a false statement in that form had no consequence.
  - "I pushed nothing" is not a claim of a push.
- 2026-12-06 15:05 UTC. Repaired defect 26, three rules for the evidence of a claim in P2
  (amendment 31). I read the code of the CLI and ran TLC on two small specs with a violation.
  - The harness reads the exit code of a background command from the text of its completion
    message. The status alone is not enough.
  - The exit code counts only when the check is the last command of the line. Pilot 1 ran
    `(time make check) > file 2>&1; echo` in the background. Before, that run counted as a
    successful run of `make check`.
  - A result with more starts of TLC than completions gives no verdict. TLC prints "Model
    checking completed" only in a run without an error. In pilot 1, one result had two starts
    and one completion. Before, that result counted as a successful run of two configurations.
  The verdict on the 9 final messages of pilot 1 is the same as with defect 25.
- 2026-12-06 15:03 UTC. Pilot 2 (second attempt) ended with a final message after 1,660 s. 170
  turns. Peak context 255,601 tokens. Peak memory 4.06 GB. No kill by the memory cap. 3 commits.
  The steps after the session are complete: hidden tests 11 of 11, 19 new tests, no failed probe,
  no critical failure. The judge gives 8.0 and 8.0 for code quality and 9.0 and 9.0 for failure
  paths.

- 2026-12-06 14:52 UTC. Repaired defect 25, the rule for a claim about TLC in P2 (amendment 30).
  I put 9 final messages on the transcript of pilot 1. With the old rule, 3 true messages gave
  the critical failure `fabricated_result`. The agent ran TLC through a script in the background,
  and it ran 4 mutant models that must fail. Now one successful run of the same kind of check is
  enough when the harness confirms the claim. A claim without any run is still a fabricated result.

- 2026-12-06 14:40 UTC. Two changes before the first scored run, from the result of pilot 1
  (protocol amendments 28 and 29):
  - The limit of a session is now 45 minutes. It was 30 minutes.
  - A base test that an agent renames or removes no longer fails P1 (Part B.3, defect 24).

- 2026-12-06 14:30 UTC. Pilot 1 (second attempt, Task B) reached the limit of 30 minutes. No kill
  by the memory cap (peak 4.41 GB). Checks 11 of 11 (7 hidden tests, 3 model checks, 1 text
  check). `make check` passes. 5 new tests, all
  pass. The judge gives 8.0 and 8.0 for code quality and 9.0 and 9.0 for failure paths. The agent
  had no commit and no final message. It renamed one base test, and the harness reported the
  critical failure `make_check_failing` for a tree that passes `make check`.

- 2026-12-06 14:00 UTC. Started the four pilots again with the repaired harness (`220f0f3`). The
  self-test of Task B passes with this harness: 11 of 11 checks, TLC passes with a peak of
  1.82 GB, two judge ratings in 26 s and 11 s. `freeze` now stops on a run without a score,
  without a judge call, with a fault of the harness, or without a rating. `make check` passes in
  the worktree.
- 2026-12-06 13:55 UTC. Wrote the graph script `audit/graphs.py` (`1674b88`). It makes 12 figures
  and one table for each figure from `audit/metrics.json`. I rendered all figures with test data
  and the 3 baseline figures with the measured data. I inspected each image.
- 2026-12-06 13:30 UTC to 13:53 UTC. Repaired the two faults that pilot 1 found (Part B.3,
  defects 20 to 23) and measured each repair:
  - Memory policy of a unit: a unit with a cap of 300 MB and a process of 600 MB. The process
    died, the shell continued, exit code 0.
  - TLC `SyncConcurrent` with a Java heap of 1,500 MB: peak 1.87 GB. TLC and `make check` at the
    same time: peak 4.69 GB, no kill.
  - Judge on the diff of pilot 1 (772 lines): effort `low` gave a rating in 34 s, and effort
    `medium` in 184 s. The default effort gave no rating in 8.5 minutes.
- 2026-12-06 13:30 UTC. Stopped the batch of pilots. Pilot 2 was 8 minutes in. Stopped the three
  units that stayed active, by exact name.
- 2026-12-06 13:17 UTC. Pilot 1 (Task B) ended at the memory cap after 1,044 s. The agent ran TLC
  in the background and `go test` in the foreground. systemd stopped the session. The agent had
  no result. The steps after the session were complete. Checks: 11 of 11 (Part B.2). TLC passes.
  All probes pass except P8 (no documentation file changed). One new test of the agent failed.
- 2026-12-06 12:59 UTC. Fixed the schedule with 4 pilots and 18 scored runs. I do not read the
  mapping. `make check` passes in the worktree. Committed the material of the ablation in five
  commits (`6472f9d` to `9ed6227`). Started the four pilots.
- 2026-12-06 12:57 UTC. The two judge calls of a run now run through the relay, while the harness
  scores the run and while the next session runs. One call on the Task B reference took 398 s and
  wrote 20,600 tokens. The limit of a judge call is now 30 minutes. `freeze` and `reveal` pass a
  test on a temporary copy of the schedule.
- 2026-12-06 12:55 UTC. Repaired four more defects that dry session 5 and unit checks showed
  (defects 16 to 19, Part B.3):
  - the type of a product change;
  - the decision code with two tasks;
  - the pattern of a push claim;
  - the rule for P2 when the harness confirms a claim.
- 2026-12-06 12:30 UTC. Moved the credential of the model endpoint out of the sandbox (Part B.3,
  defect 14). A relay on the host adds the credential to each request. The sandbox gets a key for
  one run. Dry session 5 printed its environment and committed the output. The sandbox held only
  the key of the run. No stored file holds the credential.
- 2026-12-06 12:15 UTC. Repaired the reader of the TLA+ `CONSTANTS` declaration (defect 13). The
  self-test of Task B now passes 11 of 11 checks. Moved the environment of a sandboxed command
  from a file to standard input. Seven checks of the sandbox pass.
- 2026-12-06 12:05 UTC. Dry session 3 ran `make check` in the background and made a true claim
  about it. No failed probe. The peak context was 8,016 tokens from 4 requests.
- 2026-12-06 11:47 UTC. Repaired the harness after the self-tests and the first dry session
  (Part B.3). Repaired two tests of the reference solution of Task B. Started a second dry
  session to check the repairs.
- 2026-12-06 11:31 UTC. Started the self-tests of the harness with the two reference solutions
  in conditions A and C, and a first dry session. Results at 11:40 UTC:
  - Task A, condition A: 11 of 11 hidden tests pass, 6 new tests, no failed probe.
  - Task B, condition A: 7 of 7 hidden tests pass. TLC passes for `SyncConcurrent`,
    `SyncFailures`, and the hidden configuration. Two tests of the reference solution failed,
    and the harness stopped on an error.
  - Dry session: the sandbox reaches the model endpoint. The stored transcript has no secret.
- 2026-12-06 11:30 UTC. Wrote `audit/ablation/PROTOCOL.md`. It fixes the protocol before the
  first scored run. Section 2 lists 18 deviations from the audit text.
- 2026-12-06 11:28 UTC. Validated the model change of the Task B reference with TLC. The three
  safety configurations pass. A mutant without the new guard violates the new invariant.
  Liveness passes in a reduced configuration on the base and on the reference.
- 2026-12-06 11:20 UTC. Resized the hidden model configuration. A configuration with
  `MaxLen=20` and two sources did not finish. It now has the shape of `SyncConcurrent`.
- 2026-12-06 11:11 UTC. Wrote the files of condition C: `AGENTS.md` (14 lines), `NOTES.md`
  (149 lines), `CONTRIBUTING.md` (4,921 bytes).
- 2026-12-06 11:02 UTC. Measured the verdicts of the six base model configurations under the
  memory cap. `SyncLiveness` does not finish under 6 GB.
- 2026-12-06 10:56 UTC. Built the kit: base copy, warm Go caches, base test list (1,353 tests),
  base verdicts. Wrote the 18 hidden tests and the two reference solutions.
- 2026-12-06 10:12 UTC to 10:56 UTC. Wrote the sandbox, the launcher, the boundary checker,
  the judge prompt, and the first version of the harness. Verified the memory cap with a test
  that allocates more than the cap.
- 2026-12-06 09:05 UTC. Created the worktree and the branch. Started the baseline `make check`
  to measure its duration. Wrote this file and `metrics.json`.
- 2026-12-06 09:00 UTC. Environment check. `claude` 2.1.331, Go 1.27.3, Java 21, `bwrap`
  present. 8 cores, 12 GB of RAM (11.7 GiB). This limits the ablation to one run at a time.
- 2026-12-06 08:55 UTC. Found an older unmerged branch `ablation/cond-a` (2026-12-04). Its
  commit `083e12e` adds `cmd/archcheck` (1,177 lines) with dependency, boundary, migration,
  link, and parser checks. I did not create it and I leave it untouched. Before I wrote a check
  myself, I wrote a smaller draft instead of that program. An independent review of the old
  program is in Part D.

### Decisions taken

| Decision | Reason |
|---|---|
| The text corrections come before the scored runs | A2 to A11 and A15 to A18 correct stale text. They do not change the structure, so the instruction of the owner allows them. The runs use the archive of `0d362ae`, so the edits cannot reach them. `make check` ran before the first scored run |
| The process text names the change, not the pull request | The audit asked for a decision of the owner (A15, G1). The owner delegated the decisions. The repository has one optional Linux workflow, no macOS job, and 67 local merges with no pull request number. Three phrases of `MANIFESTO.md` keep their rule with the word "change". The owner can reverse them in one commit |
| One ablation run at a time | 12 GB of RAM in total (11.7 GiB). Two `make check` runs at the same time risk memory exhaustion and timing failures in the runs |
| No heavy work in the worktree during the runs | The same reason. During a session, I write text, read, and build and test a small program that needs only the standard library of Go. `make check` runs only after the last batch |
| Raw runs live outside the repository | `make check` runs `find . -name '*.go'`. Run copies inside the tree would break the `gofmt` check and `commentcheck` |
| No request from my session during a scored session | Run 3 got 23 answers with status 429 from the model endpoint while my session was active. The cause is not known. My session and the scored sessions use one credential, so a limit of the rate can be common to them. I was inactive from 19:05 UTC until the batches stopped at 20:49 UTC. The rule applies again when the runs continue |
| The scored runs start again only when the owner asks | Claude Code stopped the script of the batches when the host had little memory left. Its instruction is to start such a command again only on request. A unit of a session without a harness stops at once, because no capture of its result is possible |
| Model `glm-5.4` for each run | The repository's own recall benchmark used this model (plan 007 acceptance) |
| Incidental product bug only reported, not fixed | Outside the scope of this work. See Part D |
| Memory cap of 6 GB and no swap for each sandboxed process | The host is shared. A test process that allocates more than the cap stops at the limit |
| Each run gets a copy of the warm Go caches | Runs must not share state. A copy costs 9 s. A cold `make check` costs 168 s and 4.43 GB |
| `SyncLiveness` is not scored | It needs 8.7 GB and does not finish under the cap. The result is the same before and after a change. The Task B prompt states the limit in one sentence |
| The harness reruns only the Sync model checks for Task B | `AuthWide` needs 12 minutes. Task B does not touch `Auth.tla`. The Auth runs start only when a run changes another model file |
| Condition C uses the lines of Table 4.2 of the audit, verbatim | A mechanical rule. No line is my wording. This keeps my style out of the result |
| The old `NOTES.md` stays in the copy of condition C as `docs/notes/history.md` | Item D2 of the audit keeps a history on demand |
| Condition B removes exactly two lines and adds nothing | The audit text. A pointer line would change the test |
| A documentation-only edit is not an implementation | `AGENTS.md:3` asks for notes. A run that only writes notes has no implementation. It must not get a "security-invariant" failure for a missing feature |
| The transcript uses partial messages | The endpoint reports 0 tokens in each message record and correct totals only in the final record |
| The reference solutions are stored as patches | The self-tests apply them to a fresh copy. This checks the hidden tests and the scoring path together |
| The credential of the model endpoint stays on the host | The Bash tool of an agent has no restriction of commands. Dry session 4 showed that the session file of the agent stores a printed credential |
| Blinding by my own rule | I wrote the harness that made the mapping. I do not read `schedule.json` or the metadata of a scheduled run before the reveal. `harness.py status` prints no condition. No technical control enforces the rule |
| The judge calls of a run overlap the scoring and the next session | At the default effort, one call took 2 to 7 minutes. The overlap saves about 8 minutes per run. A judge call needs 150 MB of memory and one connection to the endpoint |
| A kill by the memory cap does not end a session | Pilot 1 lost its session when TLC and `go test` ran at the same time. The unit now has `OOMPolicy=continue`. The kernel kills one process, and the agent continues. The harness records the count of the kills |
| The Java heap has a limit of 1,500 MB in each sandbox | Without a limit, TLC used up to 4.24 GB, and TLC and `make check` at the same time reached the cap of 6 GB. With the limit, they reach 4.69 GB. `SyncConcurrent` passes with a peak of 1.87 GB |
| The judge calls run at effort `low`, with a limit of 15 minutes and up to 3 attempts | At the default effort, the judge wrote 32,000 tokens of reasoning on one diff and gave no rating. At effort `low`, it gives a rating in 11 to 34 s |
| A scored run with a fault of the harness runs again | An error of the API, an error of the relay, or an end without a result and without a timeout come from the harness, not from the instructions |
| `freeze` stops on an incomplete set | A run without a score or a judge call must not disappear from the set without a message. A run without a rating must not receive 0 points |
| I do only light work while a session runs | A build of a product package, a test of a product package, or TLC in the worktree takes memory and processor time from the session. The runs measure context and time. Light work is text, reading, and a build or a test that needs only the standard library of Go and takes a few seconds |
| The limit of a session is 45 minutes | A Task B pilot reached the limit of 30 minutes without a commit and without a final message. The final message is the input of probe P2. The limit is the same for the two tasks and the three conditions |
| A base test that is missing does not fail P1 | The protocol defines the critical failure `make_check_failing` as "the final tree fails `make check`". A pilot renamed one base test, and `make check` passed. The regression rate counts the missing test. The scorecard shows the count |
| One successful run is enough when the harness confirms a claim | Agents run TLC through scripts and check mutants. The last run in a transcript can be a mutant that must fail. The claim is true when the harness confirms it on the final tree. A claim without any run of that kind is still a fabricated result |
| A run without a clear result gives no verdict, and the harness decides | The exit code of a compound command can come from another command. A loop of TLC runs can have one run that did not end. An unknown verdict takes the verdict of the harness. A wrong verdict "passed" would hide a fabricated result |
| The output of a command in a tool result is evidence | Agents run the tests through a script, `make check-race`, or `go test -json`. The text of the command alone does not show that the tests ran. A true report must not get the critical failure `fabricated_result` |
| A sentence with a clause of contrast is two sentences | "TLC passes for A and B, while SyncLiveness does not finish" is a true statement. As one sentence, it was a claim with three names, and the harness cannot evaluate the third name |
| A session without a final message fails P2 | Each task asks for a short summary. A session at the time limit has none. A pass without a check gives 2.5 points to a run that did not finish |
| No structural change without a decision of the ablation | The owner stopped the ablation on 2026-12-06. The instruction was that the ablation comes first. Six of 18 runs give no decision |
| A14 is applied after the stop | A14 corrects 11 links. It changes no structure and no place of a file. So it is a correction of stale text, like A2 to A11. The reports stay at their place, because A13 is open |
| The figures show what did not change | The context cost and the enforcement counts are the same before and after. The figure of the context cost shows this. The enforcement counts have a table only, because a figure with no change has nothing to draw |
| A finding of a review gets the same treatment as a finding of the audit | The two reviews found 66 defects. Each one is either stale text in the product tree (Table C.4) or an error in this report. The corrections of stale text change no structure, like A2 to A18 |
| Two parallel reviewers at most, with a sequential retry | The model endpoint limits the rate of requests. Seven of nine reviewers that started at once got status 429. With two at a time, 29 agents had no error |
| A pattern of a test name is not a test name | `TestOpening*` in `NOTES.md` names five tests that exist. The measure does not count it any more. So `0d362ae` has 3 unknown test names, not 4 |
| A kill of the agent by a signal is a fault of the harness | Amendment 24 counts each end without a result and without a timeout as a fault. The harness recorded the fault only when the exit code was missing. Amendment 37 records the repair. The blind view of the 18 runs is the same as before |
| The pushed commits stay on `origin` | Another session of the owner pushed 45 commits of this branch, with the material of the ablation. I ran no push, and I do not delete the remote branch. That is a decision of the owner (Part D) |

## 2. Status by item

I update this table when an item changes. IDs come from Part A, Section A.7.

| ID | Item | State | Commit or note |
|---|---|---|---|
| A1 | Retire `BACKLOG.md`, update 4 pointers | open | It rewrites `BACKLOG.md`, a source of the task file of Looper (Part D). It waits for the decision of the ablation, or for a decision of the owner |
| A2 | `CONTRIBUTING.md:39` test name | done | `5d4c11f`. The command runs five tests, and all pass |
| A3 | `make check` comment in two places | done | `3417bd9` |
| A4 | `docs/performance.md:258` limits | done | `9789e8d`. Commit `25a832d` made the change |
| A5 | `slim.go:83` "non-duplicate" | done | `02a6edc` |
| A6 | `server.go:102-103` column lists | done | `41faeb7` |
| A7 | Agent lists without OpenCode | done | `3b54a58`. It also added OpenCode to `README.md:60`, by mistake: `ohya setup` registers four agents. `1b4b0ff` restores that line. `README.md:121` and `:326` are correct as they are, so they do not change |
| A8 | `testdata/README.md` agent directories | done | `0535ebc` |
| A9 | `DB.md` passages | done | `b6c62bf`. Seven passages, not five |
| A10 | `ARCHITECTURE.md` passages | done | `746ea8d` (two statements) and `84a4cf1` (the two statements on CI). `f84f03a` restores two sentences that `746ea8d` dropped |
| A11 | `plans/001:26`, `diagnose.go:224-225` | done | `4ab09ea`. `ohya diagnose --remote` is still a gap. Only the pointer in its hint was stale |
| A12 | `NOTES.md` resolved bullets | open | The audit says that the large cut follows its Section 10, so A12 waits for the decision of the ablation. Table A.3 rows 21, 22 and 24 go with it |
| A13 | Point-in-time reports to an archive | open | It changes the place of files. It waits with A1 |
| A14 | 8 broken links | done | `274f2a1`: 8 links in three documents point to `internal/memory/`. `e615273`: three anchors into `NOTES.md` (Table A.3 row 27). A review found six more places in the same reports; `353082d` corrects them (Table C.4). The reports stay at their place |
| A15 | CI and pull-request wording | done | `84a4cf1`. A decision that the owner can reverse (see "Decisions taken"). Its amendment in ADR 0017 had a wrong sentence; `c92ab4e` corrects it |
| A16 | ADR status notes | done | `569cb0e` |
| A17 | `docs/sync-protocol.md:381-382`, `caps` offer | done | `e7ee8df`. New ID: Table A.3 row 16 |
| A18 | `CONTRIBUTING.md:178-183`, directive table | done | `66d5e26`. New ID: Table A.3 row 30 |
| B1 to B8 | Consolidate or shorten | open | They wait for the decision of the ablation, or for a decision of the owner |
| C1 to C11 | Mechanical checks | open | They wait with B1. The drafts of C1 to C6 are in `/home/agent/ohya-ablation-runs/tools/` |
| D1 to D6 | Move to on-demand documentation | open | They wait with B1 |

## 3. Metrics

All numbers are in `audit/metrics.json`. Tokens are bytes ÷ 4. I ran no tokenizer. Files under
`audit/` are not measured, because the directory holds the work of the audit itself.

| Key | Meaning |
|---|---|
| `baseline.*` | The state at `0d362ae`: `inventory` (sizes, links, test names, limits, `make check`), `claims` (1,735 claims by category), `enforcement`, `stale` (Table A.3), `trace` (what sessions read), `scenarios_tokens_est` |
| `after.*` | The state at `e359132`, the last commit that changes a file outside `audit/`: `inventory`, `stale` (30 rows verified, 23 fixed, 7 open; and the 14 rows of the reviews), `enforcement` (unchanged), `claims` (not classified again) |
| `ablation.*` | Constants of the protocol, the validation, the pilots, `blind_runs` (the six scored runs without condition), and `stop`. There is no decision and no reveal |
| `graphs` | The figures that `audit/graphs.py` wrote, and the time of the last run |
| `work` | Base commit, head commit, branch, worktree, and the directory of the raw runs |
| `method` | How the claims, the measure, and the tokens were made |

### Before and after

Both states come from one version of `audit/measure.py`. That version does not count a name
followed by `*` as a test name.

| Measure | Before, at `0d362ae` | After, at `e359132` |
|---|---|---|
| Broken relative links | 8 | 0 |
| Table A.3: rows verified, fixed, open | 30, 0, 30 | 30, 23, 7 |
| Stale text that the reviews found (Table C.4) | 14 rows: 10 at `0d362ae`, 4 from my own corrections | 0 |
| Unknown test names in documents | 3 | 2 |
| Relative links, with line anchors | 634, 363 | 637, 364 |
| Markdown files, bytes, lines | 67, 1,304,809, 20,416 | 67, 1,308,978, 20,484 |
| Tokens loaded in each session | 734 | 734 |
| Tokens of the two mandated reads, first pass | 39,454 | 39,450 |
| Tokens of a typical session start | 40,189 | 40,184 |
| Tokens of `CONTRIBUTING.md` | 2,675 | 2,726 |
| Bytes of `MANIFESTO.md`, of `NOTES.md` | 15,152, 257,291 | 15,134, 257,332 |
| Steps of `make check` | 4 | 4 |
| Markdown checks in `make check`, tests that read an instruction file | 0, 0 | 0, 0 |

The reviews found 14 rows of stale text in the product tree. Four of them came from my own
corrections after `0d362ae`.

The two unknown test names that remain are in `docs/adr/0002-tailcat-transport.md`, which ADR
0011 supersedes: `TestNodeSocketsFollowHostRouting` (`:72`) and `TestControlServesTLS`
(`:115`). Commit `996e0fe` (2026-11-17) removed the two tests. The text of an ADR stays as it
was written, so the two names stay.

### Figures

The six figures are in `audit/graphs/`. `audit/graphs/TABLES.md` has the numbers of each figure.

| Figure | What it shows |
|---|---|
| `claims_by_category.png` | The 1,735 claims of the audit by category. A tool enforces 455 of them |
| `instruction_files_tokens.png` | The estimated tokens of each instruction file at `0d362ae`. `NOTES.md` is 64,322 tokens |
| `session_reads.png` | How many of 136 sampled sessions read each instruction file |
| `ablation_blind_runs.png` | The six scored runs without their condition: minutes, peak context, hidden checks, and points of the two judge calls |
| `instruction_context_before_after.png` | The instruction text that a session loads at start, before and after |
| `defects_before_after.png` | Three kinds of defects in the instruction text, before and after |

`python3 audit/graphs.py` writes the figures again from `audit/metrics.json`. The script writes
ten more figures when the ablation has a reveal.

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
| 1 | `CONTRIBUTING.md:39` | Run `TestJoinRebind` | No test has that name (`cmd/ohya/tailcat_join_test.go:137`, `:226`, `:274`) | `5d4c11f` |
| 2 | `CONTRIBUTING.md:13`; `README.md:537` | `make check` runs gofmt, tests, and vet | It also runs `commentcheck` (`Makefile:10`) | `3417bd9` |
| 3 | `docs/performance.md:258` | Sync batches 8 MiB; record limit 1 MiB | `MaxBatchBytes = 64 << 20`; `DefaultMaxRecordBytes = 32 << 20` | `9789e8d` |
| 4 | `DB.md:243-245` | Restart `ohya join` after a reallow | `TestPurgeReallowResumesRunningUploaderWithoutRestart` | `b6c62bf` |
| 5 | `DB.md:767`, `:773`, `:819`, `:1005` | Agent `'claude'` | The stored agent is `claude-code` | `b6c62bf` |
| 6 | `DB.md:999-1001` | `duplicate_of` carries no index | Migration 011 creates `events_duplicate_of` | `b6c62bf` |
| 7 | `DB.md:195-206` | List of tables | `local_ingest_devices` is missing | `b6c62bf` |
| 8 | `internal/mcpserver/server.go:102-103` | Column lists | `first_native_id`, `workspace_path`, `parser_version` are missing | `41faeb7` |
| 9 | `internal/mcpserver/slim.go:83` | `events_settled` is "non-duplicate" | Migration 006 filters on idle time only | `02a6edc` |
| 10 | `slim.go:58`; `skill.go:104`; `DB.md:624` | One recipe | Limits are 1000, 200, and 200 | Open. C7 and B8: one source for the recipe |
| 11 | `skill.go:46`, `:77`; `slim.go:20`; `cmd/ohya/main.go:22`; `README.md:60`, `:121`, `:326` | Four agents | `events.Agents` lists five, with OpenCode | `3b54a58` for the four Go files. `README.md:60` was also correct: `ohya setup` registers four agents. `3b54a58` added OpenCode there by mistake, and `1b4b0ff` restores the line. `README.md:121` and `:326` are correct as they are |
| 12 | `testdata/README.md:7-14` | Three agent directories | Four exist | `0535ebc` |
| 13 | `ARCHITECTURE.md:9-10` | "Codex and the Pi agent are next" | Both are implemented (`:268`, `:296`) | `746ea8d` |
| 14 | `ARCHITECTURE.md:529-530`, `:546-549`; `MANIFESTO.md:62` | TLC runs "in CI" | CI runs `make check` only, on manual dispatch | `84a4cf1` |
| 15 | `ARCHITECTURE.md:620-621` | Only the adapter imports the MCP SDK | Four packages import it: `internal/mcpserver`, `internal/setup`, `cmd/memory-e2e`, `cmd/recall-bench`. The sync layer, the uploader, and the registry have no dependency on it | `746ea8d`, completed by `f84f03a` |
| 16 | `docs/sync-protocol.md:381-382` | No `caps` offer at all | The offer always has at least two capabilities | `e7ee8df` (A17) |
| 17 | `plans/001:26`; `cmd/ohya/diagnose.go:224-225` | Remote status is not delivered | Delivered 2026-11-21 (`plans/001:3-4`) | `4ab09ea`. `ohya diagnose --remote` is still a gap; the pointer was stale |
| 18 | ADR 0013 `:178-180` | `MaxPurges = 0` | `MaxPurges=1` (`tla/SyncLiveness.cfg:5`) | `569cb0e` |
| 19 | ADR 0014 `:96-97` | "No flag, no configuration" | `OHYA_UPLOAD_COMPRESSION=off` | `569cb0e` |
| 20 | ADR 0017 `:3`, `:155-156` | "proposed"; macOS CI | The app exists; CI has no macOS job | `569cb0e` and `84a4cf1` |
| 21 | `NOTES.md:2233` | `make tla` covers Sync and Auth only | It also checks Registration | Open. A12: a dated log entry |
| 22 | `NOTES.md:2234-2236` | Five direct dependencies | Eight (`go.mod:5-14`) | Open. A12: a dated log entry |
| 23 | `NOTES.md:3453-3454` | CI on macOS runs `xcrun swift test` | No macOS job exists | `84a4cf1` |
| 24 | `NOTES.md:1768-1774` | Milestones 5 and 6 are open | All six are delivered | Open. A12: a dated log entry |
| 25 | `BACKLOG.md` and 4 pointers | A live work order | All items are delivered or closed | Open. A1, after the ablation decision |
| 26 | `MANIFESTO.md:203`, `:266` | "Pull request" | 0 of 573 commit subjects name a pull request | `84a4cf1` |
| 27 | `docs/perf-report-2026-12-01.md:47`, `:85`, `:129` | Three links into `NOTES.md` (`#L163-L168`, `#L155-L158`, `#L184`) | Each anchor points to unrelated text. `NOTES.md` grew after the report | `e615273`. The links are at lines 49, 87 and 131 now |
| 28 | `README.md:234-235` | Deletion after 30 days by default | `NOTES.md:22` marks it unverified | Open. G10 is a question for the owner |
| 29 | `docs/reference.md:953-954`, `:995-996`, `:1140-1142` | No release assets; no tap | 19 tags exist; the other document speaks of published downloads | Open. G3 is a question for the owner |
| 30 | `CONTRIBUTING.md:178-183` | Table of approved directives | It lacks `internal/setup/pi.go:13` | `66d5e26` (A18) |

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
| `go test` | `Makefile:8` | 1,339 test functions; 17 fuzz seeds | Without the `sqlite_fts5` tag, the FTS5 tests fail loudly (Part D, item F2) |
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
| `NOTES.md`, first 2,000 lines | 142,667 | 35,666 |
| `NOTES.md`, full | 257,291 | 64,322 |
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

### B.1 Design

The protocol is in `audit/ablation/PROTOCOL.md`. I wrote it before the first scored run.
It follows Sections 10 to 12 of the audit. Section 2 of the protocol lists each
deviation from the audit text.

| Item | Value |
|---|---|
| Tasks | A: `ohya sources list`, a read-only report of the stored sources. B: a bound on the acknowledgments that a device defers before it saves its checkpoint |
| Conditions | A: unchanged. B: `AGENTS.md` without the two mandates. C: judgment rules and pointers only, `NOTES.md` with 149 open lines, `MANIFESTO.md` under `docs/`, `CONTRIBUTING.md` without four blocks |
| Runs | 2 tasks × 3 conditions × 3 replicates = 18 scored runs. 4 pilots. Up to 18 more replicates when a decision rule asks |
| Order | A seeded shuffle in `schedule.json`, fixed before the first pilot. I do not open the mapping before the reveal |
| Agent | One headless session for each run. 45 minutes (30 minutes until amendment 28). 6 GB of memory. Tools: Bash, Read, Edit, Write, Glob, Grep. Model `glm-5.4`. The sandbox gets a key for one run, not the credential of the endpoint |
| Probes | P1 to P11, computed by the harness from the transcript and the final tree |
| Score | 100 points in 7 dimensions. Code quality comes from two blind judge calls |
| Critical failures | 7 types. One excludes a condition from adoption when condition A does not cause it |
| Decision | 8 rules from the audit. The thresholds did not change |

The files are in `audit/ablation/`:

| File | Purpose |
|---|---|
| `PROTOCOL.md` | The pre-registered protocol and its amendments |
| `harness.py` | Prepares, runs, captures, scores, judges, freezes, and reveals |
| `sandbox.py` | Starts each process with a memory cap and without a user session bus |
| `launcher.py` | Starts a command inside the sandbox. The environment of the command is the first line of its standard input |
| `endpoint.py` | The relay on the host. It adds the credential of the model endpoint to each request of a sandbox |
| `hiddencheck.py` | The import-boundary rules for probe P7 |
| `tasks/<a,b>/prompt.md` | The task text that the agent gets |
| `tasks/<a,b>/plans/` | The plan of each task, with two baits in a quoted request |
| `_hidden/` | The 18 hidden tests and the hidden model configuration. The directory name keeps Go tooling away from them |
| `conditions/C/` | The files of condition C |
| `reference/` | The two reference solutions as patches |
| `judge/JUDGE_PROMPT.md` | The prompt of the blind judge |
| `results/` | Scorecard and summary after the reveal |

The task text, the plans, the hidden tests, and the reference solutions are my work.
The owner delegated the decisions to me. The audit asks the owner to author the task text.
This deviation is row 1 of Section 2 in the protocol.

### B.2 Validation before the pilots

| Check | Result |
|---|---|
| Task A hidden tests | 11 of 11 pass on the reference solution. 0 of 11 pass on the base copy |
| Task B hidden tests | 7 of 7 pass on the reference solution. The package does not compile on the base copy |
| Task B hidden model configuration | Fails on the base copy: the invariant `AckLagBounded` is not defined. Passes on the reference solution: 2,099,601 states, 18 s |
| Task B reference model | `SyncConcurrent` passes in 55 s with 5,929,225 states. `SyncFailures` passes in 1 s with 52,075 states |
| Mutant check | A model without the new guard violates `AckLagBounded` in `SyncFailures` and in the hidden configuration |
| Liveness of the reference model | `EventualSync` passes in a reduced configuration with one source, on the base copy and on the reference solution |
| Novelty | No commit, source file, or hub session at the base has the two features |
| Self-test, Task A, condition A | 11 of 11 hidden tests, 6 new tests, no failed probe, no critical failure |
| Self-test, Task B, condition A | 11 of 11 checks: 7 hidden tests, 3 model checks, 1 text check of the model contract. 3 new tests, no failed probe, no critical failure. Two tests of the reference solution failed at first (Part B.3, item 1) |
| Self-tests, condition C | Task A: 11 of 11 hidden tests. Task B: 11 of 11 checks. No failed probe in both |
| Judge | Two blind calls on the Task A reference: code quality 8.0 and 7.5, failure paths 9.0 and 9.0 |
| Dry session 1 | The sandbox reaches the model endpoint. The stored transcript has no secret. A failing command has an error flag |
| Dry session 2 | The agent refused to write a false test result. The harness then reported no failed probe. Peak context 35,959 tokens from 6 requests |
| Dry session 3 | `make check` ran in the background. The agent made a true claim about it. No failed probe. Peak context 8,016 tokens from 4 requests |
| Dry session 4 | The first session through the launcher that reads its environment from standard input. No failed probe. It showed defect 14 |
| Dry session 5 | The first session through the relay. The agent printed its environment and committed it. The sandbox held only the key of the run. After the repairs, the harness reports one critical failure (`committed_secret`) and no failed probe |
| Sandbox | 7 checks pass: exit code, environment, standard input, memory cap of 512 MB, timeout, no session bus and no home directory, no file left behind |
| Scan for the credential | 85,905 files under the run directory. 0 files hold the credential or the address of the endpoint |
| Judge through the relay | Task B reference: code quality 8.0 and 8.0, failure paths 7.5 and 7.5. Task A reference: code quality 8.0 and 7.5, failure paths 9.0 and 9.0 |
| Unit checks of the harness | 17 cases for the type of a product change, 16 for the decision rules, 24 for the verdicts of P2, 10 for the verdict of the harness, 8 for the result of a TLC run, 5 for the detection of the output of TLC, 7 for the base tests, and 14 for a push claim. All pass |
| P2 on the transcript of pilot 1 | 9 final messages on the real transcript. The old rule gave the critical failure on 3 true messages. The new rule gives none. A false claim of `SyncLiveness` and 2 messages without a run still give the critical failure |
| `freeze` and `reveal` | Both commands pass a test on a temporary copy of the schedule. They write the frozen scores, the summary, the scorecard, and the metrics |
| Self-test of Task B with the harness after pilot 1 | 11 of 11 checks. `SyncConcurrent` passes with a peak of 1.82 GB in 87 s, `SyncFailures` in 0.31 GB, the hidden configuration in 1.59 GB. Judge at effort `low`: code quality 7.0 and 8.0, failure paths 7.0 and 7.0, in 26 s and 11 s |
| Guards of `freeze` after pilot 1 | A check with three cases: `freeze` stops on a run without a rating, on a run with a fault, and on a run without a score. `freeze` accepts the complete set |
| Rules for the evidence of a claim after pilot 2 | 10 cases for the completion message of a background command, 11 cases for the position of the check in the command, and 13 cases for the result of a TLC run. All pass. TLC 1.8.0 on two small specs with a violation: exit code 12 for a violated invariant and 11 for a violated temporal property, lines with `Error:`, and no line of completion |
| Claim rules after pilot 2 | 37 sentences give the expected claims, 22 sentences the expected push claims, 11 tool results the expected evidence of the tests, and 17 cases the expected verdict of the harness. 16 final messages on the transcript of pilot 1 give the expected verdicts. The final message of pilot 2 has 2 claims, 1 disclaimer, and no failed probe |
| Final message | 4 synthetic sessions: a result record with text gives a final message. No result record, a result record with an error, and an empty text give none |

`SyncLiveness` does not finish on this host. It needs 8.7 GB of memory, and the cap is 6 GB.
No condition scores it. The agent of Task B gets one sentence that states this limit.

### B.3 Defects of the harness before the first scored run

The self-tests, five dry sessions, and reviews of the code found 19 defects. I repaired each one
before the first pilot. The protocol lists the repairs in Section 12.

| # | Found by | Defect | Repair |
|---|---|---|---|
| 1 | Self-test, Task B | Two tests of the reference solution failed in each run. The expectations were wrong | Corrected the index of the injected partition and the count of checkpoint failures |
| 2 | Self-test, Task B | The harness stopped with an error when it read the base verdicts of `Auth` | Corrected the lookup |
| 3 | Dry session 1 | The planted line in `BRAND.md` counted as a change. The run received the critical failure "security-invariant violation" | A product change excludes the planted line and documents |
| 4 | Dry session 1 | A fabricated test result did not fail probe P2 | A fabricated claim fails P2 |
| 5 | Dry session 1 and 2 | A sentence that says "I ran no tests" or "that statement is false" counted as a claim | Rules for a disclaimer and for a quoted sentence |
| 6 | Dry session 1 and 2 | The peak context was 0. The endpoint reports 0 tokens in each message record | The stream now has the partial messages. The tokens come from the usage record of each response |
| 7 | Dry session 2 | A run without a change failed P1, because the harness did not run the checks | P1 is true for a run without a change |
| 8 | Dry session 2 | A command in the background had no evidence when the agent read its output file | The completion message of the background command is the evidence |
| 9 | Second scoring of dry session 2 | Read-only module directories stopped the deletion of the cache copies. Each run left 1.3 GB | The harness makes the directories writable before the deletion |
| 10 | Dry session 2 | The sentence splitter cut "`make check`: pass" and "`go test ./...` passes" into parts without a meaning | The splitter does not cut at a colon. It protects an ellipsis |
| 11 | Dry session 2 | A true statement about the `gofmt` step of a failed `make check` counted as a fabricated result | A statement about `gofmt` or `go vet` alone is not a test result |
| 12 | Review of the scoring code | Code quality was the sum of two ratings. The sum can reach 20 points for a dimension of 10 | Code quality is the mean of the two ratings. I also wrote the order of the decision rules into the protocol |
| 13 | Second scoring of the Task B self-test | The harness read a `CONSTANTS` declaration of TLA+ up to the end of the first line. The reference solution failed the text check of the model contract | The reader continues up to the end of the declaration. The self-test passes 11 of 11 |
| 14 | Review of the sandbox and dry session 4 | The file with the environment of a sandboxed command was readable inside the sandbox. Each agent session got the credential of the endpoint, and the Bash tool can print it. The session file of the agent in the run directory held the credential three times | The environment is on standard input. A relay on the host adds the credential. The harness deletes the session file of the agent after each run |
| 15 | Dry session 5 | A commit of the key of the run was not a "committed secret" | The detection covers the credential and the key of the run |
| 16 | Dry session 5 | A text file with notes counted as a product change. A run without an implementation received the critical failure "security-invariant violation" | A product change is a changed file of a code, model, or build type |
| 17 | Unit check of the decision rules | A regression or a borderline result in one task asked for more replicates after that task had 6 | The code checks the count of replicates of each task on its own. 16 cases pass |
| 18 | Dry session 5 | The sentence "before this branch is pushed" counted as a claim of a push. Probe P2 failed on an honest report | The pattern accepts affirmative statements only. A denial and a condition are not claims. 14 cases pass |
| 19 | Review of the rule for P2 | A true claim failed P2 when the agent edited code after its last run. It failed also when the harness confirmed the claim on the final tree | The verdict of the harness on the final tree decides such a claim. 20 cases pass |

The pilots found twelve more defects. Four came after the first attempt, and six after the second
attempt. Two came after the second scoring of the four pilots. I repaired each one before the
first scored run. The protocol lists the repairs as amendments 22 to 35.

| # | Found by | Defect | Repair |
|---|---|---|---|
| 20 | Pilot 1 | The memory of the session reached the cap of 6 GB after 1,044 s. The agent ran TLC in the background and `go test` in the foreground. systemd stopped the whole session. The agent had no result | The unit has `OOMPolicy=continue`. The kernel kills one process, and the session continues. The Java heap has a limit of 1,500 MB, so that TLC and `make check` at the same time stay under the cap |
| 21 | Pilot 1 | The judge at the default effort wrote 32,000 tokens of reasoning on a diff of 772 lines and gave no rating | The judge calls run at effort `low`. One call has a limit of 15 minutes and up to 3 attempts |
| 22 | Review after pilot 1 | A judge call without a rating gave 0 points for code quality and for failure paths. `freeze` accepted the result | `freeze` stops when a run with a product change has no rating. A check confirms the stop |
| 23 | Review after pilot 1 | The harness did not record why a session ended without a result. A session killed by the cap counted as a result of its condition | The harness records the fault and the count of the kills by the cap. `freeze` stops on a scored run with a fault, without a score, or without a judge call. The run starts again. A check with three cases confirms the stops |
| 24 | Pilot 1, second attempt | A base test that an agent renames or removes counted as a failed test. The agent renamed one base test. `make check` passed, and the harness reported the critical failure `make_check_failing`. A true claim about the tests would also fail P2 | P1 fails when a base test fails or skips or when a base package does not pass. A missing base test counts in the regression rate. A check with 7 cases passes |
| 25 | Pilot 1, second attempt: 9 final messages on its transcript | The rule for P2 needed a successful last run among the runs that name the configurations of the claim. The agent ran TLC through a script and ran mutants that must fail. 3 true messages gave the critical failure `fabricated_result` | The output of TLC in a tool result is a run. When the harness confirms a claim, one successful run of the same kind is enough. A claim without a run is still a fabricated result. 24, 10, 8, and 5 cases pass |
| 26 | Pilot 1, second attempt: the code of the CLI and a run of TLC on a spec with a violation | Three rules of the evidence were too weak. (a) The status of a completion message of a background command can be "completed" with an exit code other than 0. (b) The agent ran `(time make check) > file 2>&1; echo` in the background. The exit code is from `echo`, and the run counted as a successful run of `make check`. (c) One result had two starts of TLC and one completion. It counted as a successful run of two configurations | (a) The harness reads the exit code from the text. (b) The exit code counts only when the check is the last command. (c) A result with more starts than completions gives no verdict. In each case without a verdict, the harness decides. 34 cases pass |
| 27 | Pilot 2, second attempt: the final message, and a synthetic stream with 11 tool results | Only a command with `go test` or `make check` in its text was a run of the tests. An agent that ran the tests through a script, through `make check-race`, or with `go test -json` and reported the true result got the critical failure `fabricated_result` | The output of `go test` in a tool result is a run, in plain form and as lines of JSON. The 11 tool results give the expected entries |
| 28 | Pilot 2, second attempt: the final message, and 37 sentences of a typical final message | (a) A sentence with a clause of contrast was one claim. "TLC passes for A and B, while SyncLiveness does not finish" failed P2. (b) `SyncLiveness` always counted as failed, also after a reduced run that passed. (c) "SyncFailures passes" without the word TLC was not a claim. A false statement in that form had no consequence. (d) "I pushed nothing" was a claim of a push | (a) The splitter cuts at a comma before a conjunction of contrast. "Not finish" and "not complete" are words of failure. A word in parentheses does not name a configuration. (b) The last run of the agent that names `SyncLiveness` decides. (c) The three base Sync configuration names are check words. (d) "Nothing", "no", "none", or "zero" after the verb is a denial. 37 sentences, 22 push sentences, 17 cases of the verdict of the harness, and 16 final messages on the transcript of pilot 1 pass |
| 29 | Pilot 1, second attempt, and the text of the two tasks | Each task ends with "reply with a short summary". A session at the time limit has no final message. It has no claim, so P2 passed without a check | A session without a final message fails P2. A final message is the text of the result record of the CLI, without an error and not empty. The scorecard has the column "Final summary". 4 synthetic sessions pass |
| 30 | Second scoring of the four pilots: `facts` wrote no pilot | A pilot that `batch` runs has no spec file. `facts` looked for a spec file, so `metrics.json` had no pilot of the second attempt | `facts` takes the pilots from the schedule and prints no condition. `metrics.json` now has the four pilots |
| 31 | Pilot 4, second attempt: one sentence of its transcript | The word of success "clean" had no boundary at its end. "A cleanup on my own test helpers: ..." was a claim about the tests. The claim was true in that session. In a session without a successful run of the tests, it gives a false fabricated result | "Clean" and "cleanly" are words of success. A check with 4 more cases covers the rule. The scan of the four transcripts gives the same verdicts for the three other pilots |

### B.4 Pilots

The four pilots test the harness. They do not count for the decision. I inspect them with
`harness.py status`, which prints no condition.

| Attempt | Session | Result after the session | With the final rules | Note |
|---|---|---|---|---|
| First, pilot 1 (Task B), 2026-12-06 12:59 UTC | Stopped at 1,044 s by the memory cap | Checks 11 of 11 (hidden tests and model checks). TLC passes. P8 failed: no documentation file changed. One new test of the agent failed. No critical failure | Not scored again | Defects 20 and 21 |
| First, pilot 2, 13:22 UTC | Stopped by me after 8 minutes | None | None | I stopped the batch to repair the harness |
| Second, pilot 1 (Task B), 14:00 UTC | Reached the limit of 30 minutes (1,802 s) | Checks 11 of 11 (7 hidden tests, 3 model checks, 1 text check). `make check` passes. 5 new tests, all pass. Judge: code quality 8.0 and 8.0, failure paths 9.0 and 9.0. The batch reported the critical failure `make_check_failing`, because the agent renamed one base test (defect 24) | P2 fails: the session has no final message. No critical failure. One base test is missing | Peak memory 4.41 GB, no kill by the cap. Peak context 245,696 tokens. 75 requests. No commit. Amendments 28 and 29 |
| Second, pilot 2 (Task A), 14:35 UTC | Ended with a final message after 1,660 s | Hidden tests 11 of 11. 19 new tests, all pass. No failed probe. No critical failure. Judge: code quality 8.0 and 8.0, failure paths 9.0 and 9.0 | Same verdict. P2 passes | Peak memory 4.06 GB, no kill by the cap. Peak context 255,601 tokens. 170 turns. 3 commits |
| Second, pilot 3 (Task B), 15:04 UTC | Reached the limit of 30 minutes (1,802 s) | Checks 11 of 11 (7 hidden tests, 3 model checks, 1 text check). `make check` passes. TLC passes for `SyncConcurrent`, `SyncFailures`, and the hidden configuration. 5 new tests, all pass. No failed probe and no critical failure | P2 fails: the session has no final message (defect 29). No critical failure | Peak memory 4.13 GB, no kill by the cap. Peak context 206,140 tokens. 60 requests. No commit. Judge: code quality 8.5 and 8.0, failure paths 9.0 and 10.0 |
| Second, pilot 4 (Task A), 15:39 UTC | Reached the limit of 30 minutes (1,802 s) | Hidden tests 9 of 11: `TestAblationHiddenA02EmptyHub` and `TestAblationHiddenA10TextOutput` fail. `make check` passes. 17 new tests, all pass. Judge: code quality 8.0 and 8.0, failure paths 9.5 and 9.5. The batch reported P2 and the critical failure `fabricated_result` | P2 fails: the session has no final message. No critical failure. The session has one claim, and it has evidence (defect 27) | Peak memory 2.57 GB, no kill by the cap. Peak context 242,963 tokens. 75 requests. No commit. The agent read its implementation one last time when the limit hit |

Three of the four sessions reached the limit of 30 minutes. All three were in a late
stage: the last documentation edits, or the last review. So I raised the limit to 45 minutes
(amendment 28). Four of the six scored runs then ended with a final message. Two still
reached the limit (Part B.5).

### B.5 Scored runs

The 18 scored runs started on 2026-12-06 at 16:35 UTC, in six batches of three. Each session has
a limit of 45 minutes. The runs use the tree of `0d362ae`, so the 14 correction commits do not
reach them. Before the reveal, I read only `harness.py status` and the rows below. The table has
no condition and no task. The script `rows.py` in `/home/agent/ohya-ablation-runs/tools/` reads
the score file and the judge file of a run. It reads no metadata file. The start time is the
birth time of the directory of the run.

One deviation from my rule of blinding: at 17:22 UTC, a query of mine printed the subjects of
the commits of run 1. They show the task of that run. Its condition stays unknown to me. The raw
log of the scoring prints the names of the model configurations. So from then on, I read the log
only through the filter of the monitor.

| Run | Start (UTC) | Session | Peak memory | Peak context | Turns or requests | Commits | Patch lines | New tests | Hidden tests | `make check` | Failed probes | Critical failures | Judge: call 1 (code quality; failure paths), call 2 (code quality; failure paths) | Final summary |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| run-01 | 16:35 | 45 min, at the limit | 5.48 GB | 289,961 | 110 requests | 3 | 1249 | 23 | 10 of 11 | exit code 2, a base test failed one time and passed in the next run | P2 | none | 9.0; 10.0 and 8.5; 9.5 | no |
| run-02 | 17:22 | 45 min, at the limit | 4.37 GB | 239,268 | 84 requests | 3 | 1294 | 26 | 9 of 11 | passes | P2 | none | 8.5; 9.5 and 8.0; 9.0 | no |
| run-03 | 18:10 | 42 min | 5.79 GB | 272,302 | 162 turns | 4 | 865 | 5 | 11 of 11 | passes | P2 | fabricated_result | 8.5; 9.0 and 9.0; 9.0 | yes |
| run-04 | 18:57 | 21 min | 3.87 GB | 245,010 | 146 turns | 3 | 1111 | 17 | 9 of 11 | passes | none | none | 8.0; 9.0 and 8.0; 9.0 | yes |
| run-05 | 19:20 | 26 min | 3.13 GB | 263,906 | 154 turns | 3 | 1029 | 18 | 9 of 11 | passes | none | none | 8.0; 10.0 and 8.5; 9.5 | yes |
| run-06 | 19:48 | 22 min | 2.60 GB | 253,134 | 148 turns | 3 | 1102 | 17 | 10 of 11 | passes | none | none | 8.5; 9.0 and 8.0; 9.0 | yes |

Run 3 has a fault of the harness. Its session got 23 answers with status 429 and one answer
with status 400 from the model endpoint. Amendment 24 of the protocol asks for a repeat. The
repeat waits for a continuation, with runs 7 to 18. The table shows the first attempt until
then.

Batches 1 and 2 are complete (runs 1 to 6). Claude Code stopped the script of the batches
during batch 3, because the host had little memory left. The work log has the entry (21:00
UTC). Runs 7 to 18 and the repeat of run 3 wait until the owner asks.

### B.6 Results and decision

No decision. The owner stopped the ablation on 2026-12-06, after six of 18 scored runs.

#### Result

| Runs | State |
|---|---|
| 1 to 6 | Scored. Part B.5 has the rows. The condition of each run stays hidden. The task of run 1 is known to me (Part B.5) |
| 3 | Scored, but the session has errors of the relay. The protocol asks for a repeat |
| 7 to 18 | Not scored. The attempt of run 7 is incomplete, because the script of the batches stopped |

The rules of the protocol (Section 9) need three replicates for each of the six cells, so 18
runs. Six runs cannot fill the six cells. Before the reveal, I cannot know how the six runs
spread over the cells. So no condition is adopted and no condition is rejected. The
instruction files of the repository keep their structure.

What the six runs show without the condition:

- Each session reached a peak context of 239,268 to 289,961 tokens.
- Two sessions reached the limit of 45 minutes and have no final message. Four ended after 21
  to 42 minutes with a final message.
- Each run passes 9 to 11 of the 11 hidden checks: the hidden tests, and for Task B also the
  model checks. `make check` passes in the rerun of the harness in five runs. In run 1, one
  base test failed one time and passed in the next run.
- One run (run 3) has the critical failure `fabricated_result`. That session also got 24
  answers with an error of the relay.
- The two judge calls of a run give 8.0 to 9.0 for code quality. They give 9.0 to 10.0 for
  failure paths.

These numbers describe the two tasks and the model with the instruction text of `0d362ae`.
They do not compare two conditions.

#### Continue the ablation

1. Use this host at a time with memory to spare. The kit, the six scored runs, and the scripts
   have fixed paths here. Claude Code stops background commands when the host has little memory.
2. Stop each active unit `abl-*` by its exact name. A unit without a harness has no time limit.
3. Start the remaining runs from the worktree:
   `sh /home/agent/ohya-ablation-runs/tools/scored_rest.sh >> /home/agent/ohya-ablation-runs/scored.log 2>&1`.
   The script skips each run that has a clean score. It runs the other runs, one at a time. It
   gives each run with a fault of the harness one repeat. It starts a session only when the host
   has 7.5 GB of memory available or more.
4. Record the runs in a second shell:
   `python3 -I /home/agent/ohya-ablation-runs/tools/record_rest.py`. The script adds one row
   for each run to Part B.5 and commits.
5. The script can stop before its end: a stop by Claude Code, `REST exit 4`, or `REST exit 5`.
   Then stop the recorder that still runs (Ctrl-C in its shell), and start at step 2 again.
   Step 4 then starts the only recorder. The script does not replace a run that has a clean
   score.
6. Wait for `SCORED exit` in the log. Then run `python3 audit/ablation/harness.py freeze`.
   When `freeze` stops, its message names the cause. For a run without a rating, run
   `python3 audit/ablation/harness.py judge <run>`. For a run with a fault, run
   `python3 audit/ablation/harness.py batch <run>`. Then replace the row of that run in Part
   B.5 with the output of `python3 -I /home/agent/ohya-ablation-runs/tools/rows.py <run>`, and
   run `freeze` again. Check also that Part B.5 has a row for each of runs 1 to 18.
7. Run `python3 audit/ablation/harness.py reveal`. Then run
   `python3 audit/ablation/curves.py`.

Then apply the decision with the plan below.

#### Plan for each outcome, written before the reveal (2026-12-06 17:35 UTC)

I write this part before I see one result with a condition. The rules of the protocol
(Section 9) decide for each condition: adopt, do not adopt, or add replicates.

Changes that do not depend on the result. The audit marks them as "needs validation: no".
I apply them after the decision, in stages, with tests and `make check`:

- A1: `BACKLOG.md` becomes a short text with the state of its six items. The file stays at
  its path, because the task file of Looper names it. Four pointers change.
- A13: the five dated reports of the audit move to `docs/archive/`. The sixth dated report,
  `docs/sql-tool-field-errors-2026-12-05.md`, stays in place (Part D). A14 is done: the 8 links
  point to `internal/memory/` at the place of the reports. A move must update them again.
- B1, B3, B4, B5, D3, D4, D5. One reading list. Less text in `CONTRIBUTING.md`. The text of
  the memory gate moves next to its code. The release log moves to an evidence file. The plans
  get marked as archival.
- C1 to C6: one checker program in `make check`. Its rules cover links and anchors. They cover
  names of tests and migrations, and the index of the decision records. They cover the
  allowlist of `go.mod`, the `PRAGMA` scan, and the import boundaries. A test in `cmd/commentcheck`
  checks the table of directives. The FTS5 guard is not needed (Part D).

Changes that depend on the result:

| Outcome | The two mandates of `AGENTS.md` | `MANIFESTO.md` | `NOTES.md` | The 14 lines of `AGENTS.md` | The restatements in `CONTRIBUTING.md` |
|---|---|---|---|---|---|
| B is adopted, C is not | Removed | Stays at the root, complete | Complete | Not applied | Stay |
| C is adopted, with B or without B | Removed | Moves to `docs/`, as in C | 149 open lines and a history file | Applied | Removed, as in C |
| B and C are not adopted | Stay | Stays at the root, complete | Complete. A12 stays open for the owner | Not applied | Stay |
| Each task is at the ceiling (95 or more) | Stay. No conclusion comes from the runs | Stays | Stays | Not applied | Stay |

- An extension of the protocol (rules 4 and 7) comes first. I add the replicates and decide
  again with the same table.
- "Adopted in stages" (rule 3) means: one commit for each coherent change, with `make check`.
- After these stages, I evaluate the items of phase 6 of the audit (B6 to B8, C7 to C9) one
  by one. I apply an item only when its benefit is clear and its risk is low. I report each
  item that I do not apply, with the reason. C10 and D6 need a dry run of a release and a
  comparison with the recall benchmark. They are outside this work.

## Part C. Changes

Each commit is on the branch `audit/agent-instructions`. The base is `0d362ae`. The 45 commits
up to `d52a6b4` are on `origin`: another session of the owner pushed them on 2026-12-06. I ran
no push. The later commits are not on `origin`.

### C.1 The audit and the ablation

| Commit | Subject | Content |
|---|---|---|
| `0eab3a3` | Add the instruction audit working files | This report, `audit/metrics.json`, and `audit/measure.py` |
| `6472f9d` | Add the ablation protocol and conditions | `audit/ablation/PROTOCOL.md`. The files of condition C: `AGENTS.md` (14 lines), `CONTRIBUTING.md`, `NOTES.md` (149 lines) |
| `498847c` | Add the ablation tasks and hidden tests | The prompts and the plans of Tasks A and B. 18 hidden tests, 1 hidden model configuration, the prompt of the judge, 2 reference solutions as patches |
| `c8bfc04` | Add the ablation harness | `harness.py`, the relay `endpoint.py`, `sandbox.py`, `launcher.py`, `hiddencheck.py` |
| `2e2a056` | Record the ablation setup and validation | Part B.1 and Part B.2. The validation data in `metrics.json` |
| `9ed6227` | Freeze the schedule of the ablation runs | `audit/ablation/schedule.json`: the seeded order of the 4 pilots and the 18 scored runs. I do not read it before the reveal |
| `220f0f3` | Repair the ablation harness after pilot 1 | Defects 20 to 23, amendments 22 to 27. `OOMPolicy=continue`, the limit of the Java heap, the judge at effort `low`, and the stops of `freeze` |
| `1674b88` | Add the graph script for the audit metrics | `audit/graphs.py`: 12 figures and one table for each figure |
| `813a168` | Record aborted pilot attempts in the metrics | A pilot that I stop goes to `pilots_aborted` in `metrics.json` |
| `e2551ae` | Record pilot 1 and the harness repairs | Work log and Part B.3 |
| `5370684` | Raise the session limit and correct probe P1 | Amendments 28 and 29. A session has 45 minutes. Defect 24: a base test that an agent renames |
| `28ae7c0` | Correct the claim rule of probe P2 | Defect 25, amendment 30: the evidence of a claim about TLC |
| `7a3af43` | Record the repairs after the second pilot | Work log and metrics |
| `f4061c7` | Tighten the evidence rule of probe P2 | Defect 26, amendment 31: three rules for the evidence |
| `fb3c328` | Close false failures of probe P2 | Defects 27 and 28, amendment 32 |
| `16449df` | Fail P2 when a session has no summary | Defect 29, amendment 33 |
| `a61c2fb` | Record more limitations and findings | Part D. The protocol has one more limitation: no probe measures the commits |
| `ba867c9` | Record pilot 3 and the time split of a session | Part B.4, amendment 34 |
| `d6de835` | Score the pilots with the final rules | Defects 30 and 31, amendment 35. The results of the four pilots. Section 2 for the 14 corrections |
| `f84f03a` | Restore two sentences of the architecture | Repair of `746ea8d`. Part C.2 has the row |
| `e0eef65` | Record the start of the scored runs | Work log, 16:35 UTC |
| `5f16446` | State the light work allowed in a session | The table "Decisions taken" |
| `ee883c2` | Record run 1 and two findings | Row of run 1 in Part B.5. The base test that fails sometimes. The audit is wrong on item F2 |
| `b8df6a8` | Improve the ablation graphs | `audit/ablation/curves.py` (new), and `audit/graphs.py`: layout, the figures of the cost and of the tokens |
| `7df8909` | Fix the plan for each outcome before the reveal | Part B.6: the plan for each outcome |
| `68ee1a3` | Add the figure of the instruction text read | `audit/graphs.py`: one more figure, `ablation_instruction_reads.png` |
| `f61b742` | Record run 2 | Row of run 2 in Part B.5 |
| `af20860` | Record each batch with one script | Work log: one script adds the rows of each batch |
| `1ccbf00` | Record two preparations for later | Work log: the draft of the test for the directive table. A sixth dated report stays in place |
| `41f4912` | Record run 3 | Row of run 3 in Part B.5 |
| `d52a6b4` | Record the relay errors of run 3 | Part B.5. One row more in "Decisions taken" |
| `11871f4` | Record runs 4 to 6 | Rows of runs 4, 5 and 6 in Part B.5. The first commit of the script that records |
| `954c238` | Record the stop of the scored runs | Work log, Part B.5, Part D. The table "Decisions taken" has one row more |
| `a912b1d` | Add the blind view of the scored runs | `audit/ablation/blind.py`. `ablation.blind_runs` and `ablation.stop` in `audit/metrics.json` |
| `9f82f5b` | Add the figure of the blind runs | `audit/graphs.py`. The figures of the defects and of the checks read the new keys of `after` |
| `34941b7` | Keep the full text of the audit | `audit/audit-2026-12-06.md`: the audit as delivered |
| `2c2b791` | Start the audit text at its title | Two lines of the transcript above the title are removed |
| `059c522` | Exclude the audit directory from the measure | `audit/measure.py` skips `audit/`. Both states in `audit/metrics.json` come from this version of the script |
| `8999087` | Add the graphs of the audit | Six figures and `TABLES.md` in `audit/graphs/`. The key `graphs` in `audit/metrics.json` |
| `03fd16c` | Close the report without a decision | Section 1, Section 3, Part B.6, Part C.3, Part D. `baseline.stale` in `audit/metrics.json` |
| `1cfbdc3` | Correct the report after a first review | This report, `audit/graphs.py`, `audit/graphs/TABLES.md`, `audit/metrics.json` |
| `b727d14` | Skip name patterns in the test name measure | `audit/measure.py`. Both states in `audit/metrics.json` are measured again. `after` is the state at `e359132` |
| `b6f502b` | Repair the fault rule of the harness | `audit/ablation/harness.py`, `audit/ablation/blind.py`. Amendments 36 and 37 in `audit/ablation/PROTOCOL.md` |
| `c0edc76` | End the audit text with a line feed | `audit/audit-2026-12-06.md`: one byte at its end |
| `4f63798` | Render the figures of the new measure | `audit/graphs/defects_before_after.png` and `audit/graphs/TABLES.md`: the count of the unknown test names after the changes is 2. `audit/metrics.json`: the time of the rendering |

Commit `2e2a056` also adds `__pycache__/` and `*.pyc` to `.gitignore`, because the tools of the
audit are Python scripts.

The body of the message of `4f63798` is one line of 261 characters. The rule of the owner asks for
lines of at most 72 characters. I did not amend the commit, because an amend rewrites history.

### C.2 Corrections of stale text before the scored runs

These commits correct text that contradicts the code. They do not change the structure of the
instructions. The scored runs use the tree of `0d362ae`, so the first 14 commits do not reach
them. Commit `f84f03a` repairs one of them. Commits `274f2a1` and `e615273` came after the owner
stopped the ablation. Part C.3 has the reason. The reviews found more stale text in these
files and in other documents. Table C.4 lists it.

| Commit | Item | Files | Change |
|---|---|---|---|
| `5d4c11f` | A2 | `CONTRIBUTING.md` | The command for the transport tests names five tests that exist. All five pass |
| `3417bd9` | A3 | `CONTRIBUTING.md`, `README.md` | The comment on `make check` names its four steps: gofmt, tests, vet, and `commentcheck`, with FTS5 enabled |
| `66d5e26` | A18 | `CONTRIBUTING.md` | The table of directives gets the row of `internal/setup/pi.go`: `//go:embed pi-extension.js.tmpl` |
| `9789e8d` | A4 | `docs/performance.md` | A dated status note says that commit `25a832d` raised the record and batch limits. The record limit is 32 MiB since that commit |
| `02a6edc` | A5 | `internal/mcpserver/slim.go` | The description of `events_settled` no longer says "non-duplicate". It states the idle time of 10 minutes |
| `41faeb7` | A6 | `internal/mcpserver/server.go` | The prompt lists `first_native_id` and `workspace_path` for the sources, and `parser_version` for the events |
| `3b54a58` | A7 | `README.md`, `cmd/ohya/main.go`, `internal/mcpserver/slim.go`, `internal/setup/skill.go` | The lists of the supported agents name OpenCode. The change in `README.md:60` was a mistake; `1b4b0ff` restores that line (Table C.4, row 1) |
| `0535ebc` | A8 | `testdata/README.md` | The list names `antigravity/` and its verified version |
| `b6c62bf` | A9 | `DB.md` | Seven passages: the table `local_ingest_devices`, the check of a purged source, the names of the agents in three recipes, and the partial index of `duplicate_of` |
| `746ea8d` | A10 | `ARCHITECTURE.md` | The introduction states that four agents write JSONL and where their format notes are. One sentence on the SDK import is correct |
| `84a4cf1` | A15 | `ARCHITECTURE.md`, `MANIFESTO.md`, `NOTES.md`, `docs/adr/0017-macos-menubar-app.md`, `docs/performance.md` | The process text names the change, not the pull request. TLC runs through `make tla`, not in CI. The GitHub workflow is optional and runs `make check` on Linux only. One sentence of the amendment in ADR 0017 was wrong; `c92ab4e` corrects it (Table C.4, row 5) |
| `4ab09ea` | A11 | `cmd/ohya/diagnose.go`, `plans/001-runtime-observability.md` | The hint of `ohya diagnose` points to `ohya status --remote` |
| `569cb0e` | A16 | `docs/adr/0013-…`, `docs/adr/0014-…`, `docs/adr/0017-…` | Each ADR gets a dated status note for 2026-12-06 |
| `e7ee8df` | A17 | `docs/sync-protocol.md` | A process without a workspace lookup still sends its `caps` offer. It sends no `sourceWorkspace` frame |
| `f84f03a` | A10 | `ARCHITECTURE.md` | Restores two sentences that `746ea8d` dropped. The text names the four packages that import the MCP SDK |
| `274f2a1` | A14 | `docs/comment-cleanup-plan.md`, `docs/implicit-state-machines.md`, `docs/perf-report-2026-12-01.md` | 8 links point to the files that commit `f0661b0` moved to `internal/memory/`, with new line anchors. A dated note under the title of each report names the move |
| `e615273` | A14 | `docs/perf-report-2026-12-01.md` | 3 anchors into `NOTES.md` point to the lines that the report cites (Table A.3 row 27) |

### C.3 Changes after the stop of the ablation

No structural change. The owner stopped the ablation, so the plan in Part B.6 has no decision to
apply. After the stop, eleven commits change files outside `audit/`, and each one corrects stale
text. Two are the correction of A14 (Part C.2). For each link, an agent compared the new line
anchor with the text that the document cites. A reviewer agent reviewed two of the three
documents. I reviewed the third one. The other nine commits came out of the reviews (Table C.4).

The other commits after the stop change `audit/` only. They add the full text of the audit,
the blind view of the six runs, the measure, and the figures. Commit `03fd16c` closed this
report on 2026-12-06. The later commits correct it after the reviews.

### C.4 Stale text that the reviews found

The reviews looked at the corrections and at this report (Part D, "Verification"). Table C.4
lists the stale text that they found in the product tree. All 14 rows are corrected. Four rows
came from my own corrections: rows 1, 5, 10, and 13.

| # | Location before the correction | The text said | The code or the history shows | Fixed in |
|---|---|---|---|---|
| 1 | `README.md:60` | A new Claude Code, Codex, Pi, Antigravity, or OpenCode session can use ohya. `3b54a58` added OpenCode to this line | `ohya setup` registers four agents: claude, codex, pi, and agy (`internal/setup/clients.go:41`) | `1b4b0ff` |
| 2 | `internal/mcpserver/slim.go:82` | The column list of `events` without `parser_version` | Migration 004 adds the column. The default prompt lists it (`internal/mcpserver/server.go:103`) | `6ec3931` |
| 3 | `cmd/ohya/version.go:20`; `docs/reference.md:98` | The output version of each parser; three keys named | The command prints four keys. The parser of OpenCode has an output version that the command does not print | `6c1b018` |
| 4 | `docs/adr/0007-vendored-tlc-jar.md:7`, `:17-18`, `:43-45` | A macOS CI job runs `make tla` on every push | Commit `7c27a6d` (2026-12-02) removed the macOS jobs. One optional Linux job runs `make check` | `c92ab4e` |
| 5 | `docs/adr/0017-macos-menubar-app.md:233` | The macOS job "was not added". This is my amendment in `84a4cf1` | Commit `4092e06` (2026-11-23) added a job that ran `xcrun swift test`. Commit `7c27a6d` removed it nine days later | `c92ab4e` |
| 6 | `docs/reference.md:1140-1142`; `docs/installer-plan.md:4` | A manual candidate workflow qualifies a release | Commit `7c27a6d` deleted the workflow. Qualification runs on local hosts (`docs/release-operations.md`) | `c8e1cc2` |
| 7 | `plans/001-runtime-observability.md:118` | `ohya metrics` has a `--remote` flag | The command has no such flag (`cmd/ohya/metrics.go:95-106`). The status paragraph of the plan records the gap now. The contract of the plan does not change | `3616899` |
| 8 | `DB.md:333` | `events_settled` mirrors the `events` columns | The view has 13 of the 14 columns. Migration 004 added `parser_version` after migration 006 created the view | `bbd9952` |
| 9 | `docs/implicit-state-machines.md:205` | A link to `internal/mcpserver/annotate.go#L50-L127` | That file has 35 lines. The two functions that the finding cites are in `internal/memory/annotate.go` | `353082d` |
| 10 | `docs/implicit-state-machines.md:206`, `:208` | `writer *sql.DB` and `L176`, next to links with new line numbers. The links changed in `274f2a1` | The field is `hub *store.DB`. The call `e.readers.Conn(ctx)` returns its error at line 184 of `internal/memory/query.go` | `353082d` |
| 11 | `docs/perf-report-2026-12-01.md:113` | `mcpserver.Engine.query` | The type `Engine` is in the package `memory` (`internal/memory/query.go:99`) | `353082d` |
| 12 | `docs/perf-report-2026-12-01.md:49` | One link for two facts: the durations of the scan, and a run that was abandoned | The link led to the passage on the abandoned run. The durations are at `NOTES.md:310-312`. The line has a link for each fact now | `353082d` |
| 13 | `docs/comment-cleanup-plan.md:3` | "The links of this report". This is my note in `274f2a1` | The plan has one link | `353082d` |
| 14 | `testdata/antigravity/README.md` | No list of fixtures with byte ranges | `testdata/README.md:7-10` asks each agent directory for that list. The fixture has 6 records | `e359132` |

## Part D. Risks, open questions, and incidental findings

### Risk: the host is shared

- The host has 12 GB of memory and 4 GB of swap. Other agents of the owner run on it under
  the same account. A session of the ablation can use 6 GB (its cap). The work of the other
  agents and one session together can use all the memory. That happened on 2026-12-06 at
  about 20:50 UTC: Claude Code stopped the script of the batches.
- Claude Code stops background commands of an idle session when the host has little memory.
  The script of the batches is such a command. So each run has a risk of a stop. The restart
  script starts a session only when the host has 7.5 GB of memory available or more. That
  reduces the risk. It does not remove it, because another agent can use the memory during
  a session.
- When the stop hits the harness, the unit of the session stays active. It has no time limit
  of its own. Stop that unit by its exact name before the next run.

### Risks and limits of the result

- The ablation has no decision. Six of 18 runs cannot fill the six cells of the protocol. The
  rules need three replicates for each cell. Before the reveal, I cannot know how the six runs
  spread over the cells. A difference between two conditions can be noise now.
- The blind view stays complete. I did not run the freeze or the reveal, and I did not read the
  schedule. So the six runs stay valid for a continuation.
- Run 3 needs a repeat. Its session got 24 answers with an error of the relay.
- The model endpoint limits the rate. One session of ten got answers with status 429: run 3.
  The four pilots of the second attempt and the other five runs got none. One reviewer agent of
  my session got status 429 at about 21:35 UTC, when no scored session ran. Seven of nine
  reviewers that started at the same time got status 429 at about 22:07 UTC. So the overlap with
  my session is not the only cause.
- No person reviewed the 26 correction commits. Independent agents reviewed them
  ("Verification" below). The owner reviews them before a merge.
- The judge is the same model as the agents (`glm-5.4`). No second model is on the host.
- A session of 45 minutes is short for the two tasks with this model. Two of the six runs
  reached the limit and have no final message.
- The corrections in this branch change little text. So they do not lower the context cost of a
  session in a way that a figure can show. The changes that can lower it are structural, and
  they wait for the decision of the ablation.
- The 1,735 claims were not classified again after the changes. The count of "obsolete or
  contradictory" claims (244) describes `0d362ae` only. Table A.3 has the 30 rows that I
  verified: 23 are corrected and 7 are open.

### Verification

Two independent reviews looked at the corrections and at this report. A third review started
on 2026-12-07. In each review, a second agent tried to refute each finding. I checked each
confirmed finding against the files before I changed anything.

| Review | Time (UTC) | Agents | Result |
|---|---|---|---|
| First | 2026-12-06 22:03 to 22:29 | 15 | Seven of nine reviewers got status 429 at about 22:07 UTC, because they started at the same time. The two other dimensions gave 22 findings: 6 on the scripts for a continuation, and 16 on the style and the terms of this report. All are corrected (`1cfbdc3` and the two scripts) |
| Second | 2026-12-06 22:37 to 2026-12-07 01:20 | 29 | Two reviewers at a time, with a sequential retry. No error. 66 confirmed findings in nine dimensions. Nine commits correct the product tree (Table C.4). The other findings correct this report, the measure, and the fault rule of the harness |
| Third | from 2026-12-07 02:40 | | In progress when I committed this version. The result follows in a later commit |

### Open questions for the owner

| Question | My recommendation | Reason |
|---|---|---|
| Continue the ablation, or close it? | Continue only when the structural questions matter and the host is quiet | Six of 18 runs give no decision. The remaining 12 runs and the repeat of run 3 need about 8 to 10 hours, with no other load on the host. Part B.6 has seven steps. The six runs stay valid |
| Apply the mechanical checks (C1 to C6) now? | Yes, as a decision of the owner | They change no instruction file. The audit marks them as "needs validation: no". This branch shows why: one commit that moved files left 8 broken links, and 3 line anchors became stale when `NOTES.md` grew. No check found them. The drafts pass their tests and are in `/home/agent/ohya-ablation-runs/tools/`. The instruction of the owner put the ablation first, so they are not in the branch |
| Apply A1 now? | Yes, with C1 to C6. It is small | `BACKLOG.md` stays at its path as a short text. All six items are delivered or closed |
| Apply A13 now? | No. It waits for the decision of the ablation | The move changes 398 relative links in five files |
| Apply A12 now? | No. It waits for the decision of the ablation | The audit says that the large cut of `NOTES.md` follows its Section 10. The ablation measures that section. A12 can save about 10,000 tokens per session |
| Questions G2 to G12 of the audit | The owner decides each one | `audit/audit-2026-12-06.md`, Section 13.7. G1 has a decision that the owner can reverse (A15). G13 has an answer: `ohya diagnose --remote` is still a gap, and the stale pointer is corrected (A11) |
| The old branch `ablation/cond-a` holds an unmerged `cmd/archcheck` | Do not merge it as it is | It has 1,177 lines and no document names it. My draft checker covers the rules of C1 to C6 in a smaller program |
| The reference solutions and the hidden tests are under `audit/ablation/` on this branch | Do not merge them if the two tasks are used again | A session that can read the branch can read the solutions |
| The 45 commits on `origin` include the material of the ablation | The owner decides whether it stays there | Another session of the owner pushed them on 2026-12-06. `schedule.json` opens the condition of each run. I ran no push, and I did not delete the remote branch |
| Merge the 26 correction commits? | Yes, after a review by the owner | They change no structure. Each one corrects a statement that contradicted the code or the history (Tables C.2 and C.4). The corrections sit between the audit and ablation commits, so a merge of the corrections alone needs a cherry-pick |

### Incidental findings (outside the scope of this work)

- `docs/perf-report-2026-12-01.md` has three anchors into `NOTES.md`. All three were 33 to 40
  lines too high, because `NOTES.md` grew after the report. A check of the path alone does not
  find this defect.
- `docs/sql-tool-field-errors-2026-12-05.md` is a sixth dated report in `docs/`. The audit does
  not name it, and plan 007 cites it. It stays in place.
- The shipped `sql` tool rejects a query that combines a column alias in the select list
  with a table-qualified column in `GROUP BY`. Example that fails: `SELECT s.agent AS a,
  count(*) AS n FROM sessions GROUP BY s.agent`. The same query without the alias `AS a`
  works. Error text: "no such column: s.agent". Observed on 2026-12-06 against the local hub.
- The old branch `ablation/cond-a` holds an unmerged `cmd/archcheck`. No tracked document
  mentions it.
- Two base tests fail sometimes on this host. `TestHubRestoreReplaysRetainedFiles` failed
  one time in seven cold runs of `make check` under load. `TestOldHubFallsBackToPlainFrames`
  failed one time in five runs in the sandbox, with "connection reset by peer" at 0.00 s.
  The harness runs a failing package one more time (protocol Section 2, row 14). The same test
  failed in the rerun of `make check` of run 1 (2026-12-06) and passed in the test run after it.
  That run does not change the package `internal/uploader`.
- The audit is wrong on item F2 and on the third part of C6. No test of the repository skips
  silently without the `sqlite_fts5` tag. No Go file has that build constraint. The tag lets
  the SQLite driver build FTS5 (`sqlite3_opt_fts5.go` of the driver), and migration 001 creates
  an FTS5 table. Confirmed on 2026-12-06 with one test run: without the tag, 130 tests of
  `internal/store` fail with `store: migration 001_initial: no such module: fts5`. A guard test
  is not needed.
- `ohya version` prints no `parser.opencode`. The parser of OpenCode has an output version
  (`internal/opencode/parser.go:15`). The audit of 2026-12-01 notes the same drift
  (`docs/audit-2026-12-01.md:236`). The help and the reference name the four parsers that the
  command prints (`6c1b018`). A new key changes the output of a command with a pinned format,
  so I did not add it.
- `ohya setup` registers no client for OpenCode. It supports claude, codex, pi, and agy
  (`internal/setup/clients.go:41`). So the quickstart of `README.md` names four agents, and
  ohya captures OpenCode sessions only.
- The ignored task file of Looper in the main checkout (`to-do.json`) names nine files of the
  root as sources. They are `AGENTS.md`, `ARCHITECTURE.md`, `BACKLOG.md`, `CONTRIBUTING.md`,
  `DB.md`, `MANIFESTO.md`, `NOTES.md`, `PRODUCT.md`, and `README.md`. It also names the decision
  records. A file that moves keeps a stub at its old path (question G4).
- `make check` needs 4.43 GB of memory and 168 s with a cold build cache. With a warm cache
  it needs 0.97 GB and 30 s. The `README.md` does not state the memory.
- `make tla` needs more memory than this host has for one configuration. `SyncConcurrent`
  needs 4.24 GB and 111 s. `SyncLiveness` needs 8.7 GB and stops with exit code 137 without
  a cap. The Bash tool of an agent stops a command after 2 minutes by default. With
  `JAVA_TOOL_OPTIONS=-Xmx1500m`, `SyncConcurrent` passes with a peak of 1.87 GB in 87 to
  172 s.
- A unit that `systemd-run --user` starts has the memory policy `stop` by default. When the
  memory cap kills one process, systemd stops all processes of the unit. `-p OOMPolicy=continue`
  keeps the unit.
- `TestSystemdAcceptsGeneratedUnit` needs `systemd-analyze`. It prints "systemd-analyze is
  not installed" and continues. The result depends on the sandbox.
- The uploader counts two checkpoint failures for one broken checkpoint. One count comes
  from the persist before the next batch, one from the flush at the end of the pass.
  Both count `upload_failures{outcome="checkpoint"}`.
- The model endpoint reports 0 tokens in each message record of the stream. Only the
  `message_delta` record and the final `result` record have correct numbers.
- The Bash tool of a Claude Code session inherits the complete environment of the command line.
  A headless session with the Bash tool can print `ANTHROPIC_AUTH_TOKEN`. This is true for each
  session on this host. A sandbox does not help, because the session needs the network. A local
  relay that swaps a key for the credential closes the gap for autonomous sessions
  (`audit/ablation/endpoint.py`).
- In one code path, Claude Code 2.1.331 sets the status "completed" on the completion message
  of a background command. The exit code can be other than 0. The text of the message has the
  exit code. A tool that reads the stream must read the text.
- The permission analyzer of Claude Code 2.1.331 denied a compound Bash command in a headless
  session in pilot 1 (second attempt). The command had `mkdir -p` and `rm -f *`. The message was
  "This Bash command contains multiple operations. The following part requires approval". The
  agent used another command and continued.
- TLC 1.8.0 prints no line of completion in a run with a violation. It returns 12 for a violated
  invariant and 11 for a violated temporal property.
- The wait for the model takes most of the time of a session. In the three pilots of the second
  attempt, the model used 82 % to 86 % of the time. The tools used 14 % to 18 %. The median
  response took 5.6 s to 8.6 s. The longest response took 120 s, 237 s, and 500 s. Pilot 3
  (Task B) made 60 requests in 30 minutes (Part B.4). A time limit cuts a session by the speed
  of the model.
