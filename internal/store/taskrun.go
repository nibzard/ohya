package store

import "strconv"

const (
	TaskRunPromptPrefix = "Complete task "
	TaskRunCloseOutTool = "StructuredOutput"
	TaskRunTailEvents   = 12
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
