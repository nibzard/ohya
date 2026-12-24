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

Before the next attempt:

1. Wait for the provider limit to reset. The error gives 2026-12-30
   20:09:59 without a time zone.
2. Copy the hub. Purge the Sessions that contain the answers from the
   copy only. Pass the copy with `-hub-db`.
3. Run one question first. Stop the batch at the first provider limit.
4. Reject each trace that contains the ID of an authoring Session.

The questions and traces are local in
`recall-runs/20261224-project-first/`, which Git ignores. The authoring
Session is `fd368d0d-928e-4da7-9f38-35d3f405cb0d`.
