# Contributing

Read docs/MANIFESTO.md and AGENTS.md first. Go 1.27.3 or later, CGO and a C
compiler are required (on macOS, install Xcode Command Line Tools; on
Debian or Ubuntu, `sudo apt install build-essential`). The Go
minimum comes from the pinned transport dependencies, `tailscale.com`
and `github.com/tailscale/tailcat`
([ADR 0011](docs/adr/0011-tailcat-address-transport.md)); with the default
GOTOOLCHAIN=auto the toolchain is fetched as needed. SQLite is bundled in
the driver. From the repository root:

```sh
make check  # gofmt, tests and vet, with FTS5 enabled
make build  # bin/ohya
./bin/ohya
```

`make bench` runs the ingestion and retrieval benchmarks over
deterministic synthetic corpora for each agent format (raise the volume
with `OHYA_BENCH_MIB`);
the measured limits and how to reproduce them are documented in
[docs/performance.md](docs/performance.md). Two performance regression
tests run as part of `make check`, and so does the recall evaluation
guard: `internal/recalleval` replays the synthetic question set in
[testdata/recall/](testdata/recall/README.md) through the `sql` tool
engine and fails when a known answer leaves the top 10. To compare commits instead of single
runs, `make bench-save` writes a repeated run (default 10 per benchmark)
and `make bench-diff BASE=<old> NEW=<new>` prints the benchstat table
between two saved runs. Use the same development machine for both
runs. See [Tracking across commits](docs/performance.md#tracking-across-commits).

The core transport tests run on Linux and macOS, including pairing, remote
queries, live appends, hub restarts, device rebinds, and revocation. They
run their own local DERP relay and keep synthetic state under
`/tmp/ohya-e2e-*`. To run those tests directly:

```sh
go test -tags sqlite_fts5 -timeout 10m -count=1 -v ./cmd/ohya \
  -run '^(TestServeJoinEndToEnd|TestJoinRebind|TestHubRestartReconnect)$'
```

The development environment runs the full checks:

- Run `make check`, `make check-race`, and `make tla` locally.
- Run `make check-packaging` for packaging changes.
- Run `make check-macos` on a Mac for menu bar changes.
- Fetch tags before release checks so
  `TestReleasedSchemasMatchPublishedTags` can verify released schemas.

For individual Go commands, use `-tags sqlite_fts5` for tests and vet so
the bundled SQLite includes FTS5. GitHub has one optional Linux check
under **Run workflow**. Pull requests, releases, and benchmarks use the
local checks. See [release operations](docs/release-operations.md) for
the archive and app qualification procedure.

Migrations are versioned SQL files under `internal/store/migrations/NNN_name.sql`;
the runner applies them in order and records checksums in `schema_migrations`.
Never rewrite or delete an applied migration — add a new file instead, and keep
connection pragmas in `internal/store` code rather than migration SQL (see DB.md
for the upgrade policy). TLA+ models cover sync and authorization.
Run `make tla` to check them with TLC (Java 11 or later).
See tla/README.md for the checked properties and assumptions. Use synthetic,
non-sensitive fixtures in `testdata/`.
Fuzz targets run their seed corpus in `make check`. For deep fuzzing, run one
target at a time, for example
`go test -tags sqlite_fts5 -run '^$' -fuzz=FuzzReadFrame ./internal/hubsync`.
Do not commit session transcripts or credentials. See BACKLOG.md for work order.


## Command implementation


## Code comments

Never write explanatory comments in code. Use clear names and simple
structure. Keep contracts and design rationale in documentation:
`ARCHITECTURE.md`, `DB.md`, the ADRs under `docs/adr/`, the format notes
under `testdata/`, and `tla/README.md`. Preserve required machine
directives, legal notices, and immutable historical files. Preserve
comment text when it is input data, including test fixtures.

`make check` runs `go run ./cmd/commentcheck`, which parses every Go file in
the repository with the standard Go parser and fails on each comment that is
not an approved directive. It covers test files and files for other platforms. It skips
`testdata`, `vendor`, and directories whose names start with `.` or `_`,
as the Go tool does. Add `-inventory` to list every comment with its
package and classification instead of failing.

Approved exceptions:

| Path | Comment | Reason |
|---|---|---|
| `internal/store/migrate.go` | `//go:embed migrations/*.sql` | Embeds the migration files in the binary |
| `internal/store/migrations/*.sql` | SQL comments | Applied migrations are immutable, and their checksums cover the comment bytes |
| `testdata/` | Comment text in fixtures | Fixtures are parser input |
| `internal/memory/*_test.go` | SQL comments inside string literals | Test input for the statement scanner |

To approve a new directive, add its exact prefix to `approvedDirectives` in
`cmd/commentcheck/main.go` and add a row to this table with the reason.
