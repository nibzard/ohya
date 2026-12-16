# Ohya Cloud implementation plan

**Offer developers a searchable, managed ohya hub for $5 per month, with incremental device sync and an optional local copy.**

A developer should be able to subscribe, pair a device, and search yesterday’s session while the machine that produced it is asleep. Existing ohya users should be able to bring their history, including sessions whose original files have disappeared. New users should be able to start directly in the cloud. The first release builds on the hub that already accepts authenticated uploads, runs bounded queries, and records annotations. Ohya operates that hub for the subscriber. The local app handles enrollment, shows when the hub last received data, and provides an export path back to self-hosting. The customer should understand the checkout price, included storage, data location, and recovery window before moving any history.

The pilot must answer two questions before public launch. Can one operator recover a failed host containing many customers’ hubs without mixing their data or restoring revoked access? Can the service absorb the cost of indexing, support, tax, and payments within the price ceiling? A 21.3 GB hub previously compressed to 3.81 GiB, but an unthrottled copy stalled live queries. Cheap archive capacity alone cannot answer either question. Build the first deployment in one region, measure a representative 20–30 GB workload, and rehearse a restore on another host. Add local read replicas once the team has demonstrated safe recovery and incremental catch-up. The prices and launch gates below are planning assumptions as of 2026-12-08. [Observed backup behavior](../notes-archive-2026-12-16.md) · [Engineering principles](../MANIFESTO.md)

## Table of contents

1. [Product and enrollment](#product-and-enrollment)
2. [Deployment and ownership](#deployment-and-ownership)
3. [Writes, replication, and migration](#writes-replication-and-migration)
4. [Recovery and security](#recovery-and-security)
5. [Billing and account lifecycle](#billing-and-account-lifecycle)
6. [Operating limits and measurements](#operating-limits-and-measurements)
7. [Delivery milestones](#delivery-milestones)
8. [Annex A. Business plan](#annex-a-business-plan)

## Product and enrollment

| Deployment | Write authority | Available reads |
| --- | --- | --- |
| Self-hosted | User’s hub | Existing local and remote search |
| Cloud only, first release | Managed hub | Remote search from paired devices |
| Cloud with local replica, second release | Managed hub | Remote search and offline search through the last applied commit |
| Local primary with hosted replica, future option | User’s hub | Hosted reads through the last replicated commit |

1. Offer **Connect to Ohya Cloud** during setup and as a dismissible action when local history grows. Determine size locally. Show the region, price, storage allowance and migration estimate before consent.
2. Open hosted checkout in the browser. Associate checkout with the authenticated account and an opaque pending enrollment ID. A successful browser redirect may show progress. Verified payment state authorizes provisioning.
3. Create or resume the account’s hub. Show a short-lived, single-use invitation. Reuse the current secret-input pairing flow and issue a distinct revocable credential for each device. A coding agent can poll structured status without handling a permanent account secret.
4. For an empty installation, start incremental upload. For an existing hub, offer the migration procedure below. Show import progress, pending bytes, last acknowledgment and any source gap.
5. Offer **Keep a local copy** after replica support passes acceptance. Show the last applied time and local disk requirement. Expose cloud and local query freshness to agents as well as people.

Keep billing identity, logical hub identity, device identity and physical host assignment distinct. One subscription initially entitles its owner to one managed hub. A device can recognize an enrolled replica by hub ID and generation. Independent hubs require separate connection profiles and checkpoint directories. [Current pairing and remote query behavior](../ARCHITECTURE.md) · [Command reference](../docs/reference.md)

## Deployment and ownership

| Component | State it owns | Initial implementation |
| --- | --- | --- |
| Account and provisioning service | Account, subscription reference, entitlement, hub ID, generation, host assignment, job state | One small service with transactional metadata and a retryable worker |
| Tenant hub | Sessions, Events, Sources, committed Cursors, annotations, search index | Existing Go binary, one sandboxed process and SQLite database per customer |
| Tenant state directory | Device registry, hub transport identity and configuration | Separate encrypted storage and filesystem permissions per hub |
| Recovery storage | Versioned snapshots, committed changes and manifests | Private Backblaze B2 bucket through its S3-compatible interface |
| Client | Device credentials, local source checkpoints, optional replica position | Existing uploader and remote query paths plus explicit enrollment and replica status |

Keep the provisioning service out of transcript and query traffic. Existing devices dial their assigned hub through Tailcat. Preserve or deliberately rotate the saved transport identity on host moves. Measure relay bandwidth before setting service limits. Database migrations belong to the owning hub. Route customer support and billing actions through the account service.

Assign each hub one active writer. Serialize provisioning and moves by hub ID. Enforce unique provider subscription IDs and provisioning job IDs. Retried jobs resume from durable steps. A host assignment alone cannot fence a partitioned writer. Before starting a replacement, verify that the infrastructure has stopped or isolated the old writer. Leave the hub unavailable if fencing is uncertain. Persist generation changes durably before issuing the new assignment.

## Writes, replication, and migration

**Device upload.** Keep the existing Source and Batch protocol. A device sends records starting at its acknowledged byte offset. The hub validates ownership, commits the batch transaction and returns an Acknowledgment. Retries reuse the same offsets. A disconnected device catches up from its retained source files. Report gaps when files have expired or changed. An acknowledgment describes durability on the primary. Track off-site recovery lag separately. [Sync protocol](../docs/sync-protocol.md)

**Hub replication.** Seed a consistent snapshot with its exact committed replication position. Then transfer ordered committed changes. A device cursor cannot represent annotations, purges, schema changes or updates to derived search data. Evaluate Litestream page replication on the actual SQLite build, including the full-text search tokenizer. Keep the primary on local SSD. Measure changed page bytes during normal ingest, purge, schema migration and re-derivation. Compare these with original upload bytes. [Litestream architecture](https://litestream.io/how-it-works/)

**Replica contract.** Bind the seed to hub ID, generation, database format, schema version, position and checksum. Authorize downloads per hub. Authenticate each artifact and apply only complete, contiguous transactions. Persist the applied position with the corresponding database state. Test crashes between applying pages and publishing that position. Readers must see one consistent commit. On a gap or incompatible generation, build a fresh copy separately and switch after validation. A disconnected replica serves its last complete state and displays its age. Annotation writes reach the primary when connected. Ordinary replica credentials must exclude administrative keys.

**Migration from self-hosting.**

1. Check compatible binaries, versions, local staging space, cloud quota and source identifiers. Report estimated transfer size. Preserve the existing hub for recovery.
2. Start change capture and take a consistent seed at a known position. Copy the seed in resumable parts and verify it on the target.
3. Apply later changes while devices continue to use the old hub. Keep the destination closed to customer writes.
4. Pause all local writers, including ingestion and annotations. Drain outstanding transactions. Copy final changes and matching registry and identity state through an authenticated transfer.
5. Verify the final position, database integrity, search index, source cursors, annotations, purge records and authorized devices. Fence the old writer and switch the assignment.
6. Reconnect devices. Confirm remote search, annotation and the next acknowledged upload. Before the new primary accepts writes, rollback can reopen the old hub after fencing the destination. After new writes, a return move requires another synchronized handoff.

Devices whose logs have expired may have history available only in the old hub. Migration acceptance must include that case. Rehearse export and return to self-hosting using a compatible binary. [Recovery guide](../docs/release-operations.md#backup-and-restore)

## Recovery and security

- **Backup publication.** Publish a versioned manifest after all referenced encrypted objects are durable and verified. Include hub ID, generation, position, schema version, object lengths, integrity digests and key reference. Retain every object needed by a retained restore point. Clean interrupted uploads separately. Bound snapshot concurrency and reserve local staging space.
- **Encryption and access.** Encrypt transport, live volumes and off-site copies. The managed hub must read session content to index and search it. State this in onboarding. Restrict key access to the owning workload and audited recovery operators. Separate backup write, restore and deletion permissions. The current Litestream v0.5 documentation reports that built-in age client-side encryption is unsupported. Validate the selected encryption and key recovery path before uploading customer data. [Litestream encryption](https://litestream.io/reference/config/#encryption)
- **Tenant isolation.** Run each hub under an isolated identity with access to its own files. Bound memory, CPU, disk use, query time and concurrent requests. Keep registry checks on every authenticated operation. Test cross-account invitation reuse, direct object access, stale credentials, administrative actions and quota exhaustion. Keep SQL, transcripts, device secrets and raw paths out of shared logs.
- **Restore.** Fence the failed host. Restore the database plus matching registry and transport state in isolation. Verify integrity, full-text search, source positions and annotations. Reconcile revocations and purge decisions newer than the restore point before serving. Keep a separately durable record of those decisions or require explicit owner recovery if they cannot be established. Test restoring keys after loss of the original host.
- **Loss window.** Record the last off-site recoverable commit and display lag. Restore drills must measure time to first working hub and time to recover all tenants on a failed host. Set public recovery objectives from those results. Device replay can recover some later source events. Annotations and expired sources can have no replay path.
- **Retention and deletion.** Define and disclose the restore window, expiry of old backups, and export period before paid enrollment. A pilot starting policy is seven daily recovery points plus increments needed to restore them. Measure retained bytes before adopting it. A purge stops live access and future replay. Document when older backup copies expire. Revocation stops future access, while previously downloaded local copies remain under the device owner’s control.

## Billing and account lifecycle

Use Polar hosted checkout with tax-inclusive prices. Keep provider code in the provisioning service. Record provider event IDs and validate webhook signatures against the original request body. Persist the event before acknowledging receipt. Reconcile webhook state with Polar after delayed, duplicated or out-of-order deliveries. Use a background retry for failed provisioning so a successful payment creates at most one hub.

| Event | Required behavior |
| --- | --- |
| New paid subscription | Create entitlement once, allocate capacity, initialize hub, offer pairing |
| Renewal or payment retry | Update the paid-through date monotonically from verified subscription state |
| Cancellation | Show end of paid access, export instructions and the published deletion date |
| Payment failure | Show a published grace period and billing recovery action. Preserve existing data during grace |
| End of access | Stop new ingestion, expose an authenticated export during the published export window, then delete under the retention policy |
| Refund, dispute or mistaken suspension | Reconcile account state, record operator action, and test reinstatement without creating another hub |

Choose grace and export durations before charging customers. Keep failed payment, failed provisioning and full storage distinct in the app. A temporarily full hub rejects new data without advancing device checkpoints. Warn early, show the last protected cursor, and offer owner-controlled export or purge. [Polar merchant of record](https://polar.sh/features/merchant-of-record)

## Operating limits and measurements

Start with one region and add hosts as measured capacity fills. Reserve disk for the write-ahead log, migrations, staging and recovery. Serialize expensive maintenance across tenants on a host. Apply admission limits before allocating resources. Use a stable placement record so adding a host does not move healthy hubs unnecessarily.

Measure paid accounts per host, concurrent active hubs, database and backup bytes, busiest-hour disk latency, upload acknowledgment latency, query latency, peak memory, backup lag, replica lag, support minutes and restore duration. Report median and 95th percentile latency by workload. Separate steady state, initial import and maintenance periods. Use tenant-safe aggregate metrics for fleet operations.

Build synthetic 20–30 GB fixtures with representative source sizes, annotations and search indexes. Capture a single-hub baseline, then test 30, 40 and 50 tenants with staggered and simultaneous imports. Run queries during backup and re-derivation. Fill one tenant to quota. Kill a writer after commit but before acknowledgment. Interrupt a seed transfer, expire a replica’s history, lose a host and replay a cancellation webhook. Record results with binary version, hardware, corpus and concurrency. The pilot owner must approve explicit latency and recovery thresholds before the run. Preserve failed runs for comparison.

## Delivery milestones

| Order | Work and repository entry points | Evidence required to finish |
| --- | --- | --- |
| 1. Baseline and contracts | Read the manifesto, sync protocol, store backup tests, registry and setup code. Write a decision record for identity, acknowledgment scope, recovery objectives and tenant isolation. Define the cost workbook inputs. | Reproducible single-hub baseline, threat review, agreed pilot limits and dated supplier quotes |
| 2. Hosted primary | Package the existing serve command. Build placement and provisioning with synthetic accounts. Reuse device pairing and remote query. | Two isolated tenants pass upload, search, annotation, revocation, restart and cross-tenant denial tests |
| 3. Off-site recovery | Test committed-page capture, key recovery, retention and restore on a replacement host. Add lag monitoring and a recovery runbook. | Verified restore with the original host unavailable, including post-backup purge and revocation cases |
| 4. Enrollment and billing | Add Polar sandbox checkout, reconciliation, eligibility checks and app status. Add quota and export handling. | Duplicate payment events yield one hub. Cancellation, payment failure and export complete in a sandbox rehearsal |
| 5. Migration and paid pilot | Implement seeded migration, final write handoff and self-hosted export. Run fleet load tests and a whole-host restore. | A populated hub migrates without losing historical sessions. Actual delivery cost and service limits meet the published pilot terms |
| 6. Optional local replica | Implement read-only enrollment, authenticated delta delivery, offline reads and staged reseeding. | Offline restart, long disconnect, incompatible generation and interrupted apply preserve consistent reads |
| 7. Expansion | Review real occupancy, payment mix, tax, support, replication costs and failure drills. | Approve broader enrollment only when the observed contribution margin meets the target and recovery meets the published window |

For each milestone, make a focused change and commit after checks pass. Use existing store, uploader and remote endpoint tests as fixtures. Model writer handoff, retry, durable acknowledgment and authorization changes with TLA+ and TLC. Check invariants for one authorized writer, no cross-tenant access, and no acknowledgment beyond a durable commit. Include a crash, network partition and old writer reconnect in the model. Run the repository’s required checks and update the operations guide alongside each shipped behavior. [Architecture](../ARCHITECTURE.md) · [Formal models](../tla/README.md)

## Annex A. Business plan

**Customer and offer.** Sell to individual developers who use several coding agents or devices and want searchable history while their own hub machine is offline. Keep self-hosting available. Offer managed enrollment from the local product. Measure the path from offer shown to checkout, first paired device, first successful search and renewal. Record counts with consent and avoid transcript-based marketing. A local replica and usable export give subscribers a practical exit path.

| Offer | Checkout total including applicable tax | Entitlement |
| --- | --- | --- |
| Standard monthly | $5 | One managed hub, incremental sync, remote search, recovery, published quota |
| Standard annual | $60 | Same service, billed once per year |
| Founders annual | $30 | Same entitlement, 50% off standard annual pricing while the original subscription renews |

Use a capped, private Polar discount link for founders. Define the cohort size from an approved acquisition budget. Cost the discount over expected paid lifetime and close new redemptions when the cap is reached. The modeled founders offer misses the per-account margin target. If every account must meet that target, defer the offer. If the owner accepts an acquisition expense, include the cohort in the blended margin calculation. [Polar discounts](https://polar.sh/features/discounts)

**Cost model.** Treat the requested 100% markup as a 50% contribution margin on revenue after customer tax. Divide the fixed cost of a host by the number of paying subscribers assigned to it, including idle capacity in the fleet calculation. Count backup storage, traffic, payment and payout costs, recovery capacity and direct support. Separately budget engineering and other fixed company expenses.

| Input per month | Pilot assumption |
| --- | --- |
| Host plus 2,048 GB of added local SSD | About $55.95, using €26.92 for the host, €0.012 per added GB and $1.0865 per euro |
| Host cost per subscriber | $1.12 at 50 paying subscribers. At 30 it rises to $1.87 |
| Live allowance | Test 30 GB indexed per account. Fifty full accounts use 1,500 GB before temporary space |
| Retained compressed backup data | Model 20 GB per subscriber across restore points. Measure change volume and retention |
| B2 storage | About $0.14 per subscriber at $6.95 per TB-month |
| R2 alternative | $0.30 at $0.015 per GB-month, with free direct egress |
| Operations allowance | $0.40 per subscriber for support, monitoring, requests, traffic and recovery capacity. Validate against actual spending |
| Total delivery cost before payment fees | About $1.66 per subscriber at 50 accounts using B2 |

The host quote assumes a 12-month term. Local storage stays with the host. A spare host, a large restore, low occupancy or support calls can consume the allowance. Amazon S3 is an alternative recovery destination. The earlier $4 estimate for 50 GB of AWS block storage refers to a different live-storage deployment. Verify current quotes and tax treatment before committing spend. [Netcup servers](https://www.netcup.com/en/server/vps) · [Local storage](https://www.netcup.com/en/server/local-block-storage) · [B2 pricing](https://www.backblaze.com/cloud-storage/pricing) · [R2 pricing](https://developers.cloudflare.com/r2/pricing/) · [AWS block storage](https://aws.amazon.com/ebs/pricing/)

**Tax-inclusive example.** Assume 25% value-added tax (VAT), a non-US card, Polar Starter and 50 subscribers per host. Polar handles customer tax collection and remittance. Its example fee schedule charges 5% plus $0.50 on the checkout total, with an additional 1.5% for non-US cards. Calculate monthly equivalents from the actual billing interval. Exclude payout and conversion fees from this illustration and include them in the launch decision. [Polar fees](https://polar.sh/docs/merchant-of-record/fees) · [Tax handling](https://polar.sh/features/merchant-of-record)

| Monthly equivalent | Standard monthly | Standard annual | Founders annual |
| --- | ---: | ---: | ---: |
| Customer pays | $5.00 | $5.00 | $2.50 |
| Revenue after VAT | $4.00 | $4.00 | $2.00 |
| Checkout fee | $0.83 | $0.37 | $0.20 |
| Delivery | $1.66 | $1.66 | $1.66 |
| Contribution before payout fees | $1.52 | $1.98 | $0.14 |
| Contribution margin | 38% | 49% | 7% |
| Maximum delivery cost for 50% margin, before payout fees | $1.18 | $1.63 | $0.80 |

Figures use unrounded inputs. For each sale, divide the inclusive checkout price by one plus the applicable tax rate. Subtract the actual checkout fee and direct costs from that revenue. For the fleet, divide total contribution by total after-tax revenue. Weight by actual sales across countries, billing intervals, refunds and founder redemptions. If delivery misses the ceiling, reduce the indexed allowance or improve measured host utilization before expanding. A cheaper preservation service with local indexing is a separate fallback offer. Confirm that customers still want that product before building it.

**Release decision.** Start with a bounded pilot and publish the dollar cap, retention and export terms. The owner selects the enrollment limit, region, operational targets and founder subsidy budget before accepting money. Expand when real receipts and costs demonstrate at least 50% contribution margin under the chosen cohort policy, and a tested recovery procedure preserves the service promise. Record the decision with workload, date, sample size and unresolved risks.
