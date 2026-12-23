# 0023: Fuzzed state machine test for the watcher

Status: accepted, 2026-12-04.

## Context

`internal/watch` decides which bytes of a transcript file belong to which
source and how far each source is acknowledged. ARCHITECTURE.md, "Watcher
rules", states its contract. A wrong decision either loses data silently (a
source continues over changed bytes) or duplicates history (a source is
replaced although its bytes are intact). Example tests in
`internal/watch/watch_test.go` cover the rules one at a time. Failures that
need a sequence, such as a rename after a crash after an acknowledgment, are
covered only where someone thought of them.

## Decision

Add `FuzzWatcherStateMachine` in `internal/watch/stateful_test.go`. It uses
Go's native fuzzing and no new dependency
([ADR 0022](0022-netem-property-tests.md) records why Hegel was rejected).

The fuzz input is a program. Each step reads one byte to pick an operation,
then more bytes for its arguments. A run has up to 200 steps over four file
names. The operations are:

- File operations: append, create, truncate, rewrite bytes in place and
  grow, replace through a rename over the path, delete, rename.
- Watcher operations: poll (with `ReadPending` on every outcome),
  acknowledge part or all of a pending read, rewind, flush, and a sync
  cycle that polls and acknowledges every read in full.
- A crash: the watcher is dropped without a flush and reopened from its
  state directory.

A byte model holds, for each source, its inode number, birth time,
acknowledged cursor, and the acknowledged bytes. It keeps an in-memory copy
and a durable copy, which a crash restores. Each poll checks:

- Every live file is reported once, and never as missing.
- A continued source has the model's cursor, the same inode number and
  birth time, and the same acknowledged bytes, and the path or rename it
  came from is the model's.
- A fresh source has cursor 0 and a new ID. A replaced source and its
  cursor match the model.
- `ReadPending` returns exactly the file bytes from the cursor to the end.
- No spurious replacement: a source whose inode number, birth time and
  acknowledged bytes are intact continues, and a file renamed intact to an
  untracked path keeps its source.
- No false move: a new file with the inode number of a deleted source never
  continues that source. At the path of the source it replaces the source,
  and under another path the source is missing and the new file gets its
  own source.

`Acknowledge` and `Rewind` must succeed exactly when the model says the file
still holds the source's file incarnation and the acknowledged bytes. After
every step, the checkpoint file on disk must equal the durable model. A
failure prints the steps that led to it.

The model stays inside the documented contract:

- Files stay below the 4 KiB fingerprint window, so the fingerprint covers
  every acknowledged byte and "intact" has one meaning.
- Each write sets a new modification time, one second after the previous
  one. So the accepted edge in ARCHITECTURE.md, an in-place rewrite that
  keeps the size and modification time of the previous poll, cannot occur.
- The kernel often gives a new file the inode number of a deleted one. In
  the seed corpus on the development host, 89 of the 200 programs create a
  new file with the inode number of a tracked source. The watcher tells the
  two files apart by the birth time of the inode
  ([ADR 0029](0029-birth-time-separates-file-incarnations.md)). The model
  stores the birth time of each source and applies the same rule. On a file
  system that reports no birth time, every birth time is unknown, and the
  model expects the outcomes of the inode number alone.

The seed corpus is 200 pseudo-random programs from a fixed seed, from 8 to
1,202 bytes long. `make check` runs them in about 7 s. The lengths grow, so
the first failing seed is usually a short one; under an injected rename bug
it printed 17 steps. `go test -tags sqlite_fts5 -fuzz FuzzWatcherStateMachine
./internal/watch` searches further, and Go saves each failing input under
`testdata/fuzz/` for replay.

## Consequences

- The test does not cover hardlinks, permission errors, symbolic links in
  parent directories, or files above the fingerprint window. Example tests
  cover those cases.
- Go's minimizer works on bytes, not steps, so a failure found by `-fuzz`
  can keep steps that do not matter. The step log makes them visible.

Validation on 2026-12-04, one injected bug at a time:

| Injected bug | Result |
|---|---|
| A fingerprint mismatch at poll is ignored | Fails: a source continues over changed acknowledged bytes |
| `Acknowledge` skips the prefix check | Fails: an acknowledgment succeeds on changed bytes |
| A structural change is not flushed | Fails: the checkpoint file differs from the durable model |
| Renames are never rebound | Fails: an intact rename to an untracked path gets a fresh source |
| `Rewind` skips the fingerprint check | Fails: a rewind succeeds on changed bytes |
| The birth time is ignored (2026-12-19) | Fails: 89 seeds continue a source on a new file with a later birth time |
| The size check is off by one | Passes: the fingerprint check also catches the short file |

With seeds of half that length, the `Acknowledge` bug passed, so keep the
seed lengths when changing the corpus. Three minutes of `-fuzz` on the
current code found no failure.
