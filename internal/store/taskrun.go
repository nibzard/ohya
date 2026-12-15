package store

import "strconv"

const (
	TaskRunPromptPrefix   = "Complete task "
	TaskRunCloseOutTool   = "StructuredOutput"
	TaskRunTailEvents     = 12
	TaskRunIdentityPrefix = "Looper task identity: "
)

var taskRunTail = `SELECT y.id FROM events y WHERE y.session_id = s.id
                 ORDER BY y.time_ms DESC, y.id DESC LIMIT ` + strconv.Itoa(TaskRunTailEvents)

var TaskRunCloseOutJoin = `LEFT JOIN events e ON e.id = coalesce((
  SELECT x.id FROM events x
  WHERE x.id IN (` + taskRunTail + `) AND x.tool_name = '` + TaskRunCloseOutTool + `'
  ORDER BY x.time_ms DESC, x.id DESC LIMIT 1), (
  SELECT x.id FROM events x
  WHERE x.id IN (` + taskRunTail + `)
    AND x.role = 'assistant' AND x.tool_name IS NULL AND length(x.text) > 0
  ORDER BY x.time_ms DESC, x.id DESC LIMIT 1))`

const TaskRunResultSQL = `(WITH delimiters(space, fence) AS (
  SELECT char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288), char(96,96,96)
), input(text, space, fence) AS (
  SELECT trim(e.text, space), space, fence FROM delimiters
)
SELECT CASE WHEN e.tool_name = 'StructuredOutput' THEN (
  SELECT CASE WHEN json_type(b.value, '$.input') = 'object' THEN json_extract(b.value, '$.input') END
  FROM json_each(e.metadata, '$.blocks') b
  WHERE CASE WHEN b.type = 'object' THEN json_extract(b.value, '$.name') = 'StructuredOutput'
    AND coalesce(json_type(b.value, '$.input'), 'null') <> 'null' END
  ORDER BY b.key DESC LIMIT 1
) WHEN json_valid(input.text) THEN input.text
WHEN instr(input.text, fence) > 0 THEN (
  WITH RECURSIVE lines(start, stop) AS (
    SELECT 1, instr(input.text || char(10), char(10))
    UNION ALL
    SELECT stop + 1, stop + instr(substr(input.text || char(10), stop + 1), char(10))
    FROM lines WHERE stop <= length(input.text)
  ), fences AS (
    SELECT start, stop, lower(trim(substr(input.text, start, stop - start), space)) AS label
    FROM lines WHERE substr(ltrim(substr(input.text, start, stop - start), space), 1, 3) = fence
  ), block AS (
    SELECT trim(substr(input.text, first.stop + 1, last.start - first.stop - 1), space) AS body
    FROM fences first, fences last
    WHERE first.start < last.start AND first.label IN (fence, fence || 'json')
      AND last.label = fence AND (SELECT count(*) FROM fences) = 2
  ) SELECT body FROM block WHERE json_valid(body)
) END FROM input)`

var TaskRunEarlierSQL = `WITH scope(device, workspace, cutoff, identity, heading) AS (
  VALUES ('<current-device-id>', '/workspace/runtime/worktrees/', 4102444800000, 'Looper task identity: 54313233', 'Complete task T123: Ship the export.')
), picked AS (
  SELECT id, agent, first_prompt, last_event_at_ms FROM sessions, scope
  WHERE device_id = scope.device AND substr(cwd, 1, length(scope.workspace)) = scope.workspace
    AND native_id NOT GLOB ` + SyntheticNativeIDGLOB + `
    AND substr(first_prompt, 1, 14) = 'Complete task '
    AND last_event_at_ms < scope.cutoff
    AND (substr(first_prompt, instr(first_prompt, char(10)) + 1, length(scope.identity) + 1) = scope.identity || char(10)
         OR (substr(first_prompt, 1, instr(first_prompt || char(10), char(10)) - 1) = scope.heading
             AND substr(first_prompt, instr(first_prompt, char(10)) + 1, length('Looper task identity: ')) <> 'Looper task identity: '))
  ORDER BY last_event_at_ms DESC, id DESC LIMIT 5
), runs AS MATERIALIZED (
  SELECT s.*, ` + TaskRunResultSQL + ` AS result
  FROM picked s
` + TaskRunCloseOutJoin + `
)
SELECT id, agent, substr(first_prompt, 1, 120) AS first_prompt, json_extract(result, '$.status') AS status,
  substr(json_extract(result, '$.blockers'), 1, 300) AS blockers,
  substr(json_extract(result, '$.unblock_when'), 1, 300) AS unblock_when,
  datetime(last_event_at_ms/1000, 'unixepoch') AS last_utc
FROM runs ORDER BY last_event_at_ms DESC, id DESC;`
