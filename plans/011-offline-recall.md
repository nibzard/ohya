# Plan 011 — Offline recall for a device of a remote hub

Written 2026-12-20 against `main` `2dc49b5` (v0.11.0+, schema 19).

Status: G1 and G2 done (2026-12-24). G3 and G4 are open.

## Case

A device is joined to a remote hub, for example a managed Ohya Cloud
hub. The owner works on a project, then boards an airplane without a
network. The hub is unreachable for some hours.

## Behavior on `2dc49b5`

| Part | Offline behavior | Source |
| --- | --- | --- |
| Capture | Agents write transcripts to local files. The uploader keeps its cursor for each source and resumes after the reconnect. A hub cursor behind the checkpoint causes a replay of the retained file. | `ARCHITECTURE.md`, "Sync contract" |
| `ohya mcp --remote` | Each `sql` call fails with `hub_unreachable`. The agent has no memory. | `cmd/ohya/mcp.go` `runMcpRemote` |
| `ohya sql`, `search`, `show`, `sessions` with `--remote` | Fall back to the local replica when one exists. They print one warning and set `source: "replica"` and `replica_age_seconds`. | `cmd/ohya/recall.go` `recallQueryWithFallback` |
| `ohya mcp --replica` | Reads `replica.db`. Works offline. | `cmd/ohya/mcp.go` `runMcpReplica` |
| `annotate` | Fails in each mode. Nothing queues it. | `docs/reference.md`, "Remote recall" |
| Replica freshness | Only as fresh as the last `ohya replica sync`. No service runs the sync. `ohya setup` installs `ohya.service` and `ohya-serve.service` only. | `internal/setup` |
| Sessions of the flight | Not in the replica, because the hub has not acknowledged them. Not searchable until the hub publishes them. | `internal/replica` |

## Gaps and work items

Order: G1, then G2. G3 and G4 need an ADR first.

### G1 — MCP falls back to the replica (P1)

`ohya mcp --remote` uses the same rule as the recall commands. When a
`sql` call fails with `hubsync.ErrTransport` or `hub_unreachable`, and
the device has a replica, the call reads the replica.

- Reuse the decision of `recallQueryWithFallback`. Move the rule to one
  function that both the commands and the MCP backend call. Do not copy
  it.
- The result carries `source: "replica"` and `replica_age_seconds`, as
  in `ohya mcp --replica`. Each fallback result says that the primary
  is unreachable, so the agent knows the data can be old.
- `annotate` still goes to the primary and fails with
  `annotate_unreachable`. No silent local write.
- Keep the replica reader open between calls, with the reopen rule of
  `replicaMCPBackend` (one `stat` per query).
- A device without a replica keeps the current error.
- Find the replica of the joined hub, not a fixed path. On `2dc49b5`,
  `resolveRecallTargetWithReplica` sets the replica directory of a
  `--remote` command to `~/.ohya/replica` and ignores `--state`
  (`cmd/ohya/recall.go`). A replica in another directory never serves
  the fallback. Check that the replica belongs to the same hub as the
  join state before it answers.

Tests:

- A remote MCP session whose dialer fails returns rows from a replica
  fixture with `source: "replica"`.
- The next call after the hub returns reads the hub again.
- No replica: the call reports `hub_unreachable`, as today.
- `annotate` offline fails and writes nothing to the replica.

Docs: `docs/reference.md` "Remote recall", and the MCP tool text where
it names the source of a result.

Result: the join state and the replica shared no hub identity. A device
with a replica now asks the hub for its ID once, after the first
successful remote query, and saves it as `hub-id.json` in the join state.
The fallback serves only a replica with the same hub ID. The replica is
the `replica` directory next to the join state. A device that has never
reached its hub since this change gets no fallback.

### G2 — Background replica sync (P1)

A device with a replica keeps it fresh without a manual command.

- `ohya setup` installs one more user service when
  `replica_config.json` exists. The service runs `ohya replica sync` in
  a loop with a fixed interval (default 5 min) and a back-off after a
  failure. A systemd timer or a launchd interval job also works. Choose
  the one that `internal/setup` can own, edit-check, and remove like the
  current units.
- The sync already takes `lockSync`, so a manual sync and the service
  cannot run at the same time.
- A failure offline is a normal state. Log it once for each state
  change, not each attempt.
- `ohya status` shows the age of the replica and the result of the last
  sync attempt.
- `ohya uninstall` removes the service and keeps `replica.db`.

Tests: setup owns, edits, and removes the unit like `ohya.service`. A
failed sync keeps the published `replica.db`. The status shows the last
error.

Result: `ohya-replica.service` runs `ohya replica sync --every 5m0s`.
The choice is a long-running loop, not a systemd timer, because
`internal/setup` already owns long-running units on systemd and launchd
with one template. Each sync writes `last_attempt.json`, which
`ohya status` reads. Setup installs the unit only when the replica is
enrolled, so enroll first and then run `ohya setup` again.

### G3 — Local overlay of unacknowledged sessions (P2, needs ADR)

While offline, the sessions of the flight exist only as transcript
files. A local overlay would index the records that the uploader read
and the hub has not acknowledged, and serve them next to the replica.

Open design points:

- Where the overlay lives, and that it never becomes a second writer of
  the hub (ADR 0025 "one active writer").
- Deduplication between the overlay and the replica after the hub
  publishes the records. The key is the source ID and the byte offset
  that the uploader already uses.
- The disk and CPU cost of a second parse on a laptop.

### G4 — Offline annotations (P3, needs ADR and TLA+)

Queue `annotate` operations on the device while the hub is unreachable,
and send them after the reconnect.

Open design points:

- The hub derives the writer from the authenticated device. A queued
  write must keep that rule.
- The order of a queued write against later writes by other devices.
- A revocation of the device during the flight. The hub must refuse the
  queue then. Model it in `tla/Auth.tla` before the code.

## Acceptance

1. With the hub stopped, an agent on a joined device with a replica
   gets rows from `sql` through `ohya mcp --remote`. Each row is marked
   as a replica result with its age.
2. With G2, the replica is at most 5 min plus one publish interval
   older than the hub just before the network goes away.
3. After the reconnect, the uploads of the flight reach the hub and the
   next background sync makes them searchable on the device.

## Non-goals

- Two writable hubs that stay in sync. ADR 0025 keeps one active writer
  for each hub.
