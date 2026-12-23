# What ohya can learn from Loglane

Research date: 2026-12-23. Source:
[coreplanelabs/loglane](https://github.com/coreplanelabs/loglane) at `ffbd992`.
Loglane is an observability platform on Cloudflare with an MCP server.
Its license is PolyForm Noncommercial 1.0.0. Use the ideas. Do not copy the
code: its owner keeps the commercial rights, also for a hosted ohya.

## Verified findings

All measurements are read-only queries on the hub of the hub host.

### A commit usually leads to a session

Loglane links telemetry to deploy markers. The equivalent for ohya is a
link from a commit to the session that made it.

The sample is 80 of the 805 commits of the last 30 days in this repository.
The test searched `events_fts` for the first 7 characters of each hash.

| Result | Commits |
| --- | ---: |
| `git commit` output within 5 minutes of the commit | 12 |
| Another mention within 5 minutes of the commit | 44 |
| Later mentions only | 24 |
| No mention | 0 |

A mention near the commit time is a strong hint. It does not prove that
the session made the commit. The 80 queries took 3.2 s with 3 workers.

The missing 24 have a cause. In 20 of them the author time differs from the
commit time by more than 15 minutes: a rebase changed the hash. The original work is in
the hub, under the subject of the commit and near the author time.

A search for the subject or the hash within 10 minutes of the author time
ran on 180 other commits. It found a session for 173 (96%), and for all 56
rebased commits. It returned one session for 153 commits. For 94 commits the
nearest session also held a `git commit` call or its output. The median time
was 108 ms, and the maximum was 462 ms. The recipe "The session behind a
commit" in the analytics guide uses this search.

### Failed tool results rarely repeat in a useful way

Loglane groups errors by a masked message and the top stack frames. The test
applied a similar mask to 6,141 failed tool results from 684 Claude Code
sessions of the last 30 days.

- In the last 7 days, 389 results had a specific signature.
- 179 of them (46%) had appeared in an earlier session.
- 29 of them (7%) had appeared in an earlier session of the same project.
- The common repeats are mistakes in one-off Python scripts. They are not
  project bugs.
- `String to replace not found in file` occurred 486 times in 148 sessions.

The mask is a heuristic. 2,151 results had no usable signature. Another 193
tracebacks were cut at 700 characters. Only the Claude Code parser keeps
`is_error`, so the test did not cover the other agents.

## Open questions

- 79 commits resolve to a session without direct evidence of `git commit`.
  How many of those sessions made the commit? Review a sample by hand.
- This repository repeats its subjects in agent sessions. Measure another
  repository before you add an `ohya why` command.
- Does a commit lookup improve answers to "why does this code exist"?
  Add such questions to the [recall intervention](recall-intervention.md).
- Do the edit failures concentrate in one model or one client version?
