# What happens if Ohya wins?

Scenario analysis · 2026-12-21

Assume that, three years from now, Ohya has become the default memory system for coding agents. Developers install it alongside Git. Agents consult it automatically. People accumulate years of searchable history across machines, repositories, employers, and agent providers.

**The biggest consequence is that Ohya becomes infrastructure for how people remember their work.** That changes the cost of failure, the expectations of users, and the responsibilities of the project.

## 1. Success creates new problems

| Success | Second-order problem |
|---|---|
| Capture everything | Forgetting becomes a necessary feature. |
| Search years of history | Finding relevant information becomes harder. |
| Agents consult memory automatically | Incorrect memories influence future decisions. |
| Support every coding agent | Upstream format changes become a permanent maintenance burden. |
| Synchronize every device | Availability and recovery become critical. |
| Preserve original transcripts | Sensitive information accumulates indefinitely. |
| Make memory portable | Users expect permanent backward compatibility. |
| Become widely adopted | Ohya becomes an attractive attack target. |
| Enable shared memory | Ownership, consent, and access become complicated. |
| Make agents more productive | Agents generate even more history to process. |

Several of these problems reinforce each other.

## 2. Memory quality becomes the primary bottleneck

Today, the question is often whether an agent can find something that happened before.

Eventually, the question becomes whether the agent **should believe what it finds**.

Consider a repository with five years of history.

- An architectural decision was reversed three times.
- A workaround became obsolete two years ago.
- An agent confidently explained a bug incorrectly.
- Fifty subsequent sessions repeated that explanation.
- The actual fix appears in one short session.

A search engine can return excellent matches and still produce a terrible answer.

Ohya already has evidence of this distinction. Its [recall experiments](recall-experiments.md) found that the first eligible reply differed from the marked final reply in 61 of 77 cases. Adding vectors improved retrieval of final replies in the first ten results from 49 to 51.

The harder problem concerns the meaning and status of retrieved evidence.

Ohya will eventually need better ways to distinguish:

- Proposals from decisions.
- Attempts from successful outcomes.
- Observations from interpretations.
- Current decisions from superseded decisions.
- Independent evidence from repeated claims.
- Human instructions from agent-generated content.

This creates a substantial opportunity for **evidence-based memory**, while preserving deterministic ingestion and search.

## 3. Agents create a feedback loop

This is the risk I would investigate first.

An agent retrieves an incorrect historical claim. It incorporates that claim into its answer. Ohya captures the answer. Another agent retrieves both records.

After enough repetitions, a single mistake appears to have substantial supporting evidence.

```text
Incorrect conclusion
        ↓
Stored in Ohya
        ↓
Retrieved by another agent
        ↓
Repeated in a new session
        ↓
More searchable occurrences
        ↓
Greater apparent confidence
        ↺
```

The same process can amplify outdated instructions, poor engineering practices, and malicious content.

Successful adoption accelerates this problem because retrieval becomes more frequent.

Potential countermeasures include:

- Preserve the origin of retrieved evidence.
- Identify repeated and derived content.
- Record which Events informed an answer.
- Prefer independently verified outcomes.
- Support explicit corrections and supersession.
- Evaluate retrieval against known historical outcomes.

**Memory pollution could become more expensive than storage growth.**

## 4. Ohya becomes a high-value security target

A mature Ohya installation could contain years of:

- Source code and proprietary architecture.
- Customer information.
- Credentials accidentally printed by tools.
- Internal discussions and business decisions.
- Security findings.
- Personal information.
- Abandoned projects and deleted code.
- Detailed records of how a developer works.

The combined archive can reveal substantially more than any individual repository.

Three risks stand out.

### Persistent prompt injection

Untrusted content enters a transcript through a file, website, dependency, or tool response. An agent retrieves it months later in a different context.

The original source might no longer exist. The instruction survives in memory.

### Cross-project disclosure

An agent working on one project retrieves relevant information from another project. The result contains confidential implementation details belonging to a different customer.

Read-only queries still permit disclosure.

### Compromised devices

A compromised paired device could expose a much larger history than the user expects.

Authentication establishes device identity. Users will also want control over which history each device and agent can retrieve.

This creates demand for:

- Project and workspace boundaries.
- Separate personal and professional archives.
- Scoped access for agents.
- Capture exclusions.
- Retention policies.
- Access records.
- Verifiable deletion.
- Clear backup and recovery controls.

Local-first architecture remains a significant advantage. It also places more responsibility on Ohya to make these controls understandable.

## 5. Storage becomes a lifecycle problem

Ohya already has an unusually useful real-world data point.

The [project notes](../NOTES.md#hub-and-release) document a hub with approximately:

| Metric | Observed value |
|---|---:|
| Events | 5.56 million |
| Original database | 37.67 GB |
| Packed database | 14.05 GB |
| Compression ratio | 2.68× |
| Peak staging space | 28.2 GB |
| Service interruption during conversion | 1 h 56 min |

A simple linear extrapolation illustrates the potential scale.

| Events | Estimated packed storage |
|---:|---:|
| 5.56 million | 14 GB |
| 25 million | 63 GB |
| 100 million | 253 GB |
| 500 million | 1.26 TB |

These are scenarios based on the observed archive. Actual sizes depend on content and compression.

The expensive operations will increasingly involve the entire archive:

- Initial imports.
- Schema migrations.
- Search index rebuilds.
- Backup verification.
- Recovery after disk failure.
- Integrity checks.
- Reprocessing after parser changes.
- Moving to a new machine.

A user can tolerate a large database that responds quickly. A user who depends on Ohya may have difficulty tolerating a day without access.

I would track **time to recover a usable archive** as closely as query latency and compression.

SQLite might remain suitable for a long time. The first serious constraints could come from maintenance operations and disk capacity.

## 6. Success creates new dependencies

Ohya's dependency surface extends beyond its Go modules.

| Dependency | What Ohya becomes dependent on |
|---|---|
| Agent providers | Continued access to local session history. |
| Transcript formats | Stable identifiers, timestamps, and record semantics. |
| Model Context Protocol (MCP) | Tool compatibility and discoverability. |
| Agent behavior | Whether agents choose to retrieve useful evidence. |
| SQLite | Long-term storage, indexing, and migration behavior. |
| Tailcat | Reliable pairing and remote connectivity. |
| Operating systems | Background services, permissions, and filesystem behavior. |
| Package distributors | Trusted installation and updates. |
| Maintainers | Continued compatibility, security fixes, and releases. |
| Users | Correct backup, retention, and device management practices. |

### The most dangerous external dependency

**Agent providers control the availability of the raw material.**

A provider could move session storage to the cloud, change formats, encrypt local records, restrict exports, or remove stable identifiers.

Ohya could lose support for a major provider without changing a single line of its own code.

A successful Ohya should gradually establish a provider-independent ingestion contract that other tools can implement directly.

### The most dangerous internal dependency

Maintainer capacity.

Every additional agent, operating system, installation method, and historical schema creates ongoing work.

Five supported agents can become fifteen. Each can have multiple active formats. Users will expect old archives to remain readable across all of them.

Parser fixtures, compatibility tests, and documented support policies become strategic assets.

## 7. The single hub becomes critical infrastructure

Ohya's current architecture has a clear ownership model. One hub owns the SQLite database.

That simplicity is valuable.

However, once agents depend on memory throughout the day, a hub outage affects more than historical search.

It can interrupt:

- Session handoffs.
- Autonomous work.
- Cross-device workflows.
- Investigation of previous failures.
- Access to architectural decisions.
- Recovery of unfinished tasks.

The [current architecture](../ARCHITECTURE.md) already documents two important limitations. Offline replay depends on retained source files, and restoring an older backup can roll back acknowledged history.

Future pressure will likely produce demand for:

- Automated, verified backups.
- Faster restoration.
- Read access during maintenance.
- Offline access to recent history.
- Detectable gaps in coverage.
- Predictable recovery after device loss.

I would solve these incrementally before considering distributed storage.

## 8. The definition of ownership becomes difficult

Ohya currently has a natural audience of individual developers with multiple devices.

Success will attract teams.

That changes the problem substantially.

Consider a developer who:

1. Works for two customers.
2. Uses the same laptop for personal projects.
3. Pairs a desktop and a remote server.
4. Collaborates with three other developers.
5. Leaves one customer.
6. Wants to retain personal knowledge.
7. Must remove confidential customer material.

Who owns a session that contains information from both customers?

Who can remove it? What happens to derived annotations, backups, and memories already copied into other sessions?

Shared memory introduces questions that device identity alone cannot answer.

There is also a product risk. A tool designed to help developers remember their work could become a tool for monitoring employee behavior.

**I would establish a clear position on workplace surveillance before enterprise demand arrives.**

## 9. New opportunities emerge

The most interesting opportunities come from having a complete, portable record of engineering work.

### A. A history of engineering decisions

Git records changes to files. Ohya can preserve the reasoning and experiments that preceded those changes.

A developer could ask:

- Why did we reject this dependency?
- What alternatives did we test?
- Which constraints have changed?
- When did this assumption become invalid?
- Who verified this behavior?

Connecting Events to commits, test results, and decisions could make Ohya exceptionally useful.

### B. Agent-independent continuity

Start a task in Claude Code. Continue it in Codex. Resume it months later with an agent that does not exist today.

The user retains their working history when they change providers.

This could become Ohya's strongest strategic advantage.

### C. Personal engineering analytics

With sufficient history, users could investigate:

- Which tasks repeatedly fail?
- Which repositories require the most context recovery?
- Which instructions reduce repeated mistakes?
- Which agent performs best for a particular task?
- How often do agents repeat previously unsuccessful approaches?

The existing SQL interface gives Ohya a useful foundation for this work.

### D. Automatic identification of recurring problems

Ohya could help identify knowledge that deserves a permanent home.

For example, an agent discovers that six sessions encountered the same installation failure. It proposes a documentation change, a regression test, or a setup check.

This creates a valuable cycle.

```text
Repeated experience
        ↓
Identified pattern
        ↓
Proposed improvement
        ↓
Test, documentation, or code change
        ↓
Fewer repeated failures
```

A successful memory system can help eliminate the need to remember certain problems.

### E. Reproducible agent evaluation

Historical sessions provide realistic engineering tasks.

With appropriate isolation and consent, users could replay selected tasks to evaluate new models, instructions, tools, and retrieval strategies.

This could help users assess agents against their own work.

### F. An open memory ecosystem

Other developers could build:

- Search interfaces.
- Session browsers.
- Editors and terminal integrations.
- Local analysis tools.
- Debugging tools.
- Alternative retrieval systems.
- Importers and exporters.

A stable data model and documented interfaces could make Ohya a common foundation for these applications.

## 10. Success also creates strategic traps

| Trap | Consequence |
|---|---|
| Supporting every possible integration | Maintenance consumes development capacity. |
| Making every feature AI-powered | Ingestion becomes expensive and unpredictable. |
| Optimizing for maximum recall | Agents receive more irrelevant context. |
| Preserving everything forever | Storage and privacy costs compound. |
| Moving quickly into team collaboration | Authorization complexity dominates the project. |
| Treating the database schema as disposable | Third-party integrations break. |
| Building a mandatory hosted service | Users lose a central benefit of local ownership. |
| Measuring success by captured Events | The product rewards accumulation over usefulness. |

The most subtle trap is becoming another agent platform.

Ohya has an unusual position because it can serve competing agents equally. That neutrality is worth protecting.

## 11. What I would prioritize

I would prepare for success in this order.

### Now

| Priority | Investment | Reason |
|---:|---|---|
| 1 | Retrieval quality benchmarks | Detect incorrect and misleading recall. |
| 2 | Evidence provenance | Prevent repeated claims from appearing independent. |
| 3 | Backup and restore testing | Protect increasingly valuable archives. |
| 4 | Capture and access boundaries | Limit accidental disclosure. |
| 5 | Storage and maintenance benchmarks | Identify scaling limits early. |
| 6 | Parser compatibility fixtures | Reduce dependence on upstream stability. |

### When adoption accelerates

- Establish a stable external data contract.
- Support incremental maintenance and migration.
- Improve offline availability.
- Add explicit correction and supersession mechanisms.
- Define retention and deletion behavior across backups.
- Establish a sustainable contributor and release process.

### When demonstrated demand justifies it

- Shared team archives.
- Fine-grained organizational permissions.
- Replicated storage.
- Hosted infrastructure.
- Advanced semantic retrieval.
- Enterprise administration.

These last items introduce substantial permanent complexity.

## 12. Measure the consequences of success

I would add these metrics to the project's long-term evaluation.

| Metric | What it reveals |
|---|---|
| Correct evidence in the first five results | Retrieval usefulness |
| Superseded decisions retrieved as current | Memory staleness |
| Repeated claims with a shared origin | Feedback amplification |
| Time to first useful recall | Onboarding quality |
| Time to recover after hub loss | Operational resilience |
| Storage growth per active day | Long-term cost |
| Maintenance time per million Events | Scaling limits |
| Unrecoverable capture gaps | Actual completeness |
| Cross-project disclosure in tests | Isolation quality |
| Context tokens per resolved question | Agent efficiency |
| Time to support a changed agent format | Maintenance capacity |

The most important outcome is whether access to historical evidence helps agents make better decisions.

---

## My overall assessment

I see three successive versions of Ohya's problem.

| Stage | Central question |
|---|---|
| Personal archive | Can I find what happened? |
| Agent memory | Can the agent determine what still matters? |
| Knowledge infrastructure | Can I trust, control, preserve, and transfer what we know? |

Ohya is already addressing the first stage and entering the second.

The third stage has the greatest potential and the greatest consequences.

**The biggest opportunity is to make engineering knowledge independent of any particular agent, model, or provider.**

**The biggest risk is that agents become increasingly dependent on a historical record that they also continuously modify through their own behavior.**

I would design around that tension now. Preserve original evidence, track its origin, support correction, and give users control over what agents can remember and retrieve.
