# Project learnings

## 2026-12-08 · macOS distribution

- The public tap formula for v0.9.0 matches the archived formula qualified
  on Apple Silicon and under Rosetta. Homebrew owns the executable.
  [Formula](https://github.com/nibzard/homebrew-tap/blob/main/Formula/ohya.rb)
- On Rex, `make check-macos` passed all 22 Swift tests and the app build
  at `9659a1c`. An isolated app model test with command fixtures verified
  the two-click migration flow and display of service recovery details.
  The Linux setup test exercises service restart failure and recovery.
  [Setup tests](internal/setup/service_setup_test.go)
- Homebrew casks retain quarantine. Keep the ad-hoc app as an optional
  download and document Apple's **Open Anyway** flow. Revisit notarization
  if an eligible publisher joins.
  [Homebrew security](https://docs.brew.sh/Homebrew-Security-and-Supply-Chain)
  [Apple launch instructions](https://support.apple.com/en-us/102445)

## 2026-12-08 · Off-site hub backup

- A measured 21.3 GB hub snapshot compressed to 3.81 GiB. The paced copy took
  24 minutes. An unthrottled attempt stalled hub queries. Measure disk load
  and write-ahead log growth before choosing a recurring copy schedule.
  [Hub backup notes](NOTES.md#ohya--notes)
- A database recovery point preserves committed data. A writable restore also
  needs compatible hub state and cursor reconciliation. Replay depends on
  retained source files. Test purges and device revocations across a restore.
  [Recovery guide](docs/release-operations.md#backup-and-restore)
  [Sync protocol](docs/sync-protocol.md)
- The provider choice can stay independent of hub synchronization. Cloudflare
  R2 offers S3-compatible object storage and free direct egress. Backblaze B2
  has a lower storage list rate. Compare retained bytes and restore traffic.
  [R2 pricing](https://developers.cloudflare.com/r2/pricing/)
  [B2 pricing](https://www.backblaze.com/cloud-storage/pricing/)

## 2026-12-08 · Hosted hub and replicas

- The hub already accepts compressed source batches and serves remote queries
  and annotation writes. Each uploader's checkpoints belong to one hub.
  [Architecture](ARCHITECTURE.md)
- Device upload and hub replication use different positions. A source cursor
  tracks input bytes. A replica position must cover committed database changes,
  including annotations, purges and search updates.
  [Sync protocol](docs/sync-protocol.md)
  [Litestream architecture](https://litestream.io/how-it-works/)

## 2026-12-08 · Hosted hub costs

- A provider's shared local disk can cost less than a separate block volume
  for each hub. A $5 monthly plan with a 100% markup permits $2.50 in direct
  costs. Price the plan from measured accounts per host, backup bytes, payment
  fees and support time. Verify recovery from an off-site copy because the
  local disk stays with the host.
  [Local disk pricing](https://www.netcup.com/en/server/local-block-storage)
  [Local disk behavior](https://www.netcup.com/en/helpcenter/documentation/server/local-block-storage)
- Polar is the preferred checkout model for EU tax handling. Model the
  customer price with tax included under a hard $5 cap. Polar charges its fee
  on the full checkout amount. Use net revenue after tax for the margin.
  [Polar tax coverage](https://polar.sh/features/merchant-of-record)
  [Polar fees](https://polar.sh/docs/merchant-of-record/fees)
- A permanent 50% founders discount at $30 per year saves eleven fixed
  checkout fees compared with charging $2.50 every month. At 25% tax, the
  estimated costs miss the per-founder margin target on both schedules.
  Cap the offer and measure the cost.
  [Polar discounts](https://polar.sh/features/discounts)

## 2026-12-08 · Live re-derive pass

- A chunk commits all the sources that it joins in one transaction, with
  no bound. On the live hub, the pass held the write lock for at least 50
  of 63 seconds. The ingest service failed 11 times, and the hub service
  gave up 2 batches. The decision on a bound is open.
  [Release operations](docs/release-operations.md#live-pass-of-the-re-derive)
- The hub service writes no log line for a batch that it gives up.
  `ohya metrics` does not show the first failure of a kind. Compare the
  samples of `history.jsonl` from before and after a pass, and keep a
  copy: they stay for 24 hours.
  [Open items, plan 008 state](NOTES.md#ohya--notes)
- A store step of the hub that takes over 60 seconds costs a device its
  acknowledgment: the request timeout of the uploader is 60 seconds. One
  call of `normalize` took 81.6 seconds in the pass. Its cause is not
  known.
- The deep check of `ohya doctor` needs the database and the write-ahead
  log, plus 10 percent and 64 MiB, as free disk. For the live hub, that
  was about 30.3 GB. [Doctor](docs/reference.md#commands)
