# TLA+ protocol models

`Sync.tla` specifies the sync
cursor and acknowledgment protocol from the "Sync contract" in
[ARCHITECTURE.md](../ARCHITECTURE.md); `Auth.tla` specifies the
authorization, pairing, and revocation rules from its "Authorization and
SQL" and "Agent annotations" sections. Both carry the owner purge
lifecycle of [ADR 0013](../docs/adr/0013-owner-scoped-session-purge.md):
the tombstoned source, its refusal, and re-admission. `Auth.tla` also
carries the source workspace of a device
([ADR 0018](../docs/adr/0018-device-observed-source-workspace.md)).
TLC checks the models against the properties recorded here. The sync
endpoint (T017, `internal/hubsync`), the uploader (T019), and pairing
with revocation (T018, `internal/registry`) must implement these state
machines; change the specifications first when a contract changes.
`TransportOwner.tla`, which checked shared device transport ownership
(ADR 0006), was removed with the shared node it modeled when
[ADR 0011](../docs/adr/0011-tailcat-address-transport.md) replaced the
transport.

## Run

```sh
make tla
```

You can also run `./tla/run-tlc.sh` directly; it changes to its own
directory first. `make tla` first runs `scripts/test_run_tlc.py`, which
needs `python3` and checks the runner with a stand-in for TLC. The runner
needs Java 11 or later and nothing else: the
TLA+ tools jar (1.8.0) is vendored at `tla/vendor/`, every run verifies its
SHA-256 against the pin in the script, and no download happens — a fresh
checkout cannot break when upstream rebuilds a release tag
([ADR 0007](../docs/adr/0007-vendored-tlc-jar.md)). TLC output ends with
`Model checking completed. No error has been found.` per model.

Each model runs with `-metadir states/<configuration>`. TLC makes a
dated directory under `tla/states/<configuration>/` for the index files
of the run, and removes it when the check ends without an error; the
runner then removes the empty directory. A run that stops on an error,
an interrupt, or a kill leaves the dated directory there; a violation
also writes the files `<module>_TTrace_*.tla` and `.bin` under `tla/`.
Before each model, the runner removes every entry under
`tla/states/<configuration>/` and nothing else: a directory of another
name, a loose file, and a link at the top of `tla/states/` stay. When
`tla/states/<configuration>` is a link, the runner removes the content
behind the link and keeps the link. Run one `run-tlc.sh` at a time in
one checkout: the run of a configuration removes the files that a run
of the same configuration writes. The runner passes no `-cleanup`: with
it, TLC 1.8.0 removes the whole `states` directory of `tla/` before
each model, whatever `-metadir` says, and the content behind each link
in it. The directories at the top of `tla/states/` that the runner
wrote before 2026-12-14 (`states/<date>/`) belong to no configuration;
remove them by hand.

To upgrade TLC, download the new release jar out of band, place it at
`tla/vendor/tla2tools-<version>.jar`, update `TLA_VERSION` and `TLA_SHA256`
in `tla/run-tlc.sh`, delete the superseded jar, and commit jar and pin
together.

## Source registration

`Registration.tla` models one source that needs registration. A temporary
storage failure or a read-only hub
([ADR 0025](../docs/adr/0025-hosted-hub-contracts.md), section 5) leaves
it eligible for another registration attempt: the hub answers
`CodeReadOnly`, and the uploader pauses the source instead of blocking
it. The model assumes that the device offered the capability
`CapReadOnlyCode` in its `caps` frame: the hub sends `CodeReadOnly` only
to a connection that offered it. A device below that capability gets
`CodeRejected`, and its source stays blocked until the device restarts.
The model has no device version and does not cover that case. An
unsupported parser holds the source until the device reconnects.
A device can probe only after the hub acknowledges registration.
`ReadOnlyRefusesRegistration` states that a read-only hub acknowledges
no registration. `ReadOnlyIsTemporary` states that a connected source
with a ready store and a supported parser becomes ready after a
read-only window, with no reconnect. The liveness properties assume the
store recovers, the hub accepts writes again, the hub supports the parser
after an upgrade, and the device reconnects to a stable hub. Ownership
conflicts, purges, and cursor reconciliation stay in the sync and
authorization models.

One mutation, run on 2026-12-13 against `Registration.cfg` when the
read-only window was added, was caught by `ReadOnlyRefusesRegistration`
and, in a second run without that invariant, by
`ReadOnlyIsTemporary`: a read-only refusal holds the source like an
unsupported parser, which is the contract that `CodeReadOnly` replaces.

## Remote invitations

`Invitations.tla` models two paired devices and two request nonces. The
hub grants and withdraws invite permission. Full revocation removes the
permission and prevents a later grant. An issuance and its authorization
check are one atomic transition. A replay uses the same device and nonce and preserves the original
invitation and expiry.

TLC checks that every new invitation and status disclosure requires an active
grant. It also checks that only the issuer can read that a device joined and
that each invitation has one state. Consumption and expiration are separate
transitions. The model assumes durable registry commits, distinct
authenticated device identities, and no secret collisions. Go tests cover
encoding, dropped replies, persistence, real pairing, and compatibility.

# Sync protocol model

`Sync.tla` is the executable TLA+ specification of the sync cursor and
acknowledgment protocol from the "Sync contract" in
[ARCHITECTURE.md](../ARCHITECTURE.md). The sync endpoint (T017) and the
uploader (T019) must implement this state machine; change this
specification first when the contract changes.

## What the model covers

The model abstracts one source to record indices: byte offsets and
record-boundary validation are implementation detail (Go tests cover
them), while the cursor/acknowledgment state machine is the protocol
under check. Frame encoding is likewise outside the model: a plain or
zstd-compressed batch frame (ADR 0014) is the same `SendBatch` action, and
the capability negotiation that selects the encoding happens before any
batch exists and degrades to plain frames, changing no batch/ack state.
Extend the model only if a capability changes the state machine itself.

| Domain concept | Model element |
|---|---|
| Source file (append-only) | `fileLen[s]`, grown by `AppendRecord` |
| Batch of contiguous records | `inflight[s] = <<start, end>>`, bounded by `MaxBatch` |
| Hub committed cursor (`sources.cursor_bytes`) | `hubCursor[s]` |
| Hub event storage | `stored[s]` (record indices) |
| Aggregate event count (inserts only) | `eventCount[s]` |
| Device's acknowledged cursor in memory | `memAck[s]` |
| Device's durable checkpoint (saved state file) | `ackCursor[s]` |
| Acknowledgment on the wire | `wireAck[s]` (highest value only; acks are monotone) |
| Purge tombstone (ADR 0013) | `purged[s]`, with the eviction mark `purgeMark[s]` and the owner action counters `purgeCount[s]`, `reallowCount[s]` |

| Constant | Meaning |
|---|---|
| `MaxLen` | Model bound: the most records one source file may reach |
| `MaxBatch` | The most records in one batch; batches may split a file |
| `Sources` | The set of sources; each source is one watched file |
| `ReliableNet` | `FALSE` enables message loss and crashes |
| `MaxPurges` | The most owner purges one source may receive; `0` disables the purge actions entirely |

`NoBatch` (the empty tuple) and `NoAck` (`MaxLen + 1`, above every real
cursor) mark an empty channel. They keep each channel single-typed,
because TLC rejects equality across types and TLA+ has no negative
numbers. `AckMax` keeps the newer of two acknowledgments; `NoAck` never
wins over a real one.

Each source models one device's uploader; several sources in one model
synchronize concurrently on separate connections. A real device crash
resets every one of its connections at once; the model allows each
source's connection to reset independently, which explores a superset of
those grouped behaviors.

Actions and the failure scenarios they cover:

| Action | Scenario |
|---|---|
| `AppendRecord` | The agent appends records; appends interleave with sync arbitrarily |
| `SendBatch` | Batch upload from the durable checkpoint; one in-flight batch per source |
| `HubCommit` | One durable transaction: insert new records, count them once, advance the hub cursor, emit the ack; a repeated batch is a no-op that returns the existing cursor; refused (no transition) while the source is tombstoned |
| `DeliverAck` | The device moves its in-memory cursor to the acknowledged cursor; a stale ack that arrives late changes nothing |
| `FlushCheckpoint` | The device saves its in-memory cursor as the durable checkpoint; it never saves while an acknowledgment is on the wire, and it may wait any number of steps (coalesced saves) |
| `PurgeSource` | The owner purges a source (ADR 0013): storage empties, the eviction mark freezes at the committed cursor, the tombstone is set; the cursor itself never moves |
| `ReallowSource` | The owner re-admits a purged source: the tombstone clears, storage stays empty, sync resumes from the frozen cursor |
| `DropBatch` | Batch lost in transit, or connection timeout and reset; the device retries from its checkpoint |
| `DropAck` | Lost acknowledgment; the device retries, the hub replays the overlap |
| `CrashClient` | Device crash: the durable checkpoint survives, the in-memory cursor rolls back to it, and in-flight messages for its source vanish — the window between hub commit and local persistence |
| `CrashHub` | Hub crash: committed state survives, all connections reset, no cursor rolls back |

`HubCommit` requires `lo =< hubCursor[s]`. This guard restates the
contract rule "reject gaps ahead of the stored cursor". Batches start at
`memAck`, which never passes `hubCursor`, so the guard always holds in
the model. The hub checks it anyway.

`PurgeSource` and `ReallowSource` model the owner actions of ADR 0013.
Records below the eviction mark are the purged content: `HubCommit` never
stores them again, because it only stores records at or beyond the
committed cursor and purge never lowers that cursor. The bound `MaxPurges`
keeps the counters and the state space finite. The liveness configuration
allows one purge per source. The purged state is
per-source, so with two sources every interleaving of a refused source and
a healthy one is explored: the refusal cannot wedge unrelated sources.

## Safety invariants

Every configuration checks all of these.

- `AckLeCommit` — no acknowledged cursor passes the hub's committed
  cursor. Cursor advancement never precedes durable storage. Holds for
  purged sources too, because purge never lowers the hub cursor.
- `CheckpointLeAck` — the durable checkpoint never passes the in-memory
  cursor. The device saves only acknowledged cursors, never the end of a
  batch it sent, so a crash rolls the cursor back, never forward.
- `AckedRecordsStored` — every record below an acknowledged cursor is
  durably stored at the hub, or lies below a purge mark: the owner's purge
  is the only way an acknowledged record stops being stored. Events are
  not lost after acknowledged commits by any other path.
- `StoredPrefixContiguous` — the hub stores exactly the contiguous range
  from the purge mark to the committed cursor (the mark is 0 for a source
  that was never purged, so this is the original prefix property).
  Records of one source become visible in file order, whatever the
  interleaving across sources. No phantom record sits beyond the cursor,
  and none sits below a purge mark.
- `NoResurrection` — no record below a purge mark is ever stored again.
  Named separately from `StoredPrefixContiguous` (which implies it) because
  it is the property the tombstone exists for.
- `PurgedSourceStoresNothing` — a tombstoned source stores nothing; only
  `ReallowSource` reopens the write path.
- `TombstoneConsistent` — the tombstone is set exactly when the purge
  count exceeds the reallow count, so it flips only through the paired
  owner actions: an acknowledged-then-purged source stays purged until the
  owner re-admits it.
- `EventsCountedOnce` — aggregates count each stored record exactly once.
  Retries and reconnections create no duplicate events.
- `HubWithinFile` — the hub never commits records the file does not hold.
- `InflightFromAck` — a batch in flight never starts ahead of the
  acknowledged cursor. The device never infers success from having sent a batch.
  A batch may start at an older checkpoint than the current one, because
  an earlier ack can arrive while the next batch is already on the wire.
- `WireAckLeCommit` — an acknowledgment on the wire never passes the
  committed cursor.

Three action properties hold as well: `HubCursorNeverRegresses` (no cursor
regression — not even a purge moves the hub cursor),
`PurgeMarkNeverRegresses` (the eviction mark only grows, so re-purging
after a reallow can only widen the purged range, never shrink it), and
`CheckpointNeverRegresses` (a crash rolls back only the in-memory cursor,
never the saved checkpoint).

## Liveness property

`EventualSync` applies while a source is admitted. Each pending record
eventually reaches the hub or the owner purges the source. If the owner
re-admits it, pending records at or above the purge mark are subject to
the same condition again. Each stored record is eventually acknowledged.
TLC checks this under weak fairness per source for `SendBatch`,
`HubCommit`, `DeliverAck`, and `FlushCheckpoint`; the last one states that
a deferred save happens eventually, which the checkpoint interval and the
save on shutdown provide. The owner can leave a source purged.

## Assumptions

- **Retained source files.** A source file is append-only and never loses
  bytes. Replacement and truncation create a new source incarnation
  (watcher logic, T005/T028), not a protocol transition.
- **Intact hub storage.** A hub commit is atomic and durable (WAL,
  `synchronous = FULL`). Committed cursors and events never roll back.
  Backup restoration that regresses the hub cursor is a recovery problem
  outside this model; the uploader (T019, `internal/uploader`) detects it
  by probing every source on each new connection, then replays the retained
  file or reports the unrecoverable gap.
- **Durable local checkpoints.** The device persists its checkpoint
  atomically (`internal/durablefile`), and `FlushCheckpoint` models each
  save. The implementation saves pending acknowledgments when the
  checkpoint interval has passed (`internal/watch.Watcher.FlushDue`, at
  the end of an upload or ingest pass) and on shutdown
  (`Watcher.Flush`), so a crash can lose the acknowledgments of one
  interval: `CrashClient` rolls `memAck` back to `ackCursor`. The device
  then re-sends from the older cursor, and the hub's replay is
  idempotent. The model does not include the probe on a new connection,
  which moves the device cursor forward to the hub cursor before any
  batch; that step only shortens the replay. Registrations and rewinds
  are saved at once; the model has no action for them.
- **Immutable record content.** A record's bytes never change, so an
  overlapping retry always matches stored content. The hub's
  conflicting-content rejection (`internal/store` validation) guards the
  cases this assumption excludes.
- **Eventual reconnection (liveness only).** Loss and crashes stop, and
  the device retries. The liveness model states this by disabling loss
  and crash actions (`ReliableNet = TRUE`); the safety models enable them.
- **Registered sources.** Every source exists at the hub before its first
  batch. The registration step is T017: the 'R' frame of `internal/hubsync`
  performs it, bound to the authenticated device, and its tests cover it.
  The uploader may probe the hub cursor of a source before the registration;
  the hub answers such a probe with `CodeUnknownSource`, and no batch comes
  before the registration. The keepalive of an idle connection is a `caps`
  exchange, not a sync action: it changes no checkpoint, batch, or
  acknowledgment.
- **Fixed ownership.** Each source's device is fixed. Authentication,
  spoofing, revocation, and ownership binding are the authorization model
  (`Auth.tla`, below), not this one.
- **Purge and reallow are owner actions** (ADR 0013), assumed correct and
  not subject to protocol fairness; `MaxPurges` bounds their counts so the
  state space stays finite. The model assumes the client retries once
  the source is admitted. Go integration tests cover how a running client
  discovers re-admission through polling and reconnection. The device-side
  below-cursor replay they must survive cannot arise through the uploader
  (every new connection probes the hub cursor first and reconciles), so
  its deterministic rejection is pinned by write-path tests in
  `internal/store`, and the resumed-sync behavior by the uploader e2e.

## Models

| Configuration | Bounds | What it exercises | Measured state count and duration |
|---|---|---|---|
| `SyncConcurrent.cfg` | 2 sources, `MaxLen` 5, `MaxBatch` 2, 1 purge per source, loss and crashes | Cross-device interleaving under every failure action, including purge and reallow against a still-syncing neighbor | 11,628,100 states, 79 s (2026-12-02, Apple silicon, all cores) |
| `SyncFailures.cfg` | 1 source, `MaxLen` 12, `MaxBatch` 3, 1 purge, loss and crashes | Long retry chains, many partial batches, every loss/crash window, purge between commit and acknowledgment | 102,154 states, 1 s (2026-12-02) |
| `SyncLiveness.cfg` | 2 sources, `MaxLen` 4, `MaxBatch` 2, 1 purge per source, reliable network | `EventualSync` under fairness through purge and reallow, plus all invariants | 1,069,156 states, 11 min 24 s (2026-12-02; 163,216 states and 68 s before the in-memory cursor) |

All runs use `-deadlock`: the drained system legitimately reaches a
quiescent fixed point where no action changes state, and that is not an
error. The `Quiescent` operator describes that fixed point for readers of
traces; no configuration checks it.

## Non-vacuousness

The invariants are not true by accident of formulation. Three one-line
mutations, run against `SyncFailures.cfg` during review of this model,
each produced a TLC violation:

- Device acknowledges optimistically at send time: `AckLeCommit` violated.
- Hub counts every record in a batch instead of only fresh ones:
  `EventsCountedOnce` violated.
- Hub advances the cursor while skipping one record insert:
  `StoredPrefixContiguous` violated.

Three further mutations, run 2026-11-19 against `SyncConcurrent.cfg` when
the purge actions were added (ADR 0013), were each caught:

- `HubCommit` drops the tombstone guard (a purged source keeps committing):
  `PurgedSourceStoresNothing` violated.
- `PurgeSource` sets the eviction mark one below the committed cursor (a
  purge that leaves the newest record resurrectable):
  `StoredPrefixContiguous` violated, because the still-stored records no
  longer match the range above the mark.
- `PurgeSource` resets `hubCursor` to 0 instead of freezing it: the
  in-flight acknowledgment passes the reset cursor, so `WireAckLeCommit`
  reports the violation first and `HubCursorNeverRegresses` holds the same
  step — the modeled equivalent of restoring a reallowed source at cursor
  0, which would invite a full replay.

One mutation, run 2026-12-02 against `SyncFailures.cfg` when the
in-memory cursor and `FlushCheckpoint` were added, was caught:

- `FlushCheckpoint` saves the end of the batch in flight instead of the
  acknowledged cursor (a save of the sent cursor): `CheckpointLeAck`
  violated. Without that invariant, `AckLeCommit` reports it after a
  crash, because the restarted device then skips records the hub never
  committed.

## Not proved here

- Byte-boundary arithmetic and JSONL framing: the model uses record
  indices. The Go write path tests boundaries, contiguity, and overlap
  validation (`internal/store`); the endpoint tests repeat them over the
  wire (`internal/hubsync`, T017).
- Content of a conflicting retry: excluded by the immutable-content
  assumption above.
- Transport behavior (Tailcat framing, reconnect mechanics): behind the
  `internal/transport/address` boundary; the model is
  transport-independent.
- Authorization, pairing, and revocation: `Auth.tla`, below.
- Hub cursor regression after backup restoration: detected and replayed
  by the uploader, tested in Go (`internal/uploader`, T019).
- The pause of a batch upload during a read-only window of the hub: the
  uploader treats `CodeReadOnly` like the quota refusal, and Go tests
  pin it (`internal/uploader`). `Registration.tla` covers the refusal of
  the registration.
- Finite bounds only: TLC checks the models listed above, not all sizes.

## Implementation check

`TestSyncMatchesModel` in `internal/uploader/model_test.go` drives the
real uploader and the real hub endpoint through random sequences of the
actions of `Sync.tla` (24 seeds of 30 steps, about 5 s in `make check`).
Each step checks the invariants on durable state: the checkpoint that a
new watcher reads, and the `sources` and `events` rows of the hub.

| `Sync.tla` | Go action |
|---|---|
| `AppendRecord` | Append a complete line or half a line to one of two sources |
| `SendBatch`, `HubCommit`, `DeliverAck`, `FlushCheckpoint` | `Sync` without a fault |
| `DropAck` | `Sync` with `loseAck`: the hub commits, the acknowledgment is lost |
| `DropBatch` | `Sync` with `dropBatch`: the connection closes as a data batch starts |
| `CrashClient` | A new uploader on the same state directory |
| `CrashHub` | Stop the endpoint, close the store, open and serve it again |
| `PurgeSource` | `store.ApplyPurge` of the session of a source, at most twice for each source |
| `ReallowSource` | `store.ReallowSource` of its tombstone |

A dial failure (`closedHub`) adds an unreachable hub. The test checks
`AckLeCommit` (as checkpoint at most hub cursor), `HubWithinFile` (on a
record boundary), `StoredPrefixContiguous` from the purge mark,
`NoResurrection`, `PurgedSourceStoresNothing`, `TombstoneConsistent`,
`EventsCountedOnce` (also against `sessions.event_count`), both
never-regress properties, and `EventualSync` after each purged source is
reallowed and a final sync runs. The uploaders of the test recheck a
purged source on each pass (`PurgeRecheckInterval` of 1 ns); that stands
for the fairness of the model. The first sync after `CrashHub` may
report `ErrDisconnected` once: the pooled connection can pass its
liveness check before the close of the stopped hub arrives, which is the
contract of the uploader (it resends after it reconnects). Any other
sync without a fault must succeed. A failure prints the invariant, the
action trace, and the uploader log; rerun one seed with
`go test -tags sqlite_fts5 -run 'TestSyncMatchesModel/seed=7$' ./internal/uploader`.
The test also fails when a change stops any action from running.

The uploader is stricter than the model: it probes the hub cursor
before it sends, so no batch overlaps the hub cursor in this test. The
replay path of the hub is covered by `TestIngestReplayAndOverlap`
(`internal/store`) and `TestReplayAndOverlap` (`internal/hubsync`).

Mutations that the test catches: an acknowledgment before the hub
commits, a reconcile that acknowledges the file end, a reallow that
restores cursor 0, and an uploader that never rechecks a purged source.

# Authorization model

`Auth.tla` is the executable TLA+ specification of the authorization
rules in the "Authorization and SQL" and "Agent annotations" sections of
[ARCHITECTURE.md](../ARCHITECTURE.md): the hub-owned device credential
registry, one-time expiring pairing invitations, per-request revocation
checks, source ownership, annotation writer ownership, and the source
workspace of a device
([ADR 0018](../docs/adr/0018-device-observed-source-workspace.md)). Pairing,
credentials, and revocation (T018) implement this state machine in
`internal/registry` (the registry store and its endpoint authenticator)
with `internal/hubsync` carrying the per-request `Authorize` gate and the
revocation teardown; change this specification first when a rule changes.
`Sync.tla` assumes
fixed source ownership — this model is that assumption, checked.

## What the model covers

| Domain concept | Model element |
|---|---|
| Pairing invitation (one-time, expiring) | `invState[i]`: unissued → open → used or expired |
| Device that consumed an invitation | `invUsedBy[i]` |
| Device credential registry | `registry[d]`: absent → active → revoked |
| Credential provenance of a device | `pairedVia[d]`, set once at admission |
| Revocation history | `revokedEver`, the set of ever-revoked devices |
| Session (connection) | `sesDevice[c]`, permanent binding, and `sesLive[c]` |
| Source registration lifecycle (ADR 0013) | `srcReg[s]`: registered ↔ purged through the owner actions, with counters `srcPurges[s]`, `srcReallows[s]` |
| Source ownership | `srcOwner[s]`, with history `srcEverOwned[s]` |
| Annotation slot (event, namespace, key) | constant `Annotations`; the writer completes the identity |
| Annotation rows and their writers | `annRows[a]`, `annRowSes[a][d]` |
| Workspace observation (ADR 0009) | `wsObs[d][w]`, stored until a purge forgets it, and its writer session `wsWriter[d][w]` |
| Source workspace (ADR 0018) | `srcWs[s]`, written once, and its writer session `srcWsWriter[s]` |

| Constant | Meaning |
|---|---|
| `Devices` | Device identity strings, for example `{"d1", "d2"}` |
| `Invitations` | Invitation identity strings |
| `Sessions` | Session (connection) slot strings |
| `Sources` | Source identity strings |
| `Annotations` | Annotation slots: the `(event_id, namespace, key)` part of the annotation identity. The `writer_id` part is state (the row owner), not a constant |
| `Workspaces` | Workspace paths, observed by a device or reported for a source. The device part of the `(device_id, path)` identity is state, not a constant |
| `Repos` | Observed values, including the "no repository" value |
| `MaxPurges` | The most owner purges one source may receive; bounds the counters so the state space stays finite |

`None` is one sentinel string for "no device", "no invitation", and "no
session". The domains are disjoint, and no predicate compares sentinels
across domains, so one sentinel keeps the value sets small.

A session slot is single-use. It binds to its device when the session
opens and stays bound after the session closes, because annotation
history refers to it. Only a fresh slot can serve the device again.

`revokedEver`, `srcEverOwned`, and `annRowSes` are history variables.
They record what happened and never forget it, so "revocation is final",
"at most one registrar", and "the writer comes from the session" are
checkable as state invariants. Without them, a rebinding or a reversal
would leave no trace in the state. The credential secret is not modeled
state; it is an assumption below.

Actions and the scenarios they cover:

| Action | Scenario |
|---|---|
| `IssueInvitation` | The operator issues an invitation |
| `ExpireInvitation` | An invitation dies before consumption; unfair, so consumption must race it and can lose |
| `ConsumeInvitation` | One atomic hub transaction consumes the invitation and admits the device; only a stranger ("absent") device may consume |
| `RevokeDevice` | Registry flips to revoked and every live session of the device closes with its in-flight requests cancelled, in one step |
| `OpenSession` | Only an active device establishes a session; the slot binds to it permanently |
| `CloseSession` | A session ends; the device binding survives |
| `Upload` | The first accepted upload binds the source to the session's device; the same device's retries are accepted; any other device — stranger, paired, or the revoked former owner — is rejected; refused while the source is tombstoned (ADR 0013) |
| `PurgeSource` / `ReallowSource` | The owner's purge and re-admission of a source (ADR 0013): the registration flips registered ↔ purged, and the purge may forget any observation of the owner device with its writer. Ownership, the source workspace, the registry, and sessions are untouched |
| `Annotate` / `DeleteAnnotation` | Upsert or delete of the session device's own row on a slot; the request carries no writer, so another device's row is not addressable. Deleting an absent row succeeds and removes nothing |
| `Observe` | A workspace observation for the session device's own workspace. The first one is stored; a repeat, with the same or another value, changes nothing while the observation is stored. After a purge forgot it, the next observation is stored again |
| `SetSourceWorkspace` | A session reports the workspace of a registered source of its own device (ADR 0018). The first report is stored with the session as its writer; a repeat, with the same or another path, changes nothing; refused while the source is tombstoned |

A rejected request is the absence of a transition: the authorization
guard fails and no state changes.

## Safety invariants

Every configuration checks all of these.

- `SessionLiveHasDevice` — a live session always belongs to a bound
  session slot.
- `InvitationSingleUse` — at most one device ever paired through one
  invitation. An invitation cannot be consumed twice.
- `PairingConsistent` / `InvitationUsedByPairer` — the registry admits
  devices only through invitation consumption, and what the pairing
  record claims is true: the invitation is used, by exactly this device.
  A pairing through an expired or still-open invitation breaks this.
- `NoLiveSessionForRevoked` — no live session belongs to a device that is
  not active. A revoked device cannot establish a new authorized session.
- `RevocationIrreversible` — a device revoked at any time is revoked now.
- `OwnershipImmobile` / `OwnerIsRegistrar` — a source is bound by at most
  one device ever, and the live owner is exactly that registrar. Source
  ownership cannot move between devices, and a purge or reallow moves it
  nothing: the tombstone keeps a purged source's ID bound exactly as the
  row did.
- `TombstoneMatchesOwnerActions` — the registration is purged exactly when
  the purge count exceeds the reallow count, so the tombstone flips only
  through the paired owner actions. Together with the `Upload` guard this
  is the checked half of "revocation still wins over re-admission": after
  `RevokeDevice`, no reallow can make the revoked owner's uploads pass, and
  before a reallow no device's uploads pass.
- `AnnotationWriterFromSession` / `AnnotationRowTouched` — every recorded
  annotation write or delete went through a session bound to the row's
  writer. The writer comes from the session, never from the request.
- `ObservationWriterFromSession` / `ObservationHasWriter` — every stored
  workspace observation was written through a session of the device that
  owns the workspace.
- `SourceWorkspaceWriterFromSession` / `SourceWorkspaceHasWriter` — every
  stored source workspace was written through a session of the device that
  owns the source.

The action properties `ObservationWriteOnce` and `SourceWorkspaceWriteOnce`
check that a stored observation keeps its value and its writer until a
purge forgets it, and that a stored source workspace and its writer never
change. `ObservationForgottenByPurgeOnly` checks that an observation
disappears only in a step that purges a source of its device.

## Design decisions fixed by the model

- **Revocation is final for the device identity.** Re-pairing a revoked
  device with a fresh invitation would establish a new authorized
  session, which the safety property forbids — so consumption requires
  registry state "absent", which revocation never returns to. Re-admitting
  a user means enrolling a new device identity, not re-inviting the old
  one.
- **Orphaned sources stay locked.** Revocation does not unbind a device's
  sources, and no other device may take them over. This is the
  conservative reading of the sync contract's "reject … change source
  ownership".
- **Revocation closes sessions atomically in the model.** The per-request
  registry check in `Authorized` is redundant in-model (the atomic close
  already ends the sessions) but stays in the specification, because a
  real hub cannot tear a connection down atomically with a request
  already in flight — the check is the rule every request applies, and
  the single hub writer serializes it against revocation.

## Assumptions

- **Unguessable, protected credentials.** Authentication yields the true
  device identity; spoofing and credential theft are excluded.
  Cryptography is explicitly out of scope (ARCHITECTURE.md).
- **Correct transport identity.** The mapping from the transport-level
  peer identity (Tailcat pre-shared / node-key authentication) to the
  registry device is correct.
- **One serialization point.** Every request and every revocation commits
  through the single hub writer, so each atomic model action is one
  implementation transaction.
- **Requests ride live connections.** A closed connection cannot carry a
  request; the transport guarantees it, so the model does not re-check
  `sesLive` outside `Authorized`.
- **Already returned data cannot be revoked.** An acknowledged limit, not
  a property. Revocation also does not erase history: revoked devices'
  annotation rows stay written.
- **A purge may forget any observation of the owner device.** The hub
  deletes the workspace row of a purged session when no session of that
  workspace stays (`internal/store/purge.go`, ADR 0013). The model ties no
  workspace to a source, so `PurgeSource` may forget any subset of the
  observations of the owner device: a superset of the behavior of the hub.
  An observation never changes while its row exists (ADR 0009).
- **Expiry is a nondeterministic action, not a clock.** The protocol
  property is that consumption must race expiry and can lose; the TTL
  length is configuration, not protocol.
- **Annotation value semantics are out of model.** Atomic batches,
  identical-retry no-ops, limits, and foreign keys are Go tests
  (`internal/store`, T009). This model covers only ownership and
  authorization.
- **A source workspace follows its registration.** `Upload` folds the
  registration of a source into its first accepted batch, so in the model
  `SetSourceWorkspace` is enabled only after an `Upload` by the owner
  device. On the wire, the device sends the `sourceWorkspace` frame after
  the hub acknowledged the registration frame; the uploader tests pin that
  order (`internal/uploader`). The hub checks the path, and sets the
  working directory of the sessions that have none, in Go tests
  (`internal/store`, `internal/hubsync`).
- **Reads, remote diagnostics, and batched source probes.** `ReadDiagnostics(c)`
  and `ProbeSources(c)` model the bounded remote-status and batched source-cursor
  probe requests on an authenticated session: each requires the exact same
  `Authorized(c)` guard (live session + active registry state, so revocation
  blocks it) and leaves every authorization, ownership, annotation, and
  workspace variable unchanged (`UNCHANGED vars`), proving these reads cannot
  mutate committed state or bypass revocation. SQL queries share the same
  read-only `Authorized(c)` guard.
- **The device symmetry of `AuthWide.cfg` is sound.** `Init` gives every
  device the same registry state, provenance, and observations. Every
  action uses a device only as the session device `sesDevice[c]` or as
  its own argument, and every property quantifies over all devices. So
  each action and each property is the same under every permutation of
  `Devices`. This is an argument by reading. The tool check is that each
  mutation of the non-vacuousness section that `Auth.cfg` catches is
  caught under the symmetry too.

## Models

| Configuration | Bounds | What it exercises | Size (checked 2026-12-14) |
|---|---|---|---|
| `Auth.cfg` | 2 devices, 2 invitations, 3 sessions, 2 sources, 1 workspace, 2 values, 1 purge per source | Full interleaving: pairing races, revocation under live sessions, cross-writer annotations on one slot, competing observations of one workspace, a purge that forgets an observation and a second observation after it, a source workspace racing purge and revocation, purge and reallow racing uploads | 235,018,969 states generated, 18,286,389 distinct, 6 min 42 s |
| `AuthWide.cfg` | 3 devices, 2 invitations, 3 sessions, 2 sources, 1 workspace, 2 values, 1 purge per source, symmetry over the devices | Pairing scarcity: one device stays a stranger whatever happens; one device owning both sources while another owns none | 117,829,309 states generated, 9,143,235 distinct, 5 min 12 s |

Both times are from a Linux host with 8 cores and the JVM heap capped
at 1.5 GiB. The action `SetSourceWorkspace` raised both state counts by a
factor of 3.9. The purge that forgets an observation adds 9,996,480
generated states to `Auth.cfg` and no distinct state: a state with a
forgotten observation is one that the model reached before the
observation was stored.

`AuthWide.cfg` checks the model under a symmetry over the devices
(`Symmetry == Permutations(Devices)`). TLC accepts a symmetry only over
model values, so the configuration declares `d1`, `d2`, and `d3` as model
values. Without the symmetry, the model has 51,982,533 states and took
59 minutes on the CI image (`notes-archive-2026-12-16.md`, 2026-11-29). `Auth.cfg` uses no
symmetry: it is the complete check of the same specification, and it
rests on no argument about the symmetry.

In `Auth.cfg`, three session slots let both devices hold live sessions
and still close a session and open a new one on a fresh slot. In
`AuthWide.cfg`, a race between consumption and expiry can leave
invitations dead before any device wins them.

Both run with `-deadlock`: the drained system (every invitation dead,
every paired device revoked, no live session) is a legitimate fixed
point. The `Quiescent` operator describes it for readers of traces; no
configuration checks it.

## Non-vacuousness

Six one-line mutations, run against `Auth.cfg` during review of this
model, each produced a TLC violation (TLC reports the first violated
invariant):

- Consume a used or expired invitation: `InvitationUsedByPairer` violated.
- Upload rebinds another device's source: `OwnershipImmobile` violated.
- Revoke without closing the device's sessions:
  `NoLiveSessionForRevoked` violated.
- The hub writes the row the request names instead of the session's
  device (spoofed `writer_id`): `AnnotationWriterFromSession` violated.
- A revoked device consumes a fresh invitation:
  `RevocationIrreversible` violated.
- A session opens without the registry check:
  `NoLiveSessionForRevoked` violated.

Two mutations of `Observe`, run on 2026-11-16, were also caught:

- The hub overwrites a stored observation: `ObservationWriteOnce`
  violated.
- The hub writes the observation for any device instead of the session's
  device: `ObservationWriterFromSession` violated.

One further mutation survived by design: an already-active device
consuming a second invitation violates no stated property (each
invitation is still single-use); the specification blocks it anyway with
the "absent" guard.

A purge mutation also survived by design (checked 2026-11-19, when the
registration lifecycle was added): dropping the `srcReg` guard from
`Upload` violates no property here, because an upload to an owned purged
source changes no authorization state. The refusal's observable content —
no recreated source row, no stored records — is what `Sync.tla` checks
(`PurgedSourceStoresNothing` and its mutations above); this model pins
that purge and reallow never move ownership or registry state, so
revocation still wins over re-admission.

Three mutations of `SetSourceWorkspace`, run on 2026-11-24 against
`Auth.cfg` when the action was added (ADR 0018):

- The hub stores the workspace through a session of another device:
  `SourceWorkspaceWriterFromSession` violated.
- The hub overwrites a stored source workspace:
  `SourceWorkspaceWriteOnce` violated.
- Dropping the `srcReg` guard survived by design, like the `Upload` purge
  mutation above: a report for an owned purged source changes no
  authorization state. The refusal is pinned by Go tests
  (`internal/hubsync`, `internal/store`).

Four mutations of the purge and the observation, run on 2026-12-14
against `Auth.cfg` after `PurgeSource` learned to forget an observation:

- The purge forgets the value of an observation and keeps its writer:
  `ObservationHasWriter` violated.
- The purge rewrites the value of a stored observation and keeps its
  writer: `ObservationWriteOnce` violated.
- The purge forgets the observations of any device, not only of the owner
  of the source: `ObservationForgottenByPurgeOnly` violated.
- `Observe` clears a stored observation: `ObservationForgottenByPurgeOnly`
  violated.

The property text that came before this change, `wsObs[d][w] # None =>
wsObs' = wsObs /\ wsWriter' = wsWriter`, is false on the new model. TLC
reports it at the first purge of a source whose owner device has an
observation. So the forgetting step is in the state space. The
former `PurgeSource`, which keeps every observation, violates no property
under the new configuration (run 2026-12-14, 225,022,489 states
generated, 18,286,389 distinct). No safety property can tell it from the
new one, because the steps of the former purge are a subset of the steps
of the new purge. The hub forgets the row (`internal/store/purge.go`),
so the model keeps the forgetting and states write-once only while the
row exists.

Under the symmetry of `AuthWide.cfg`, the ten mutations above that
`Auth.cfg` catches were caught again (run 2026-12-14). For nine of them
TLC named the invariant or the property of the list above. For the
mutation that lets a device consume a used or an expired invitation,
TLC named `InvitationSingleUse`, which the configuration lists before
`InvitationUsedByPairer`: both are false when two devices consume one
invitation.

## No liveness property

Every property in scope is safety. Pairing and revocation are single
atomic decisions with no retry protocol at this abstraction; the retry
loop that makes pairing eventually succeed is device reconnection, whose
liveness assumption (eventual reconnection) belongs to `Sync.tla`. An
invitation may always expire first — that is required behavior, not a
starvation bug.

## Not proved here

- Cryptography, credential storage, and transport security: assumptions
  above.
- Annotation value and batch semantics: Go tests (`internal/store`, T009).
- The path of a source workspace: the device observes it, and the hub
  checks only its length and its text (ADR 0018).
- Batch validation, cursors, and replay: `Sync.tla` and Go tests (T017).
- Hub-side rate limiting, connection bounds, request quotas: operational
  limits, not protocol states.
- Finite bounds only: TLC checks the models listed above, not all sizes.

# Hosted hub model

`HostedHub.tla` specifies the single-writer, fencing, tenant isolation,
acknowledgment, and post-backup decision reconciliation invariants of
[ADR 0025](../docs/adr/0025-hosted-hub-contracts.md).

## What the model covers

| Domain concept | Model element |
|---|---|
| Generation of a hub (ADR 0025, section 2) | `generation[h]` |
| Host assignment | `assignedHost[h]` |
| Host under the control plane | `hostState[n]`: `alive`, `partitioned`, `fenced`, or `lost` |
| Hub that answers its devices | `serving[h]` |
| Writer process of `h` on host `n` | `writerRunning[h][n]` and the generation it started at, `writerGen[h][n]`; `0` means that no writer for `h` started on `n` |
| Durable commit and its generation | `durableCursor[h]`, `durableGen[h]` |
| Highest acknowledged cursor | `ackCursor[h]` |
| Device tenant | `ownerHub[d]` |
| Active revocation and purge | `revoked[h]`, `purged[h]` |
| Latest off-site backup | `backupCursor`, `backupRevoked`, `backupPurged` |
| Decision log of the control plane (ADR 0025, section 6) | `decisionRevoked[h]`, `decisionPurged[h]` |
| Devices that committed on a hub | `committedBy[h]` |
| Loss window after a restore (ADR 0025, section 4) | `restoredFromLag[h]` |

| Constant | Meaning |
|---|---|
| `Hubs` | Tenants; each hub has one durable state |
| `Hosts` | Hosts that can run a hub |
| `Devices` | Devices that pair with a hub |
| `MaxGen` | The most generations one hub may reach |
| `MaxLen` | Model bound: the most records one hub commits |

A hub serves while its assigned host is `alive` or `partitioned`
(`ServingStates`). The hub process cannot see a partition, so it keeps
committing and acknowledging until the control plane fences or loses the
host. `fenced` means that infrastructure fencing isolates the host from
the storage of the hub and from its devices. `lost` means that the host
and its storage are gone. `CrashWriter`, `LoseHost`, and `FenceHost`
stop a hub, and a hub leaves its host only after that host is fenced.

Actions and the scenarios they cover:

| Action | Scenario |
|---|---|
| `ProvisionHub(h, n)` | The control plane places a new hub on an alive host at generation 1 |
| `PairDevice(d, h)` | A device enrolls in a provisioned hub |
| `WriteCommit(h, n, d)` | One durable commit of one record by a device of the hub, by the writer of the current generation on the assigned host, alive or partitioned; refused while the device is revoked, the hub is purged, or the devices replay a lost range |
| `DeliverAck(h)` | The hub acknowledges its committed cursor |
| `ReplayLostRange(h)` | After a restore with lag, the devices replay one acknowledged record that the restore lost; the window closes when the replay reaches the acknowledged cursor |
| `CrashWriter(h, n)` / `RestartWriterSameHost(h, n)` | The writer process stops, then restarts on the same host at the current generation |
| `NetworkPartition(n)` | The control plane loses the host; the hub on it keeps serving |
| `LoseHost(n)` | The host and its storage are lost; its writers stop |
| `FenceHost(n)` | Infrastructure fencing isolates the host; a hub on it stops serving |
| `FenceAndHandoff(h, newHost)` | The control plane moves a hub whose old host is fenced: it raises the generation and starts the writer on the new host; the durable state stays |
| `OldWriterReconnectAttempt(h, oldHost)` | A stale writer notices its old generation and stops |
| `TakeBackup(h)` | An off-site backup of the durable state and of the active decisions, from an alive host |
| `RevokeDevice(h, d)` / `PurgeData(h)` | Owner decisions: the decision log and the hub record them together |
| `RestoreToReplacementHost(h, newHost)` | After the loss and the fence of the old host: the control plane raises the generation, restores the backup, replays the decisions of the log, and opens the loss window when the backup is behind the acknowledged cursor |

## Safety invariants

- `AtMostOneAuthorizedWriter`: at most one host runs a writer at the current
  `generation`; while serving on `assignedHost[h]`, that host is alive or
  partitioned and runs the writer at the current generation; and every
  other host that ever ran a writer for `h` is fenced.
- `NoCrossTenantAccess`: every committed write on `h` originates from a device
  whose `ownerHub` is `h`.
- `NoAckBeyondDurableCommit`: outside a loss window (`~restoredFromLag[h]`),
  `ackCursor[h] <= durableCursor[h]`. Only a restore that rolls the hub back
  below its acknowledged cursor opens the window, and only the replay that
  reaches the acknowledged cursor closes it.
- `RestorePreservesDecisions`: whenever `serving[h]` is true, every revocation
  in `decisionRevoked[h]` and purge in `decisionPurged[h]` is active on `h`.
- Action property `HandoffAdvancesGeneration`: whenever the assigned host of
  `h` changes, the generation grows, and the writer of the new host runs at
  the new generation. Each handoff gives the new host a generation above the
  old one (ADR 0025, section 2).

What the model shows about a partition: the old writer commits and
acknowledges until its host is fenced. Those acknowledgments are the loss
window of ADR 0025, section 4. They are void when a later restore starts
from a backup that lies behind them. From the fence on, the hub on that
host serves nothing, and the hub serves on another host only after the
generation grew.

## Assumptions

- **Fencing isolates.** A fenced host cannot reach the storage of the hub
  or its devices, so no action of the model lets a fenced host commit or
  acknowledge. The control plane verifies the fence before a handoff
  (ADR 0025, section 3): `FenceAndHandoff` and `RestoreToReplacementHost`
  require the state `fenced`.
- **A partition does not heal, and the fence is not timed.**
  `NetworkPartition` is the only action that makes a host `partitioned`,
  and the host stays so until it is fenced or lost. Between the partition
  and the fence, the old writer commits and acknowledges, with no bound.
- **One durable state per hub.** `durableCursor[h]` follows the hub: a
  handoff keeps it, and only a restore lowers it, to the backup.
  The first assumption excludes the commit of a fenced writer.
- **The generation is durable before the new writer starts** (ADR 0025,
  section 2). Each handoff is one atomic step. Crashes of the control
  plane and two handoffs that read one generation are outside the model.
- **Backups and the decision log survive the host.** `TakeBackup` runs on
  an alive host only, so the latest backup of a lost host can lie behind
  the acknowledgments of a partition. The backup and the decisions outlive
  `LoseHost`.
- **The devices keep the acknowledged range** and replay it after a
  restore with lag (ADR 0025, section 4). Annotations and the records of
  expired files have no replay path; that loss is outside the model.
- **One cursor for all devices.** While the window is open, every commit
  is a replay, so `WriteCommit` is disabled. The model cannot show new
  records of one device that commit while another device has not
  replayed, nor a range that only a revoked device holds.
- **A purge is final.** `WriteCommit` and `ReplayLostRange` refuse a
  purged hub, and a restore replays the purge decisions. A loss window
  on a purged hub stays open, and the hub commits nothing from its
  purge on.

## Models

| Configuration | Bounds | States and duration |
|---|---|---|
| `HostedHub.cfg` | 1 hub, 3 hosts, 2 devices, `MaxGen=3`, `MaxLen=2`, symmetry | 448,496 states generated, 76,861 distinct, 4 s (2026-12-14) |
| `HostedHubWide.cfg` | 2 hubs, 2 hosts, 2 devices, `MaxGen=2`, `MaxLen=1`, symmetry | 5,508,383 states generated, 683,857 distinct, 26 s (2026-12-14) |

Both run on a Linux host with 8 cores and the JVM heap capped at 1.5 GiB.
Both end in a fixed point where no action is enabled, so they run with
`-deadlock`, which turns the check for deadlock off.

## Non-vacuousness

Three one-line mutations tested against `HostedHub.cfg` on 2026-12-08
and repeated on 2026-12-14:

- Drop `hostState[oldHost] = "fenced"` from `FenceAndHandoff`:
  `AtMostOneAuthorizedWriter` violated.
- Drop `ownerHub[d] = h` from `WriteCommit`: `NoCrossTenantAccess`
  violated.
- Drop `decisionRevoked[h]` from `RestoreToReplacementHost`:
  `RestorePreservesDecisions` violated.

Seven runs against `HostedHub.cfg` on 2026-12-14 cover the partition,
the loss window, and the handoff:

- `FenceHost` keeps `serving`: `AtMostOneAuthorizedWriter` violated. This
  is the fence: a hub serves nothing on a fenced host.
- `RestoreToReplacementHost` drops `hostState[oldHost] = "fenced"`:
  `AtMostOneAuthorizedWriter` violated.
- `RestoreToReplacementHost` never sets `restoredFromLag`:
  `NoAckBeyondDurableCommit` violated at the restore.
- `ReplayLostRange` closes the window after each record:
  `NoAckBeyondDurableCommit` violated one record before the acknowledged
  cursor.
- `DeliverAck` acknowledges one record beyond the committed cursor:
  `NoAckBeyondDurableCommit` violated.
- `FenceAndHandoff` keeps the generation, and `FenceAndHandoff` starts
  the writer of the new host at the old generation: with a configuration
  that lists `HandoffAdvancesGeneration` alone, TLC reports that property
  for each mutant. With the full configuration TLC names
  `AtMostOneAuthorizedWriter` first, because the new writer does not run
  at the current generation either. With only the former property
  `GenerationNeverRegresses`, both mutants pass: every action that writes
  `generation` adds one to it or keeps it, so the former property cannot
  fail.

Four scratch properties, checked on 2026-12-14 against copies of the
module, show that the new behaviors are in the state space. Each one is
false in the model on purpose:

- A serving hub is never on a partitioned host: violated at
  `NetworkPartition`.
- No commit reaches the hub while its host is partitioned: violated at
  `WriteCommit` after `NetworkPartition`.
- No acknowledgment leaves the hub while its host is partitioned:
  violated at `DeliverAck` after `NetworkPartition`.
- A loss window never closes: violated at `ReplayLostRange`.

# Archive packing model

`ArchivePacking.tla` specifies the Plan 004 D2 background-packing, snapshot,
purge, rederivation, restart, and rollback state machine from
[Plan 004](../plans/004-storage-efficiency.md#d2-implement-the-chosen-design).

## What the model covers

- **Durable ingestion and idempotency:** `Ingest(e)` writes directly to `live`
  at version `1`, advances `cursor[s]`, and adds `e` to `acked`, regardless of
  `packingEnabled`. `RetryIngest(e)` models idempotent replay for committed Events.
- **Background candidate packing:** `StartPack(s, M)` selects a non-empty subset
  of retained `live` Events for one Source outside the write transaction;
  `VerifyCandidate` models byte-for-byte decode verification; `CommitPack`
  rechecks in one atomic transaction that `s` is not tombstoned, `M \subseteq live`,
  and every Event's `curVer` still matches, then publishes the lowest free
  block `b` and switches `packedLoc`; `DiscardCandidate` drops stale or
  aborted work.
- **Purge and rederivation:** `PurgeSource(s)` atomically tombstones `s`,
  clears `curVer`, removes `s` from `live` and `packedLoc`, and invalidates
  `readerCache`. `RederiveSourceToLive(s)` and `RederiveSourceToBlock(s)`
  atomically advance `curVer` across retained Events of `s` and invalidate
  `readerCache`, retiring superseded blocks only after active snapshots close.
- **WAL snapshots, cache, and GC:** `OpenSnapshot(r)`, `LoadBlockCache(r, e)`,
  and `CloseSnapshot(r)` pin packed block locations and versions per reader;
  `GCBlock(b)` reclaims retired blocks only when no live `packedLoc` and no
  active snapshot references `b`.
- **Operations and crash recovery:** `DisablePacking` / `EnablePacking`,
  `TakePreCutoverBackup`, `RollbackRestoreBackup` (guarded on unchanged
  `committed`, `tombstoned = {}`, and version `1`), `RollbackExport` (exports
  packed retained Events back to `live` while preserving newer commits,
  purges, and versions), and `Restart` (clears volatile `candidate`,
  `readerCache`, and `snapshots`).

## Safety invariants and liveness properties

- `SingleVisibleRepresentation`: every retained Event is in `live` XOR
  `packedLoc[e] # NoBlock` with `<<e, curVer[e]>> \in blocks[packedLoc[e]]`,
  and no non-retained Event is visible.
- `BlocksSingleSource`: every allocated block holds Events from one Source
  with no duplicate Event IDs.
- `NoPurgedVisible`: no Event of a tombstoned Source appears in `live` or
  `packedLoc`.
- `AckedImpliesCommittedAndDurable` and `CursorMatchesAcked`: `acked \subseteq committed`,
  all retained acknowledged Events remain visible, and `cursor[s]` tracks
  acknowledged Events.
- `SnapshotsAlwaysReadable` and `CacheMatchesBlocks`: pinned snapshot blocks
  remain intact until snapshots close, and valid `readerCache` entries match
  `blocks`.
- Action properties `MonotonicSyncAndPurge` and `PackingPreservesSyncState`:
  `committed`, `acked`, `tombstoned`, and `cursor` never regress, and
  operations that leave `committed`, `tombstoned`, and `curVer` unchanged
  never alter `acked` or `cursor`.
- Liveness (`ArchivePackingLiveness.cfg`): under weak fairness on
  `VerifyCandidate`, `DiscardCandidate`, and `Ingest`, any in-flight
  candidate resolves (`CandidateResolves`) and ingestion remains unblocked
  when packing is disabled (`IngestionUnblockedWhenPackingDisabled`).

## Models

| Configuration | Bounds | States and duration |
|---|---|---|
| `ArchivePacking.cfg` | `BlockIDs={1,2}`, `Readers={"r1"}`, `MaxVer=2`, `MaxPurges=1` | 14,320,603 states (1,178,576 distinct), 23 s (2026-12-14) |
| `ArchivePackingLiveness.cfg` | Same bounds with weak fairness | 14,320,603 states (1,178,576 distinct, 4,714,304 tableau), 2 m 13 s (2026-12-14) |

## Non-vacuousness

Three mutations tested against `ArchivePacking.cfg` on 2026-12-14:

- Omit `candidate.src \notin tombstoned`, `candidate.members \subseteq live`, and
  `candidate.recs` rechecks from `CommitPack`: `SingleVisibleRepresentation` violated (state 6).
- Omit the active-snapshot check from `BlockReferenced(b)` in `GCBlock`:
  `SnapshotsAlwaysReadable` violated (state 9).
- Omit `committed = backup.committed` from `RollbackRestoreBackup`:
  `SingleVisibleRepresentation` violated (state 8).

## Assumptions

- Write transactions are atomic and single-writer under SQLite WAL.
- Zstandard frame compression, SHA-256 checksums, byte-for-byte candidate
  verification, and physical space checks are covered by Go tests in
  `internal/store` and `internal/storeanalysis`.

## Replica enrollment

`ReplicaEnrollment.tla` models one directory under the replica lock.
It covers three available tokens, a lost response, a conflicting file,
a failed save, revocation after failure and repeated sync. An existing
configuration stays in place. A sync uses only the saved token.
A failed download never issues another token. The check reached 189
distinct states on 2026-12-16. The model excludes external revocation
and manual replacement of a configuration. A lost response can leave
an unused server token. The model makes no claim that cleanup succeeds.
