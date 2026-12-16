# 0022: Hegel and netem property tests

Status: rejected, 2026-12-04. [ADR 0023](0023-watcher-state-machine-test.md)
records what replaced them.

## Context

The sync contract (ARCHITECTURE.md, "Sync contract"; `tla/Sync.tla`) says
that the device checkpoint never passes the hub's committed cursor, that the
hub stores each record once and byte for byte, and that one sync after the
network heals makes the hub, the file, and the checkpoint agree. Two tools
were evaluated to test it on real code:

- Linux `netem` (the `sch_netem` queuing discipline, set through `tc`) adds
  delay, jitter, loss, duplication, reordering, and partitions in the
  kernel.
- Hegel (`hegel.dev/go/hegel` v0.10.4) is a property-based testing library
  with generators, shrinking, and a stateful testing API.

## What was tried

A `netem`-tagged test in `internal/uploader` drew a `netem` profile on `lo`,
random workloads over 1 to 3 source files, and partitions of up to 3 s. It
checked the safety properties after every round and convergence after the
network healed. A script ran it in a private network namespace through
`sudo unshare --net` with only `CAP_NET_ADMIN`.

A Hegel state machine test for `internal/watch` drove file operations,
watcher operations, and crashes against a byte model.

## Results

- The `netem` test passed 50 cases in about 130 s on the current code. A
  bug that moved the checkpoint after a failed exchange passed 50 cases
  until partitions could start before the sync; then the test caught it.
- TCP hides loss, duplication, and reordering from the application, so the
  `netem` test mainly explores timeouts, which the frame-level fault tests
  in `internal/uploader` already cover in part.
- Hegel cannot control `netem` randomness, so a failing case may not
  replay, and its shrinking does not apply.
- The Hegel watcher test caught five injected watcher bugs. The same model
  under Go's native fuzzing caught the same five
  ([ADR 0023](0023-watcher-state-machine-test.md)).
- Neither test found a bug in the current code.

## Decision

Do not adopt Hegel or the `netem` test.

- Hegel embeds a prebuilt native engine (about 24 MB of libraries for all
  platforms), loaded at test time through an alpha version of
  `github.com/ebitengine/purego`. `make check` would run it on development
  machines and on release hosts. It is in beta, and it has no engine for
  macOS on Intel, where the release process runs `make check`. Its one clear
  advantage, structured shrinking, did not justify the dependency: Go
  fuzzing with growing seed lengths gives failing step logs of about 20
  steps.
- The `netem` test needs `sudo`, cannot run in `make check`, and adds little
  over the existing fault tests on TCP.

## Revisit when

- A `netem` test targets the slow relay link that notes-archive-2026-12-16.md records (about
  3 Mbit/s): use `netem rate` with large backfills, and check that batches
  do not hit the request timeout and retry without progress.
- The sync test runs over the Tailcat transport, which uses UDP, so loss and
  reordering reach transport code.
