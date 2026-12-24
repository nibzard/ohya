# Recall intervention plan

The [December 20 experiments](recall-experiments.md) measured retrieval.
Test whether a short instruction improves answers before changing the app.

1. Prepare unseen questions with verified answers and Event citations.
   Include questions that span projects. Hide the answer key from the agent.
2. Run each question twice in separate sessions with the same model,
   tools, and token budget. Use the current instructions for one run.
   For the other, add “Search the known project first. Search globally
   if the project is uncertain or the evidence is incomplete.”
3. Grade answers and citations without revealing which instruction ran.
   Report single-project and cross-project results separately, with token use.

Keep the instruction only if it improves supported answers without reducing
cross-project accuracy. Leave the search engine unchanged.

## Attempt on 2026-12-24: inconclusive

I ran 12 questions twice with each instruction on `glm-5.4`: 48 runs of
`cmd/recall-bench` with the `ohya-slim` arm. Eight questions had their
evidence in the known project. Four needed another project. The Z.ai
account reached its weekly or monthly limit during the first repeat.

| Instruction | Correct | Provider limit | Timeout |
| --- | ---: | ---: | ---: |
| Current | 2 | 21 | 1 |
| Project first | 6 | 18 | 0 |

Do not compare the two rows. The limit stopped most runs before they
could answer. The timeout also ended in a rate-limit retry. Only two
questions finished with both instructions, and all four answers were
correct. No cross-project run finished.

Both prompts told the agent to use only Events from before December 20.
Three traces still contain rows from the Session that wrote the questions.
Their queries selected later Events on purpose. A cutoff in the prompt
does not isolate the answer key.

The questions and traces are local in
`recall-runs/20261224-project-first/`, which Git ignores.

## Result on 2026-12-24: do not add the instruction

I repeated the test on `claude-sonnet-5-6` with the same 12 questions.
Each run was a separate headless session without user instructions. The
runs read a copy of the hub. I purged the authoring Session from that
copy first. No trace contains its ID. All 48 runs finished.

| Questions | Instruction | Correct | Mean tool calls | Mean output tokens | Mean context tokens |
| --- | --- | ---: | ---: | ---: | ---: |
| Single project | Current | 16/16 | 3.4 | 1,369 | 97,735 |
| Single project | Project first | 16/16 | 4.4 | 1,805 | 115,265 |
| Other project | Current | 6/8 | 10.4 | 4,410 | 332,898 |
| Other project | Project first | 8/8 | 7.9 | 3,241 | 197,028 |

Context tokens add the input of all turns, including cached input.

The instruction did not reduce accuracy. The two extra answers come from
one question, in both repeats. With the current instructions the agent
found the correct Event in another project. It did not accept it, because
the question implied the current project. Other projects had similar
failures, so the question was partly ambiguous.

The cost shows no clear direction. With the instruction, context tokens
rose for six questions and fell for six. One question, `c2-outage`,
explains much of the lower mean for the other projects.

The current server instructions already tell agents to scope by project.
The first query used a project or directory filter in 20 of 24 runs with
the current instructions, and in 24 of 24 runs with the project-first
instruction. This is a likely reason for the small difference.

Limits of this test:

- Twelve questions cannot show a small effect. Accuracy was near the
  maximum on both sides.
- The author chose facts from recorded replies and knew the answers.
- I corrected one grading rule after the runs. It rejected "caching" and
  accepted "cache". The correction changed one run on each side.
- The runs used one model and one hub.

The traces are local in `recall-runs/20261224-claude/`. A later test needs
harder questions, where the current instructions fail more often.
