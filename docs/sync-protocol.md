# Sync wire protocol

This document specifies the binary frame protocol between a device and the
hub. `internal/hubsync` implements it, and `internal/uploader` and
`hubsync.RemoteSession` speak it from the device side. ARCHITECTURE.md,
"Sync contract", states the guarantees; `tla/Sync.tla` and `tla/Auth.tla`
model them.

## Transport

The frames ride the Tailcat address transport ([ADR 0011](adr/0011-tailcat-address-transport.md)):
the hub listens on TCP port 9027 inside the transport's network stack and
opens no host port, and each device process dials the hub address on its
own with a fresh transport key. Admission is the pre-shared key inside the
hub address — only a holder of the address completes a handshake — while
authorization stays in the device registry (`tla/Auth.tla`). A join code
(`ohya1.<invitation>.<tailcat-address>`) carries both halves to the device,
which saves the address in its join state next to `credential.json`. A
device that re-presents a join code proves its credential with one hello
and one read-only query before it uses the invitation; no new frame or
state transition exists for that probe ([ADR 0012](adr/0012-two-step-multi-machine-setup.md)).

## Frames

Every frame starts with a one-byte marker and the protocol version byte. The
version is 1. A frame with another version is refused; there is no
negotiation. All integers are big-endian. A length prefix of `n` bytes is
written as `name(n)`.

```text
registration = 'R' ver(1) devLen(2) dev srcLen(2) src agentLen(2) agent pathLen(4) path
batch        = 'B' ver(1) devLen(2) dev srcLen(2) src start(8) end(8) count(4)
                 count * [ offset(8) len(4) json ]
zbatch       = 'Z' ver(1) devLen(2) dev srcLen(2) src start(8) end(8) count(4)
                 rawLen(8) compLen(4) payload
caps         = 'V' ver(1) caps(2)
welcome      = 'v' ver(1) caps(2)
ack          = 'A' ver(1) status(1) cursor(8) inserted(8) stopOffset(8) stopLen(2) stop
error        = 'E' ver(1) code(1) msgLen(2) msg
hello        = 'H' ver(1) credLen(2) cred
pair         = 'P' ver(1) invLen(2) inv devLen(2) dev
credential   = 'C' ver(1) devLen(2) dev credLen(2) cred
query        = 'Q' ver(1) sqlLen(4) sql
queryResult  = 'S' ver(1) jsonLen(4) json
annotate     = 'N' ver(1) reqLen(4) json
annotateRes  = 'K' ver(1) applied(8) unchanged(8)
workspaces   = 'W' ver(1) devLen(2) dev agentLen(2) agent count(2)
                 count * [ pathLen(2) path repoLen(2) repo ]
pending      = 'D' ver(1) applied(8) unchanged(8) ignored(8) count(2)
                 count * [ pathLen(2) path ]
sourceWorkspace = 'F' ver(1) devLen(2) dev srcLen(2) src pathLen(4) path
probes       = 'I' ver(1) devLen(2) dev count(2) count * [ srcLen(2) src ]
probesRes    = 'i' ver(1) count(2) count * [ status(1) cursor(8) msgLen(2) msg ]
```

- `registration` announces one source before its first batch: the source ID
  that the device persisted, the agent whose parser owns the records, and the
  device-local path. The hub maps it onto `store.RegisterSource`, which binds
  the source to the authenticated device.
- `batch` carries one source's contiguous records. `start` is the first
  record's offset, which is the device checkpoint when the batch was built.
  `end` is the offset just past the last record's terminator. Each record is
  the JSON text without its terminator; its end is `offset + len + 1`. A
  batch never splits a record. A batch with no records is a cursor probe,
  and its `start` must equal its `end`.
- `zbatch` is the same batch with its record section zstd-compressed
  ([ADR 0014](adr/0014-zstd-compressed-batch-upload.md)). The header is the
  plain batch header; `payload` is one zstd stream (encoder level 3, frame
  CRC on) over exactly the bytes a plain batch carries after its header —
  `count` times `offset(8) len(4) json` — and `rawLen` is that section's
  uncompressed length. The writer sends `zbatch` only when compression wins
  and only after the hub's `welcome` offered it; probes and incompressible
  batches travel as plain `batch` frames. `WriteBatchCompressed` sends a
  plain `batch` when the compressed payload is not smaller than the plain
  record section, or when the payload is larger than the 64 MiB batch bound,
  so the device never writes a frame that the hub refuses. The hub
  decompresses before validating the records. `rawLen` must be at least the
  framing bytes of the declared records and at most their largest plain
  record section: `count × 12 ≤ rawLen ≤ min(64 MiB, count × 32 MiB) + count × 12`,
  and a batch with no record declares `rawLen` 0. `compLen` must fit the 64
  MiB batch bound. Decompression allocates exactly `rawLen` and fails
  deterministically on any expansion past it; the hub answers that failure
  with `CodeTooLarge` and not with `CodeMalformed`, whichever error text the
  decoder reports. The hub then reads each record
  as a slice of the decoded section, with no copy, and the section passes the
  plain batch's per-record, total, and exact-consumption checks.
- `caps` offers a 16-bit capability mask as the first request frame after a
  successful `hello`; `welcome` answers with the mask the hub honors, the
  intersection of the offer and the hub's support. Bit 0 (`0x0001`) is zstd
  batch compression; bit 1 (`0x0002`) is remote hub status aggregates
  (`CapRemoteStatus`, advertised only when the hub enables its diagnostics
  provider); bit 2 (`0x0004`) is the `sourceWorkspace` frame
  (`CapSourceWorkspace`); bit 3 (`0x0008`) is batched source cursor probing
  (`CapBatchProbes`); bit 5 (`0x0020`) is the read-only refusal code
  `CodeReadOnly` (`CapReadOnlyCode`). A device that offers `CapReadOnlyCode`
  states that it handles that code, and the hub sends the code only to a
  connection that offered the bit. The mask must be nonzero, and a hub supporting
  nothing offered answers with zero. An old hub answers `caps` with `CodeMalformed` like any
  unknown marker, which is how a device detects it and falls back cleanly; an
  old device sends no `caps` frame and is unaffected. The uploader also sends
  one `caps` frame as a keepalive on an idle connection ("Device side").
- `diagnostics` (`G`, 1-byte format version `1`) requests cached hub aggregate
  status on a short-lived authenticated connection after negotiating
  `CapRemoteStatus`. `diagnosticsRes` (`g`) replies with at most 256 KiB of
  JSON carrying hub build identity, the serve process's device ID
  (`hub.device_id`), up to 4,096 sorted device IDs recorded by local ingest
  in the hub database (`hub.local_ingest_device_ids`), monotonic uptime,
  cached snapshot timestamp, storage file sizes (without filesystem paths),
  resource readings, and configured bounds. Either identity field may be
  absent on older hubs. Diagnostics omit logs, source details, paired device
  records, SQL, and transcripts. Per-frame authorization and revocation apply.
  The hub enforces a 5 s deadline, 2 concurrent requests globally, and a 10 s
  per-device rate limit (`CodeBusy` on excess).
- `ack` acknowledges a registration, a source workspace, or a batch. The hub
  writes it only after the durable commit. `cursor` is the committed cursor,
  and `inserted`
  counts only new events, so a replayed batch reports 0. `status` 1 means
  the parser refused a record: the valid prefix before `stopOffset`
  committed, and `stop` holds the parser's diagnostic. A device accepts only
  `status` 0 or 1 and only values of `cursor`, `inserted`, and `stopOffset`
  that are 0 or more. Any other `ack` is a decode error: the device closes
  the connection and does not move a checkpoint.
- `hello` presents a paired device's credential. `pair` presents a pairing
  invitation and the device's stable ID. The hub answers a successful pairing
  with `credential`, exactly once.
- `query` carries one SQL statement. `queryResult` carries the bounded result
  as JSON, in the same shape the local `sql` tool returns: `columns`, `rows`,
  `row_count`, `truncated`, optional `truncation_reason`, `redactions`,
  `injection_flags`, and `hint`, then `elapsed_ms` and `output_bytes`. The
  hub adds `ingest`, the state of the ingest instance that feeds its
  database: an object with `state` (`fresh`, `stale`, `stopped`, or
  `unknown`) and, when a snapshot exists, `age_seconds` (amendment of
  2026-12-15, [ADR 0005](adr/0005-json-output.md)). A hub below that
  amendment sends no `ingest`, and a device that reads its replica sends
  none. A client ignores a field that it does not know.
- `annotate` carries the `annotate` tool's JSON arguments
  (`{"operations":[...]}`) verbatim. No writer travels in the frame; the hub
  uses the authenticated device. `annotateRes` carries the committed
  `applied` and `unchanged` counts.
- `workspaces` carries a device's workspace observations for one agent
  ([ADR 0009](adr/0009-workspace-repository-observations.md)): a session
  `cwd` and the normalized repository the device found there, or an empty
  `repo` for none. The count can be 0. The hub takes the writer from the
  authenticated device, stores each new observation write-once, and answers
  with `pending`: the counts, then up to 256 `cwd` values of that device and
  agent whose sessions have no repository and no observation yet. The hub
  ignores an observation for a path that is not a `cwd` of the device's
  sessions, and rejects the frame when a `repo` is not in normalized form.
  A purge deletes the observation of a `cwd` when the last session of that
  directory on the device goes, and the next session there observes the
  directory again ([ADR 0013](adr/0013-owner-scoped-session-purge.md)).
- `sourceWorkspace` carries the workspace of one registered source
  ([ADR 0018](adr/0018-device-observed-source-workspace.md)): the device, the
  source ID, and a path with the bound of a registration path. The hub takes
  the device from the authenticated connection, and the frame must name it.
  The hub maps the frame onto `store.SetSourceWorkspace`, which stores the
  first path of a source and ignores each later path, and answers with `ack`.
  A device sends the frame only after the hub's `welcome` offered
  `CapSourceWorkspace`, so the supported upgrade order is hub first: a hub
  without the bit gets no frame, and the sessions of the device that carry
  no working directory stay without one until the hub is upgraded.
- `probes` queries the hub state of 1 to 4,096 source IDs for the
  authenticated device in one round trip after the hub's `welcome` offered
  `CapBatchProbes`. `probesRes` returns one positional entry per requested
  source ID: `status` 1 (`unknown`, cursor 0), 2 (`known`, committed
  `cursor`), 3 (`ownership` refusal with `msg`), or 4 (`purged` refusal with
  `msg`). Per-source ownership and purge refusals travel inside `probesRes`
  instead of failing the whole frame, so one refused source never blocks the
  remaining sources on the connection.

## Bounds

Every declared length is checked against its bound before the reader
allocates a buffer, so a hostile or broken frame cannot make the peer
allocate without limit. A payload of 64 KiB or less is read into one buffer.
A larger payload is read in steps of 64 KiB as its bytes arrive, so memory
grows with the bytes that the peer sends and not with the declared length; a
short read or a transport error fails the frame without that memory. A frame
past its bounds cannot be resynchronized, so the connection closes.

| Field | Bound | Reason |
|---|---|---|
| Device and source IDs | 64 bytes | IDs are 32 hex characters |
| Agent name | 64 bytes | Agent names are short slugs |
| Path | 4,096 bytes | One filesystem path |
| Error and stop text | 1,024 bytes | Never carries transcript content |
| Invitation and credential | 128 bytes | Secrets are 32 hex characters |
| Record | 32 MiB | The parser's own record limit |
| Batch record bytes | 64 MiB | Holds the largest record and its newline (ADR 0004 amendment) |
| Batch record count | 65,536 | Bounds normalization work for tiny records |
| Uncompressed zbatch section | 12 B per record to 64 MiB + 12 B per record | The plain record section's own range, given the validated count (ADR 0014) |
| Compressed zbatch payload | 64 MiB | The batch bound; writers send plain when the payload does not shrink or reaches this bound |
| Query text | 64 KiB | The `sql` tool's input limit |
| Query result | 4 MiB | 16 times the engine's default output bound |
| Annotate request | 1 MiB | The `annotate` tool's request limit |
| Workspaces per frame | 256 | Both in `workspaces` and in `pending` |
| Probes per frame | 4,096 | Bounds per-frame allocation and SQLite lookup size |
| Repository | 1,024 bytes | A normalized `host/path`; it can be empty |

The writers refuse to build a frame past these bounds. An engine configured
past the query result bound gets `CodeInternal` instead of a cut payload.
String fields with a 2-byte length must not be empty, except `repo` in
`workspaces`, the `stop` of an `ack` (empty when `status` is 0), and the `msg`
of a `probesRes` entry (empty for `unknown` and `known`).

## Error codes

| Code | Value | Meaning | Connection |
|---|---|---|---|
| `CodeAuth` | 1 | The registry refused the device (it is not paired, or its pairing was revoked), a frame names another device, or the first frame of the connection is not a valid hello or pairing request | Closes |
| `CodeVersion` | 2 | Unsupported protocol version | Closes |
| `CodeMalformed` | 3 | Undecodable frame | Closes |
| `CodeTooLarge` | 4 | A record or batch above its bound, or a compressed batch that expands past its declared length | Closes |
| `CodeRejected` | 5 | Deterministic rejection: a gap ahead of the cursor, conflicting content, invalid boundaries, a purged source ([ADR 0013](adr/0013-owner-scoped-session-purge.md)), a source workspace that fails its checks, or a denied query | Stays open |
| `CodeOwnership` | 6 | The source belongs to another device | Stays open |
| `CodeUnknownSource` | 7 | The hub never registered the source | Stays open |
| `CodeUnsupported` | 8 | The hub has no parser for the agent | Stays open |
| `CodeBusy` | 9 | The hub is at one of its three connection bounds, all query slots are taken, a diagnostics limit is reached, or the hub could not read its device registry | Retry later |
| `CodeInternal` | 10 | A hub-side failure that survived retries | Retry later |
| `CodeNoRemote` | 11 | The endpoint serves uploads only | Stays open |
| `CodeDeadline` | 12 | The hub stopped a query or an annotate request at its execution deadline | Stays open |
| `CodeInvitePermission` | 13 | The device is not permitted to issue or check remote invitations | Stays open |
| `CodeInviteNotFound` | 14 | The requested remote invitation was not found | Stays open |
| `CodeQuotaExceeded` | 15 | The hub database reached its storage quota; mutation rejected without advancing checkpoints | Stays open |
| `CodeReadOnly` | 16 | The hub serves reads only: a registration, a source workspace, a batch with records, an annotate request, or workspace observations are refused until the hub accepts writes again. The hub sends the code only to a connection that offered `CapReadOnlyCode`; a device without that capability gets `CodeRejected` ([ADR 0025](adr/0025-hosted-hub-contracts.md)) | Stays open |

## Hub endpoint

- Admission uses three bounds. Each bound is a pool of slots.
  - `MaxPendingAuth` (`hubsync.DefaultMaxPendingAuth`, 16) bounds the
    connections that authenticate. `Serve` takes a slot before it starts to
    read, and releases it when the authenticator returns. Connections that
    authenticate do not use the slots of the connections that serve frames,
    so they cannot starve them.
  - `MaxConns` (`hubsync.DefaultMaxConns`, 128) bounds the authenticated
    connections. The endpoint takes a slot after authentication and releases
    it when the connection closes. `ohya serve --max-conns N` sets the bound;
    the flag accepts positive numbers only, and diagnostics reports the value
    in `limits.max_conns`.
  - `MaxConnsPerDevice` (`hubsync.DefaultMaxConnsPerDevice`, 16) bounds the
    authenticated connections of one device. The endpoint counts the
    connections of the device and binds the connection under one mutex, so
    two connections of a device cannot pass the count at the same time.
- The first frame of a connection is `hello` or `pair`. A `pair` frame must
  carry a 32-lowercase-hex `device.ValidID` (`ReadAuthFrame` and
  `registry.DB.Consume` reject malformed IDs before touching invitations), and
  `ohya serve` reserves the hub's own device ID plus every ID known to the hub
  store (`store.DeviceIDKnown`) so a stranger cannot claim them
  (`ErrDeviceReserved`). The handshake has a deadline of 15 s
  (`hubsync.DefaultAuthTimeout`). The deadline covers the read of the frame,
  the authenticator, and the reply of a pairing under a bounded write
  deadline, so a silent or slow peer holds a pending slot for at most 15 s.
  The auth reader reads exactly the frame's bytes. Frames inside a connection
  never establish an identity; the `Authenticator` derives it. The endpoint
  clears the deadline when the handshake is complete.
- A connection above a bound gets `CodeBusy` with a message that names the
  bound, then the hub closes it. The accept loop never writes to a connection
  that it refuses. It hands the connection to a pool of at most
  `MaxPendingAuth` goroutines, and each goroutine writes the reply under a
  write deadline of 250 ms. `Serve` closes a connection with a stalled reply
  when its context ends. When the pool is full, the hub closes the connection
  without a reply. `Accept` and the shutdown of `Serve` never wait for a peer
  that reads slowly.
- Each reply is written under a write deadline: the handshake deadline
  before authentication, then `hubsync.DefaultWriteTimeout` (30 s). When a
  reply fails, the hub closes the connection, because the stream of the peer
  is no longer in sync with the frames that follow.
- The hub closes a connection that sends no frame for 5 minutes
  (`hubsync.DefaultIdleTimeout`). The read deadline is set before each frame.
- Frames on one connection are strictly sequential, so a connection holds at
  most one decoded frame in memory. The endpoint checks the registry before
  it processes each frame. A verdict of the registry answers `CodeAuth`, and
  so does a handshake frame that does not decode as a hello or a pairing
  request; a wrong version or an oversized field answers `CodeVersion` or
  `CodeTooLarge`. A registry that cannot be read, at the handshake or before
  a frame, answers `CodeBusy` and the hub closes the connection, so the
  device retries and keeps its pairing. A revocation closes the
  device's connections and cancels their requests; data already returned
  cannot be recalled. If the revocation watch fails, the per-frame check
  stays in force.
- A per-source gate keeps one batch in flight per source across all
  connections. A second uploader of the same source waits and validates
  against the first commit.
- A `caps` frame is answered by one `welcome` with the offered capabilities
  this hub honors. The hub keeps each capability that the device offered
  on the connection, and uses it for one answer: the refusal of a hub in
  read-only mode. The frame holds no other connection state: a `zbatch` is
  self-describing and bounded per frame, so the hub accepts it on any
  connection. Decompression failures are deterministic decode errors —
  `CodeTooLarge` for a declared or expanded size past its bound,
  `CodeMalformed` for a corrupt stream, a length mismatch, or trailing
  bytes — and close the connection; the hub never allocates beyond the
  declared uncompressed length (ADR 0014).
- Before parsing, the endpoint checks that the records are contiguous, start
  at the batch start, and end at the batch end. Normalization uses
  `events.Parse` with the record bound passed explicitly, so it cannot drift
  from the wire bound. Each framed record must parse to exactly one record at
  its framed boundaries; JSON with an embedded line terminator fails this
  check. A batch that holds offset 0 supplies the first native ID for the
  rest of the batch.
- Transient write failures, such as `database is locked` while another
  process holds the write lock for longer than the busy timeout of 5 s,
  retry with the hub policy: 3 attempts, waits from 100 ms doubling up to
  2 s. Each wait is a random value from half the delay to the full delay
  (equal jitter), so processes that failed at the same time do not retry at
  the same time. A store transaction waits for the lock first, so a held
  lock fails a batch after about 15 s.
  Deterministic rejections (`ErrBatchRejected`,
  `ErrSourceOwnership`, `ErrSourceNotRegistered`, `ErrSourcePurged`) never
  retry. A purged source's registration and batches are answered with
  `CodeRejected` and the refusal text names the purge date and the
  `ohya sources reallow` remedy; the connection stays open, so the device's
  other sources are unaffected.
- A `workspaces` frame that names another device closes the connection, like
  a batch. An unknown agent gets `CodeUnsupported` and a value that is not
  in normalized form gets `CodeRejected`; both stay open.
- A `sourceWorkspace` frame that names another device closes the connection,
  like a batch. A source that the hub never registered gets
  `CodeUnknownSource`, a source of another device gets `CodeOwnership`, and a
  purged source or a path that fails the workspace checks gets
  `CodeRejected`. For these three the connection stays open.
- A hub that serves with `--read-only` answers `CodeReadOnly` to each
  frame that writes: a registration, a source workspace, a batch with
  records, an annotate request, and workspace observations. The hub sends
  that code only to a connection whose device offered `CapReadOnlyCode`
  in a `caps` frame. A device below that capability, and a connection
  without a `caps` frame, get `CodeRejected` with the same message, so a
  device that does not know the code never receives it. Cursor
  probes, `probes`, queries, and a `workspaces` frame without
  observations are answered. No row commits, and the connection stays
  open. An invitation request is outside that rule: a hub with
  `--read-only` installs no invitation handler and answers `CodeNoRemote`.
  The `pair` frame is outside that rule as well: a device that presents a
  valid invitation pairs with a hub that serves with `--read-only`, and the
  hub then answers the registration of that device with `CodeReadOnly`.
- Query and annotate outcomes are always answered in band, and the connection
  stays open. Policy and input rejections map to `CodeRejected`, contention
  to `CodeBusy`, an expired execution deadline to `CodeDeadline`, and other
  failures to `CodeInternal`. A statement that the memory budget of the hub
  stops or refuses also maps to `CodeRejected`
  ([ADR 0026](adr/0026-statement-memory-budget.md)). One input rejection maps to `CodeInternal`:
  a query above the input bound of the hub's engine, which only a hub
  built with a bound below the wire bound answers. An annotate request
  above that bound maps to `CodeRejected`
  ([ADR 0003](adr/0003-remote-query-annotate.md), amendment of 2026-12-07).
  `CodeDeadline` is the only code that reports the hub's execution
  deadline. A hub below this code reports the deadline as `CodeRejected`.
  A device below this code keeps the connection open, prints the frame by
  its number (`hubsync: code(12): …`), reports a query as `query_failed`,
  and records the call as `sql_error`. The device-side record of a hub
  deadline is exact only after the device has this code too. The storage
  quota of the hub answers an annotate with `CodeQuotaExceeded`; the device
  records that call as `rejected`. An annotate request from a device that
  offered `CapReadOnlyCode` on a hub in read-only mode gets `CodeReadOnly`:
  the session returns it without a retry and keeps the connection, `ohya
  annotate --remote` reports `annotate_rejected` with a hint, and the
  device-side record of `ohya mcp --remote` or `ohya mcp --replica` counts
  the call as `rejected`. `ohya annotate --remote` writes no device-side
  record.
- Cancelling `Serve` closes every connection and waits for the handlers and
  for the pending overload replies. A batch in flight either commits or
  leaves the cursor unchanged.

## Device side

The uploader (`internal/uploader`) implements the `SendBatch`,
`DeliverAck`, and `FlushCheckpoint` actions of `tla/Sync.tla`:

- A batch always starts at the checkpoint. One connection carries strictly
  sequential exchanges, so each source has at most one batch in flight.
  Only an acknowledgment moves the checkpoint; a timeout, reset, or lost
  acknowledgment leaves it, and the next pass sends the same bytes. The
  move happens in memory immediately (`memAck` in the model). It reaches
  disk (`ackCursor`) at the end of a `Sync` call when the checkpoint
  interval has passed since the last save, and when `Run` stops. A crash
  rolls the cursor back to the last saved checkpoint. On the next
  connection the probe returns the hub cursor, and the uploader moves its
  checkpoint forward to it, so the rollback sends no bytes again.
- Offline catch-up needs no queue, because the retained source files are the
  backlog. On every new connection, the uploader prepares each source once.
  When the hub's `welcome` offered `CapBatchProbes`, the uploader probes all
  checkpointed sources first in chunks of at most 4,096 with `probes`; against
  an older hub it probes each checkpointed source with an empty batch.
  The hub cursor in the answer shows that the hub knows the source, and no
  registration follows. `CodeUnknownSource` means that the hub has no row for
  the source, for example after the hub was set up again: the uploader
  registers the source and probes again. A source without a checkpoint is
  registered first and probed after the acknowledgment. A temporary
  registration refusal leaves the source awaiting registration on the next
  pass. A refusal of a hub in read-only mode (`CodeReadOnly`) pauses the
  source: it tries again after the recheck interval of the quota (30
  seconds by default) and on each new connection, and it is never
  blocked. A parser refusal lasts for the connection, so a reconnect after a
  hub upgrade can register the source. A hub cursor ahead of
  the checkpoint is a lost acknowledgment and is persisted. A hub cursor
  behind it is a regression, for example after a backup restore:
  `watch.Rewind` replays the retained file, or the uploader reports an
  unrecoverable gap when the file is gone. A rewind over a file that no
  longer holds the acknowledged bytes blocks the source with that gap. When
  the watcher cannot read the file at that moment, for example for a
  permission error, the source skips the pass. A hub cursor past the end of
  the file also skips the pass, for example after a power loss cut the end of
  a file that the hub stores: the checkpoint never moves past the file, and
  the other sources continue. For a skipped source, the failure counts in
  `upload_failures{failure_kind="checkpoint"}`, the log reports it once per
  source and cause, and the next pass tries again. A `CodeRejected` gap
  during a pass triggers a new probe before the uploader declares a conflict.
  A replay after a regression is not part of the upload backlog. The
  backlog of a pass holds the bytes that waited in each source when the
  pass began, and an acknowledgment subtracts from it only the bytes after
  the cursor that the pass measured. `upload_backlog_bytes` stays at zero
  or above, and a replay of bytes before the checkpoint leaves it as it is.
- A file that moves keeps its source ID and its checkpoint. The uploader
  remembers the path of each source that it saw in its process. When the path
  of a source changes, it registers the source again with the new path before
  it sends anything else for that source, so the hub follows the move. It
  then uploads from the checkpoint. A registration that a failed pass did not
  reach is sent by the next pass that reaches the hub. The watcher detects a
  move by the file identity and the birth time in its persisted state, so it
  reports a move that happened while the process was down at the next start.
  A new file that got the inode number of a deleted source is not a move:
  the source stays missing, and the new file starts its own source. The
  uploader keeps the path to compare in memory only: when the process
  restarts before a pass delivers the registration of a move, the hub keeps
  the old path.
- An uploader that watches no session file connects for the workspace
  exchange when it starts. After that exchange, a pass without a session file
  makes no connection and no exchange. The uploader connects when the first
  session file appears, so an agent without sessions holds no connection of
  the hub.
- A record above 32 MiB, or an incomplete tail already above it, stops the
  source locally, because sending it would close the connection. A parse
  stop is not sent again until the file grows. A source refused for a
  permanent ownership or content conflict is blocked for the rest of the
  process. A refusal of a read-only hub, on a registration or on a batch
  with records, is temporary: the source waits like a source that reached
  the storage quota and resumes without a restart of the device. The hub
  sends `CodeReadOnly` only to a device that offered `CapReadOnlyCode` in
  its `caps` frame. A device below this code does not offer the bit, gets
  `CodeRejected`, and keeps its old behavior: the source stays blocked
  until the device restarts. The device never receives a code that it
  does not know, so its upload loop does not end. A changed
  file is a new source and starts clean. A purge refusal pauses
  only that source. The uploader records the refusal and preserves the
  device's file and checkpoint. It probes again on reconnect, when the file
  changes, or on the first poll after 30 seconds. After re-admission, the
  probe returns the cursor at the purge point. The uploader resumes there
  and never replays purged bytes
  ([ADR 0013](adr/0013-owner-scoped-session-purge.md)).
- The uploader reports bytes it can see were lost before upload: a replaced
  file whose observed end passed its acknowledged cursor, and a deleted file
  with unsent bytes. Each loss and gap is reported once.
- After the hello, the uploader offers its capabilities with one `caps`
  frame (zstd batches, source workspaces, batched source probes, and the
  read-only refusal code) and compresses data batches
  with `zbatch` while the hub's `welcome` offers it
  ([ADR 0014](adr/0014-zstd-compressed-batch-upload.md)). A hub
  that refuses the offer with `CodeMalformed` or `CodeVersion` is old: the
  uploader marks it plain for the rest of the process, reconnects once with
  a plain hello, and never offers again. The capability changes no
  checkpoint, batch, or acknowledgment behavior — a compressed batch is the
  same `SendBatch` action with a different encoding. Because only a new hub
  answers `welcome` and only a new device asks, the supported upgrade order
  is hub first: devices then pick up compression as they are upgraded, and
  no mixed pair ever exchanges a compressed frame. Pairing sends the plain
  hello and no `caps` frame; remote queries stay plain in protocol
  version 1, and an annotate sends one `caps` frame first on a connection
  that did not negotiate (see `hubsync.RemoteClient` below). `ohya mcp --remote` sends no keepalive (see
  `hubsync.RemoteSession` below). Setting the environment
  variable `OHYA_UPLOAD_COMPRESSION=off` in the joining process removes the
  zstd bit from the `caps` offer for its lifetime (`ohya join` reads it once
  and sets `uploader.Options.DisableCompression`; the uploader reads no
  environment), so the device sends plain
  frames even against a compression-capable hub — the escape hatch for
  diagnosis and A/B measurement. A process without a workspace lookup still
  sends its `caps` offer; it sends no `sourceWorkspace` frame.
- When the joining process has a workspace lookup
  (`uploader.Options.SourceWorkspace`), the uploader looks the workspace of
  a source up once per connection, when the hub confirms the source. A
  source that the hub does not know is registered first, and the lookup
  follows the acknowledged registration. A source that the hub knows gets a
  cursor probe and no second registration, and the lookup follows that
  probe. In both cases the frame comes before the next batch. It sends one
  `sourceWorkspace` frame only when the hub's `welcome` offered
  `CapSourceWorkspace`. The hub's acknowledgment counts for the rest of the
  process, so a source is told once. Three signals end that count, and the
  uploader sends the frame again before the next batch of the source: the hub
  answers `CodeUnknownSource` because it no longer knows the source, the hub
  cursor is behind the checkpoint, or the file moved to another path. A
  source without a workspace is looked up again on each new connection and
  never on each pass. A hub error for
  the frame is reported once per connection and never blocks the batches of
  the source. A transport error ends the pass like any other frame does. A
  hub that offers no `CapSourceWorkspace` gets no frame, and the uploader
  reports that once per process.
- Each exchange has a 60 s timeout. Failed passes reconnect with backoff from
  1 s doubling up to 1 min. `Run` stops only on `ErrUnauthorized` (the
  credential was refused, for example after revocation), `ErrIncompatible`
  (the hub refused the uploader's frames), a discovery error, or lost local
  state. A directory that cannot be read is not a discovery error: discovery
  skips it and reports it
  ([ADR 0028](adr/0028-tolerant-session-discovery.md)). When the hub closes a connection after a refusal, the uploader reads
  the hub's error frame first, so it reports the hub's reason.
- Before each pass, a non-blocking read checks that an idle connection is
  still open. The hub never sends unsolicited frames, so a closed connection
  means a hub restart. This is how an idle device notices a restored hub.
- A connection that is still open after 3 minutes without an exchange
  (`uploader.DefaultKeepaliveInterval`) receives one `caps` frame before the
  pass, and the `welcome` proves that it is open. The hub closes an idle
  connection after 5 minutes, so the keepalive holds one connection open from
  pass to pass. An idle device sends one frame in 3 minutes. It does not
  register and probe each source at each pass, and a pass with nothing pending
  makes no other exchange. A keepalive that fails ends the connection, and the
  pass connects again with the backoff below. A hub that refuses the `caps`
  frame is old (see the capability bullet above): the uploader reconnects in
  the same way and sends no keepalive for the rest of the process. An
  uploader without a session file does not connect and does not send a
  keepalive, so the hub closes its connection after the idle timeout.
- After it connects, and after a pass that inserted events, the uploader
  runs the workspace exchange: it sends its observations, resolves the
  returned paths with `workspace.Resolve`, and repeats until no new path
  resolves. A path it cannot read stays pending for a later exchange.
  Only normalized repositories leave the device, so remote credentials do
  not. An older hub answers the unknown `W` marker with `CodeMalformed` and
  closes the connection; the uploader then stops workspace exchanges for
  the process, reports it once, and keeps uploading.
- The checkpoint state must belong to one hub. Its cursors are that hub's
  acknowledgments, so a state directory that local ingestion also writes to
  would skip bytes the hub never received.

`hubsync.RemoteClient` runs query and annotate exchanges on one
authenticated connection, serialized like the uploader's exchanges, with a
60 s timeout per exchange. `hubsync.RemoteSession` backs `ohya mcp --remote`:
it dials and authenticates on first use, checks with a non-blocking read that
an idle connection is still open before each call, and replaces a dead
connection once per call. The session sends no keepalive, so the hub closes
an idle connection after its 5-minute idle timeout and the connection is
free for other clients; the next call connects again. A retry is safe,
because a query is read-only and an identical annotate batch
converges to a no-op. A protocol rejection is returned as the hub's answer,
not retried. A refused credential is terminal (`ErrRemoteUnauthorized`). A
reply that does not decode, and a reply above its bound (`ErrTooLarge`), make
the session drop the connection before it returns the error, because the
unread bytes of that reply would desync the next exchange.
- A failed dial, a failed hello, and a failed request write or reply read
  on the connection are transport failures: the error wraps
  `hubsync.ErrTransport`. A reply that breaks the protocol is not a
  transport failure. A transport failure is never the hub's execution
  deadline.
- A connection negotiates when a call needs a capability. The first
  annotate on a connection and a diagnostics request send one `caps`
  frame with `CapRemoteStatus` and `CapReadOnlyCode`, and read the
  `welcome`. A later annotate or a later diagnostics request on the
  connection sends no second frame. A query sends no `caps` frame. A hub
  without capability frames answers `CodeMalformed` or `CodeVersion` and
  closes the connection. The session then reconnects without the `caps`
  frame, repeats the annotate, and sends plain frames for the rest of its
  life. A diagnostics request on that session is reported as unsupported.
- The session retries an exchange once when it fails on an open
  connection: it drops the connection, connects again, and repeats the
  exchange. When the retry fails too, the returned error names the first
  attempt and how long it ran. A failed first dial or hello returns at
  once. A query without a statement, with more than one statement, or
  with a NUL byte, a query above 64 KiB, and an empty or an oversized
  annotate request are refused on the device before it connects. They
  are not sent and are not retried, and an open connection stays open.
  On a query the device runs the two checks of the engine, the byte
  bound first and then the statement check, and returns their errors
  (`ErrTooLarge` with `memory.ErrQueryTooLarge`, `memory.ErrEmptyQuery`,
  `ErrMultipleStatements`, or `ErrDenied`). None is a transport failure.
- A call whose caller context ended returns the caller's context error,
  also when the connection fails at the caller's own deadline or during
  the retry. It is not a transport failure. A request that the device
  refuses is the exception: the device refuses it before it reads the
  context, as the engine does for a local call, and the device-side
  record counts it as `rejected`.
- An error frame with `CodeDeadline` is returned as `memory.ErrDeadline`
  as well as `*Error`, so callers classify it with `errors.Is` and do not
  read the message. The execution deadline of a hub below this code
  arrives in a `CodeRejected` frame and stays a rejection on the device.
- The device-side usage record counts a transport failure as
  `transport_error` and the execution deadline of the hub as `timeout`.
