# Contributing

Read MANIFESTO.md and AGENTS.md first. Go 1.27.3 or later, CGO and a C
compiler are required (on macOS, install Xcode Command Line Tools; on
Debian or Ubuntu, `sudo apt install build-essential`). The Go
minimum comes from the pinned transport dependencies, `tailscale.com`
and `github.com/tailscale/tailcat`
([ADR 0011](docs/adr/0011-tailcat-address-transport.md)); with the default
GOTOOLCHAIN=auto the toolchain is fetched as needed. SQLite is bundled in
the driver. From the repository root:

```sh
make check  # every commit gate of the Makefile check target
make build  # bin/ohya
./bin/ohya
```

`make bench` runs the ingestion and retrieval benchmarks over
deterministic synthetic corpora for each agent format (raise the volume
with `OHYA_BENCH_MIB`); `make ingest-stages` runs the ingestion stage
harness of `TestIngestStageAttribution` at 32 MiB (`STAGE_MIB`) and fails
below its two rate floors, while `make check` runs the same harness
at 4 MiB with its integrity assertions and no rate floor;
the measured limits and how to reproduce them are documented in
[docs/performance.md](docs/performance.md). Two performance regression
tests run as part of `make check`, and so does the recall evaluation
guard: `internal/recalleval` replays the synthetic question set in
[testdata/recall/](testdata/recall/README.md) through the `sql` tool
engine and fails when a known answer leaves the top 10 or does not hold its pinned rank. To compare commits instead of single
runs, `make bench-save` writes a repeated run (default 10 per benchmark)
and `make bench-diff BASE=<old> NEW=<new>` prints the benchstat table
between two saved runs. Use the same development machine for both
runs. See [Tracking across commits](docs/performance.md#tracking-across-commits).

Two stack workloads of [docs/performance.md](docs/performance.md) have a
target of their own and stay out of `make check`. `make freshness-load`
runs `TestFreshnessSmoke` with a light loaded configuration: a second
device, a backlog writer, and one query round per second
(`FRESH_DEVICES`, `FRESH_DEVICE_MIB`, `FRESH_BACKLOG_BPS`, and
`FRESH_QUERIES_EVERY` set the load). Run it after a change to the device,
backlog, or query paths of the harness. `make workload-import` runs
`TestWorkloadImport`, the initial-import and restart workload; it
generates the import fixture and takes minutes.

The core transport tests run on Linux and macOS, including pairing, remote
queries, live appends, hub restarts, device rebinds, and revocation. They
run their own local DERP relay and keep synthetic state under
`/tmp/ohya-e2e-*`. To run those tests directly:

```sh
go test -tags sqlite_fts5 -timeout 10m -count=1 -v ./cmd/ohya \
  -run '^(TestServeJoinEndToEnd|TestJoinRebindKeepsDevice|TestJoinRebindRevokedRejected|TestJoinRebindDifferentHubRejected|TestHubRestartReconnect)$'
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
Run `make tla` to check them with TLC (Java 11 or later); it runs the
test of the TLC runner first (`scripts/test_run_tlc.py`, `python3`).
The pinned TLC jar is vendored under `tla/vendor/` and checksum-verified on
every run; the runner downloads nothing
([ADR 0007](docs/adr/0007-vendored-tlc-jar.md)).
See tla/README.md for the checked properties and assumptions. Use synthetic,
non-sensitive fixtures in `testdata/`.
Fuzz targets run their seed corpus in `make check`. For deep fuzzing, run one
target at a time, for example
`go test -tags sqlite_fts5 -run '^$' -fuzz=FuzzReadFrame ./internal/hubsync`.
List the targets with
`grep -rn '^func Fuzz' --include='*_test.go' .`.

`TestFixtureGolden` in `cmd/ohya` runs the CLI on each fixture under
`testdata/{claude-code,codex,pi,antigravity}`. It places the fixture at
the default path of its agent in a scratch `HOME`, runs
`ingest --once --json` and two `sql` queries over the sessions and
events, and compares the report with
`testdata/golden/<agent>/<fixture>.txt`. Scratch paths become `$HOME`
and `$STATE`, and source IDs become `<source-id>`. Use it to see a
parser or ingest change in the real command:

```sh
make drive                        # every fixture; reports under drive-runs/<time>/
make drive RUN=codex/malformed-line
make golden                       # rewrite the golden reports; review git diff testdata/golden
```

A new fixture needs `make golden` once. A golden diff is the evidence
of the change: commit it with the code that causes it.
Do not commit session transcripts or credentials.

`make memory-e2e` is the memory verification gate for release claims. It
seeds an isolated hub database with synthetic recorded decisions through the
real ingest path, then a real Claude Code and a real Codex client — launched
headlessly with `CLAUDE_CONFIG_DIR` and `CODEX_HOME` redirected under
`memory-e2e/` — must retrieve the evidence through the `sql` MCP tool and
cite event IDs that resolve in the hub; a later-correction case must return
the corrected value, and a current-context case must be answered without
querying memory at all. The gate never reads `~/.claude` or `~/.codex`; the
clients authenticate from ambient environment variables (`ANTHROPIC_*`, and
`OPENAI_API_KEY` for a one-time `codex login` inside the isolated home), and
all traces stay under `memory-e2e/` (gitignored). It is not part of
`make check`: it needs both CLIs on `PATH`, network access, and credentials.

The gate (`cmd/memory-e2e`) works as follows:

- The ingest subprocess uses a scratch `HOME` and an empty `CODEX_HOME`,
  which also isolates Codex's archive root. Before launching either client,
  the gate verifies the exact fixture source paths, session IDs, and raw
  event records. It aborts on missing or unexpected data.
- The Claude Code fixture holds the explicit decision, and the Codex
  fixture holds the original decision and its later correction. Each
  client must therefore read a decision that the other agent recorded.
  Every marker must match exactly one seeded event, and the stale and
  corrected markers never appear in each other's events.
- The current-context case supplies a release codename in the prompt. The
  codename appears nowhere in the seeded history.
- An answer cites evidence as `evidence: <event-id>`. The last citation
  wins, because models sometimes repeat the instruction first. The gate
  resolves the cited ID through its own session on the `sql` tool.
- Claude Code gets an environment allowlist (`PATH` and `ANTHROPIC_*`), a
  scratch `HOME`, and an isolated `CLAUDE_CONFIG_DIR`.
- Both clients work outside the checkout, so its instruction files and
  skills cannot change a result. `newGate` creates the agent working
  root with `os.MkdirTemp` under the system temporary directory, each
  client runs each case in its own directory under that root, and
  `close` removes the root at exit. The client state and the traces
  stay under `-out`. The Codex check for a `.codex/config.toml` ancestor
  starts from that root: a `TMPDIR` with such an ancestor stops the gate.
- Codex keeps the operator's `HOME`, because a mise shim launcher
  busy-spins when `HOME` is redirected (verified 2026-11-14).
  `CODEX_HOME` still isolates every file that Codex reads or writes.
- Codex 0.169 does not read `OPENAI_API_KEY` by itself. The gate pipes the
  key to `codex login --with-api-key` and never logs it. The login
  rewrites `config.toml`, so the gate then verifies that the `ohya` MCP
  server is still registered.
- Codex runs with `--trust` for the scratch case directory, because it
  gates project MCP servers behind project trust. The trust record stays
  inside the isolated `CODEX_HOME` (verified 2026-11-14).
- Codex also discovers project configuration from the working
  directory. A `.codex/config.toml` in any ancestor of the child's
  working directory is merged over `$CODEX_HOME` and wins on
  server-name collision (verified against 0.169.0), which would point
  the gate's `ohya` server at the machine's real hub whenever the gate
  runs under such a tree. `codex mcp list` reads only `$CODEX_HOME`, so
  the registration check cannot detect this. The agent working root can
  itself sit under such a tree. The gate then moves the Codex children
  to a second scratch directory (`os.TempDir()`, then `/tmp`) that has
  no such ancestor, and it fails fast with the shadowing configs named
  when no clean location exists.
- Codex emits WebSocket fallback error items even on successful runs: the
  wss endpoint rejects API-key auth, Codex falls back to HTTPS, and the
  run completes. The observed message starts with "Falling back from
  WebSockets to HTTPS transport." The trace parser records each error
  item and each top-level `error` event, and keeps reading. That known
  fallback message is report-only in both forms: it is printed in the
  report as a note and never fails a case. Any other error item or
  error event still fails the case, so an unexpected Codex error on a
  release run stays visible.

## Command implementation

- `cmd/ohya` uses only the standard `flag` package. Each command level has a
  `commandSpec` (usage line, description, arguments, flags, examples) and
  one shared template. The flag package's own output is discarded: the
  template renders into a buffer, and the caller sends it to stdout for a
  help request or drops it for a usage error. Flags render with two
  dashes, and a default is shown only when it differs from the zero value
  of its type; string defaults are quoted.
- Local ingestion reads at most 8 MiB per batch. A record larger than the
  batch bound extends the read to its end, up to the record size limit, so
  a batch never splits a record. Ingestion never acknowledges inside
  `ingestSource`; the caller acknowledges the committed cursor afterwards.
- `ohya devices invite` recomputes the hub address from the saved transport
  identity before it issues the registry invitation, so it never issues half
  a join code. The code is `ohya1.<invitation>.<address>`; the address holds
  the pre-shared key, so the code is a secret and never appears in output
  beyond the code line itself.
- The `cmd/ohya` tests run the test binary as a child process. A first
  argument of `child-run` runs the full CLI with the production exit codes.
  `child-serve`, `child-join`, and `child-mcp` run those commands for the
  end-to-end sync test. With `OHYA_MCP_TEST_DB` set, the binary serves
  `ohya mcp`, so the test framework writes nothing to the protocol stream.
  A first argument of `mcp` runs the full CLI too. The bridge accepts only
  that argument, so its test passes the scratch database of the fixture in
  the arguments and sets `OHYA_TEST_FIXTURE_CHILD` for it. With that
  variable set, the binary refuses to run the suite, so a fixture command
  that loses the `mcp` role stops at once.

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
| `internal/setup/pi.go` | `//go:embed pi-extension.js.tmpl` | Embeds the Pi extension template in the binary |
| `internal/store/migrations/*.sql` | SQL comments | Applied migrations are immutable, and their checksums cover the comment bytes |
| `testdata/` | Comment text in fixtures | Fixtures are parser input |
| `internal/memory/*_test.go` | SQL comments inside string literals | Test input for the statement scanner |

To approve a new directive, add its exact prefix to `approvedDirectives` in
`cmd/commentcheck/main.go` and add a row to this table with the reason.

## Repository checks

`make check` runs `go run ./cmd/repocheck`, which parses every Go file
with the same skip rules as `commentcheck` and fails on each finding:

| Rule | Fails on | Fix |
|---|---|---|
| `home-resolution` | `os.UserHomeDir`, `os.UserConfigDir`, `os.UserCacheDir`, or `os.Getenv("HOME")` and `os.LookupEnv("HOME")` outside a non-test file of `package main` | Resolve the path in the command and pass it as a parameter |
| `doc-link` | A relative Markdown link outside code that resolves to no file. URLs, anchors in the same file, and absolute paths are skipped | Correct the path relative to the document |
| `notes-size` | `NOTES.md` larger than 16 KiB | Delete resolved bullets; move durable facts into the documentation |
| `doc-test-name` | A `Test`, `Fuzz`, or `Benchmark` name in a code span or fenced block that names no test function | Use the current name, or drop the reference |

The Markdown rules read the files that `git ls-files` lists, without
`audit/`. `doc-test-name` skips history documents, where an old name is
a fact: `NOTES.md`, `learnings.md`, `brainstorm.md`, files with a date
(such as `notes-archive-2026-12-16.md`, the notes up to that day)
in their name, and ADRs whose status is superseded or rejected.

The `home-resolution` rule keeps every default path in a command, where a test controls
it. The `TestMain` of `cmd/ohya` runs the suite and each child process
in a scratch `HOME` and unsets the agent overrides (`CODEX_HOME`,
`CLAUDE_CONFIG_DIR`, the Pi and Antigravity directories, and the XDG
directories), so a test that omits a root flag reads an empty home and
never the host state. `TestDefaultRootsResolveInScratchHome` proves it.
