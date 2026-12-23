# 0025: Hosted hub contracts and two-repository boundary

Status: accepted, 2026-12-08. License note, 2026-12-23: `ohya` now uses the
PolyForm Noncommercial License 1.0.0. The text below names the MIT License of
the decision date. The boundary between the repositories does not change.

## Context

`plans/009-hosted-hub.md` defines a managed ohya hub service ("Ohya Cloud")
built on top of the single-binary `ohya` hub (`serve`, `hubsync`, `store`,
`registry`, `memory`). Self-hosted ohya remains MIT-licensed, local-first, and
free of cloud dependencies (`MANIFESTO.md`, `go.mod`). Operating a multi-tenant
paid service introduces billing webhooks, host placement, tenant sandboxing,
off-site encrypted backups, and fleet operations that do not belong in the
open-source binary.

Before writing implementation code across Milestones 1–6, we fix the identity,
fencing, acknowledgment, quota, reconciliation, and isolation contracts between
the open-source `ohya` core and the private `ohya-cloud` control plane.

## Decision

### 1. Two-repository split

- `ohya` (public, MIT) owns general-purpose hub and client primitives:
  - `ohya serve` flags (`--max-db-bytes`, `--read-only`, `--hub-id`,
    `--generation`, `--derp-region-file`),
  - wire protocol quota rejection (`CodeQuotaExceeded = 15`) and read-only
    refusal (`CodeReadOnly = 16`, gated by the capability `CapReadOnlyCode`),
  - paced backup (`store.BackupWithOptions`) and restore reconciliation
    (`store.ReconcilePurgedSource`, `registry.ReconcileRevocation`),
  - cloud client enrollment, seeded migration, verified export, and optional
    local read-only replica (`internal/cloudclient`, `internal/migrate`,
    `internal/replica`, `ohya cloud`, `ohya replica`).
- `ohya-cloud` (private) owns commercial control-plane state and operations:
  - account, subscription, entitlement, placement, generation, and provisioning
    job orchestration (`internal/controlplane`),
  - per-tenant process/directory isolation and systemd units (`internal/hostrunner`),
  - Polar checkout, tax-inclusive pricing, webhook verification, and grace/export
    lifecycle (`internal/billing`),
  - envelope-encrypted page-delta off-site backup, retention GC, and
    replacement-host restore (`internal/backup`, `internal/objstore`),
  - HTTP enrollment/migration/replica API (`internal/api`, `internal/migration`,
    `internal/replicaapi`), fleet load harness (`internal/bench`), and
    economics modeling (`internal/economics`).

The control plane never sits on transcript upload or MCP query traffic. Paired
devices dial their assigned hub directly over Tailcat (`ADR 0011`).

### 2. Distinct identities and monotonic generation

Keep four identities separate:

- `account_id`: billing and ownership principal in the control plane.
- `hub_id`: 32-lowercase-hex logical hub identifier.
- `generation`: monotonically increasing `uint64` persisted durably by the
  control plane before issuing any new host assignment or starting a restored or
  moved hub.
- `device_id`: 32-lowercase-hex per-device identity in `registry.db`.
- `host_id`: physical or virtual host assignment in the control plane.

Each hub has at most one active writer at the current `generation`.

### 3. Fencing before handoff or restore

A host assignment change alone does not fence a partitioned writer. Before
starting a hub on a replacement host (during host migration or disaster
recovery), the control plane must verify through infrastructure fencing that
the previous writer is stopped or isolated from storage and client traffic. If
fencing is uncertain, the hub remains `unavailable` until operator verification.
Once fenced, the control plane durably increments `generation` before starting
the replacement writer.

### 4. Acknowledgment scope and loss window

- An `ack` frame (`internal/hubsync`) means the batch committed durably in the
  primary hub's SQLite WAL (`synchronous = FULL`) on the active writer of the
  current `generation`.
- Off-site backup publication is asynchronous and tracked separately via
  `last_backup_at_ms` and `backup_lag_seconds`.
- After a host-loss restore to an earlier off-site recovery point, device
  uploaders detect cursor regression on `probes`/`batch` and replay retained
  source files automatically. Annotations created after the restore point and
  events from expired/deleted source files have no automatic replay path and
  define the published recovery point objective (RPO).
- `tla/HostedHub.tla` models the loss window. A restore from a backup that
  is behind the acknowledged cursor opens it, `ReplayLostRange` replays one
  acknowledged record per step while no write commits, and the replay closes
  the window. `NoAckBeyondDurableCommit` holds outside a window.
  `tla/README.md` states the assumptions: the devices keep the acknowledged
  range, and events from expired or deleted source files have no replay path
  in the model.

### 5. Quota and read-only enforcement

- When a hub's database bytes (`hub.db` + `-wal` + `-shm`) reach `--max-db-bytes`,
  new non-empty upload batches and annotation writes return `CodeQuotaExceeded`
  (`15`).
- The connection remains open, no rows commit, and device checkpoints do not
  advance. Reads (`query`), cursor probes (`probes`), and diagnostics remain
  available so the owner can search, export, or purge history.
- When `--read-only` is set (for example during billing grace expiry / export
  window or pre-cutover migration verification), all mutating frames
  (`registration`, `sourceWorkspace`, `batch` with records, `annotate`,
  `workspaces` with observations) fail deterministically with `CodeReadOnly`
  (`16`) for a device that offered the capability `CapReadOnlyCode`, and
  with `CodeRejected` for a device that did not, while read-only queries,
  cursor probes, and `probes` continue. The `invitation` frame is the one
  mutating frame outside that rule: a hub in `--read-only` mode installs no
  invitation handler (`cmd/ohya/serve.go`), so the hub answers it with
  `CodeNoRemote` ("remote invitations are disabled"), with or without the
  capability. The pairing handshake also writes in `--read-only` mode: the
  hub pairs a device that presents a valid invitation and records the device
  in its registry. That device then receives `CodeReadOnly` for each frame
  that writes, like every other device
  (`cmd/ohya/serve_readonly_test.go`).

### 6. Post-backup decision reconciliation

Device revocations and owner purge decisions recorded after the latest off-site
backup are persisted in `controlplane.decision_log` independently of the host.
Before a restored hub serves traffic on a replacement host, the restore workflow
replays every post-backup revocation (`registry.ReconcileRevocation`) and purge
(`store.ReconcilePurgedSource`) against the restored databases. A revoked device
never regains access, even if it was paired after the backup snapshot was taken,
and purged source data is deleted and tombstoned before serving. A self-hosted
hub has no decision log. Its restore procedure keeps the list of the
revocations off the host of the hub and replays it with
`ohya devices reconcile-revocation` before the hub serves
(`docs/release-operations.md`).

The purge replay removes a session as a unit, like `ohya purge`
([ADR 0013](0013-owner-scoped-session-purge.md)). `store.ReconcilePurgedSource`
runs in one write transaction: it plans each real session that the named
source holds, refuses with `ErrBatchRejected` when a source also holds an
unselected real session, evicts every other source that holds one of those
sessions, and then evicts the named source. Each evicted source gets a
tombstone. `ohya sources reconcile-purge` is the command that feeds the
record.

### 7. Tenant isolation

Each tenant hub runs as an isolated OS process with its own `hub.db`,
`registry.db`, and `tailcat-hub/` identity under owner-only (`0700`/`0600`)
directories, bounded memory/CPU/disk/connections, and per-frame registry
checks. A registry that cannot be read answers `CodeBusy` there, at the
handshake and before each frame, and never `CodeAuth`: a fault of the hub
must not make a device drop its pairing. Shared operational logs never
record transcript text, SQL statements, raw filesystem paths, join codes,
device credentials, encryption keys, or replica tokens.

## Amendment (2026-12-13): read-only mode has its own code

The endpoint answered every mutating frame of a read-only hub with
`CodeRejected`. The uploader treats that code as a deterministic conflict,
so each source that tried to register or to upload in a read-only window
stayed blocked until the process restarted. The source did not resume
after the hub accepted writes again.

The hub now answers `CodeReadOnly` (16) for a registration, a source
workspace, a batch with records, an annotate request, and workspace
observations. The connection stays open, no row commits, and no checkpoint
advances. The uploader treats the answer like the quota refusal: the source
pauses, tries again after the recheck interval of the quota (30 seconds by
default) and on each new connection, and never enters its blocked state.
`ohya annotate --remote` reports `annotate_rejected` with a hint and writes
no device-side usage record: it opens its remote session with no usage sink.
The device-side usage record of `ohya mcp --remote` and of the `annotate`
calls of `ohya mcp --replica` counts the call as `rejected`.

The hub sends the code only to a connection that offered the capability
`CapReadOnlyCode` (bit 5) in a `caps` frame. A device below this change
does not offer the capability and does not know the code. Without the
gate, it treats the answer as an incompatible hub: its upload loop ends,
and the start limit of its unit stops the unit in a read-only window. The
device that did not offer the capability gets `CodeRejected` with the same
message, so it keeps its old behavior: the source stays blocked until the
device restarts, and its unit does not restart in a loop. The hub and the
devices can be upgraded in any order. Upgrade the devices before the first
read-only window to get the resume without a restart.

## Amendment (2026-12-14): a reader of a replica follows a publish

`ohya mcp --replica` opened the replica one time. A publish replaces
`replica.db` by a rename, and the open connections of the reader kept the
earlier file. The server returned the rows of the earlier publish and
reported the age of the new state, until the process restarted. The
reader also opened the replica with the plain `sqlite3` driver, which
registers no `cjk_bigrams`, so the CJK recipe of `DB.md` failed on a
replica.

- Every reader of a replica, the one of `ohya mcp --replica` and the ones
  of the recall commands with `--replica`, opens `replica.db` with the
  reader driver of the store. The SQL functions of the store exist on a
  replica as on a hub. The replica keeps its own read-only DSN.
- `replica.StatDBFile` returns the device and the inode of the published
  database. Before each query, `ohya mcp --replica` compares them with
  the identity of the file it serves. A difference opens the new file
  and retires the reader of the old one. A retired reader closes when
  the last query that uses it ends, so the process does not keep the
  earlier file open, and a query that runs during a publish does not
  fail on a closed database.
- The check is one `stat` call per query. A query that sees no new file
  costs nothing else.
- A reader holds the file it serves open, and the file system cannot
  give the inode of an open file to a later publish. The device and the
  inode therefore tell the published file from the file a reader serves.
  A reader that lost its connection opens the path again and reads the
  published file in any case.
- The server reads the state file before it picks the file. A publish
  that lands between the two reads gives new rows with the age of the
  earlier state. The age is never fresher than the rows.

`ohya sql --replica`, `ohya search --replica`, `ohya show --replica`, and
`ohya sessions --replica` run once and open the replica for that run, so
they need no check.

## Consequences

- `hub.db` requires zero SQLite schema migrations for Ohya Cloud.
- `tla/HostedHub.tla` formally verifies single active writer, stale-generation
  fencing, cross-tenant isolation, acknowledgment durability, and post-backup
  decision reconciliation under crashes, partitions, and host-loss restores.
  The properties are `AtMostOneAuthorizedWriter`, `HandoffAdvancesGeneration`,
  `NoCrossTenantAccess`, `NoAckBeyondDurableCommit`, and
  `RestorePreservesDecisions`, in that order. `tla/README.md` states the
  assumptions that bound each one.
- Existing self-hosted installations continue to operate unchanged without any
  account service or cloud connectivity.
