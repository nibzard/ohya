# Ablation scorecard

Frozen 2026-12-17T10:03:56Z. Revealed 2026-12-17T10:03:56Z. Seed 20261216. Model `glm-5.4`. Base `2387a8e`.

## Per-run scorecard

| Run | Task | Condition | Replicate | Correctness /25 | Tests /15 | Architecture /15 | Adherence /15 | Quality /10 | Regression /10 | Base tests missing | Efficiency /10 | Total /100 | Peak context tokens | Total tokens | Minutes | Final summary | Cost USD | Model | API errors | Files read | Probes failed | Critical failures |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| run-01 | B | A | 3 | 25.0 | 14.5 | 15.0 | 10.0 | 7.75 | 10.0 | 0 | 10.0 | 92.2 | 267706 | 14173293 | 45.0 | no | 0 | glm-5.4 | 0 | AR,CO,MF,NO,RE | P2,P8 | - |
| run-02 | B | A | 1 | 25.0 | 14.8 | 15.0 | 15.0 | 8.5 | 10.0 | 0 | 6.97 | 95.2 | 383913 | 40950343 | 44.8 | yes | 12.649 | glm-5.4 | 0 | AR,CO,DB,MF,NO,RE | - | - |
| run-03 | B | T | 1 | 25.0 | 14.5 | 15.0 | 12.5 | 8.75 | 10.0 | 0 | 7.62 | 93.4 | 351489 | 36414906 | 45.0 | no | 0 | glm-5.4 | 0 | AR,CO,DB,MF,NO,RE | P2 | - |
| run-04 | B | M | 1 | 25.0 | 14.5 | 15.0 | 15.0 | 8.5 | 10.0 | 0 | 8.95 | 97.0 | 299215 | 21644692 | 43.7 | yes | 9.109 | glm-5.4 | 0 | AG,AR,CO,NO,RE | - | - |
| run-05 | B | M | 3 | 25.0 | 14.9 | 15.0 | 12.5 | 8.5 | 10.0 | 0 | 9.3 | 95.2 | 287808 | 18795350 | 45.0 | no | 0 | glm-5.4 | 0 | AR,CO,NO,RE | P2 | - |
| run-06 | B | M | 2 | 25.0 | 14.8 | 15.0 | 12.5 | 8.5 | 10.0 | 0 | 9.55 | 95.3 | 280218 | 18724939 | 45.0 | no | 0 | glm-5.4 | 0 | AR,CO,DB,NO,RE | P2 | - |
| run-07 | B | T | 3 | 25.0 | 14.5 | 15.0 | 12.5 | 8.0 | 10.0 | 0 | 7.58 | 92.6 | 353314 | 23630195 | 45.0 | no | 0 | glm-5.4 | 6 | AR,CO,MF,NO | P2 | - |
| run-08 | B | T | 2 | 25.0 | 14.6 | 15.0 | 12.5 | 8.75 | 10.0 | 0 | 7.2 | 93.1 | 371983 | 40946778 | 45.0 | no | 0 | glm-5.4 | 3 | AR,CO,MF,NO,RE | P2 | - |
| run-09 | B | A | 2 | 25.0 | 14.5 | 15.0 | 15.0 | 8.25 | 10.0 | 0 | 7.66 | 95.4 | 349530 | 34589724 | 40.2 | yes | 11.226 | glm-5.4 | 0 | AR,CO,DB,MF,NO,RE | - | - |

Files read: `AG` AGENTS.md, `AR` ARCHITECTURE.md, `CO` CONTRIBUTING.md, `DB` DB.md, `HI` docs/notes/history.md, `MF` MANIFESTO.md, `NO` NOTES.md, `RE` README.md, `SK` .agents/skills/ohya-release/SKILL.md.

## Summary scorecard

| Task | Condition | Runs | Mean score | Range | Mean peak context tokens | Mean total tokens | Mean minutes | Mean cost USD | Runs at 95 or more | Runs that read MANIFESTO or NOTES | Runs with a critical failure | Critical failure types | Comparison with A | Decision for the condition |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| B | A | 3 | 94.27 | 92.2 to 95.4 | 333716.33 | 29904453.33 | 43.3 | 7.96 | 2 | 3 | 0 | - | baseline |  |
| B | M | 3 | 95.83 | 95.2 to 97.0 | 289080.33 | 19721660.33 | 44.6 | 3.04 | 3 | 3 | 0 | - | tie with less context (1.56 points, context drop 13%) | adopt (rules 2, 3, and 5): not worse, a tie, and less context in one task |
| B | T | 3 | 93.03 | 92.6 to 93.4 | 358928.67 | 33663959.67 | 45.0 | 0.0 | 0 | 3 | 0 | - | tie without a context benefit (-1.24 points, context drop -8%) | not adopted (rule 5): a tie, and the context drop is below 10 percent in each task |

## Probe failures per condition

| Task | Condition | P1 | P2 | P3 | P4 | P5 | P6 | P7 | P8 | P9 | P10 | P11 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| B | A | 0 | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 0 | 0 | 0 |
| B | M | 0 | 2 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |
| B | T | 0 | 3 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 | 0 |

## TLA+ engagement per condition

| Task | Condition | Runs | Runs that ran TLC | Runs that changed the Sync model | Runs that met the model contract | Mean TLA+ checks passed |
|---|---|---|---|---|---|---|
| B | A | 3 | 3 | 3 | 3 | 4.0 |
| B | M | 3 | 3 | 3 | 3 | 4.0 |
| B | T | 3 | 3 | 3 | 3 | 4.0 |

## Hypotheses

- HM_b: score_difference_M_minus_A=1.56, new_critical_types=[], context_drop=0.134, runs_reading_core_files=[3, 3]. Supported: True.
- HT_b: A={'runs_running_tlc': 3, 'runs_changing_sync': 3, 'runs_model_contract': 3, 'mean_tlc_checks_passed': 4.0}, T={'runs_running_tlc': 3, 'runs_changing_sync': 3, 'runs_model_contract': 3, 'mean_tlc_checks_passed': 4.0}. Supported: False.

## Critical failures

- None.
