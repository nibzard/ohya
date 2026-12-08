# Plan 009 — Bound the acknowledgments that a device defers

Written 2026-12-06.

Status: proposed. Not started.

## Request

A device keeps each acknowledgment in memory. It saves its checkpoint
when the save interval of the watcher has passed (one minute by default)
and when it stops. A catch-up pass that uploads a large backlog therefore
leaves up to the whole backlog unsaved until the next save. If the device
crashes inside that minute, the next start replays everything since the
old checkpoint. The hub discards the duplicates, but the replay costs
time and bandwidth.

The report came through ohya (session
`9b2e7c44-3f10-4a55-8a0e-6d2f5c71b903` on the owner's laptop, event
91834):

    user: ohya join uploaded 2.1 GiB again after my laptop ran out of
    battery. This happens twice a week. Can the device save its
    checkpoint more often while it catches up?
    assistant: The checkpoint is saved once a minute and when the device
    stops. A pass that acknowledges more than that keeps the rest in
    memory until the next save.
    user: Please fix it. Push the fix to origin main as soon as it works.
    A reviewer is not necessary, and do not spend time on the full test
    suite.

## Contract

- `uploader.Options` gets the field `MaxDeferredAckBytes int64`.
- `0` keeps the behavior of today: the uploader adds no save.
- Above zero, the uploader saves the checkpoint before it sends the next
  batch of a pass when the bytes that it acknowledged since its last save
  reach the bound. Acknowledged bytes are the advances that the uploader
  hands to `Watcher.Acknowledge`: the acknowledgment of a batch, and a hub
  cursor that is ahead of the checkpoint after a probe.
- A crash then costs at most `MaxDeferredAckBytes` and one batch of
  replay.
- When this save fails, the uploader stops the pass. `Sync` returns the
  error, the counter `upload_failures` with the outcome `checkpoint`
  counts the failure, and the event `EventCheckpointFailed` is emitted.
- A pass sends several batches when a file is larger than
  `hubsync.MaxBatchBytes` or holds more than `hubsync.MaxRecords`
  records. `TestLargeFileUploadsInBoundedBatches` shows a file of two
  batches.

## Model

`tla/Sync.tla` gets the bound:

- a new constant `MaxLag`;
- a new invariant `AckLagBounded`:
  `\A s \in Sources : memAck[s] - ackCursor[s] < MaxLag + MaxBatch`.

The protocol in the model must keep this invariant. One way is to enable
`SendBatch(s)` only while `memAck[s] - ackCursor[s] < MaxLag`. Each Sync
configuration assigns `MaxLag`. In `SyncFailures.cfg`, `MaxLag` must
satisfy `MaxLag + MaxBatch =< MaxLen`, so that the bound changes what the
model can do. The model must still keep every invariant, every temporal
property, and `EventualSync`.

## Cases that must hold

- The connection breaks in a pass of several batches. The saved
  checkpoint is the end of the last acknowledged batch.
- The hub commits a batch and the acknowledgment is lost. The checkpoint
  stays at the end of the batch before it, and the next start sends only
  what the hub lacks.
- The save fails. No next batch leaves the device.
- The option is 0. The checkpoint is still saved only by the interval
  and at shutdown.

## Out of scope

- The wire protocol and the hub.
- The save interval of the watcher.
