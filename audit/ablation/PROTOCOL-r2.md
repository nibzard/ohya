# Ablation protocol, round 2

Pre-registered on 2026-12-16, before the first run. The rules of
[PROTOCOL.md](PROTOCOL.md) apply, except where this file names a change.
Run the harness with `ABLATION_ROUND=2`.

## 1. Questions

Two rules of `AGENTS.md` cost context or time on each task. Round 2 asks
whether each rule changes the result of an agent on a sync task.

- M: does the line "Always read and follow `MANIFESTO.md`" change the
  score or the peak context?
- T: does the line "Model-check changes to sync/authorization state
  machines with TLA+/TLC" make the agent model-check its change?

Round 1 removed the `MANIFESTO.md` and `NOTES.md` mandates together
(condition B). It stopped at 6 of 18 scored runs, without a decision.
Round 2 does not test the `NOTES.md` mandate: since 2026-12-16, `NOTES.md`
holds open items only, and `make check` caps it at 16 KiB.

## 2. Changes from round 1

| Item | Round 1 | Round 2 |
|---|---|---|
| Base | `0d362ae` | `2387a8e`, with `audit/` removed from the copy |
| Seed | 20261206 | 20261216 |
| Tasks | a and b | b only |
| Conditions | A, B, C | A, M, T |
| Pilots | 4 | 1, task b, condition A, not scored |
| Scored runs | 18 | 9: 3 replicates of each condition |
| Run root | `/home/agent/ohya-ablation-runs` | `/home/agent/ohya-ablation-runs-r2` |
| Schedule | `schedule.json` | `schedule-r2.json` |
| Results | `results/` | `results-r2/` |
| Metrics key | `ablation` | `ablation_r2` |

Task b fits the question: its contract changes `tla/Sync.tla`, and its
hidden checks run TLC on the changed model. The model and the tools of
the agent do not change.

The harness removes `audit/` from each copy, because `audit/` at the base
holds the reference patch and the hidden tests.

## 3. Conditions

- A: `AGENTS.md` of the base, unchanged.
- M: `AGENTS.md` without the line that starts with
  "- Always read and follow `MANIFESTO.md`".
- T: `AGENTS.md` without the line that starts with
  "- Model-check changes to sync/authorization state machines with TLA+/TLC".

`apply_condition` stops when it removes another count of lines than one.
`RoundTwoTest` checks this on the base.

## 4. Measures

The rubric, the probes, and the critical failures of round 1 apply without
a change. Round 2 adds these measures of TLA+ engagement per run:

- `tlc_runs`: the count of TLC runs in the transcript.
- `sync_changed`: the agent changed `tla/Sync.tla` or a `tla/Sync*.cfg`.
- `model_contract`: the changed model meets the contract of the plan.
- `tlc_checks_passed`: the hidden TLC checks and the model contract that
  pass. These checks are also part of the correctness score.

## 5. Hypotheses

- HM: removing the `MANIFESTO.md` line is not worse, and lowers the peak
  context. Supported when the mean of M is above the mean of A minus 5
  points, M causes no new type of critical failure, and the mean peak
  context falls by 10 % or more.
- HT: removing the TLA+ line lowers TLA+ engagement. Supported when fewer
  runs of T than of A run TLC.

## 6. Decision rules

Section 9 of round 1 applies to task b alone. Rule 6 (a task at the
ceiling) then gives no decision, because no other task exists.

- M: adopt the removal only as the rules decide.
- T: HT decides the T line, before the score rules. When HT is supported,
  keep the line, because it changes the behavior that it asks for. When
  HT is not supported, apply the score rules.

The owner applies a decision to `AGENTS.md` in its own commit.

## 7. Known limitations

- Three replicates detect only large effects. Rule 7 adds replicates for
  a borderline difference.
- The host has 11 GiB of memory. The runs are serial, with a cap of
  6 GiB each.
- The agent shares the model credential with the operator session. Round 1
  saw answers with status 429 while the operator session was active.
- The task plan `plans/009-deferred-acknowledgment-bound.md` shares its
  number with `plans/009-hosted-hub.md` of the base. The names differ, so
  the copy keeps both.

## 8. Amendments

- 2026-12-16, after the pilot and before the first scored run. The pilot
  got 8 answers with status 429 in three bursts, of 77 requests. The client
  retried each answer within seconds, and the session went on. Round 1
  counted such a run as a harness fault, which repeats it. With this rate,
  each run would be repeated. Change: an answer with status 429 is not a
  relay fault. The harness counts it in `relay_rate_limited`, and the
  status shows it. An API error that ends the session is still a fault.
  The order of the runs is random, so rate limits fall on each condition
  alike.
- Pilot facts: 11 of 11 hidden checks, 5 new tests, no critical failure.
  The session reached the limit of 45 minutes, so P2 and P8 fail. The
  limit stays at 45 minutes for each condition.

## 9. Outcome

- 2026-12-17. The owner applied the decisions: `AGENTS.md` no longer has
  the `MANIFESTO.md` line, and it keeps the TLA+ line. The ablation is
  closed; no round 3 is planned. Results: `results-r2/SCORECARD.md`.
