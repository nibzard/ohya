# 0029: Birth time separates file incarnations

Status: accepted, 2026-12-19. Amended 2026-12-23: only a later birth time
separates two files (see "Amendment").

## Context

The watcher knows a tracked file by its platform file identity, the device
and inode numbers (ARCHITECTURE.md, "Watcher rules"). A checkpoint also
holds the size and a fingerprint of the bytes before its cursor. The kernel
gives the inode number of a deleted file to the next file that is created
in the same directory. On the development host (ext4, Linux 6.8), a file
that a probe created right after a deletion got the freed inode number in
200 of 200 tries.

Agent session trees delete and create files all the time. A new session
file can therefore have the identity of a deleted source whose checkpoint
still exists. The watcher read the new file as the old source that moved:

- Under another path, the watcher rebound the deleted source to the new
  file, and the size or fingerprint check then replaced the source.
  `ohya ingest` and `ohya join` gave the reason as a rewrite in place or a
  truncation, and neither happened. `ohya join` reported a source with
  unsent bytes as replaced before upload instead of disappeared. A source
  without unsent bytes got no report of its deletion, or one about bytes
  that it may have gained.
- At the path of the source, the new file continued the source when the
  cursor was 0 or when the bytes before the cursor were equal. The watcher
  then returned bytes of the new file as the tail of the old source, in a
  poll and in a read after a poll.

Not every file system shows the defect. In a test on tmpfs (Linux 6.8),
no new file got the number of the deleted file in 64 tries. The defect
needs a file system that gives a freed number to a new file, like ext4.

`NOTES.md` held the defect since 2026-11-23. A code review on 2026-12-18
raised it again. It was not observed with real data. A test failed 32 of
1000 runs on the development host because it depended on the reuse
(`80d5dd6`).

## Decision

1. **A checkpoint stores the birth time of its inode.** `birth_time_ns`
   holds the birth time in nanoseconds since the epoch. It is omitted when
   the kernel reports none. Linux reads it with `statx` and `STATX_BTIME`;
   macOS reads `st_birthtimespec`. The format version stays 1, because a
   binary that does not know the field ignores it.
2. **A file with the same identity and another birth time is another file
   incarnation.** At the path of a source, it starts a fresh source that
   replaces the old one. That is the existing outcome of a changed
   identity. Under another path, it is not a move: the deleted source is
   reported missing with its checkpoint, and the new file is registered as
   a new file.
3. **No read serves a source from another incarnation.** The verified open
   that serves the fingerprint read, `ReadPending`, `Acknowledge` and
   `Rewind` reads the identity and the birth time of the open file itself,
   not of its path. It refuses a file with another identity or another
   birth time. Its error tells the caller to poll again, and the next poll
   reports the replacement.
4. **An unknown birth time decides nothing.** The rules of the identity
   alone then apply, as before.
5. **The watcher reads the birth time only when it needs it.** It reads it
   at registration, and when the identity, size, or modification time of a
   tracked path changed since the previous poll. A checkpoint without a
   birth time gets it from such a read that finds the source intact, so
   every live source has one after the first poll of the new binary.

Other designs were rejected:

- **A fingerprint of the first bytes of a file, kept in the checkpoint.**
  It cannot tell a reused inode number from a rewrite in place, because
  both change the first bytes at a tracked path. It also needs more state
  and one more read for each verification.
- **The birth time as a part of the identity string.** The identity of
  every source would change when a device installs the new binary. Every
  source would be replaced once, and its history would be imported again.
- **A `statx` call for every file in every poll.** A poll that sees no
  change reads nothing but `stat`. The lazy read keeps that. Alternated
  runs of `BenchmarkPollUnchanged` on 500 unchanged files, before and after
  the change, show no measurable difference: 689 to 737 µs before, 695 to
  714 µs after, with the same allocations.
- **No move for a source with an unknown birth time.** A rename while the
  process is down would then split one session into two sources. The old
  rule stays for that case.
- **A birth time read by path in the verified open.** The path can hold a
  third file between the open and the read. The path then reports an
  unknown birth time, and the read would serve a new file that took the
  inode number of the source. The open file cannot become another file,
  so its birth time is read instead: `statx` with `AT_EMPTY_PATH` on its
  descriptor on Linux, and `fstat` on macOS.

The fuzz model of [ADR 0023](0023-watcher-state-machine-test.md) applies
the rule. With the rule removed, 89 of the 200 seeds fail and four example
tests fail. Without the check in the verified open alone, two example tests
and two seeds fail. With the rule, all pass, and 150 s of fuzzing found no
failure.

## Amendment: an earlier birth time is the same file

The first run of the tests on macOS (27.2.1, APFS) failed on 2026-12-23.
macOS moves the birth time of a file back when a program sets a
modification time that is older. The birth time stays there afterwards.
Under decision 2, a restored modification time made the watcher replace a
live source and read the file again from its start.

A file that takes the inode number of a deleted file is born after it. So
only a later birth time marks another incarnation in decisions 2 and 3. An
earlier or equal birth time continues the source, and the size and
fingerprint checks still apply. The checkpoint keeps the birth time that it
holds.

APFS gave a higher inode number to each new file in a probe of three
deletions, so the reuse that this rule detects was not seen there. A clock
that steps back between the two files hides a reuse on Linux.

## Consequences

A new session file that gets the inode number of a deleted source starts
its own source without a log line. The deleted source gets the report of a
disappearance, which says that its checkpoint is kept. A file that is
deleted and created again at the same path is a new source, also when the
kernel gives it the old inode number. No consumer changes: the path of the
source gets the existing replacement outcome, and a missing source keeps
its checkpoint.

Limits that stay:

- A source without a recorded birth time is not protected. That is a
  source that was missing at every poll of a binary that records birth
  times, or a source on a file system that reports none. The kernel can
  then give its inode number to a new file that the watcher reads as a
  move.
- Two files that a process creates within one kernel time stamp tick have
  the same birth time. The tick was 1 ms on the development host
  (`CONFIG_HZ=1000`, ext4). The rule cannot tell the two files apart.
- A new file that replaces a tracked file within one tick, with the same
  size, leaves the observed values of the poll unchanged. The watcher then
  reads no birth time and continues the source. That is the accepted limit
  of the fingerprint read.
- The birth time was stable across an append and a truncation on ext4 and
  tmpfs. On APFS it can move back. Other file systems were not examined.
