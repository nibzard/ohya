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
