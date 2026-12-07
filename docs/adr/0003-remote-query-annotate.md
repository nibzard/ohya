# 0003: Remote query and annotate ride the sync connection

Status: accepted, 2026-11-13 (T036).

## Context

Paired devices upload their sources to the hub, but the shared memory was
one-way: `sql(query)` and `annotate(operations)` ran only over stdio
against a local hub database (`ohya mcp`). PRODUCT.md expects "a local
stdio MCP bridge connects coding agents to the remote hub through Tailcat",
and ARCHITECTURE.md fixes the MVP rule: all paired devices may read all
history and upload only their own sources. tla/Auth.tla anticipated remote
reads — "reads carry no ownership state to check" — and its per-request
`Authorized` guard was written to cover them.

Two surfaces had to be connected: the sync endpoint, which already owns
authenticated device connections, per-frame registry checks and revocation
teardown (T017, T018), and the query engine, which already owns the
read-only policy and every bound (T008, T009).

## Decision

Query and annotate are protocol frames on the existing sync connection,
served by the endpoint through a `RemoteEngine` interface that the
`internal/mcpserver` engine implements.

- A query frame carries one SQL statement (64 KiB wire bound, the sql
  tool's input limit). The reply frames the engine's bounded result —
  columns, rows, row count, explicit truncation — exactly as the stdio
  tool shapes it, as JSON within a 4 MiB wire bound.
- An annotate frame carries the tool's JSON arguments (1 MiB wire bound).
  The reply carries the committed applied/unchanged counts. The frame has
  no writer field: the hub derives `writer_id` from the authenticated
  device, the same rule the stdio tool applies with the local Device ID.
- The endpoint's existing per-frame `Authorize` check and revocation
  teardown gate both frames exactly as they gate registrations and batches;
  a revocation mid-query cancels the statement through the request context
  and closes the connection before any result is delivered.
- An endpoint constructed without a `RemoteEngine` stays upload-only and
  answers these frames with `CodeNoRemote`; the connection stays usable.
- `hubsync.RemoteClient` is the device side: one authenticated connection,
  sequential exchanges, mirroring the uploader's discipline.

The implementation is a library, built and tested ahead of deployment the
way `internal/hubsync` and `internal/uploader` preceded T033/T034. The
serving command attaches the engine when it wires the endpoint; the
device-side stdio MCP bridge over `RemoteClient` ships with the joining
command. Both ride T034.

## Rejected alternatives

- A separate MCP-over-Tailcat bridge service: a second listener, a second
  authentication path, and a second place where bounds could drift from the
  stdio tools. The endpoint already holds everything authorization needs.
- Proxying the MCP protocol itself over the transport: the wire would
  inherit the SDK's protocol versioning, and the hub would re-parse tool
  calls it can answer with two small frames.
- A dedicated query port: more configuration for operators, no isolation
  gain — the registry and the policy are identical either way.

## Consequences

`internal/hubsync` imports `internal/mcpserver` (the sync protocol now
carries the remote MCP surface, and the engine is the one authority on
bounds and policy — DRY); `mcpserver` stays free of sync concerns, and no
new external dependency is introduced. Deterministic annotate rejections
carry sentinels (`mcpserver.ErrAnnotateRejected`,
`store.ErrAnnotationRejected`) so the endpoint can classify them as
`CodeRejected` while transient write failures answer `CodeInternal`. A hub
engine configured past the 4 MiB result wire bound produces an explicit
internal error instead of an undeliverable frame; the engine's default
output bound (256 KiB) fits sixteen times over. Offline devices still have
no query replica: shared-history queries require a reachable hub
(PRODUCT.md).

## Amendment (2026-12-05): engine separated from the MCP adapter

The import `internal/hubsync` → `internal/mcpserver` coupled the sync
protocol to the MCP SDK. The protocol needs only the engine result, its
errors, the usage sink, and the request origin. But the import compiled the
SDK into `hubsync`, `internal/uploader`, and `internal/registry`, and an SDK
upgrade or a tool-description change touched the sync layer.

The bounded engine now lives in `internal/memory`: `Engine`, `Options`,
`Result`, the error sentinels (`memory.ErrAnnotateRejected` and the others),
`UsageSink`, and `Origin`. `internal/mcpserver` keeps the MCP adapter: the
server, the tool and guide descriptions, the `Backend` interface, and
`Opening`. Both `hubsync` and `mcpserver` import `memory`, so the engine
stays the one authority on bounds and policy. Neither imports the other, and
only `mcpserver` and the commands that serve or verify MCP import the SDK.

## Amendment (2026-12-07): the hub's deadline has its own code

The endpoint folded `memory.ErrDeadline` into `CodeRejected`, so a device
could not tell the hub's execution deadline from a policy rejection. The
hub now answers an expired execution deadline with `CodeDeadline` (12).
A context deadline without the sentinel leaves with the same code, so no
deadline of the hub leaves as a refusal.
`hubsync.RemoteClient` returns that frame as an error that is both
`memory.ErrDeadline` and `*hubsync.Error`, so a caller classifies it with
`errors.Is` and `errors.As` and never reads the message.

The device side got its own class at the same time. A failed dial, hello,
request write, or a failed read on the connection wraps
`hubsync.ErrTransport`, and the device-side usage record counts it as
`transport_error`. A reply that breaks the protocol is not a transport
failure. Before, a stalled connection was recorded as `timeout`, so a
call that waited on the transport read as a 5 s SQL deadline in the
usage records. The two classes share no error: an `os.ErrDeadlineExceeded`
from the connection socket is a transport failure, and
`memory.ErrDeadline` comes only from the hub's error frame.

A hub below this change reports its deadline as `CodeRejected`, and a new
device keeps that as a rejection, because it does not read the message.
A device below this change keeps the connection open for `CodeDeadline`,
prints it by its number, and records the call as `sql_error`. The
device-side record of a hub deadline is exact only after the devices have
this change too.

## Amendment (2026-12-07): the input bounds of the wire

The two input bounds of the wire (`hubsync.MaxQueryBytes`,
`hubsync.MaxAnnotateRequestBytes`) take their value from the engine
defaults, not from the bounds of the hub's engine. A hub that builds its
engine with a smaller input bound refuses a request that the device
accepted, and the device reports the refusal by its wire code, not by its
cause. For a query the hub answers `CodeInternal`, so `ohya sql --remote`
reports `query_failed` and a device-side record counts `sql_error`; a
local engine with that bound reports `query_too_large` and `rejected`.
For an annotate request the hub answers `CodeRejected`, so the device
reports `annotate_rejected`, the code that a local engine with that bound
reports. Build the hub's engine with the default input bounds; `serve`
does.
