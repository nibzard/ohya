# 0028: Session discovery skips an entry it cannot read

Status: accepted, 2026-12-19.

## Context

`ohya ingest` and `ohya join` walk the agent roots before each pass. Until
this decision, one stat or read error under a root ended the walk, unless the
entry had merely vanished. `ohya ingest` returned the error and exited. In
`ohya join`, the uploader returned the error of `discover()` at once, and
`join` then cancelled the uploaders of all agents. One unreadable
subdirectory was enough, for example after a permission change, or a symbolic
link whose target cannot be resolved. The walk stopped before it returned one
file, so no agent on the device was captured or uploaded. The managed service
restarted with a growing delay and met the same error again, until a person
repaired the path. A code review found the defect on 2026-12-18. It was not
observed with real data.

The walk had two rules that disagreed. An entry that vanished during a pass
was skipped without a report, but an entry that stayed and could not be read
ended the process. Both cases mean the same thing for the pass: the files
below that entry are not available now.

## Decision

1. **A pass never fails on an entry it cannot read.** Discovery skips the
   entry and returns its path with the cause. That holds for a directory or
   a link under a root whose stat or read fails with another error than
   "does not exist", and for a root that disappeared after the start. An
   entry that vanished keeps its rule: it is skipped without a report and
   read again when it returns.
2. **The report is the report of skipped sources.** The command prints one
   stderr line when a path becomes unreadable and one when it reads the path
   again. The gauge `source_refresh_failures{agent}` holds the exporter
   failures and the unreadable paths of the latest pass, so `ohya status`
   reports them as `source_refresh_failed`. The counter
   `discovery_errors{failure_kind="read"}` counts one per unreadable path
   per pass. `ohya ingest --once` counts each unreadable path as a failure
   and exits 3.
3. **A directory you pass must exist when the command starts.** `ohya join`
   now checks its roots as `ohya ingest` does, and both exit with
   `missing_agent_root`. A default directory and `--allow-empty` stay
   tolerated. After the start, a root that disappears is one more
   unreadable path.
4. **`Uploader.Run` keeps its contract.** An error of `discover()` still
   stops the uploader, because it can only be a configuration error now,
   and a configuration error must stop the command.

Two other designs were rejected:

- **Retry with backoff in `Uploader.Run`, as after a lost connection.** The
  loop is not the defect, the walk is. A retry would also leave `ohya
  ingest` with the same exit, and it would hide the path that needs a
  repair.
- **Fail only when a root is missing at the start, and ignore read errors
  without a report.** Silence hides that sessions are missing. The start
  check alone would also let a root vanish later without any line in the
  log.

## Consequences

Capture and upload continue with the files that can be read. The files
below an unreadable entry are not captured until the entry can be read
again, and the log names the entry. The watcher also reports each watched
file below it as disappeared, and as returned when it is back. A path that
stays unreadable adds one line to the log and one count to the counter on
each pass, and keeps one `source_refresh_failed` finding in `ohya status`.

The fourth rule moves one failure: `ohya join` with a directory that does
not exist now fails after pairing, before the first pass, with the same
error as `ohya ingest`. Before, it paired and then exited on the first
pass with a less specific error.
