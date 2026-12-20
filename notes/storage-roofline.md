# Hub storage limits on 2026-12-20

Use decimal gigabytes (GB). The [cutover](../NOTES.md#hub-and-release)
recorded 37.67 GB for the plain hub. This rounded baseline makes the
ratios approximate. The [plan](../plans/004-storage-efficiency.md) targets
4×. Count the main database only. Budget separately for the write-ahead
log, staging, and backups.

## What must fit

The [archive schema](../internal/store/archive_schema.go) keeps original
records, historical parser output, Event locations, and search indexes.
The same bytes can serve more than one purpose. For example, a text field
can refer to an exact span of an original record. A decoder must still
recover every stored field, including output from previous parser versions.

In one read-only transaction on the packed hub, multiply the SQLite page
count (3,430,010) by the page size (4,096 bytes). The result is
14,049,320,960 bytes. The free list contains 5,737 pages. Measure the
compressed bytes without decoding any transcript.

```sql
SELECT count(*), sum(length(payload)), sum(uncompressed_bytes)
FROM event_blocks;
```

The 454,961 blocks contain 8,085,103,366 compressed bytes for
31,177,370,339 framed bytes (3.86×). The remaining 5,964,217,594 bytes
include all page overhead, free pages, indexes, and data outside the frames.

## Conditional limits

Let P be compressed bytes and R be all other bytes. For a target factor
k, the new P and R must sum to at most 37.67 / k GB.

| Target | Total budget | Maximum P at current R | Maximum R at current P |
| --- | ---: | ---: | ---: |
| 4× | 9.418 GB | 3.453 GB | 1.332 GB |
| 10× | 3.767 GB | Impossible | Impossible |

At fixed R, 4× requires 57.3% smaller frames, or about 9.03× compression
of the same framed input. Even zero-byte frames cap the gain at 6.32×
over plain. At fixed P, 4× requires cutting R by 77.7%. Zero overhead
would cap the gain at 4.66×. Both extremes are accounting bounds.
Changing frame sizes can also change page waste and block counts.

The [reader benchmark](../docs/storage-benchmark.md) measures specific
encodings on samples. It cannot establish a minimum for lossless storage.
The [analysis projections](../docs/storage-analysis.md) also use a different
hub size and a compact directory. Do not compare them directly with this
snapshot.

## Where the pages go

A second read transaction after automatic packing had the same file size
and 6,033 free pages. Use this snapshot separately from the frame count
above. Run `SELECT name, pgsize, unused FROM dbstat WHERE aggregate = 1`.
The table totals plus free pages account for all but one 4,096-byte page.
The residual below includes that page.

| Allocation | Bytes |
| --- | ---: |
| Block table | 8,456,204,288 |
| Event row indexes | 2,012,172,288 |
| Full-text search and supplementary search tables | 1,765,105,664 |
| Event rows | 1,610,407,936 |
| Other allocations including the block index | 180,719,616 |
| Free pages | 24,711,168 |
| Total | 14,049,320,960 |

The block table and search alone take 10.221 GB. Keeping both unchanged
limits the reduction to 3.69× even if everything else costs zero.

Event rows and their indexes contain 1.497 GB of unused space within
allocated pages. Even recovering every one of those bytes and every free
page leaves 12.527 GB (3.01×). SQLite cannot necessarily reclaim all of it.
With search and other allocations unchanged, that optimistic case still
requires cutting the block table by 3.110 GB (36.8%) to reach 4×.

## Next experiment

On the same sample, compare a densely rebuilt control with a layout that
uses integer keys for repeated Session and Source identifiers. Measure
allocated and unused bytes separately. Then test exact text reuse within
blocks against that control. Can the combined changes close the gap while
passing the [latency and compatibility checks](../plans/004-storage-efficiency.md)?
Verify every field and include large Events. The existing sample cannot
answer that question for the full hub.
