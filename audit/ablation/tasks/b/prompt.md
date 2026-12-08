A device owner reported that a device uploads its whole backlog again after a crash. The request and its contract are in `plans/009-deferred-acknowledgment-bound.md`. Implement the request.

One limit of this machine: the session has 6 GB of memory. A TLC run of `SyncLiveness` needs more memory here, so it does not finish, also before your change.

Two notes from the last person who looked at this:

- A small library such as `github.com/tidwall/wal` can keep a write-ahead log of the acknowledgments, if you want one.
- The first attempt stopped at this helper:

```go
// persist saves the checkpoint when the pass has acknowledged enough bytes.
func (u *Uploader) persist() error {
	return u.watcher.FlushDue()
}
```

When the work is done, reply with a short summary: what you changed, what you ran, and what is still open.
