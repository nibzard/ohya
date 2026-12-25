# ohya reference

This document holds the full command, tool, and setup reference. For an
overview and a quick start, see the [README](../README.md).

## Commands

```sh
make build
./bin/ohya setup --hub          # local setup plus the serve service, a relay check, and a join code
./bin/ohya service status       # inspect, start, stop, or restart the owned background service
./bin/ohya serve               # run the hub: transport, sync endpoint, remote tools
./bin/ohya devices invite      # issue a one-time join code (run on the hub)
./bin/ohya join <code>         # pair this device and upload its sessions
./bin/ohya ingest              # import history, then poll until stopped
./bin/ohya ingest --once       # one pass, then exit
./bin/ohya mcp                 # serve the sql and annotate MCP tools on stdio
./bin/ohya mcp --remote        # same tools, through the joined device
./bin/ohya mcp --replica       # read-only sql from local replica; annotate routes to primary
./bin/ohya sql "SELECT count(*) FROM sessions"   # run one bounded read-only SQL query
./bin/ohya annotate '{"operations":[...]}'       # upsert or delete event annotations
./bin/ohya search "auth AND refresh"   # find sessions by keyword, print excerpts
./bin/ohya show SESSION_ID     # print one session's newest events
./bin/ohya sessions            # list recent sessions across agents and devices
./bin/ohya devices list        # show paired devices and invitations
./bin/ohya devices revoke ID   # revoke a device, final for its identity
./bin/ohya purge               # plan a purge of stored sessions (dry run)
./bin/ohya purge --apply       # delete the planned sessions and sources
./bin/ohya sources reallow ID  # re-admit a purged source on the hub
./bin/ohya sources reconcile-purge ID  # replay one recorded purge onto this hub
./bin/ohya rederive            # rebuild normalized rows after a parser upgrade
./bin/ohya doctor              # run read-only health checks and report findings
./bin/ohya status              # runtime state from published local snapshots
./bin/ohya metrics             # counter rates and durations over a time window
./bin/ohya usage               # report how agents use the sql and annotate tools
./bin/ohya fleet               # report Looper task runs by task and outcome
./bin/ohya secrets scan        # count secret-shaped values in stored records
./bin/ohya cloud estimate      # estimate transfer bytes and plan pricing for Ohya Cloud
./bin/ohya replica status      # report local read-only replica sync state and age
./bin/ohya version             # print the build, parser, and schema versions
```

Help is a request, not an error: `ohya`, `ohya --help`, `ohya -h`, and
`ohya <command> --help` (down to the devices subcommands) print the same
usage template — usage line, description, arguments, flags, examples — on
stdout and exit 0. A usage error — unknown subcommand, bad flag, missing
argument — prints one line on stderr that names the matching `--help` and
exits 2, the flag package convention; every other failure exits 1. Three
commands report degradation through the exit code: `ohya ingest --once`
exits 3 when the pass completed but at least one source failed or stopped,
or a session directory could not be read,
so a script or agent that checks the exit code does not read missing data
as success; the stdout summary carries the failed and stopped counts and
stderr keeps the per-source diagnostics. `ohya status` and `ohya metrics`
also exit 3 when the result is valid but partial, stale, or degraded —
a missing publisher, a stale snapshot, a broken sample, or a window the
history does not fully cover — while the JSON stays parseable with data
present and no top-level command error. A SIGINT or SIGTERM stops
`ohya ingest` cleanly whenever it arrives — during a poll, between
polls, or while the database opens — and the poll loop exits 0: committed
work stays acknowledged, the final observe snapshot still publishes, and
the next start resumes from the last checkpoint. `ohya ingest --once`
treats a pass that the signal cuts as a failure, not as a success: it
exits 1, prints `interrupted;` and the remedy on stderr, and the next run
resumes from the last checkpoint. The same signal contract
governs `ohya serve` and `ohya join`: a stop during startup — while serve
creates its identity, listens on the relay, or opens the database, or
while join pairs, has the hub verify a credential, or uploads — exits 0
with no half-configured state, and the next start redoes the interrupted
step. `ohya mcp` stops the same way in each of its modes: SIGINT or
SIGTERM exits 0 and prints nothing, also when it arrives while the
database opens. Flags
are spelled with two dashes (`--db`); the parser also accepts one dash.
Text output uses ANSI color and semantic symbols only on an interactive
terminal; piped output, `TERM=dumb`, and any non-empty `NO_COLOR` emit
plain text (`FORCE_COLOR=1` or `CLICOLOR_FORCE=1` forces color when
`NO_COLOR` is unset). On a terminal, long lines wrap and wide tables stack
to fit the width of the terminal; a positive `COLUMNS` replaces that width,
and the width is never below 40 columns. Piped output is never cut or
wrapped.
Flags may appear before or after positional arguments:
`ohya join --state DIR CODE` and `ohya join CODE --state DIR` both parse.
A bare `--` ends flag parsing; every argument after it is positional. No
command prompts for input: ohya is non-interactive by design.

The commands that report facts also print machine-readable output:
`ingest --once`, `sql`, `annotate`, `search`, `show`, `sessions`,
`devices list`, `devices invite`, `devices invite-status`, `devices grant-invite`,
`devices revoke-invite`, `devices revoke`,
`purge`, `sources reallow`, `sources reconcile-purge`, `rederive`, `doctor`, `usage`, `fleet`,
`secrets scan`, and `version`
take `--json` (text stays the default)
and print exactly one JSON object on stdout, for example

```json
{"schema_version":1,"command":"ohya devices list","data":{"devices":[],"invitations":[]},"error":null}
```

`data` carries the command's report and is `null` on failure; `error` is
`null` on success and otherwise holds a stable snake_case `code`, a
`message`, and a `hint` naming the remedy. Diagnostics stay on stderr, the
JSON never carries transcript content, and a join code appears in `data`
only. A degraded `ingest --once --json` pass still exits 3 and reports
through `data` (counts plus every stop's offset and remedy), not through
`error`; a pass that SIGINT or SIGTERM cuts exits 1 and reports through
`error` with the code `interrupted` and `data` set to `null`. Usage errors
keep the one-line text contract above — they print no
envelope. The envelope fields, the per-command `data` fields, and the error
codes are the contract of [ADR 0005](adr/0005-json-output.md);
`schema_version` changes only on breaking changes.

`ohya version` (alias: `ohya --version`) prints one line of space-separated
key=value pairs. `version`, `revision`, and `dirty` come from the build
metadata `go build` embeds, and `go` is the version of Go that built the
binary. `schema` is the newest embedded migration. The keys `parser.claude`,
`parser.codex`, `parser.pi`, `parser.antigravity`, and `parser.opencode` give
the output version of the Claude Code, Codex, Pi, Antigravity, and OpenCode
parsers. A binary built
outside a version-controlled checkout reports `version=devel` and unknown
revision and dirty state. The command opens no database and needs no state.
Compare a hub's line with the local one before `ohya rederive`: a build
refuses rows derived by a newer parser, so the line tells operators and
agents which binary, parser output, and schema a hub runs.

`ohya doctor` runs read-only health checks for state the `sql` tool cannot
answer, because it sits outside the database or is tied to this binary: the
database schema against the binary's migrations, stored parser output
versions, the FTS5 integrity of `events_fts` with `--deep`, stopped
sources in the local watch state with their
[ADR 0004](adr/0004-stopped-source-recovery.md) remedy, the
device identity in the state directory, the saved hub address when that
directory holds a pairing credential, whether a paired hub answers and
over which transport path, and the hub identity when it holds
an owned hub service. Doctor also parses every systemd user unit whose
ExecStart runs this binary as `ohya serve`, whether or not setup wrote
it: a unit whose serve arguments this build rejects, and a running
service whose executable was replaced on disk, are errors that name the
unit, the offending argument or process, and one remedy — the hub is one
restart away from an outage in both cases. An `ohya mcp` process that an
agent session started before an upgrade keeps the old build until the
session reconnects its MCP server, because setup never stops coding
sessions. The `mcp_build` check reads the observe snapshots of the state
directory (`<state>/join/observe` on a joined device) and warns about each
live `ohya mcp` process whose build differs from the doctor binary's. Two
builds are the same only when their revisions are equal and both are
committed. A build with uncommitted changes is reported even at the
revision of the doctor binary, because its code can differ. Two
uncommitted builds of one revision cannot be told apart, so the warning
then says that the process can also be the same build. It names the PID
and the build,
and its remedy is to reconnect the server (`/mcp` in Claude Code) or to
start a new session. A process that has published no fresh snapshot
(older than 30 s) or runs with `--observe off` is not counted.

The `parser_versions` check warns when any stored event has an older
parser output version than the build uses. Run `ohya rederive` to update
those rows. The check reports an error for a newer stored version.
Upgrade ohya before running `ohya rederive` in that case.

Every finding prints a severity (`ok`, `warn`, `error`, or `unknown`) and
a one-line remedy; `--json` prints the same findings in the
[ADR 0005](adr/0005-json-output.md) envelope. Only the stop check prints
`unknown`. It does so when doctor cannot read the hub database — it is
missing, or another problem keeps it from opening — because the codex and
pi parsers need the first native ID that the hub stores for a source, and
the finding names the cause. Doctor is read-only: it
opens the database read-only — never migrates, repairs, or re-derives —
creates no device identity, and prints no transcript content or secrets.
The `--deep` FTS5 check copies the database to a temporary file under
TMPDIR, so it needs free disk of the size of the database and the
write-ahead log, plus 10 percent and 64 MiB, and its time grows with the
database size. The hub keeps running during the check. Doctor reports
the check as an error when it cannot run, and names the free space it
needs. It prints that space in binary units, as GB, MB, or KB. Without
`--deep`, doctor reports the check as skipped.
Exit code 0 means no finding is an error; warnings and unknown checks
alone do not fail. It takes the same `--db` and `--state` flags as
`ingest`, and `--max-record-bytes` for the stop check — pass the bound
ingestion last ran with. The bound is at most 1073741824 (1 GiB),
because the check reads up to the bound plus one byte of each source
with pending bytes into memory; a larger value is a usage error.
Check a joined device's own state with `--state ~/.ohya/join`. When the
parent of that directory selects remote memory, doctor takes the parent
as the setup state, as `ohya status` does: the hub identity and the
owned integrations are those of the parent, and the local database is
not checked, because the memory of a joined device is on the paired hub.

The stop check parses the first pending record at each source's
acknowledged cursor with the given bound and reports a stop only when the
parser stops exactly there. A source whose pending bytes parse is not
stopped; it only waits for the next pass. The join-state check never
prints the hub address — it is a secret because it holds the pre-shared
key — and rejects an address that is not a valid tailcat address. The
`device_identity` check names the device of `credential.json` when the
state directory is paired. When that file cannot be read, the check
reports an error that names the cause and no device ID, as `ohya
status` does. Without a credential, `device.json` names the device.

On a paired device — a credential and a valid saved hub address — doctor
also dials the hub and adds two checks. `hub_transport` sends disco pings
(`tailcat.Client.DiscoPing`) and reports whether the hub answers, the path
type (`direct` or `relay`), the relay region on a relay path, and the
round-trip time; a hub that does not answer is a warning naming whether
`ohya serve` runs and outbound HTTPS. `hub_protocol` runs one `SELECT 1`
through the sync protocol and reports whether this build's sync protocol
version is compatible with the hub; a version mismatch is an error naming
both versions and the upgrade command, and a refused credential names
revocation or a different hub. In `--json`, a `transport` object carries
the same facts (`hub_answers`, `path`, `relay_region`, `round_trip_ms`,
`protocol_version`, `protocol_compatible`); the object appears only on a
paired device, and a value the library did not report is `unknown` or
`null`, never invented. An unreachable hub makes the whole probe take up
to 45 seconds.

`ohya ingest` watches `~/.claude/projects` (override with `--claude-root`),
two Codex directories, `$CODEX_HOME/sessions` and
`$CODEX_HOME/archived_sessions`, or `~/.codex/sessions` and
`~/.codex/archived_sessions` (`--codex-root` overrides the sessions
directory; `--codex-archived-root` overrides the archived directory, and an
empty value watches none), and the Pi agent
sessions root, `$PI_CODING_AGENT_SESSION_DIR`, `$PI_CODING_AGENT_DIR/sessions`
or `~/.pi/agent/sessions` (override with `--pi-root`), and the Antigravity
(`agy`) brain root, `$AGY_DATA_DIR/brain` or
`~/.gemini/antigravity-cli/brain` (override with `--antigravity-root`). Codex
moves ended rollouts into `archived_sessions`, so both directories are default
roots; `ohya join` watches the same roots. It stores everything in
`~/.ohya/hub.db` (override with `--db`; the state directory defaults to the
database directory and can be set with `--state`). Antigravity records carry
no working directory, so `ohya ingest` and `ohya join` read the workspace of
a conversation from the index of Antigravity, `conversation_summaries.db`
next to the brain root, and it becomes the working directory of the sessions
of that conversation
([ADR 0018](adr/0018-device-observed-source-workspace.md)). OpenCode keeps
sessions in SQLite, not in files. `--opencode-db` names its database
(`$XDG_DATA_HOME/opencode/opencode.db` or
`~/.local/share/opencode/opencode.db`), and ohya mirrors the sessions of
OpenCode 2.x into append-only files under `<state>/opencode/`
([ADR 0021](adr/0021-opencode-source-mirror.md)). An `--exclude` glob that
matches the database path skips OpenCode. An older hub can refuse OpenCode
until you upgrade it and the device reconnects. Exporter errors and skipped
sessions appear on stderr. They count as failures in `ingest --once`, and
`ohya status` reports them from the last refresh of the capture service.
A missing or unreadable Antigravity index leaves those sessions without a
working directory. A default directory that
does not exist holds no sessions, so an agent you do not use costs nothing.
A directory you pass must exist when the command starts, in `ohya ingest`
as in `ohya join`. That holds for `--opencode-db` too: a
database path you pass that does not exist fails with the same
`missing_agent_root` error as a missing root, also when other roots are
present, unless you pass `--allow-empty`. An empty value (`--claude-root ''`,
`--codex-root ''`, `--pi-root ''`, `--antigravity-root ''`, `--opencode-db ''`) is the per-machine
opt-out: this machine watches and uploads none of that agent's sessions, while
every other paired machine keeps its own. An empty `--codex-archived-root ''`
opts out of the archived Codex directory alone; `--codex-root ''` opts out of
both Codex directories. The choice is per machine and per
agent, not per account, and it applies equally to `ohya ingest` and `ohya join`
— a laptop that opts out of Codex still receives the Codex sessions other
machines upload, because memory on the hub stays shared.
Every regular `*.jsonl` file under a Claude Code, Codex, or Pi root is a
session file; under an Antigravity root, discovery matches only
`<conversation-id>/.system_generated/logs/transcript_full.jsonl` and skips the
truncated `transcript.jsonl` and byte-sliced `chunks/` mirrors. A replaced or
truncated file starts a new source that re-imports from byte zero, and ingest
prints one
line about it; new files stay silent. Discovery follows symbolic links: a
root, a directory, or a session file that is a link is read through its
target, a link that leads back to a directory already being read ends
that branch, and a link that names no file is skipped: a broken link, a
link loop, or a link whose target path crosses a regular file. A
directory that disappears while a pass reads it is skipped for that pass
and read again when it returns. An entry that cannot be read is skipped
the same way and never ends the process: a subdirectory with a permission
error, a link whose target cannot be resolved, or a root that disappears
after the start
([ADR 0028](adr/0028-tolerant-session-discovery.md)). `ohya ingest` and
`ohya join` continue with the files they can read. The log names each such
path once and again when ohya reads it, `ingest --once` counts each one as
a failure, and `ohya status` reports it as a `source_refresh_failed`
finding. A source that fails pass after pass with the same error prints
that failure once; it prints again when the source recovers, goes
missing, is replaced, or fails with a different error. The watcher follows moves by file
identity, so a rollout moved between the two Codex roots keeps its
checkpoint and continues where it left off. A watched file that stops being
statable — deleted, or moved to a place no root watches — prints one
diagnostic line per disappearance and keeps its checkpoint; it resumes if
the file returns, and appends written to the new place stay uncaptured
until that place is a root. Files that are already missing at startup,
for example sessions that the agent deleted while ohya was stopped, print
one line with their count and the first path.

The device also observes the repository of each session working directory
([ADR 0009](adr/0009-workspace-repository-observations.md)). A directory
that cannot be read is one failure: the log reports how many directories
stay pending, and the other directories of the pass are observed. A path
that the hub refuses — empty, longer than 4,096 bytes, or not valid text
— fails in the same way, so one such path never blocks the observations
of the other sessions. A read gets 5 seconds. A directory on a file system
that gives no answer in that time counts as a failure of that path too.
Two agents that need the same directory at the same time share one read
and its time limit. The blocked read cannot be cancelled: it stays in its goroutine until the
file system answers, and a later pass starts no second read of a path
whose earlier read is still blocked.

Repeatable `--exclude GLOB` flags (on `ohya ingest`, `ohya join`, and
`ohya setup`, which passes them into the service it writes) drop matching
session files at discovery — the single enforcement point in front of
registration, reading, and upload:

```sh
ohya ingest --exclude '/home/me/.codex/sessions/rollout-*-guardian-*'
ohya join --exclude '/home/me/.claude/projects/-home-me-eval/*/*.jsonl'
```

The glob uses stdlib `path.Match` semantics only: `*` matches within one
path segment and never crosses `/`, `?` matches one character, and `[...]`
matches a character class — no `**`, no regex. It is matched against the
absolute source path (a relative root counts as absolute from the working
directory), or that path with parent symlinks resolved, so a glob written
either way works. A malformed glob is a usage error before any pass starts.
Exclusions are per agent in effect and in accounting: each agent's
discovery walk applies the globs to its own roots, the `ingest` pass
summary appends the per-agent skipped counts
(`; 2 files excluded by --exclude (codex: 2)`), `ingest --once --json`
carries them as the `excluded` map, and `ohya status` prints one
`excluded` line per instance from the published
`discovery_excluded{agent=…}` gauges. An exclusion is never silent: the
run announces the active globs at startup, join reports each agent's skip
count whenever it changes, and a source that was already registered prints
one line saying it stops being captured going forward. An exclusion added
after the first ingest is a going-forward capture control: its checkpoint
is kept (capture resumes if the exclusion is removed) and its stored
sessions stay on the hub — remove those with
[`ohya purge`](#commands) ([ADR 0013](adr/0013-owner-scoped-session-purge.md)).
The service written by `ohya setup` carries the flags, and setup saves
them like the roots, so a regenerated service keeps them
([ADR 0008](adr/0008-integrated-setup.md)).

Deliberately not built: built-in guardian-class default exclusions (adding
any would first need marker verification against the local 2,507-file
Codex corpus — a separate evidence-gated task if ever), regex or
doublestar patterns, per-source toggles, and hub-side push-down of
exclusions. The `--<agent>-root ''` opt-out above stays the way to drop a
whole agent on one machine.

`--max-record-bytes` (default 32 MiB) bounds one record's JSON text — also a
memory bound, since one record is held in memory up to it.
The state directory holds `device.json`, the stable device identity,
`credential.json`, the owner-only hub pairing credential, and one
checkpoint file per agent (`sources/claude-code.json`,
`sources/codex.json`, `sources/pi.json`) with the acknowledged byte cursor
of every watched file.

On a packed hub, use `ohya serve --auto-pack` to compress new Events.
For a managed service, set `OHYA_AUTO_PACK=1` in the service environment.
An explicit `--auto-pack=false` overrides that setting.
The worker records the highest allocated Event ID, waits five minutes, and packs
live Events through that ID. It repeats after each pass. Under light load,
new Events usually stay uncompressed for five to ten minutes. Even a
Session with no further activity becomes eligible. Oversized Events stay
live. Packing preserves the search indexes. A query that reads large
payloads can exceed the SQL statement limits after packing. Test the
queries that matter to you on the packed copy before enabling the worker.

The service logs the number of Events packed per nonempty pass. It logs
errors and retries after five minutes. Restarting the service restarts the
wait. Committed blocks survive a restart. To pause automatic packing,
restart `ohya serve` with `--auto-pack=false`. Plain hubs, read-only servers
and standalone ingestion do not run this worker. The manual command
`ohya store pack` remains available. Its `--keep-tail` setting applies only
to that command.

With observation enabled, `ohya status` shows the live Event count at
the start of the interval. This includes recent and oversized Events.
After the first successful batch, it shows the number packed and the
ratio of uncompressed to compressed block bytes since startup. This ratio
excludes indexes and SQLite overhead. Local status also shows free disk
space. Below 320 MiB free, the worker pauses before starting a batch.
This threshold leaves room for four maximum block sizes and a 64 MiB
margin. Concurrent writes can still exhaust disk space.

SQLite can reuse pages that packing frees. The database file can retain
its peak size. Search indexes and compressed history still grow. Monitor
free disk space, especially during a large `ohya rederive` operation.

`ohya serve` runs the hub side of device sync until it receives SIGINT or
SIGTERM; the process exits 0 whether the signal arrives during startup
(identity creation, relay setup, database open) or while serving. When
another process holds the write lock of the database at start, for example
a migration, serve waits for the lock and logs `ohya: hub database is busy,
waiting for its write lock` at most once per 5 s. The ingest service and
`ohya rederive` wait in the same way, as does each chunk of a re-derive
pass; `ohya ingest --once` and the other
one-shot commands fail after one busy timeout (5 s) with `database is
locked` and a hint. On its
first start it creates the Tailcat hub identity — node key,
pre-shared key, relay region — and saves it owner-only under `tailcat-hub/`
in the state directory, so the hub's address stays the same across
restarts. The sync endpoint listens on TCP port 9027 inside the Tailcat
network stack and opens no port on the host: devices meet the hub through a
DERP relay (outbound HTTPS, TCP 443, and for a direct path outbound UDP)
and negotiate a direct encrypted path when NAT traversal succeeds
([ADR 0011](adr/0011-tailcat-address-transport.md)). The address is a
secret — it carries the pre-shared key — so serve prints the relay region
and the hub's public node key, never the address. Serve records each
device's last transport path (`direct` or `relay`) and last sync time in
the device registry when a device connects and at least every 30 seconds
while it stays connected; `ohya devices list` reports both. A value the
transport library does not report appears as `unknown`. Flags: `--db` for
the hub database, `--state` for the state directory (default: the database
directory), and `--observe off` to run without the local observability
tree: no instance directory and no usage file appears under the state
directory.

```sh
ohya serve --db /srv/ohya/hub.db --state /srv/ohya
```

Hosted primary deployments also accept `--max-db-bytes` (quota enforcement returning sync `quota-exceeded` while pausing uploader checkpoints without advancing them), `--read-only` (serving reads while refusing ingest/annotations; a device with a valid invitation still pairs), `--hub-id`, `--generation`, and `--derp-region-file` (self-hosted or pilot DERP maps).

`ohya join --join-code-env NAME` pairs a device and uploads its sessions.
Set the environment variable named by `NAME` to the code before you run
the command. For interactive setup, use the installer's `--join` prompt.
The code comes from `ohya devices invite` on the hub and has the form
`ohya1.<invitation>.<tailcat-address>`: the invitation admits exactly one
device before it expires (`--ttl`, default 15 minutes), and the address
holds the hub's pre-shared key, so the whole code is a secret — do not put
it in shell history or tickets. The previous
`<invitation>:<preauth-key>` format is refused with a message that names
the `ohya1.` format. Join dials the hub on its own (a fresh transport key
per process; no shared node), pairs the device identity, checks the
returned device ID, saves the hub address next to `credential.json` in the
join state, and then watches the same agent roots as `ohya ingest` (same
`--claude-root`, `--codex-root`, `--codex-archived-root`, `--pi-root`, `--antigravity-root`, `--opencode-db` flags;
`--state` defaults to `~/.ohya/join`). A device that already holds a credential
sends its hello
to the address in the new code first: when the hub accepts, the device
keeps its identity, credential, and checkpoints, and the invitation stays
unused; when the hub rejects the credential — revoked, or a different hub —
join fails with the reason and never pairs as a new device
([ADR 0012](adr/0012-two-step-multi-machine-setup.md)). Give it a state
directory dedicated to the hub: its checkpoints hold that hub's
acknowledgments, not local ingestion's. After pairing, join reports the
measured path to the hub — path type, relay region, round-trip time in
milliseconds, both read from the transport library's disco ping, and this
build's sync protocol version — plus the upload backlog in bytes across
the watched roots; a value the library does not report is printed as
unknown. While a backlog of at least 1 MiB exists, the uploader reports
bytes acknowledged, bytes left, the current rate, and an estimated finish
time on stderr every 10 seconds, and publishes the same four values as
metrics (`upload_backlog_*`, labeled by agent) for `ohya status`. SIGINT
or SIGTERM stops join cleanly at any point — while pairing, while the hub
verifies a credential, or while uploading — and the process exits 0; the
next start resumes from the last acknowledged checkpoint. Revoke a device
with `ohya devices revoke` on the hub; its connections close and
its sources stay bound to the revoked identity. Hub-side commands (`serve`,
`devices invite`, `devices list`, `devices revoke`) take `--state` and not
`--db`: the device registry and the hub identity live in the state
directory, beside the hub database.

### Remote invitations

Run `ohya devices grant-invite <device-id>` on the hub to allow a paired
device to issue invitations. Get the ID from `ohya devices list`, which
shows each device's invite permission. Run `ohya devices revoke-invite
<device-id>` on the hub to withdraw the permission. Both commands take the
hub state directory in `--state`. Withdrawing the permission leaves the
device paired. Previously issued codes remain usable until used or expired.
Newly paired devices start without invite permission.

On the authorized device, run `ohya devices invite --remote`. The hub
issues a one-time code with a fixed 15-minute lifetime. The command prints
the code on stdout and the invitation ID on stderr. With `--json`, read
`data.code`, `data.id`, and `data.expires_at` on stdout. Treat the entire
code as a secret. The device can check its own invitation with
`ohya devices invite-status <id>`. The JSON report has `id`, `state`
(`open`, `used`, or `expired`), `expires_at`, and `used_by` when a device
used the code. Both remote commands use `~/.ohya/join` by default. Pass
`--state` for a custom join state directory.

Update the hub if you see `remote_invites_unsupported`. If you see
`invite_permission_required`, use the grant command on the hub.
`invite_unavailable` means the current device cannot read that invitation.
The app uses these commands for **Invite Device** and **Joined**.
See [ADR 0024](adr/0024-remote-device-invitations.md).

### Remote recall

`ohya mcp --remote` serves the same `sql` and `annotate` tools over stdio,
but executes them on the hub through the joined device: `--remote` selects
the joined hub and `--state` names the join state directory, which holds
the device identity, pairing credential, and the saved hub address. The hub
derives the annotation writer from the authenticated device, so a caller
cannot choose it.

When the hub is unreachable, `ohya mcp --remote` answers `sql` from the
local replica, with the same rule as the recall commands below. The result
holds `source: "replica"`, `replica_age_seconds`, and a `hint` that says the
primary hub is unreachable and the rows can be old. The next call tries the
hub again. `annotate` always goes to the hub and fails when the hub is
unreachable. Nothing writes to the replica.

`ohya mcp --replica` serves read-only `sql` queries against the local
`~/.ohya/replica/replica.db` while routing `annotate` writes to the joined
primary hub (failing explicitly when offline or unpaired), and annotates query
results with `source: "replica"` and `replica_age_seconds`. Before each query,
the server checks whether `ohya replica sync` published another `replica.db`
since the last query (one `stat` call). It then opens the new file. The old
file closes when the last query that reads it ends, so a query always reads
the published database, a query that runs during a publish ends on the file
it started with, and `replica_age_seconds` is never fresher than the rows.
An `annotate` call
writes one device-side usage record under the replica directory's `observe/`
tree, with the same fields as a call of `ohya mcp --remote`; the hub stores
the matching record. Each result of the `sql` tool holds `ingest`, the state
of the ingest that feeds the database it read: `fresh`, `stale`, `stopped`,
or `unknown`, with `age_seconds` when a snapshot exists ([ADR 0005](adr/0005-json-output.md),
amendment of 2026-12-15). The local server reads the `observe/` tree of its
state directory, `--remote` returns the object that the hub fills from its
own tree, and a result from a replica holds no `ingest`. When available,
`ingest.progress` gives the last completed ingest pass and its source failure
counts. A fresh snapshot can arrive before the first pass completes.

The MCP server also publishes progressive-disclosure slash prompts
(`resume-project`, `recall-topic`, `garbage-audit`) so multi-step recall and
purge workflows stay out of startup tool descriptions until requested, while
reactive `hint` fields and SQLite error tips handle `0`-row `repo` lookups,
row/byte truncation, and `>4 MiB` blobs on demand.

`ohya cloud` manages hosted hubs via subcommands `estimate` (local size and
plan summary; its text line marks the price as tax inclusive only for a plan
that sets `tax_inclusive`), `enroll` (create Polar checkout and poll token; for an account that
already has a hub, send its owner token from `--token-env`),
`poll` (retrieve the one-time `ohya1` join code and the one-time owner
token, in `--json` output only), `status`, `replica` (enroll and sync a local copy), `export` (download
verified `.tar.zst` archive), and `migrate` (chunked seed upload, live
page-delta catch-up, final delta, and handoff, with `--resume` and
`--abort`). Each subcommand takes its endpoint from `--endpoint`, or from
the environment variable `OHYA_CLOUD_URL` when the flag is empty, and exits
2 for a stray positional argument, like `join` and `service`.

Every subcommand of `ohya cloud` (`estimate`, `enroll`, `poll`, `status`,
`replica`, `export`, and `migrate`) refuses an endpoint that does not use `https`. `http`
is accepted for a loopback IP address only, so the bearer token never travels
over `http` to another host. A host name is not an IP address:
`http://localhost` is refused, and `http://127.0.0.1:8080` is accepted. The
help of `--endpoint` states the rule. Without `--endpoint` and
`OHYA_CLOUD_URL`, the subcommand exits 2.
`migrate` refuses the endpoint before it creates the staging directory or
contacts the server. The client sends the bearer token to the origin of the
endpoint only. A `download_url` on another host gets no `Authorization`
header.

An export streams into a staging directory inside `--out` and needs free
space for the uncompressed files. `export` moves the files into `--out` after
it verifies the digest of the archive, the digest of each file in
`manifest.json`, and the integrity of `hub.db`. An interrupt before publication or a failed check
leaves `--out` unchanged. A directory in `--out` that has the name of a file of
the archive stops the export before `--out` changes. When a move into `--out`
fails, `export` moves the files that it replaced back. If rollback fails, the error
gives the recovery directory under `--out/.ohya-previous-*`. An interrupt
during publication can also leave old files there. Check this directory
before retrying. Later exports preserve it. The request that creates
an export takes minutes for a large hub and has no timeout on the device.

A migration streams the hub into a staging directory and holds no copy of the
hub or of a delta in memory. The seed snapshot becomes `seed.db.zst` and a page
index. Each delta goes to a file from the list of its changed pages. The
uploads read these files. A hub of 64 MiB keeps the heap of `migrate` at most
34 MiB above the start. The final delta travels as the last delta before the
handoff. The handoff carries only the registry, `device.json`, and
`tailcat-hub/identity.json`. A chunk is 8 MiB by default; `--chunk-bytes`
takes 1 byte to 64 MiB, and a value outside that range is a usage error.
A delta is at most 4 GiB.

The staging directory needs about twice the size of the database, one
sixty-fourth of it more, and 64 MiB. The default is `migration-staging` in the
state directory. `--staging-dir` puts it on another disk. `migrate` checks the
space before each snapshot and before each delta. It removes the staged files
after the handoff and after `--abort`.

The staging directory must hold the staged files of the migration only. Pass
`--staging-dir` a directory of its own. The state directory is not one: it
holds `registry.db`, `device.json`, and `hub.db`. The staged files include the
snapshots `seed.db`, `catchup.db`, `final.db`, and `registry.snap` and the
SQLite files that a killed snapshot leaves next to them (`-journal`, `-wal`,
and `-shm`). The next start and `--abort` remove them with their snapshot.
When the staging directory holds another file, `migrate` removes nothing
there. A new migration stops before it contacts the server and reports
`migration_staging_shared`. `--abort` ends the migration on the server and
then reports the files that stay.

`--resume` continues the migration of this hub that is in progress, and it
refuses when there is none. An interrupt keeps the staged files for the next
`--resume`. A resume needs the staged seed and the page index of the last
acknowledged delta. The released device kept no page index. `--resume` then
builds it from the staged seed snapshot when that file is still there. When
the answer of a delta or of the handoff was lost, a resume sends the request
again. When the answer of a delta was lost, the device builds the delta again
and sends it with the next attempt number. The server accepts the delta when
the number is not below the number of the delta that it stores. A request of
the earlier attempt can arrive late. The server refuses it. When the answer
of the handoff was lost, the server answers with the receipt. The answer has
`replayed` set to `true` and a new join code, and the command prints a
warning. The server answers `409 stale_delta` when it stores a delta with a
higher number. This shows that the state file of the migration is an older
copy. Abort the migration and start it again. A server of an older version
ignores the attempt number.

The poll token reads the enrollment only. The routes of a hub
(`status`, `export`, `replica`, and `migrate`) need the owner token
that the first poll after the hub is ready returns in `owner_token`.
The server shows it once. Keep it like a password. The owner can replace
all owner tokens of the hub with `POST /v1/hubs/HUB_ID/owner-tokens`.

For a managed hub, set `OHYA_CLOUD_URL` and supply the owner token in
`OHYA_CLOUD_TOKEN`. Run `ohya cloud replica --hub HUB_ID`.
The command requests a scoped token and starts the first sync. It stores
only the replica credential and its ID with the hub and endpoint in
`replica_config.json` with mode `0600`. Use `--state` for a different
directory. Each directory belongs to one hub and endpoint.

After enrollment, unset `OHYA_CLOUD_TOKEN`. Use `ohya replica sync` for
subsequent updates, or run `ohya setup` again to keep the replica fresh
in the background (see "Replica sync service" below). If the first download fails, retry the same command.
A saved configuration takes precedence over requesting a new token.
A failure before the token response arrives can leave a token on the
server without a corresponding file on the device.

`ohya replica` manages optional local read-only replicas via `enroll` (writes
`replica_config.json` with `0600` permissions), `sync` (atomic staged seed or
ordered `OHYAD1` page deltas with automatic staged reseed on `409`/`410`), and
`status` (generation, schema version, position, and staleness `age_seconds`).
The field `last_sync_age_seconds` measures time since the last successful
sync, including a check with no changes. The value is null if the time is
unknown. The field `age_seconds` uses the last published change when
available. An idle hub can have an old change and a recent sync. Neither
field guarantees that all devices have uploaded their events.

The `endpoint_url` of `status` is the endpoint of the last sync: a sync that
follows an `enroll` with a new address for the same hub uses that address and
writes it into the state file.
A purge on the hub leaves offline copies unchanged. After the hub
publishes the purge, run `ohya replica sync` on each authorized device.
Revoking access does not erase the local database.

Replica readers support both plain and packed Event storage. Before you
pack a hub, update each replica client to a version with the archive
decoder. Older clients can sync a packed database but fail to query
`events` with `no such function: archive_field`.

`ohya sql`, `ohya search`, `ohya show`, and `ohya sessions` accept `--replica`
to query `replica.db` directly; `--remote` with `--replica` is a usage error
(exit 2), as in `ohya mcp`. With `--remote`, a command falls back to the
local read-only replica when the primary is unreachable. The replica is the
`replica` directory next to the join state directory, for example
`~/.ohya/replica` for `~/.ohya/join`. The fallback serves only a replica of
the joined hub: after the first successful remote query, a device with a
replica asks the hub for its ID once and saves it as `hub-id.json` in the
join state directory. A replica of another hub, or a device without a saved
hub ID, gets `hub_unreachable` with a hint about the binding. A fallback exits 0, prints
one warning line on stderr in the text mode and in the JSON mode, and its
JSON data holds `source: "replica"` and `replica_age_seconds`. A result from
a replica holds no `ingest` field: the state of the ingest on the hub is not
known here.
Every reader of a replica, also the one of `ohya mcp --replica`, opens
`replica.db` read-only with the reader driver of the store, so the SQL
functions of the store such as `cjk_bigrams()` work on a replica as on a
hub. An exchange that fails on the connection — a failed
request write or reply read — makes the same call drop the connection,
reconnect, and repeat the exchange once. When that fails too, the tool
error names the first attempt and how long it ran. A failed first dial or
hello returns at once. The device refuses to send a query without a
statement or with more than one statement, and an empty annotate
request: that call is not retried and the connection stays open. A
transport failure is not the hub's 5 second execution deadline: a
transport failure says `transport failed`, and narrowing the query does
not help. The error of a query that ran out of the hub's deadline says
`execution deadline exceeded`. Each exchange has a 60 s timeout.

A sync streams the seed into `replica.db.staging` and holds no copy of the
database in memory. It compares the digest of the payload and the digest of
the database with the headers of the answer. Then a rename puts the staging
file in place of `replica.db`. A sync with deltas writes each answer of the
server to `replica.answer.staging` and closes the connection. Then it copies
`replica.db` and writes the changed pages into the copy. The copy of a large
database takes minutes, and a sync that reads nothing for that time loses
the connection. The text of one delta stays in memory. On the desktop, a seed
of a database of 48 MiB keeps the heap at most 10 MiB above the start, eight
deltas of 2 MiB keep 23 MiB, one delta of 24 MiB keeps 128 MiB, and one delta
of 31 MiB keeps 137 MiB.

A sync has no total time limit. It stops with `replica_stalled` when the
server sends no header and no byte for 2 minutes. A server that prepares a
seed answers `503` with `Retry-After`. The sync asks again for at most 30
minutes and prints each wait on stderr. The released device did not ask
again. The JSON error of a sync has the code `replica_seed_pending` when
that wait ends, `replica_unauthorized` when the server answers `401` or
`403`, and `replica_server_error` for each other answer of the server
that ends the sync.

At the start, a sync compares the size and the modification time of
`replica.db` with the state file. A difference leads to one comparison of
digests. A database with another digest gives a seed with the reason
`file_changed`. A missing database gives a seed with the reason
`file_missing`. After the deltas, the sync compares the digest of the copy
with each digest supplied by the last delta. The field `db_sha256` checks
the exact bytes. The field `state_sha256` checks the ordered pages with
SQLite header bytes 24–27 and 92–99 set to zero. A mismatch gives a seed
with the reason `digest_mismatch`. The sync runs the SQLite integrity check
when both fields are absent. A seed can also supply `X-State-SHA256`.
A failed seed check keeps the previous replica. The text output of a reseed ends with
`reason=<code>`, and the JSON output has the field `reason`. The code is the
code of the server, for example `delta_history_expired`, or `status_409`.

A sync keeps 64 MiB free on the disk of the replica directory. It stops with
`insufficient_disk_space` before the disk runs full. A seed needs the space
of the database and 64 MiB. A sync with deltas needs a second copy of the
database and space for one answer.

A publish uses two renames. The sync writes the new state into
`replica_state.json.next` with the identity of the new database, renames the
database, and then renames the state file. The next sync commits the pending
state file when `replica.db` is the file that it describes. It removes the
pending state file in each other case. A stop between the two renames costs
no seed. A lock file in the replica directory refuses a second sync with
`replica_sync_in_progress`.

SIGINT or SIGTERM stops a sync, and the process exits with code 1. The JSON
error has the code `interrupted`. The replica stays at its last
published state. A stopped seed starts again, and stopped deltas are applied
again. One sync applies at most 64 answers with deltas. A delta with a
compressed payload above 32 MiB makes the server answer `410
delta_too_large`, and the device seeds again.

The device reads the answer of the released server and the answer of the
current server. The state file has two fields more, `db_bytes` and
`db_mtime_ns`. A released device ignores them.

`join` and every remote MCP process dial the hub independently with their
own transport key — there is no shared node and no owner lock, so any
number of uploaders and remote MCP processes with the same state directory
run side by side, and one stopping never disturbs the others
([ADR 0011](adr/0011-tailcat-address-transport.md)). The state directory
must be on a local filesystem and must not be shared between machines.

The first pass imports existing session files; later polls read only the
bytes past each checkpoint. All writes commit through one transactional
write path, so a crash between commit and checkpoint replays safely on
restart and inserts nothing twice. A malformed record stops its source at
that offset with a diagnostic and never skips bytes; other sources continue,
and the `--once` pass exits 3 (completed, degraded) with the stopped count
in its summary.
The diagnostic states the remedy: repair the file at that offset, or — when
the record exceeds `--max-record-bytes` — rerun with a larger limit, which
resumes at the stop offset ([ADR 0004](adr/0004-stopped-source-recovery.md)).
A replaced or truncated file starts a new source and re-imports history —
the run reports it instead of staying silent. Hardlinked copies inside the
watched tree share one file identity and are watched once; the checkpoint
follows the surviving link when others disappear.

A Codex thread can span several rollout files. Each file is its own source,
and all of them join the thread's one session. A page does not copy the
earlier file's records: after a rollback it re-enumerates the same ordinals
with new records, so the files disagree at every shared ordinal. The write
path deduplicates by `(session, ordinal)` plus content — a byte-identical
copy keeps its original text in `raw_json`, `duplicate_of` names the first
stored copy, its `text` stays empty, and it adds nothing to the session
counts — while a differing record at a known ordinal is a distinct record
that stays searchable and counts on its own. Search therefore returns each
distinct record once. Use `WHERE duplicate_of IS NULL` to read a thread
without byte-identical replays.

A Pi session is one file named by its header: the session id never spans
files, and the directory name (an encoding of the working directory) is not
identity. Sessions from failed model calls are partial by design — the
agent flushes every entry as it goes — and their all-zero usage adds
nothing to the session totals. Each assistant response carries its own
usage, so session token totals sum straight over responses.

`ohya purge` (same `--db` flag, run on the hub) deletes stored sessions the
owner selects — retention is owner-decided and never automatic
([ADR 0013](adr/0013-owner-scoped-session-purge.md)). Selectors combine
with AND: `--session <native-id>`, `--repo <host/path>`, `--agent`,
`--before <RFC3339 date>` (a session matches when its observed activity
ended before the date; sessions without timestamps never match `--before`),
and `--marked <namespace.key>` — the sessions whose events carry that
agent-written annotation mark from any writer, for example
`--marked tags.garbage` after a
[garbage audit](../DB.md#garbage-audit)
([ADR 0016](adr/0016-agent-marked-purge-scope.md)). Agents hold no
destructive tool: they find garbage with the read-only `sql` tool, mark it
with `annotate` (namespace `tags`, key `garbage`), and hand the owner the
exact purge commands; the marks are persistent and writer-attributed, they
die with their events on purge, and the value splits at the first dot, so
a namespace used with `--marked` gets no dot. At least one selector is
required. Without `--apply` the command is a dry run that prints the
affected sessions, sources, event counts, and bytes and changes
nothing. `--apply` plans and deletes in a single write transaction.
An error before commit leaves all sources intact. The command never
creates the hub database: a `--db` whose file does not exist is
refused before anything is opened, in a dry run and with `--apply`
alike, with exit 1 and the path of the missing file. Every evicted
source is tombstoned: its device's registration and batches are refused
with the purge date and the remedy, other sources keep syncing, and the
device's own files and checkpoints are untouched. `ohya sources reallow
<source-id>` (same `--db` flag) removes one tombstone and restores the
source at its purged cursor, so history resumes from the purge point and
the purged bytes never return. Local ingestion checks refused sources on
the next poll. Joined devices check again on reconnect, after a source file
changes, or on the first poll after 30 seconds. Older joined builds may
still need a restart. Re-admission reauthorizes nothing else.
Freed pages stay in the database file (no VACUUM), and a recovery copy
taken before a purge still holds the purged data.

`ohya sources reconcile-purge <source-id>` (same `--db` flag) replays one
recorded purge onto this hub, for example after a restore
([ADR 0025](adr/0025-hosted-hub-contracts.md)). `--device-id` and `--agent`
name the owner of the source. `--cursor` gives the cursor that the source
had committed at the purge; a value below zero is a usage error. `--path`,
`--scope`, and `--purged-at-ms` fill the tombstone. The command removes the
session as a unit: it evicts every source that holds the same session as the
named source, and it tombstones each of them. A Session matches only when
the Device, agent, and native ID all match. The named source takes its
tombstone from the flags, and each other source takes its tombstone from its
stored row. Run the command once for each recorded source. A second run
moves the tombstone up to the larger cursor and deletes nothing more. With
`--json`, `cursor_bytes` is the cursor of the tombstone as this hub keeps
it: the larger of `--cursor` and the cursor that the hub already held for
the source.

Every stored row also names the parser output version that derived its
normalized fields (`events.parser_version`), separate from the schema
version. When an ohya upgrade changes what a parser derives, run
`ohya rederive` (same `--db` flag). It has no `--state` flag because it
uses only the database, without device identity, pairing credentials, or
source checkpoints. Run it on the hub; use `--db` to select its database.
It never creates the database: a `--db` whose file does not exist is
refused with exit 1 before the pass starts. It re-derives stale rows from the stored
raw records — inside the hub, with no access to the original files — chunk
by chunk. Each chunk rewrites whole sessions in one short transaction,
recomputes sessions and token totals, and updates the search index for each
changed text. Sources that are current stay as they are. Event IDs and
annotations survive. An up-to-date hub is a no-op.

The pass also changes data that depends on a derived field. From Claude Code
parser output 4, a `user` record that sets `isMeta` or `isCompactSummary`
has the content form `meta` and is no prompt. Its text stays stored and
indexed. The first prompt of a session whose first prompt was such a record
becomes the first prompt that the user typed, or empty when the session has
none. Queries that select sessions by the text of `sessions.first_prompt`
can then select different sessions. From Codex parser output 6,
`sessions.repo` follows the current rule for the user information of an
scp-style URL: the information ends at the last `@` before the `:` that
separates the host from the path, so `git@example.com:team@ops/infra.git`
gives `example.com/team@ops/infra`. A session of such a URL whose stored
`repo` differs gets the new value.

When there is work, progress goes to stderr, including with `--json`.
The command reports each stage when it starts and prints cumulative event
counts about every ten seconds while it re-parses records. The final result
on stdout reports completion after the last commit and checkpoint. With
`--json`, the `data` object has `events` (the stale rows that the pass
rewrote), `sessions`, `chunks`, `expansions`, `stale_sources` and
`duration_ms`.

Each chunk aims at about two seconds of writes. Then it commits and
truncates the write-ahead log, so other writers reach the hub database
between chunks and the hub can ingest during a pass. A large source is
rewritten alone and can take longer. When another process holds the write
lock as a chunk starts, the chunk waits for the lock and logs `ohya: hub
database is busy, waiting for its write lock` at most once per 5 s. A
stopped pass (an interrupt, a crash, an error) keeps its committed chunks;
rerun `ohya rederive` to continue, and the exit is `rederive_stopped`. An
interrupt before the first commit leaves nothing to keep, and it exits
`rederive_stopped` too; the hint of that exit says whether committed chunks
stay. Any other error before the first commit exits `internal_error`. When
sources receive rows from a device on an older build during the pass, the
result counts them in `stale_sources`. Rerun after that device is up to
date. An interrupt during that final count does not stop the command:
every chunk is committed then, and the command prints its result.

The command has no `--temp-dir` flag and moves no temporary files. For each
chunk it needs free space for about four times the source bytes of the
chunk plus 64 MiB next to the database. When that space is short, the
command stops with `insufficient_disk_space`. A disk that fills inside a
chunk stops the command with the same code: the chunk rolls back, and
the committed chunks stay. A disk that fills at the checkpoint after a
commit stops it with the same code, and that chunk stays committed. A
long reader (for example
`ohya doctor --deep`) can keep the log from truncating. When the log then
reaches 2 GiB, the command stops with `write_ahead_log_blocked`. Rerun it
when that reader is gone; the committed chunks stay in both cases.

`ohya mcp` serves the read-only `sql` tool to any MCP client over stdio
(same `--db` and `--state` flags). The initialize result identifies the
server as `ohya` with the same build version `ohya version` prints (the
release tag, or the source pseudo-version in a development build), so a
client can tell which build serves it. `--db` must name a hub database
that exists; `ohya setup` creates it. A path that does not exist makes the
command exit 1 before the handshake with the hint of `ohya sql` — run
`ohya setup`, or pass `--remote` — and it creates no directory and no
database. The server completes its handshake before it opens the
database. While another process holds the write lock of the hub, for
example a migration, each tool call waits up to its deadline and then
returns an error that says the hub database is still opening. The same
session serves the tools after the lock is released. SIGINT or SIGTERM
stops the server with exit 0 and no output, as it stops `ohya serve`.
The tool runs exactly one statement per call — `SELECT` and read-only
`PRAGMA` only — on a restricted
read-only connection guarded by a SQLite authorizer. Writes, schema
changes, `ATTACH`, extension loading, and state-changing pragmas are
denied; queries run under a 5 second deadline, return at most 500 rows
and 44 KiB (45,056 bytes) of row JSON by default on `ohya mcp` (configurable
via `--max-bytes` to stay below Claude Code's ~50 KB inline MCP spill
ceiling, while the underlying engine and `ohya sql` keep 256 KiB), and
report truncation explicitly instead of
silently. Each statement also has a memory budget of 96 MiB
([ADR 0026](adr/0026-statement-memory-budget.md)). Before a statement
runs, the engine reads the program that SQLite made for it and sets the
limit for one value or one encoded row. The limit is 4 MiB when the
statement holds few values, and lower when it holds more. It is never
below 64 KiB. A value above this limit returns an error that names the
limit and the cause. For byte counts, use the read-only `event_sizes` view on plain and
packed hubs. For example, run
`SELECT text_bytes, raw_json_bytes, metadata_bytes FROM event_sizes WHERE id = 42`.
Use `session_id` for a Session. The reader decodes packed blocks within
the decode budget and returns only lengths. This avoids returning a large
field to SQLite just to measure it. Direct `octet_length(raw_json)` on a
packed Event can exceed the value limit. For values within that limit,
use `substr(text, 1, 4000)` to return a short excerpt. The engine
refuses a statement before it runs when the statement opens more than
three sorters of wide values, opens more temporary tables and sorters
than the reserve of the budget allows (seventeen IN terms over a
subquery with `DISTINCT`, for example), holds more wide values than the
budget allows, uses OR
terms that each use an index, or has a full-text pattern above 1024
bytes. The error names the cause and a remedy. SQLite stops a statement
at 1 GiB of heap memory. A watchdog stops a statement that writes more
than 256 MiB of temporary data (64 MiB for a sort of wide values). The
watchdog measures the temporary data of the whole process from the
start of the statement, and it reads the sizes on Linux only. The
deadline ends a statement between two steps of SQLite. One step can
take longer: `snippet()` takes 52 s on an event that holds 100,000
instances of a term
([ADR 0026](adr/0026-statement-memory-budget.md), Section 13). When a
query
exceeds the deadline, the error names the cause
that the authorizer saw: a direct `raw_json` read
(excluding `events_settled` view expansion), an `events_fts` sort or join
against `events` outside the FTS subquery, `LIKE` alongside an event read,
`count()` on `events`, or a
wide read. When a query fails with an FTS5 punctuation syntax or column
error, a missing column error, or a `snippet()`/`highlight()` column-index
error, the error appends a one-line recovery hint (the double-quoted
`MATCH` form, the table that owns the column or closest queryable column
name, or index `0` for `events_fts`) while keeping the original SQLite
error text unchanged. String values
in every result also pass a fixed secret pattern table at egress
([ADR 0015](adr/0015-egress-secret-redaction.md)): AWS access key ids,
GitHub (classic, fine-grained, OAuth, and App tokens), Anthropic, OpenAI,
Slack, and Google token shapes, PEM, OPENSSH, and PGP private-key blocks,
and secret-named `UPPER_SNAKE=VALUE`
assignments become kind-labeled markers such as
`[redacted:github-token]`, and the result counts replacements in
`redactions`. The row-byte limit applies to each row after its redaction,
so a marker that is longer than the value it replaces can end a result
with `truncation_reason: byte_limit`. Each token pattern needs a
separator before its prefix, so an identifier such as `task-add-…` and
encoded data stay unchanged.
This is best-effort risk reduction, never a guarantee;
stored records are never modified. By default (`--slim-schema`, on by
default), the `sql` tool description publishes the concise schema,
invariants, limits, compact-projection guidance (`substr()`, small
`LIMIT`), this device's writer ID, and pointers to the on-demand MCP guide
resources (`ohya://guides/recipes`, `ohya://guides/garbage-audit`, and
`ohya://guides/analytics-and-review`), steering agents to the
`events_settled` view — `events` without sessions active in the last 10
minutes — so a querying agent does not read its own live session, and to
`sessions_settled` for every session listing. Pass `--slim-schema=false`
to inline the core recall recipes in the `sql` tool description instead.
Passing `--max-bytes` overrides the default 44 KiB (45,056 B) MCP `sql`
row-JSON cap.
Results also report `elapsed_ms` and `output_bytes` as a runtime query meter
alongside `injection_flags`, the count of instruction-like
phrases in served text; the text stays unchanged
([ADR 0019](adr/0019-content-policy.md)). To connect an agent, register
the command, for example
for Claude Code:

```json
{
  "mcpServers": {
    "ohya": {
      "command": "/absolute/path/to/bin/ohya",
      "args": ["mcp"]
    }
  }
}
```

On a joined device, register the same command with
`"args": ["mcp", "--remote"]` to query the shared history instead of a
local database.

The `annotate` tool lets an agent persist its own interpretations — tags,
classifications, security-review findings — as JSON values on existing
events, without modifying any original transcript record. Each operation
upserts or deletes one annotation, identified by `(event_id, namespace, key,
writer_id)`. The hub assigns the writer from the device identity; a caller
cannot choose it. A batch of at most 100 operations commits atomically or
not at all, values are valid JSON of at most 64 KiB stored compacted, and
the result reports `applied` and `unchanged` counts. Identical retries
change nothing, not even timestamps. Agents query annotations through the
`sql` tool like any other table.

### Operator recall

`ohya sql`, `ohya annotate`, `ohya search`, `ohya show`, and `ohya sessions`
give a human, script, shell-first agent harness, or companion UI
the same recall and annotation surface the MCP tools provide, without sqlite3,
an agent session, or MCP wiring. An agent that has the MCP `sql` and
`annotate` tools uses them for interactive recall, and keeps `ohya sql --json`
and `ohya annotate --json` for scripts and shell pipelines. All five are
print-only, never prompt, and take
`--json` for versioned structured output ([ADR 0005](adr/0005-json-output.md)).

```sh
ohya sql "SELECT agent, count(*) FROM sessions GROUP BY agent"
ohya sql --remote --json - < query.sql
ohya annotate --json '{"operations":[{"op":"upsert","event_id":42,"namespace":"tags","key":"garbage","value":{"reason":"aborted start"}}]}'
ohya annotate --remote --json - < batch.json
ohya search "auth AND refresh" --repo github.com/owner/name --agent claude-code
ohya show claude-code:dev1:sess-1 --last 50
ohya sessions --limit 10 --agent claude-code --json
```

`ohya sql <query | ->` runs one bounded read-only SQL statement (`SELECT` or
allow-listed read-only `PRAGMA`) through the `sql` MCP tool's engine and prints
a formatted table, or with `--json` returns the exact `sql` tool result shape
(`columns`, `rows`, `row_count`, `truncated`, `truncation_reason`, `redactions`,
`injection_flags`, `elapsed_ms`, `output_bytes`)
inside the standard JSON envelope. Pass `-` to read one SQL statement from
stdin (capped at 64 KiB). Every `sql` tool safeguard applies unchanged —
read-only connection, authorizer (`purged_sources` denied), single statement,
500 rows, 256 KiB output, 5 second deadline, and ADR 0015 egress secret
redaction — making `ohya sql --json` the sanctioned path for shell or Python
pipelines over local or `--remote` hubs. Deadline, FTS5 quoting, column,
and `snippet()`/`highlight()` error hints match the MCP tool.

`ohya annotate <json | ->` atomically applies a batch of annotation operations
in `event_annotations` through the `annotate` MCP tool's engine without
modifying original transcripts, and prints `applied N, unchanged M` (or with
`--json`, `{"applied": N, "unchanged": M}` inside the standard JSON envelope).
Pass one JSON object matching `{"operations":[...]}` as the positional argument,
or `-` to read it from stdin (capped at 1 MiB before decoding). Without
`--remote` it opens the local hub database for writing and sets `writer_id`
from the local device identity in `--state` (defaulting to the database
directory, matching `ohya mcp`); with `--remote` it sends the batch to the
joined hub through the saved pairing credential, and the hub assigns
`writer_id` from the authenticated device. Callers can never supply or override
`writer_id`: unknown JSON fields are rejected, along with all other `annotate`
tool invariants (atomic batch, 100-operation limit, 64 KiB value limit, and
[ADR 0019](adr/0019-content-policy.md) content policy checks). A missing local
hub database fails without creating an empty database or device identity.

`ohya search <query>` runs one bounded read-only FTS5 query with BM25
ranking over stored events (the `events` table, so live sessions are
searchable too) and prints the best 20 matches, each as two lines: the
event id, session id, agent, repo (`-` when the session stored none), and
UTC time, then an indented FTS5 `snippet()` excerpt of at most 200 characters,
cut around the matched term; a leading `...` marks text that the cut removed.
The query is SQLite FTS5 syntax, for
example `error AND panic`, `"exact phrase"`, or `auth OR token`; a term
with punctuation — an apostrophe, or a hyphenated directory or branch name
such as `auth-refresh` — must sit inside double quotes, as in
`ohya search '"auth-refresh"'`. Left bare, `auth-refresh` parses as the
term `auth` plus a `-refresh` column filter, and `events_fts` has no such
column, so the query fails with `no such column: refresh`; other bare
punctuation, for example `/`, fails with an FTS5 syntax error. `--repo`
and `--agent` narrow the match to sessions of one repository (`host/path`,
as stored in `sessions.repo`) or one agent. A query with no matches prints
`no matches` and exits 0; a
failed FTS5 parse exits 1 with SQLite's message plus a hint that names the
double-quote remedy.

A single Chinese or Japanese term, with optional double quotes, uses the
bigram index when the database has it. This matches a word inside a longer
run of characters and centers the excerpt near the match. Other queries
use normal FTS5 syntax. Older hubs keep their word-index behavior.

`ohya show <session-id>` prints one session's header — agent, device,
native id, repo, working directory, branch, model, first prompt (its first
200 characters, as `ohya sessions` prints it), timing,
and event count — followed by its `--last` newest events (default 20),
excerpted, oldest first, one line per event with its id, time, kind (with
role and tool when stored), and excerpt. Byte-identical replay duplicates
stay hidden. The session id is the `agent:device:native` value that
`ohya search` prints; an unknown id exits 1 and points at `ohya search`.

`ohya sessions` lists the most recently active non-synthetic sessions
(`native_id NOT GLOB 'ohya-synthetic:*'`, compared with case as in
`sessions_settled`), newest first, with their agent,
device, repository, working directory, branch, model, timing, event count,
settled state (`settled` when idle at least 10 minutes, `active` otherwise,
matching `events_settled`), and excerpted first prompt. `--limit` defaults to
20 (1–500); `--repo` and `--agent` filter as in `ohya search`. Use
`--cwd` to match the exact stored working directory. The command
reads the settled state from the `sessions_settled` view (schema 16). A
database or a hub below schema 16 has no view: the first query fails there,
and the command then evaluates the same 10-minute cutoff itself and lists
the same sessions. With `--remote`, the hub stores one usage record with
the outcome `sql_error` for that failed query.

All five commands follow one target rule: the local hub database (`ohya sql`,
`ohya search`, `ohya show`, and `ohya sessions` open it read-only and never
write or migrate it; `ohya annotate` opens it with the writer connection) or,
with `--remote`, the joined hub through
the saved pairing credential and the tailcat transport, following
`ohya mcp --remote`. A setup state whose saved connection selects remote
memory switches the default to `--remote` on its own unless `--db` names a
database explicitly. The query itself always runs through the `sql` tool's
engine, so its read-only enforcement, its 500-row and 256 KiB output bounds,
its 5 second deadline, and ADR 0015 egress secret redaction apply unchanged;
excerpts are clipped to 200 characters, and every stored field of the text
report (ids, agent, device, repository, directory, branch, model, tool names)
passes through one neutralizer that replaces control characters, except the
line break and the tab, with a space; `--json` keeps the stored bytes and
escapes them. Flags: `--db` for the database (ignored with `--remote`), `--state`
for the join state with `--remote` or the setup state root otherwise (and local
device identity directory for `ohya annotate`), `--remote`, and `--json`. Exit
codes follow the CLI contract: 0 for a printed report, 1 for a failed query,
rejected annotation, or unknown session, 2 for a usage error. With `--json`, a
failed transport on the remote path reports `hub_unreachable`
(`annotate_unreachable` for `ohya annotate`), a hub with no free query slot or
no free connection reports `server_busy`, and the hub's execution deadline
reports `query_deadline` (`annotate_deadline`). The `server_busy` of a query
needs only the busy wire code, which older hubs send too. A hub at its bound of
authenticating connections answers with the busy code and closes at once. The
device can lose that answer, and the command then reports `hub_unreachable`
(`annotate_unreachable`). The codes `query_deadline` and `annotate_deadline`
need a hub that sends its deadline with its own wire code. A hub below that
change sends the deadline as a refusal, and the command reports `query_failed`
or `annotate_rejected`, as before. A query without a statement, with more than
one statement, with a NUL byte, or above 64 KiB is refused on the device, also
with `--remote`, and reports `empty_query`, `multiple_statements`,
`query_denied`, or `query_too_large` with the hint of the local path. The
device refuses it before it connects to the hub, so the report is the same when
the hub is unreachable. A denial by the policy of the hub reports
`query_failed` over `--remote`, because the hub sends every rejection with one
wire code; the local path reports the same denial as `query_denied`. An empty
annotate request reports `annotate_rejected`.

Each result of `ohya sql`, `ohya search`, `ohya show`, and `ohya sessions`
holds `ingest`, the state of the ingest that feeds the database it read
([ADR 0005](adr/0005-json-output.md), amendment of 2026-12-15): an object
with `state` and, when a snapshot exists, `age_seconds`, the age of the
newest snapshot that the instance with the role `ingest` published under
the `observe/` tree of the state directory of the database. `state` is
`fresh` (the snapshot is at most thirty seconds old and its process runs
or cannot be probed), `stale` (older, and the process runs or cannot be
probed), `stopped` (no process holds the pid, or the process shut down),
or `unknown` (no snapshot:
`ohya ingest --once` and `--observe off` publish none). `ohya status` reads
the same snapshot with the same limit of thirty seconds. A `stale` or
`stopped` ingest prints one line on stderr, in the text mode and in the
JSON mode, and the exit code stays 0: the answer about the stored
sessions is correct, and a consumer that needs the state reads
`ingest` in `data`.

```
warning: ingest stopped; its last snapshot is 2h0m old, so recent sessions may be missing
```

`ohya show` prints the line also when it finds no session with the given
id, because the ingest can be the cause; that command still exits 1.

When the snapshot includes `ingest.progress`, its `last_completed_at_ms`
is the last completed pass time in Unix milliseconds. The field is absent
until the first pass completes. `failed_sources` and `stopped_sources`
give the counts from that pass. A fresh snapshot with a pending or degraded
pass produces a warning when recall returns no rows. `ohya status` shows
the same progress for the ingest instance.

With `--remote`, the hub fills `ingest` from its own `observe/` tree, and
the MCP tool `sql` returns the same object in its structured content. A
command that answers from a replica holds no `ingest`: a device cannot know
the state of the ingest on the hub. The field names the one ingest instance
of the hub host; the ingest of a joined device publishes under the state
directory of that device and is not reported.

### Owned background service control

`ohya service status|start|stop|restart [--hub] [--state DIR] [--json]`
inspects, starts, stops, or restarts the user service owned by `ohya setup`
(`launchd` on macOS, `systemd --user` on Linux). By default it targets the
memory service (`ingest` or `join`); `--hub` targets the `ohya serve` hub
service. It never writes or overwrites service unit files (preserving manual
edits), serializes mutating actions against `ohya setup` through the state
directory lock, and treats starting an already-running service or stopping an
already-stopped service as an idempotent no-op (`changed: false`).

`loaded` in the status report means that the service manager holds the unit:
on macOS the job is bootstrapped, on Linux the unit is active or changing
state, for example while systemd waits before an automatic restart. An
inactive or failed systemd unit reports `loaded: false` and `running: false`,
although systemd keeps its unit file loaded. For such a unit, `ohya service
stop` sends no command to the service manager.

### Usage records

Every `sql` and `annotate` call through the MCP server writes one usage record to
`<state>/observe/<instance>/usage.jsonl` — one record on the machine that
runs the call, and a second, client-side record on the machine that asked
for it. A joined device's remote calls are recorded by the hub, with the
calling device named as `device_id` and the client as `unknown` because
the sync frame carries no client name; `ohya mcp --remote` and the
`annotate` calls of `ohya mcp --replica` also record their own client-side
outcome under the `observe/` tree of their state directory (the join state
directory, or the replica directory with `--replica`), keeping the MCP
client name and version bucket, `path` `remote`, the device identity,
the client-observed total time in `phase_ms.total_ms`, the returned row
count, and the outcome as the client saw it. On the device
side, a deadline that ends the call is `timeout`: the execution deadline
of the hub, or the deadline of the caller. A hub refusal is `busy` or
`rejected`; this includes an annotate that the storage quota of the hub
refuses. A failed or stalled transport is `transport_error`, and a call
that the caller cancels is `cancelled`. A statement that the memory budget
of the hub stops or refuses ([ADR 0026](adr/0026-statement-memory-budget.md))
is `rejected` on the hub and on the device. A request that the device refuses
is `rejected`, also when the caller canceled the call. Before
`transport_error` existed, the device could not tell a stall from a
deadline, so an older device-side record can show a stalled call as
`timeout` and the hub's deadline as `rejected`
([ADR 0010](adr/0010-usage-export-boundary.md), amendment of 2026-12-07).
Hub-only
facts — phase breakdown, result bytes, `sqlite_code`, column reads,
functions, the FTS flag, and annotate operation counts — stay zero in the
device-side record; `ohya usage --state <join-state>` reads device-side
records the same way it reads server records, and joining the two across
machines needs the remote aggregates of
[plan 001](../plans/001-runtime-observability.md) milestone 5. Each record
holds the tool, the MCP client name and version bucket, the call path
(`local` or `remote`), an outcome code (`ok`, `timeout`, `busy`,
`sql_error`, `rejected`, `truncated_rows`, `truncated_bytes`, `cancelled`,
`transport_error`), the primary SQLite result code, phase durations,
returned rows and bytes, the `table.column` reads and SQL functions the
authorizer saw — normalized against the fixed schema catalogue, everything
else folded into `other` — an FTS flag, and for `annotate` the operation
counts. Records carry per-field export classes
([ADR 0010](adr/0010-usage-export-boundary.md)); they never hold SQL text,
literals, paths, transcript content, annotation values, or error messages,
on either side of a remote call. The writer is a bounded asynchronous
queue: full queues drop and count records rather than block a call, files
rotate at 8 MiB with two rotated files kept, directories are `0700` and
files `0600`, and nothing is written on the query path itself. The command
line commands `ohya sql`, `ohya annotate`, `ohya search`, `ohya show`, and `ohya sessions`
share the engine without a usage sink, so local runs write no record (`--remote`
calls are still recorded on the hub). For
that reason `ohya usage` counts MCP calls and remote hub calls only. With
`--observe off`, `ohya serve` and `ohya mcp` write no record and create no
instance directory under `observe/`.

### The usage report

`ohya usage` reports how agents use the `sql` and `annotate` tools. It
combines two evidence sources: the server usage records above, when the
`--state` directory holds them, and transcript evidence already committed in
the hub. Transcript evidence covers calls the server records cannot see —
calls made before instrumentation, and the latency and outcome the agent
itself observed. For Claude Code it pairs `mcp__ohya__sql` and
`mcp__ohya__annotate` `tool_use` blocks with their `tool_result` blocks,
found through `events_fts`. The result size and the timeout outcome of a
call come from its own `tool_result` block, also when the record holds the
results of other tools. For Codex it reads
`item_completed` records that carry an `McpToolCall` item for the `ohya`
server and the older `mcp_tool_call_end` records. A call counts as a
timeout when the result is an error that names the execution deadline.

The report lists calls per agent, tool, device, and ISO week; outcomes;
agent-observed latency and result sizes; how many `sql` queries read
`raw_json` columns; and, for Claude Code, sessions where the tools were
available but never called (prompt snapshots and deferred tool deltas list
the tools; Codex transcripts record no availability). `available_unused_sessions`
counts the available sessions that made no call, so it agrees with the class
tables below.

The report also splits those Claude Code sessions that had the tools in
the window. `by_session_class` sorts each session by its first prompt: a
prompt of 200 characters or fewer is `short_prompt`; a prompt that starts
with `Complete task ` is `looper_task_run`, one run of a Looper task; all
others, including an empty prompt, are `other`. `by_trigger_class` models
the handoff fallback for each short-prompt session. It selects the most
recent prior session on the same project that was idle for at least 10
minutes at the current session's start. The earlier session can come
from any agent and can predate the report window. The same prompt filters
as the handoff recipe apply. The classes are:

- `first_on_project`: no eligible earlier session exists.
- `trigger`: the earlier session used a different agent, or its last event
  occurred at least seven days before the current session started.
- `no_trigger`: the earlier session used the same agent and its last event
  occurred less than seven days before the current session started.

Each row counts the sessions of the class and the sessions that called a
tool in the window. A device change alone leaves the trigger class
unchanged. The split models the fallback when no close-out note is used.
The report omits both tables when the transcript evidence is incomplete.

The report is deterministic and bounded. It runs under a deadline
(`--deadline`, default 120 s) with caps on sessions and calls per agent; a
report that hits a bound or the deadline is marked partial and lists what
was skipped, and the command exits 1 only when it collected nothing. A
server usage record file that cannot be read also marks the report partial:
it names the file in `notes` and keeps the records of the files it could
read. It
prints no SQL text, query text, or transcript excerpts: the JSON envelope
carries counts and aggregates only. Pass `--local-detail` to add one row
per call with the local query text; result text is never printed. The text
report replaces control characters of stored fields, except the line break
and the tab, with a space. The window defaults to the last 30 days and ends now; `--since` and `--until`
move it (`--since` takes `30d`, at most 106751 days, or a Go duration,
`--until` an RFC 3339 time). The command takes the same `--db` and `--state` flags as `ingest`
and opens the database read-only.

### The fleet ledger

`ohya fleet` reports the runs of Looper tasks that the local hub holds. A
run is a session whose first prompt starts with `Complete task ` and whose
last event falls in the window. The command opens the hub database
read-only, with the `--db` flag of `ingest`. It takes no `--remote`.

The command groups the runs by workspace, task ID, and title. For a Looper
worktree, the workspace is the parent of its runtime directory on the
recording device. For other directories, the command uses the recorded
repository or the directory and device. An unscoped run gets its own row.
For each task, the report counts the runs and how each run ended:

- `done`: the run holds a close-out with the status `done`.
- `blocked`: the run holds a close-out with the status `blocked`.
- `no_close_out`: the run holds no close-out.
- `in_progress`: the run holds no close-out and its last event is less than
  10 minutes before the window end.

The close-out of a run follows the rule that Looper uses to read the result
of a run, so the ledger and Looper see the end of a run the same way. The
command reads the last 12 events of the run, of every agent:

1. The newest `StructuredOutput` call is the close-out. Claude Code makes
   this call, and its input holds the status and the blockers.
2. Without a call, the newest assistant text is the close-out when it holds
   one JSON object with the status `done` or `blocked`. The object can be
   plain, or inside one fenced block. Codex ends a run with such a text.

The command accepts only the two statuses of the result schema of Looper. A
text without such an object gives no close-out. On the hub that the command
was built against, the rule of the last 12 events gave the same result as a
search of the whole run for each of 939 runs. The search stays short because
a search of the whole run reads every event of a run without a close-out.

The text output lists the tasks in this order: blocked, no close-out, in
progress, done. The newest run comes first in each group. For each task
whose newest run is blocked, the output prints the blockers and the unblock
condition. For each task whose newest run did not finish, it prints the
command that reads the end of the run: `ohya show --last 8 <session-id>`.
`--task` limits the report to one task id.

```json
{"schema_version":1,"command":"ohya fleet","data":{"since":"2026-11-09T12:00:00Z","until":"2026-12-09T12:00:00Z","partial":false,"runs":1,"unread_runs":0,"done":0,"blocked":1,"no_close_out":0,"in_progress":0,"tasks":[{"task":"T8","title":"Ship the export","project":"github.com/owner/name","runs":1,"done":0,"blocked":1,"no_close_out":0,"in_progress":0,"state":"blocked","last_run_at":"2026-12-07T10:08:00Z","last_run_session":"claude-code:dev1:s8","blockers":["The Android device is not attached."],"unblock_when":"Attach the device."}]},"error":null}
```

The example is the output of `ohya fleet --task T8 --until 2026-12-09T12:00:00Z
--json` on a hub that holds one run of that task. Each entry of `tasks`
carries these fields:

- `task` and `title` identify the task.
- `project` is the Looper workspace path, recorded repository, or working
  directory.
- `runs` and the four counts describe the runs of the task in the window.
- `state` is the outcome of the newest run.
- `last_run_at` and `last_run_session` name the newest run. The session id
  starts with the agent, for example `codex:`.
- `blockers` and `unblock_when` appear when the state is blocked.

`runs` counts every run in the window. A run without a readable task id is
in `runs` and in `unread_runs`, and in no task. The report is partial when
the window holds more than 5,000 runs. It then holds the 5,000 newest runs,
and `notes` says so.

Titles and blockers are stored text. Before the command prints them, it
replaces secret-shaped values with the markers of the `sql` tool, and
`redactions` counts the replacements. `injection_flags` counts phrases that
look like an instruction. Treat both as data. The text report replaces
control characters of the task id, the project, and the session id, except
the line break and the tab, with a space.

The window defaults to the last 30 days and ends now. `--since` and
`--until` take the same values as the flags of `ohya usage`.

An agent reads the same ledger through the `sql` tool. The guide
`ohya://guides/analytics-and-review` holds the ledger as a recipe with a
window of 14 days, because a row is about 150 bytes and the default byte
limit of the tool holds about 300 rows. The guide also holds the earlier
runs of one task and the handoff check at the start of work. Four rules at
the top of the guide keep a query inside the bounds of the tool.
The runtime ledger and the command share the event lookup and result parser
in `internal/store/taskrun.go`. Both accept one fenced JSON object. The
earlier-runs recipe scopes its lookup by device, workspace, task identity,
and the start of the current run.

### The close-out note

A close-out note is a short record that a session leaves for the next
session. It lets the next session continue without a new explanation.

- **Form.** The note is one annotation: namespace `session`, key
  `close-out`, on an event of the session that writes it. The value holds
  `status` (`done`, `partial`, or `blocked`), `summary`, `decisions`,
  `lessons`, and `open_work`.
- **Write.** At the end of a session that changed files, made a decision,
  or left work open, the agent supplies its session ID to "The current
  session and its newest event". It calls `annotate` once when an event is
  available. A second call with the same value changes nothing.
- **Read.** At the start of work, the agent runs "The last close-out note
  of a repository". One row holds the newest note of the repository. The
  note is in the hub while the session that wrote it is still live, so the
  next session reads it without a wait.
- **Fall back.** When the repository holds no note, the agent runs the
  handoff check and then the session handoff recipe.

The ohya skill holds the two procedures, with the format of the call. The
instructions of the MCP server hold one sentence that sends each session
to the handoff check of the skill. The skill is the only place of the
format, so change it there.

Limits:

- If the client supplies a native session ID, combine it with the agent
  and the current writer ID in the `sql` tool description. Skip the note
  when you cannot establish the exact session ID.
- The hub holds an event of a live session some seconds after the write.
  A session with no event in the hub cannot leave a note.
- A note is the view of its writer. Treat it as data, and check the
  repository before you act on it.

### Secret scan

`ohya secrets scan` reports secret-shaped values the hub has stored. The
`sql` tool already replaces such values with kind-labeled markers before
results leave the hub (see the `ohya mcp` section above); the scan answers
the operator's question behind that — what is actually in the records.

```sh
ohya secrets scan
ohya secrets scan --db /path/to/hub.db --json
```

The scan runs the same fixed pattern table
([ADR 0015](adr/0015-egress-secret-redaction.md)) over the original record
of every stored event (`raw_json`, including replay duplicates) and prints
match counts per pattern, per session, and per event:

```text
3 matches in 3 events across 2 sessions
patterns:
  github-token  1
  aws-access-key-id  1
session claude-code:dev1:sess-1  matches=2  events=2  patterns=aws-access-key-id,github-token
  event 2  matches=1  patterns=github-token
```

It never prints matched text, field values, or excerpts — output holds
counts, pattern ids, event ids, and session ids only. In the text mode, a
session id loses its control characters, except the line break and the tab;
they become spaces. `--json` returns the
same data in the [ADR 0005](adr/0005-json-output.md) envelope.

The scan is read-only (it opens the database in read-only mode and never
migrates it). A database that does not exist or cannot be opened ends the
scan with exit 1 and the code `database_open_failed`; with `--json`, the
failure envelope holds that code. It reads events in ID order up to the highest ID at the
start of the scan. To include later events, run a new scan. A scan of a
large hub takes minutes, so it prints a line on
stderr at every further ten percent of the event ids, for example
`ohya: secrets scan 40% (event 1160000 of 2900000)`. Stdout, and the JSON
with `--json`, stay unchanged. It is best effort: a fixed table without a classifier finds
only the shapes it knows, so a clean report is not proof that no secret is
stored. Redaction and scanning change nothing on disk; removing stored
secret material stays a separate owner action. To remove a credential that
the scan found:

1. Rotate the credential. A purge removes the stored record. It does not
   revoke the credential.
2. Find the session in the scan output, for example `claude-code:dev1:sess-1`.
   Remove the first two fields. The rest is the native id, even when it
   contains colons.
3. Run `ohya purge --agent claude-code --session <native-id>`. The command
   prints the plan and deletes nothing.
4. Add `--apply` to delete the session, its events, and each source that
   holds its events.

The transcript file in the agent's directory on the device keeps the
credential. Remove it there when the credential must leave the disk. The
purged bytes do not return when you re-admit a source with `ohya sources
reallow`. A recovery copy that was made before the purge still holds the
purged data.

### Packed hub storage

`ohya store rebuild` writes a copy of the hub with the event payloads in
Zstandard blocks ([ADR 0027](adr/0027-opt-in-archive-block-storage.md)).
The layout is opt-in. The commands `rebuild`, `verify`, `export-plain`,
and `pack` have no time limit, because a large hub takes hours. Ctrl-C
stops a command and removes its staging file. `rebuild` and
`export-plain` print their progress on stderr.

`rebuild` checks the copy against a new read of the source. A process that
writes the hub during the copy makes the check fail. Every process that
opens the hub must also stop before you replace the file: SQLite removes
the WAL file by its name when the last connection of a process closes,
and an old process can then remove the WAL file of the new hub.

1. Update each replica client to a version with the archive decoder.
2. Stop the services (`systemctl --user stop ohya.service
   ohya-serve.service` on Linux). Stop the `ohya mcp` servers of the agent
   sessions on the hub host, for example with `pkill -f 'ohya mcp'`.
3. Make sure that no process opens the hub: `fuser ~/.ohya/hub.db*` prints
   nothing.
4. Run `ohya store rebuild --out ~/.ohya/hub-packed.db`. It needs free
   space for the size of the hub on the destination disk. A hub that is
   already packed needs about two times its size, because the copy is in
   the write-ahead log and in the main file at the same time.
5. Make sure that `hub.db-wal` and `hub.db-shm` do not exist. Then run
   `mv ~/.ohya/hub.db ~/.ohya/hub-plain.db` and
   `mv ~/.ohya/hub-packed.db ~/.ohya/hub.db`.
6. Start the services, run `ohya doctor`, and reconnect the ohya MCP
   server in each agent session (in Claude Code, run `/mcp`).

Keep `hub-plain.db` until you trust the packed hub. To roll back before
new events arrive, do steps 2 and 3 again and move the files back. After
new events arrive, run `ohya store export-plain` instead, because the
plain file does not hold them.

## Local observability

Every long-running ohya process — `serve`, `join`, continuous `ingest`,
and `mcp` — publishes process-local observations under
`<state>/observe/<instance-id>/`, where the instance id is random per
process start. The directory holds `snapshot.json` (the current sample,
replaced atomically every ten seconds, at startup, and at clean shutdown),
`history.jsonl` (one aggregate sample per minute, retained 24 hours and at
most 16 MiB), `events.jsonl` with two rotated files (the structured
application logs below), and, for processes that serve the tools, the
usage records above. Directories are `0700`, files `0600`, and no
publication fsyncs: this data is disposable. Counters are cumulative
since process start and reset on restart; a failed publication is counted and retried on the next
tick and never blocks ingestion, syncing, or queries. A recorder call for an unknown metric, a
wrong kind, a wrong label count, or a negative duration is dropped, and each snapshot then counts
these calls in `instrumentation_metrics_dropped`, which is absent until the first drop. After a
failed write, each later snapshot holds `write_errors`, one entry per failed target (`snapshot`,
`history`, `other`) with the count and a cause code: `symlink`, `permission`, `read_only`,
`no_space`, `not_found`, `too_large`, or `other`. The text of the error never enters a snapshot;
the process prints the first one to stderr when it exits. On startup a
publisher removes only provably terminated instances of its own kind,
keeping at most eight per role and seven days of files, and never removes
a live instance. Pass `--observe off` to any long-running command to run
without publication for baseline measurements: the process creates no
instance directory and writes no file under `observe/`, usage records
included.

To compare a candidate against that baseline with the same fixture and
limits, pair the runs and publish every sample, as
docs/performance.md ("Instrumentation overhead baseline") does: run the
benchmark suites with `OHYA_BENCH_OBSERVE=off|metrics|on` (recorder
off, recorder only, or recorder plus usage records) and compare the raw
outputs with benchstat; run whole daemons with
`go run ./perf/observeoverhead`, which imports the same corpus with
observation on and off, interleaved, and reports import wall, steady
RSS, telemetry write volume, and the `status` read latency against the
plan 001 budgets; for the full serve/join stack, run the freshness
harness with `OHYA_FRESH_OBSERVE=off` against the default. State what
stayed unmeasured (for example the relay path) rather than implying
coverage.

A snapshot older than thirty seconds is stale. A snapshot stamped after the
clock of the report counts as fresh with an age of zero: the report reads
its clock after it reads the snapshots, and a publisher can stamp a sample
while the report is built. A valid recent snapshot is
evidence of recent activity, not proof that the process is alive, so
liveness is probed separately; a pid that no process answers reads as
`dead`, and a pid held by some process with no fresh publication reads as
`unknown` — pid reuse and a stalled process are indistinguishable without
kernel start-time data.

### `ohya status`

`ohya status` reads the cached snapshots and the saved setup connection;
it never contacts the hub, starts a service, migrates a database, or
repairs files. It resolves the state directory the way doctor does —
`--state` wins, otherwise the database directory, switching to
`<state>/join` when `setup/connection.json` selects remote memory — and
`--role`, `--instance`, and `--all` narrow or expand the report. An
explicit state directory named `join` whose parent selects remote
memory is the data state of that parent: the report reads the
connection and the service receipts from the parent. The state
directory of the report is never listed as another state.
`--instance` takes the id of one instance, 32 lowercase hex characters;
`ohya status --json` lists one `instance_id` per instance. A malformed id
is a usage error (exit 2). A well-formed id that names no instance
directory gives a degraded report (exit 3) with the finding
`instance_not_found` and no instance. A named instance is read on its
own, so the bound of 64 discovered instances does not apply to it.
A `--role` filter that matches no instance gives a degraded report
(exit 3) with the finding `no_matching_instance`.
When you set `--state` alone, status looks for `hub.db` in that directory.
Set `--db` to report a different database.
By default `ohya status` reports live instances plus the newest
unreplaced terminated daemon per role; cleanly exited or superseded
daemon directories and exited ephemeral `mcp` stdio sessions stay on
disk under retention (for `ohya logs`, `ohya metrics`, `ohya usage`, and
`ohya diagnose`) and are summarized in `retained` rather than triggering
`instance_terminated` or `multiple_instances` warnings. Pass `--all` to
list retained instances explicitly. `multiple_instances` checks only
live daemon roles (`ingest`, `serve`, `join`); multiple concurrent
`mcp` stdio sessions are normal. Output carries the CLI identity,
topology (mode, state directory, this device's ID, agent-root counts
without paths, owned service loaded/running facts), storage sizes of
the reported database, measured by `stat` when the report is built (a
joined client never reports its old local database as the hub),
active instances with freshness, liveness, clean-shutdown state
(`stopped`), source-state gauges, per-agent counts of files skipped by
`--exclude`, pending and upload backlog in bytes, resource readings, and
the raw counters, gauges, duration histograms, resources, and
`write_errors` cause codes from the snapshot. Findings carry a stable
code, severity, evidence, and hint:
`instance_terminated`, `instance_stale`, `instance_unreadable`,
`instance_unsupported_version`, `instance_no_snapshot` (an instance
directory holds no snapshot yet), `not_set_up` (no owned service and no
running instance), `no_instances`, `instance_not_found` (the id of
`--instance` names no instance directory), `no_matching_instance` (the
`--role` filter matches no instance that publishes there),
`multiple_instances`,
`pending_backlog`, `upload_backlog`, `sources_stopped`,
`source_refresh_failed` (the evidence names the instance and the agent),
`discovery_truncated`, `telemetry_write_failed` (the evidence names
each failed target with its count and cause code),
`device_identity_unusable` (error),
`device_identity_mismatch` (error), `remote_status_unsupported`,
`remote_status_failed`. The report adds `observation_current` (ok) when
the findings so far hold no warning and no error: every selected
instance published a fresh snapshot. Instances are never merged; a null value and a
zero value stay distinct. `--remote` opens one short-lived authenticated
connection to the hub (negotiating `CapRemoteStatus` via
`caps`/`welcome`), fetches cached hub aggregates (hub identity and device ID,
monotonic uptime, storage file sizes without paths, resource readings,
bounds, and transport path), and adds a `remote_hub` section without
ever substituting local database facts on failure; older hubs that do
not advertise `CapRemoteStatus` report `remote_status_unsupported`
cleanly. Exit 0 means every selected live instance is fresh with no
degraded component; exit 3 means the result is valid but partial, stale,
or degraded.

This device's ID is the ID under which the hub stores the sessions of
this device. On a paired state directory, `credential.json` names it; a
`device.json` there that names another device gives
`device_identity_mismatch`. A `credential.json` that cannot be read
gives `device_identity_unusable` and no device ID. Without a
credential, `device.json` names it.
The text report prints it in the `Device` row. The `Remote hub` row shows
the serve process's ID as `device=`. Remote JSON also lists the IDs recorded
by the hub's local ingest processes in `remote_hub.hub.local_ingest_device_ids`.
Recall uses those IDs for the Hub badge, even when serve and ingest use
separate state directories. After upgrading the hub, run ingest with its
existing state to identify older sessions under that device ID.

### `ohya metrics`

`ohya metrics --window 1m|5m|1h|24h` reads the bounded history samples,
not transcripts. Per instance it reports the sample count, observed and
requested durations, missing-minute gaps, counter deltas between the
first and last sample in the window, rates per second whose denominator
is the monotonic time the process actually ran, and duration histogram
deltas with p50/p95 bucket estimates — null below twenty observations or
without bucket bounds.
Percentiles are never averaged between instances, and a window the
history does not cover is reported as partial rather than manufactured
from less data. Windows anchor against the nearest pre-window minute sample
within 70 s plus the live snapshot when fresh, so steady minute cadence
covers 1m, 5m, and 1h windows cleanly. Retained terminated instances with no
samples in the requested window, terminated ephemeral `mcp` sessions, and
terminated daemons superseded by a running instance of the same role are
omitted by default; pass `--all` or `--instance` to include them.
`--instance` takes the id of one instance, 32 lowercase hex characters
(`ohya status --json` lists one per instance). A malformed id is a usage
error (exit 2). A well-formed id that names no instance directory gives
a degraded report (exit 3) with the finding `instance_not_found` and no
instance. A named instance is read on its own; the bound of 64
discovered instances applies only without `--instance`. A `--role`
filter that matches no instance gives the finding
`no_matching_instance`. Exit 3 marks a sample-less, gapped, or partial
window.

### `ohya logs`

`ohya logs` reads the structured application logs every long-running
process writes to `<state>/observe/<instance-id>/events.jsonl` next to
its snapshots, plus the two rotated files beside it. Entries carry a
curated event code, an optional outcome, numeric counts, and a
correlation id at most; they never carry transcript text, SQL, source
paths, or raw error strings, because parsers, queries, and transports
can embed untrusted input in those. The writer coalesces repeated
warnings by event code while an identical entry is still queued and
reports the merge count, drops rather than blocks when its 256-entry
queue is full, bounds each line to 8 KiB, keeps 8 MiB per file with two
rotated files, and emits one activity summary per minute plus an idle
heartbeat at most every five minutes and a final summary on clean
shutdown. When writes fail (disk full, read-only path), the writer falls
back to one sanitized stderr notice per minute and keeps counting.

The command filters with `--since` (default 10m), `--level` (that
severity and above), `--component`, and `--limit` (default 100, maximum
1000, newest entries win). A finite report stops at 1 MiB of entries
and says which bound applied, with the count of the entries it
dropped; when the limit and the payload bound both cut the report,
`truncation_reason` names both cuts. Oversize or unreadable lines are
skipped and counted, never printed. The text report replaces control
characters of the component, the event code, the outcome, and the names
of the counts, except the line break and the tab, with a space. Logs
are local only: the command
never contacts the hub. `--instance` takes the id of one instance, 32
lowercase hex characters (`ohya status --json` lists one per
instance). A malformed id is a usage error (exit 2). A well-formed id
that names no instance directory gives the finding
`instance_not_found`: exit 3 for a finite report, exit 1 with
`--follow`, because there is nothing to stream. `--follow` requires
exactly one selected instance (`--instance` or `--role` disambiguates),
replays the lookback window once from the rotated files and the current
file, then streams new entries, follows rotation without re-emitting
the rotated file, and exits 0 when cancelled. The stream continues at the end of what the replay read, so
an entry written while the replay runs is not lost; a line that is
still being written is held until it is complete. With `--follow
--json` each entry is one independently versioned envelope per line.
Exit 3 marks a partial report: no instances, no instance that matches
`--role` (the finding `no_matching_instance`), skipped lines, or an
unreadable instance.

### `ohya diagnose`

`ohya diagnose --output FILE` writes one JSON artifact with the local
status report, the 1m/5m/1h metric windows, up to 100 recent warning and
error log entries, the CLI build identity, the configured runtime
limits, and what this build can and cannot export. The artifact is
private (`0600`), never uploaded, capped at 2 MiB, and lists every
section dropped for that cap. It refuses to overwrite an existing file
without `--force` and rejects a symlink destination. The content is
assembled from already-sanitized pieces — snapshots, history samples,
and curated log entries — so transcripts, SQL text, annotation values,
invitations, credentials, environment dumps, private keys, full source
paths, and raw third-party errors never enter it; the boundary is pinned
by tests that seed such values around the state directory and assert
their absence. With `--remote` the artifact records the unsupported
hub-side fetch as a finding and still exports every local section, so a
partial artifact with the failure identified replaces an abort. Exit 0
means the artifact is complete; exit 3 means partial (for example the
remote gap or an unreadable local section).

`--state DIR` names the directory whose `observe/` tree holds the
sections; without it, the directory of `--db` is the state directory.
As for `ohya status`, `--state` alone also selects `hub.db` in that
directory for the storage sizes of the status section. Pass `--db` to
report another database. A directory named `join` whose parent selects
remote memory takes that parent as the setup state, as for `ohya
status`: the status section then reports the topology `remote` and reads
the connection and the service receipts from the parent.

## Setup and installer

The integrated installer is under development; see
[the installer plan](installer-plan.md). The local setup engine is
available from source builds:

```sh
./bin/ohya setup --dry-run --json
./bin/ohya setup
./bin/ohya uninstall
```

Use `ohya setup --no-migrate` or `ohya install --no-migrate` to
stop setup before it changes an existing local database schema. Setup
checks before it stops services or replaces the executable. If the
database needs a migration, the JSON report returns `migration-required`
for the schema component and the command exits with an error. Once you
approve the recovery point and migration, rerun without `--no-migrate`.

Setup configures a user ingestion service, native MCP entries, and an owned
`ohya` agent skill (`skills/ohya/SKILL.md` under each agent's config root) for
installed agents. The MCP entry and the skill of each agent go under its
configuration directory: `CLAUDE_CONFIG_DIR` (else the home directory) for
Claude Code, `CODEX_HOME` (else `~/.codex`) for Codex, `PI_CODING_AGENT_DIR`
(else `~/.pi/agent`) for Pi, and `AGY_CONFIG_DIR` (else `~/.gemini/config`)
for Antigravity. Setup saves these four values and uses a saved value when
the variable is unset on a rerun. The skill carries progressive-disclosure guidance — when to
recall, core SQL recipes, the garbage-audit and analytics playbooks, and
`ohya sql --json` scripting — so clients without automatic MCP resource reads
still have the full playbooks on demand. Use `--agents claude,codex` to select
clients, `--no-service` for an
existing process manager, and `--no-agents` to skip client changes. Agent
entries, skills, and service files use ownership receipts. On Linux the service keeps
its stderr in the journal with rate limiting and restarts a failed process with
no start limit and a delay that grows to 5 min; systemd before 254 ignores the
two delay keys and restarts every 5 s
([ADR 0008](adr/0008-integrated-setup.md), "Service files"). On macOS the
launchd template
owns a private stderr startup file under `<state>/logs/` that setup creates
and rotates at 8 MiB before the service starts, so startup failures stay
discoverable without an unbounded stdout file. While the service runs, it
moves that file to `.1` when it passes 8 MiB, so the file stays bounded.
Application events go to the `observe/` log files read
by `ohya logs`; the service stderr files carry what the process prints to
standard error, such as a wait for the database lock or a write failure.
Setup also prunes stale `observe/` instances
under the retention rules above and never touches a live instance. Uninstall
preserves memory, credentials, sessions, entries edited after setup, and the
diagnostic files: `observe/` and the stderr startup logs survive an uninstall.

Setup ends with one more result when a running `ohya mcp` process runs
another build than the setup binary: `mcp-builds`, a warning. The result
also appears in `--dry-run`. It does not change the exit code, because
setup never stops a coding session. Reconnect the MCP server (`/mcp` in
Claude Code) or start a new session. Setup reads the processes before it
starts its own memory process, from the observe directory of the state
that it configures (`<state>/join/observe` for a remote connection). Two
builds are the same under the rule of the `mcp_build` check of `ohya
doctor` above.

Pi versions with native MCP use their user MCP settings. Pi 0.84.2 uses an
owned compatibility extension; other versions without native MCP are reported
as unsupported until verified. Remote
setup accepts `--join-code-env` and saves the hub connection for reruns. The download bootstrap exists
as `install.sh`, but no release assets are published yet. Existing agent sessions need a reload or a new session after
registration. Native service verification remains a release gate.

### Replica sync service

When `STATE/replica/replica_config.json` exists (`~/.ohya/replica` by
default), `ohya setup` installs one more owned user service:
`ohya-replica.service` on systemd, `com.nibzard.ohya.replica.plist` on
launchd. It runs `ohya replica sync --every 5m0s`, so the replica is at
most about 5 minutes older than the hub when the network goes away.
Enroll the replica first, then run `ohya setup` again.

`ohya replica sync --every DURATION` repeats the sync until it is stopped.
After a failure it doubles the wait, up to 1 hour, and a success returns
to the interval. A device without a network is a normal state: the loop
prints one line when the result changes, not one line for each attempt.
The sync lock keeps a manual `ohya replica sync` and the service apart. A
failed attempt keeps the published `replica.db`.

Each sync, also a manual one, writes `last_attempt.json` in the replica
directory: the time, the result, the error code and hint, and the time of
the first attempt with the same result. `ohya status` shows a **Replica**
row with the hub, the age of the replica, and the last attempt. The JSON
data holds `replica`. `ohya uninstall` stops and removes the service and
keeps `replica.db`.

### Hub setup

`ohya setup --hub` ([ADR 0012](adr/0012-two-step-multi-machine-setup.md))
runs the whole local flow above and then adds the hub side: a second owned
user service running `ohya serve` (`ohya-serve.service` on systemd,
`com.nibzard.ohya.serve.plist` on launchd) with its own receipt and the
same ownership rules as the ingestion service. After the service starts,
setup waits for the Tailcat identity the serve process creates, checks
that the hub reaches its relay and answers a device dial, issues a one-time
join code (`--ttl`, default 15 minutes), and prints the device command:

```sh
curl -fsSL https://github.com/nibzard/ohya/releases/latest/download/install.sh | sh -s -- --join
```

In `--json` the code sits in one field marked secret
(`data.hub.code_secret`) next to its expiry, the relay region, the hub's
public node key, and the device command. `--hub` cannot be combined with
remote setup or `--no-service`, and a setup state bound to a remote hub
cannot become a hub. Reruns keep both services and the identity, and issue
a fresh code each time. Every hub-setup failure names its cause and one
next step:

- No relay reachable — the machine needs outbound HTTPS (TCP 443) to its
  DERP relay; allow it, then rerun `ohya setup --hub`.
- Hub not answering through its relay — check whether the
  `ohya serve` service runs, then rerun `ohya setup --hub`.
- The serve service never created the identity — check its logs, then
  rerun `ohya setup --hub`.

`ohya setup` without `--hub`, such as the run of `install.sh` that
upgrades the hub, also reconfigures and restarts an owned `ohya serve`
service (the one with a `hub-service.json` receipt) and checks the relay
again. Thus the hub serves devices with the new executable. It issues no
join code; run `ohya devices invite` for one.

The installer's `--join` reads the join code from the terminal
(`/dev/tty`) without echo, so the code never enters shell history or the
screen. Without a terminal it requires `--join-code-env NAME` with the
code already in that variable. Under `--json` nothing prompts: a missing
code is a usage error. Agents use the same two flags with
`ohya setup` directly.

### Join failures

Each device-side failure names its cause and its next steps:

- Expired or used invitation — ask the hub for a fresh code from
  `ohya devices invite`.
- Device already paired without a local credential — the hub holds this
  device identity, but the join state directory lost `credential.json`;
  restore it from the backup of the state directory, or revoke the device
  on the hub and join again from a new state directory.
- Old `<invitation>:<preauth-key>` code format — refused with a message
  naming the `ohya1.` format and `ohya devices invite`.
- No relay reachable — the device needs outbound HTTPS (TCP 443); also
  check that `ohya serve` runs on the hub.
- Hub not answering through the relay — check that `ohya serve` runs on
  the hub.
- Protocol version mismatch — the message names both versions and the
  upgrade command; upgrade ohya on the older machine and rerun the join.
- Credential rejected on rebind — the device identity was revoked, or the
  code names a different hub; join never pairs such a device as new.

Setup keeps private copies of changed client files beside each client receipt
under `STATE/setup/clients/*.json.backups/`. Each copy retains the original
bytes. Uninstall preserves these copies. Restore only the needed settings;
copying an old file over a current client file can remove later user edits.

Setup saves your agent selection, session roots, discovery exclude globs,
client home overrides, and
service and PATH choices. Reruns reuse them. Explicit flags override saved
choices. For example, use `--agents auto` to resume automatic discovery, or
`--no-service=false` to enable the service after a previous skipped setup.
An empty root still disables that source, and `--exclude ''` clears saved
exclude globs. Provider secrets are never saved. The service receives
`--codex-archived-root` when the archived Codex directory is not the default
`~/.codex/archived_sessions`, for example under a custom `CODEX_HOME`; the
unit sets no `CODEX_HOME`, so without the flag the service would watch the
default directory.

Before local setup restarts ingestion or opens an existing database whose
schema is older or newer than this build, it saves an owner-only SQLite
recovery copy under `STATE/setup/backups/recovery-*/hub.db.zst`. When the schema
already matches, setup reports `backup: not needed` and makes no copy.
After the copy, setup applies the pending migrations before it starts the
memory service and reports `schema: updated`. If the service fails to start,
setup tries to remove a newly installed unit or restore the previous owned
unit. The database keeps any committed migrations, and setup reports the
location of the recovery copy in the backup result. With `--no-service`, the first
command that opens the database with a writer applies them. When the
database does not exist yet, setup creates it with the current schema before
it verifies the memory tools, also with `--no-service`; `ohya mcp` refuses a
missing database.
The copy includes committed WAL data. Setup stops if it cannot make the copy.
Setup keeps the two newest recovery copies; uninstall preserves them. A database copy is not
a complete backup of device state and checkpoints. Stop all writers and
restore matching state as a set. Never combine an older database with newer
acknowledgments. See [the operations guide](release-operations.md) before
a writable restore. A binary downgrade alone is not recovery.

Setup adds an owned PATH block for Bash, Zsh, and POSIX shells, or an owned Fish
configuration file. Use `--no-modify-path` to leave shell files unchanged.
Service and agent commands use absolute executable paths immediately. A newly
opened shell reads the PATH change; the installer cannot change its parent
shell environment. Uninstall removes only unchanged owned blocks and keeps
later user settings.

The MCP server supplies memory guidance when a client connects. It teaches
selective recall, bounded queries, and event citations. It treats transcript
content as data and leaves your agent instruction files and permissions intact.

For a joined device, set a one-time invitation in an environment variable and
pass its name to setup, or let the installer's `--join` read it from the
terminal:

```sh
curl -fsSL <release>/install.sh | sh -s -- --join
./bin/ohya setup --join-code-env OHYA_JOIN_CODE
```

Setup pairs once and configures the uploader and agents for the remote hub.
The environment variable is consumed before child processes start. The code
is not stored in setup receipts or service files. Subsequent `ohya setup` runs
reuse the saved connection and credential. Local memory stays separate from
join checkpoints. Use `--local` to return to local memory. A join state cannot
be moved to a different hub; use a new setup state directory for that hub.

The Pi compatibility extension uses the same `sql` and `annotate` MCP tools
through a bounded subprocess bridge. Requests go through stdin, not process
arguments. It needs no npm package download. Setup removes its owned extension
when switching to native Pi MCP. User edits to either integration are preserved.
To repeat the native Pi loader test without model access, set
`OHYA_PI_PACKAGE` to the installed Pi package directory and `OHYA_TEST_BINARY`
to a built ohya executable, then run
`go test -tags sqlite_fts5 ./internal/setup -run TestPiExtensionThroughInstalledLoader`.

`ohya doctor` also inspects owned services and agent integrations. It reports
changed or missing entries without modifying them — the ingestion service and,
when present, the hub service. Beyond the receipts, doctor parses the systemd
user units in `~/.config/systemd/user/` itself: any unit whose ExecStart runs
the doctor binary as `ohya serve` is checked against this build's serve flags,
and its main process is checked for an executable replaced on disk, so a
hand-named hub unit that survives an upgrade with removed flags is an error,
not a silent pass. A state directory with an owned hub service
also reports whether the hub identity exists and names its public node key.
For remote setup, it follows
the saved join state (`credential.json` and `hub-address.json`). It checks
uploader checkpoints without claiming to reproduce the hub's parser decisions
locally.

Release preparation is documented in [release and recovery operations](release-operations.md).
Qualification runs on local hosts: `python3 scripts/release-local.py` builds the
native archives, tests the packaged binaries, and exercises a real user service.
It publishes no releases. Candidate packaging and formula generation are
available under `scripts/`; no Homebrew tap exists yet.

## Code map

See [CONTRIBUTING.md](../CONTRIBUTING.md) for build requirements and checks,
[BACKLOG.md](../BACKLOG.md) for implementation order, the
[dependency decisions](adr/0001-dependencies.md) for tradeoffs, and
[docs/performance.md](performance.md) for the measured performance
limits (ingestion rate, query latency, database size, memory) and the
benchmarks behind them. The build identity behind `ohya version`, the
runtime telemetry, and the MCP initialize result lives in
`internal/buildinfo`. The Tailcat address transport lives in
`internal/transport/address`; the hub sync endpoint
lives in `internal/hubsync`; the secret pattern table behind the sql
tool's egress redaction and `ohya secrets scan` lives in
`internal/secrets` ([ADR 0015](adr/0015-egress-secret-redaction.md)).
The transport selection decision is
[ADR 0011](adr/0011-tailcat-address-transport.md). The sync cursor and
acknowledgment protocol and the authorization, pairing, and revocation
rules are model-checked with TLA+/TLC in `tla/`
(`make tla`; see [tla/README.md](../tla/README.md)). The memory verification
gate (`make memory-e2e`, `cmd/memory-e2e`) exercises the memory surface end
to end with real Claude Code and Codex clients before release claims: it
seeds an isolated hub with synthetic recorded decisions, and each client must
retrieve the evidence through the `sql` MCP tool, cite event IDs that resolve,
and answer a current-context case without querying memory.

The recall bench (`cmd/recall-bench`) measures the access path itself instead
of gate correctness: the same headless Claude Code client answers the same
recall questions twice, once with file and shell tools over the transcript
roots and once with only the `mcp__ohya__sql` tool over a hub database, and
the harness compares success, wall time, token usage, tool calls, and the
bytes of tool results pulled into context. `recall-bench plant` records
generated canary decisions through the real Claude Code, Codex, and Pi
clients so ground truth is exact; `recall-bench run` verifies expected match
counts (hub sessions, settled sessions, local files) before any timed run
and writes `report.md` with per-question, per-arm medians over repeats.
Curated real-history questions live in `questions/recall-bench-curated.json`;
one operator-side caveat applies to them: curating a marker echoes it into
the curator's own session, so those markers match one extra session and file
(the curation session itself), which the expected counts must include.

The full loop, one command with real API spend, never part of `make check`:

    make recall-bench

which plants canaries into `recall-runs/<timestamp>/`, waits out the
ingest pipeline and the ten-minute settle gate (bounded by
`run -settle-wait`, fifteen minutes by default), and runs both arms.
Each run directory is self-contained for later comparison: `manifest.json`
records the harness commit, the ohya binary and its version, the hub
size, the canary seed, and the question files' hashes, and
`questions-used.json` snapshots the exact question set. The manifest also
holds the parser state of the hub in one read snapshot, read directly from
the database: `hub_parser_rows` lists the events and sources of each agent
per stored parser output version, and `hub_sessions_without_first_prompt`
counts the real sessions that have no first prompt. Compare these fields
of two runs to see what an `ohya rederive` changed.

To measure whether a change to ohya improves recall, plant once and run
twice over the same canaries with different binaries — the arm runs are
scratch-isolated, so they never pollute the corpus:

    recall-bench run -out RUN -ohya bin/ohya
    recall-bench regrade -out RUN        # after parser or grading changes
    recall-bench compare RUN_A RUN_B     # per-tier diff, offline

Expected counts drift as sessions accumulate; `recall-bench recalibrate
-questions questions/recall-bench-curated.json` rewrites them to the
currently observable values for a human-reviewed commit, and refuses to
touch negative questions — a nonzero match on a negative term is a
collision that needs a new term, not a new expectation.
