# Codex session fixtures

Synthetic, hand-authored fixtures for the OpenAI Codex CLI session format. All
values are invented. The files contain no real transcripts.

Verified against codex-cli 0.166.0 on 2026-11-13 (the corpus also contains
files written by 0.104 through 0.167; the envelope is unchanged). The corpus
held 2,488 files under `~/.codex/sessions/` (3.0 GB), from 2026-02-20 onward.
Re-verified corpus-wide on 2026-11-14 (T044) over 2,491 files written by
0.104.0 through 0.169.0: the usage-field identities below and the resumed-page
enumeration under [Native session identity](#native-session-identity). The
MCP tool-call records were captured live from 0.169.0 on 2026-11-16 (T103,
[mcp-tool-call.jsonl](#mcp-tool-calljsonl)). The message records of a turn
were captured live from 0.172.0 on 2026-11-30
([user-message-item.jsonl](#user-message-itemjsonl)).

## Verified format

### File layout

- `~/.codex/sessions/YYYY/MM/DD/rollout-<timestamp>-<uuid>.jsonl` — one rollout
  file. The date directories come from the local session-start time. Every
  file in the corpus matches this pattern; there are no other files under
  `sessions/`.
- `~/.codex/archived_sessions/` — a sibling of `sessions/` holding rollouts
  Codex moved out of it (observed 2026-11-15: 6 plain-JSONL files, 1.5 MB,
  Feb–Sep 2026, none duplicated under `sessions/`; the directory was absent
  again on 2026-11-16 while `sessions/` remained). ohya watches it as a
  second default codex root (`$CODEX_HOME/archived_sessions`), so archived
  rollouts ingest like `sessions/` rollouts and a file moved between the two
  roots keeps its checkpoint.
- Resumed or paginated threads add a second UUID:
  `rollout-<timestamp>-<thread-id>_<resume-id>.jsonl`. The second UUID never
  appears inside the file. See [Native session
  identity](#native-session-identity).
- No compressed session files exist anywhere under `~/.codex`: all 2,488
  session files are plain JSONL (the only `.gz` files are plugin assets).
- `CODEX_HOME` overrides the root. Verified with codex-cli 0.166.0: with
  `CODEX_HOME=<dir>` set, Codex created `<dir>/tmp/` and read `auth.json` from
  there, and never touched `~/.codex`. Ingestion must honor `CODEX_HOME`.
- Other content under `~/.codex` is not a session source: `history.jsonl`
  (user prompt history, duplicates session text), `session_index.jsonl`
  (thread id, name, updated time), `attachments/`, `log/`, and several SQLite
  databases (below).

### Framing

Append-only JSONL. One record per line. The envelope is
`{"timestamp", "type", "payload"}`; records from newer versions add an
`ordinal` (a per-thread counter, see below). Timestamps are ISO 8601 UTC with
milliseconds, for example `2026-11-13T09:00:01.000Z`. Files almost always end
with `\n`; one file in a 150-file sample did not (a crash mid-write).
Malformed complete lines also occur (two in the same sample). Both are
reproduced in fixtures below.

### Record kinds

Top-level `type` values observed:

- `session_meta` — always the first line. The payload carries `id`,
  `timestamp`, `cwd`, `originator` (`codex-tui`, `codex_exec`,
  `codex_cli_rs`, `symphony-orchestrator`), `cli_version`, `source` (`cli`,
  `exec`, `vscode`, or a `subagent` object), `model_provider`, and often
  `base_instructions`, `git` (`commit_hash`, `branch`, `repository_url`),
  `history_mode` (`legacy` or `paginated`), `runtime_workspace_roots`, and
  account ids.
- `response_item` — the model transcript. Payload types: `message` (roles
  `developer`, `user`, `assistant`; `content` is an array of
  `input_text`/`output_text` blocks), `reasoning` (often only
  `encrypted_content`), `function_call` (`name`, JSON string `arguments`),
  `function_call_output`, `custom_tool_call` (`name`, string `input`),
  `custom_tool_call_output`, `web_search_call`, `agent_message`, and rare
  tool-search variants. 0.169 also writes `additional_tools`, a developer-role
  message listing the tool catalog (MCP tools appear as
  `mcp__<server>__<tool>`). Assistant messages carry `status`, `phase`
  (`commentary` or `final_answer`), and an `msg_…` id.
- `event_msg` — UI events that mirror the transcript, so a parser must pick
  one stream (prefer `response_item`) or dedupe. Two forms carry the human
  prompt: `user_message` holds it in `message`, and `item_completed` holds
  it in an item of type `UserMessage` (`id`, `client_id` or `text_elements`,
  and a `content` array of text blocks). `agent_message` and an
  `AgentMessage` item repeat assistant text. Other events carry detail the
  transcript lacks: `token_count` (rate limits), `exec_command_end`
  (aggregated output, exit code), `patch_apply_end` (file changes),
  `item_completed` (`CommandExecution`, `McpToolCall`, and message items),
  `sub_agent_activity`, `task_started`, `task_complete`, `agent_reasoning`,
  `context_compacted`, `turn_aborted`, `thread_rolled_back`,
  `web_search_end`, `mcp_tool_call_end`, `thread_settings_applied`,
  `image_generation_end`, `thread_goal_updated`.
  Which form a rollout has was measured on the production hub on 2026-11-30
  (686 real sessions of 14 to 80 events): `user_message` occurs only up to
  codex-cli 0.147.0, the `UserMessage` item is the only form from 0.150.1 on
  and occurs on one device also from 0.87.0 on, and no session has both
  forms.
- `turn_context` — per-turn settings: `turn_id`, `root_turn_id`, `cwd`,
  `approval_policy`, `sandbox_policy`, `model`, `effort`, `summary`.
- `token_usage_record` — usage per API response (below).
- `world_state` — a large harness snapshot (instructions, skill and tool
  hashes, environment). No conversation turns.
- `compacted` — context compaction boundary with a `replacement_history`
  array and window ids.
- `inter_agent_communication_metadata` — collaboration metadata only.

### Native session identity

- `session_meta.payload.id` is the thread id and equals the first UUID in
  the file name (checked on all sampled files). It is the native session id.
- One thread spans multiple files. When a thread resumes or pages, Codex
  writes a new file whose `session_meta.payload.id` is still the original
  thread id; `history_base` records `{thread_id, end_ordinal_exclusive,
  end_byte_offset}` and `history_mode` is `paginated`. Example pair in the
  corpus: the original file holds ordinals 1–984 and its page 979–1019, so
  the ordinal ranges overlap (see the T044 enumeration below for what the
  overlap means). Group files of one thread into one session; never rely on
  byte offsets across files.
- `ordinal` orders records within a thread, including across pages. Older
  files (before about 0.15x) carry no `ordinal`.
- Corpus-wide resumed-page enumeration (2026-11-14, T044): exactly 7 threads
  span two files, all written by 0.157.1 through 0.166.0. Four pages carry
  `history_base` and their ordinal ranges overlap the original's tail; the
  other three re-enumerate from ordinal 1 and carry no `history_base` at
  all. Every record in every page carries an `ordinal`.
- A page does not byte-replay the original's records. At every one of the
  140 ordinals where a page and its original overlap, the two files hold
  *different* records (verified pair `01a18b83…`: the original's turn at
  ordinals 978–984 ends with `event_msg/turn_aborted`; the page's
  `history_base.end_ordinal_exclusive` is 978, and the page re-enumerates
  from 979 — two `thread_settings_applied`, `task_started`, the same user
  prompt the aborted turn had at ordinal 980, now at 983, then the answer
  the aborted turn never produced). A resumed page is a re-enumeration after
  rollback, not a copy.
- Consequence for `(thread id, ordinal)` deduplication: a colliding ordinal
  names two unrelated records, so suppressing the later copy loses real
  data — ingesting the 7 real pairs under the original rule left 140
  suppressed rows and dropped 11 per-response usage records (3 of the 7
  threads) from the token totals. ohya therefore keys the deduplication by
  content (migration 005): a later copy whose bytes equal a stored
  original's is a replay duplicate as before, while a differing record at
  a known ordinal is a distinct record — another original, searchable and
  counted once, usage included. Rollback-aware winner selection through
  `history_base` was evaluated and rejected: it would have to demote
  already-stored originals whenever the original file is ingested before
  its page, which breaks the insert-only write path, and it has no signal
  for the 3 pages that re-enumerate from ordinal 1 without a
  `history_base`.
- No file written before 0.147.0 is a resumed page: no pre-0.147 thread spans
  multiple files, and every file whose own meta has `session_id != id` (331
  files) is a subagent rollout (`source.subagent`, `thread_source`
  `subagent`), not a resume. So no pre-0.147 replay exists that ordinal
  deduplication would miss.
- A page's opening `session_meta` carries the ordinal one below its first
  re-enumerated record (observed 978 opposite a first record at 979), which
  is why parsers must never assign `session_meta` an ordinal: it names an
  existing ordinal of the original file.
- `session_meta.payload.session_id` is the root thread and can differ from
  `id` when the file is itself a resume. Subagent records' usage carries
  `thread_id` (own) and `session_id` (root).
- Subagent rollouts open with their own `session_meta` (with
  `source.subagent.thread_spawn.parent_thread_id`, `depth`, `agent_path`,
  `agent_nickname`, and `parent_thread_id`/`forked_from_id`) followed by the
  parent's `session_meta` as the second line. Two `session_meta` records in
  one file can therefore be legitimate.

### Usage fields

Each `token_usage_record` covers one API response (`response_id`):
`usage` is per response and not cumulative. `turn_token_usage` and
`thread_token_usage` on the same record are running totals for the turn and
the thread. To total a session, sum `usage` over records; never sum the
cumulative fields twice. Keys: `input_tokens`, `cached_input_tokens`,
`cache_write_input_tokens`, `output_tokens`, `reasoning_output_tokens`,
`total_tokens`.

Corpus-wide check (2026-11-14, T044): no file written before 0.153.4
carries a `token_usage_record`, and all 22,209 usage records (versions
0.153.4 through 0.169.0) share the same six keys. Every record satisfies
`total_tokens == input_tokens + output_tokens`, and `cached_input_tokens` is
never above `input_tokens` — so `cached_input_tokens` is part of
`input_tokens`. `cache_write_input_tokens` is 0 in every one of the 310,936
occurrences in the whole corpus (including the cumulative
`turn_token_usage`/`thread_token_usage` objects), so whether it is part of
`input_tokens` stays unverified. Map it to cache-creation tokens only after
a non-zero sample confirms the relation; until then the adapter leaves it
out, and `input + cache reads` still sums to `input_tokens` exactly.

### SQLite databases under CODEX_HOME

The older layout `~/.codex/sqlite/codex-dev.db` (`local_thread_catalog`) does
not exist on 0.166.0. Its successors are schema-numbered files directly under
the Codex home, and the "metadata only" claim does not hold for all of them:

- `thread_history_1.sqlite` — `thread_items`, `thread_turns`,
  `thread_realtime_items`. `item_json` holds full message and command bodies
  (`userMessage` rows average 2.2 KB, maximum 450 KB). It is a projection
  cache, not the source of truth: 511 threads were projected versus 2,488
  rollout files, and `thread_history_projection_state.next_rollout_byte_offset`
  points back into the rollout files. Ingest rollout files, never this cache.
- `state_5.sqlite` — thread metadata (read receipts, attachments, dynamic
  tools); its `rollout_migration_*` tables were empty on this install.
- `logs_2.sqlite`, `goals_1.sqlite`, `memories_1.sqlite`, `queue_1.sqlite` —
  app logs and feature state, not transcripts.

## Parser normalization

`internal/codex` follows the shared parser contract in ARCHITECTURE.md,
"Record handling". For this format it derives:

- Native ID: the non-empty `payload.id` of a `session_meta` at offset 0.
  Every later record of the file belongs to that thread. A file whose first
  record is not such a meta gets the source's synthetic ID.
- Kind: the top-level types `session_meta`, `response_item`, `event_msg`,
  `turn_context`, `token_usage_record`, `world_state`, `compacted`, and
  `inter_agent_communication_metadata`. Every other type is `unknown`. The
  payload type goes to metadata as `payloadType`.
- Ordinal: a non-negative integer `ordinal`, never on a `session_meta`,
  because a page's opening meta repeats an ordinal of the original file.
- `session_meta`: the thread ID goes to metadata as `threadId`. A meta that
  names another thread is embedded context (a subagent rollout repeats its
  parent's meta as line 2). It is marked `embedded` and contributes no
  observations. The thread's own meta contributes `cwd`, `git.branch`,
  `originator`, `cli_version`, `history_mode`, `parent_thread_id`,
  `forked_from_id`, and `source` (`subagent` for a subagent object).
- `response_item` is the searchable stream. A `message` contributes its role,
  the text of every content block with a string `text` field, and `phase`.
  A `reasoning` item contributes its summary and content text. A
  `function_call` or `custom_tool_call` sets the tool name and contributes
  the name and its `arguments` or `input` string. Tool outputs contribute
  their string or block text, and a `web_search_call` its `action.query`.
  `call_id` and `id` go to metadata as `callId` and `itemId`.
- `event_msg` contributes no text, because it mirrors the transcript. It
  sets the prompt, because `response_item` user messages also carry injected
  context: `user_message` from `payload.message`, and `item_completed` with a
  `UserMessage` item from the `text` of its `content` blocks. Other events,
  a `UserMessage` item without text, and other items set no prompt.
- `turn_context` contributes `cwd`, `model`, and `turnId`.
- `token_usage_record` contributes its `response_id` as the message ID, its
  per-response `usage` as written, and `turnId`.

The events adapter maps usage as DB.md, "Invariants", describes.

## Fixtures

Every fixture is synthetic. Each table lists the byte range of each record,
including the trailing `\n`, so tests can assert exact offsets. All records
except the last of `incomplete-tail.jsonl` are `\n`-terminated.

### main-session.jsonl

A main session: meta with `git`, a developer message, a user prompt mirrored
by an `event_msg`, `turn_context`, a reasoning record, a shell
`function_call` pair with its `exec_command_end`, an assistant message
mirrored by `agent_message`, two `token_usage_record`s in one turn (the
second shows per-response `usage` versus growing `turn_token_usage`), and
`task_complete`. The thread id is
`00000000-0000-7000-8000-0000000000c1`, ordinals 0–13.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 422) | `session_meta` | `git.branch` `main`, `originator` `codex-tui` |
| 2 | [422, 718) | `response_item/message` | Role `developer`, permissions |
| 3 | [718, 939) | `response_item/message` | Role `user`, the prompt |
| 4 | [939, 1141) | `event_msg/user_message` | Mirrors line 3 text |
| 5 | [1141, 1478) | `turn_context` | Model `gpt-5-codex` |
| 6 | [1478, 1678) | `response_item/reasoning` | `encrypted_content` |
| 7 | [1678, 1947) | `response_item/function_call` | `shell`, JSON arguments |
| 8 | [1947, 2190) | `response_item/function_call_output` | Answers `call_fixture_0001` |
| 9 | [2190, 2542) | `event_msg/exec_command_end` | Exit code 0 |
| 10 | [2542, 2890) | `response_item/message` | Role `assistant`, phase `commentary` |
| 11 | [2890, 3137) | `event_msg/agent_message` | Mirrors line 10 text |
| 12 | [3137, 3848) | `token_usage_record` | `resp_fixture_0001`, first response |
| 13 | [3848, 4561) | `token_usage_record` | `resp_fixture_0002`; `usage` resets, turn totals grow |
| 14 | [4561, 4780) | `event_msg/task_complete` | Last line; 4,780 bytes total |

### subagent-session.jsonl

A subagent rollout. Line 1 is the subagent's own meta with
`source.subagent.thread_spawn` pointing at the main fixture's thread; line 2
embeds the parent's `session_meta`, as observed in real files. The usage
record sets `thread_id` to the subagent and `session_id` to the root thread.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 565) | `session_meta` | Subagent `Finch`, depth 1, parent `…0c1` |
| 2 | [565, 987) | `session_meta` | Parent's meta, embedded |
| 3 | [987, 1234) | `response_item/message` | Role `user`, the task |
| 4 | [1234, 1555) | `response_item/message` | Role `assistant`, phase `final` |
| 5 | [1555, 2362) | `token_usage_record` | `thread_id` `…0d1`, `session_id` `…0c1`; 2,362 bytes total |

### resumed-page.jsonl

A continuation page for `main-session.jsonl`'s thread: the same
`payload.id` (`…0c1`), `history_mode` `paginated`, and `history_base` with
`end_ordinal_exclusive` 12 and `end_byte_offset` 3,848 — the byte offset
where `main-session.jsonl`'s ordinal 12 starts. Lines 2 and 3 hold
ordinals 12 and 13, which the original file also uses, then new records
continue at ordinal 14. A parser must group both files into one native
session, and the write path deduplicates the byte-identical copies by
`(thread id, ordinal)` plus content. Note: the fixture's
lines 2 and 3 are byte-copies of the original's records, which keeps the
byte-replay dedup path testable — real pages re-enumerate instead (see the
T044 findings under [Native session
identity](#native-session-identity)); `reenumerated-page.jsonl` below
reproduces that shape.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 568) | `session_meta` | Same id as main; `history_base` present |
| 2 | [568, 1281) | `token_usage_record` | Replay of main line 13 (ordinal 12) |
| 3 | [1281, 1500) | `event_msg/task_complete` | Replay of main line 14 (ordinal 13) |
| 4 | [1500, 1726) | `response_item/message` | Role `user`, new prompt (ordinal 14) |
| 5 | [1726, 2048) | `response_item/message` | Role `assistant` (ordinal 15); 2,048 bytes total |

### reenumerated-page.jsonl

A continuation page for `main-session.jsonl`'s thread with the real
resumed-page shape (T044): the same `payload.id` (`…0c1`),
`history_mode` `paginated`, and `history_base` with
`end_ordinal_exclusive` 12 — the page asserts that ordinals below 12 are
the durable prefix, which rolls the original file's ordinals 12–13 back.
Unlike `resumed-page.jsonl`, the page re-enumerates
ordinals 12 and 13 with different records: the aborted turn's prompt is
re-sent as a `user_message`, the regenerated turn's API response lands
under a new `response_id` (`resp_fixture_0003`), and the answer the
aborted turn never produced follows. Ingestion must store these records
as originals beside the original file's differing copies, not as
duplicates of them.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 568) | `session_meta` | Same id as main; `history_base` present |
| 2 | [568, 771) | `event_msg/user_message` | Ordinal 12; the aborted turn's prompt, re-sent |
| 3 | [771, 1484) | `token_usage_record` | Ordinal 13; `resp_fixture_0003`, the regenerated turn |
| 4 | [1484, 1819) | `response_item/message` | Role `assistant`, phase `final` (ordinal 14) |
| 5 | [1819, 2073) | `event_msg/task_complete` | Ordinal 15; 2,073 bytes total |

### mcp-tool-call.jsonl

One turn in which the model calls the ohya `sql` MCP tool. Captured from a live
codex-cli 0.169.0 `codex exec` run (2026-11-16, T103) against an
`ohya setup`-written `[mcp_servers.ohya]` entry, then authored synthetically.
Codex 0.169 exposes MCP tools to the model both directly and through the `exec`
meta-tool; here the model uses `exec`, so the call appears three times: the
`response_item/custom_tool_call` running `tools.mcp__ohya__sql(...)`, the
`event_msg/item_completed` record whose payload item carries
`type: "McpToolCall"` with `server`, `tool`, `arguments`, `status`, `result`
(`content[].text` plus `structuredContent`), `duration`, and the payload-level
`started_at_ms`/`completed_at_ms`, and the `custom_tool_call_output` echoing the
tool result. The `McpToolCall` event sits between the two `response_item`
records, not adjacent to either. The thread id is
`00000000-0000-7000-8000-0000000000e1`, ordinals 1–10.

`event_msg` records carry no searchable text (see Parser normalization), so
usage scans read these records through `json_extract` over the stored raw
JSON — this fixture pins that path end to end (parser fixture plus
`cmd/ohya` `TestUsageCodexMCPFixture`).

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 402) | `session_meta` | `originator` `codex_exec`, `source` `exec`, `cli_version` `0.169.0` |
| 2 | [402, 552) | `event_msg/task_started` | Ordinal 1 |
| 3 | [552, 827) | `response_item/message` | Role `user`, the prompt; ordinal 2 |
| 4 | [827, 1135) | `turn_context` | Ordinal 3 |
| 5 | [1135, 1418) | `response_item/message` | Role `assistant`, phase `commentary`; ordinal 4 |
| 6 | [1418, 1707) | `response_item/custom_tool_call` | Tool `exec`, invokes `tools.mcp__ohya__sql`; ordinal 5 |
| 7 | [1707, 2365) | `token_usage_record` | `resp_fixture_00e1`; ordinal 6 |
| 8 | [2365, 3086) | `event_msg/item_completed` | Item `McpToolCall`, server `ohya`, tool `sql`; ordinal 7 |
| 9 | [3086, 3615) | `response_item/custom_tool_call_output` | Echoes the tool result; ordinal 8 |
| 10 | [3615, 3853) | `response_item/message` | Role `assistant`, phase `final_answer`; ordinal 9 |
| 11 | [3853, 3986) | `event_msg/task_complete` | Ordinal 10; 3,986 bytes total |

### user-message-item.jsonl

Two turns of a session that carries the prompt as a message item. The record
order and the key sets come from one turn of a live codex-cli 0.172.0 session
(`source` `vscode`, 2026-11-30); the values are synthetic. A turn starts with
`task_started`. `response_item` records then hold injected context as `user`
messages (the project instructions and `<environment_context>`), followed by
`turn_context` and `thread_settings_applied`. The human prompt then appears
two times: as a `response_item` user message and as an
`event_msg/item_completed` record whose item has type `UserMessage`. The
parser takes the prompt from the item only. An `AgentMessage` item follows
the reply of each turn and sets no prompt. The file has no `user_message`
event. The thread id is `00000000-0000-7000-8000-0000000000f1`, ordinals
1–15.

A live turn also writes `additional_tools`, more `developer` messages, and
`world_state` records before the prompt; they are omitted here. This fixture
pins the session prompt through the write path (`internal/events`
`TestCodexFixturesThroughWritePath`) and through a re-derive of rows that an
earlier parser output stored without a prompt (`internal/store`
`TestReDeriveFillsCodexPromptFromUserMessageItem`).

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 332) | `session_meta` | `originator` `codex-tui`, `source` `vscode`, `cli_version` `0.172.0` |
| 2 | [332, 755) | `event_msg/task_started` | Ordinal 1 |
| 3 | [755, 1062) | `response_item/message` | Role `developer`, permissions text; ordinal 2 |
| 4 | [1062, 1414) | `response_item/message` | Role `user`, two injected-context blocks; ordinal 3 |
| 5 | [1414, 1816) | `turn_context` | Ordinal 4 |
| 6 | [1816, 2237) | `event_msg/thread_settings_applied` | Ordinal 5 |
| 7 | [2237, 2458) | `response_item/message` | Role `user`, the prompt; ordinal 6 |
| 8 | [2458, 2925) | `event_msg/item_completed` | Item `UserMessage` with `client_id`; the prompt; ordinal 7 |
| 9 | [2925, 3371) | `event_msg/item_completed` | Item `AgentMessage`, phase `commentary`; ordinal 8 |
| 10 | [3371, 3633) | `response_item/message` | Role `assistant`, phase `commentary`; ordinal 9 |
| 11 | [3633, 4057) | `event_msg/task_started` | Second turn; ordinal 10 |
| 12 | [4057, 4273) | `response_item/message` | Role `user`, the second prompt; ordinal 11 |
| 13 | [4273, 4703) | `event_msg/item_completed` | Item `UserMessage` with `text_elements`; ordinal 12 |
| 14 | [4703, 5179) | `event_msg/item_completed` | Item `AgentMessage`, phase `final_answer`; ordinal 13 |
| 15 | [5179, 5475) | `response_item/message` | Role `assistant`, phase `final_answer`; ordinal 14 |
| 16 | [5475, 5866) | `event_msg/task_complete` | Ordinal 15; 5,866 bytes total |

### incomplete-tail.jsonl

A crash mid-write. The first three records are complete. The fourth record
has no trailing `\n` and its JSON string is cut. A parser must retain bytes
from offset 797 for the next poll and stop the cursor at 797. The file is
942 bytes and does not end with `\n`.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 288) | `session_meta` | `originator` `codex_exec`, `source` `exec` |
| 2 | [288, 503) | `response_item/message` | Role `user` |
| 3 | [503, 797) | `response_item/message` | Role `assistant`; cursor stops here |
| 4 | [797, 942) | partial | No trailing `\n`; JSON cut mid-string |

### malformed-line.jsonl

A complete but invalid record mid-file, as observed in real data. Line 3
ends with `\n` but its JSON breaks inside `payload.message` (an unescaped
quote). Lines before and after are valid. A source must stop at offset 502
with a diagnostic and must not skip bytes.

| Line | Bytes | Kind | Notes |
|---|---|---|---|
| 1 | [0, 286) | `session_meta` | |
| 2 | [286, 502) | `response_item/message` | Role `user` |
| 3 | [502, 681) | invalid | `\n`-terminated, invalid JSON |
| 4 | [681, 1007) | `response_item/message` | Valid; unreached without recovery |

## Limits

These fixtures cover the common paths, not every field. Real records carry
more optional fields (`creator_user_id`, `context_window`, `dynamic_tools`,
`runtime_workspace_roots`, `internal_chat_message_metadata_passthrough`,
`world_state` snapshots, and others). Parsers must tolerate unknown fields
and unknown record kinds, and store unknown valid records with kind
`unknown`. Files written by versions before 0.147.0 carry no `ordinal` and
rely on file order alone; no resumed page among them exists in this corpus,
so a page whose ordinal collisions deduplication cannot see has never been
observed (a hypothetical pre-0.147 page would double the records its
ordinal range shares with the original).
