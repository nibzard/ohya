package antigravity

import (
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nibzard/ohya/internal/record"
)

const AgentName = "antigravity"

const OutputVersion = 1

var ErrNoNative = errors.New("antigravity: no conversation id available from Options.Native, Options.SourcePath, or Options.SourceScope")

var knownTypes = map[string]string{
	"USER_INPUT":       "user_input",
	"PLANNER_RESPONSE": "planner_response",
	"GENERIC":          "generic",
	"SYSTEM_MESSAGE":   "system_message",
	"CHECKPOINT":       "checkpoint",
	"ERROR_MESSAGE":    "error_message",
}

type Options struct {
	SourceScope    string
	SourcePath     string
	Native         string
	MaxRecordBytes int64
}

type Record struct {
	Offset    int64
	End       int64
	Raw       string
	Native    string
	Kind      string
	Role      string
	ToolName  string
	Text      string
	Prompt    string
	HasTime   bool
	TimeMS    int64
	Cwd       string
	Model     string
	MessageID string
	Usage     json.RawMessage
	Metadata  string
}

type Result struct {
	Records []Record
	Cursor  int64
	Native  string
}

const transcriptSuffix = "/.system_generated/logs/" + transcriptFileName

func ConversationIDFromPath(sourcePath string) string {
	if sourcePath == "" {
		return ""
	}
	slashed := path.Clean(filepath.ToSlash(sourcePath))
	prefix, ok := strings.CutSuffix(slashed, transcriptSuffix)
	if !ok {
		return ""
	}
	base := path.Base(prefix)
	if base == "" || base == "." || base == "/" || base == ".." {
		return ""
	}
	return base
}

func resolveNative(o Options, base int64) (string, error) {
	if base > 0 && o.Native != "" {
		return o.Native, nil
	}
	if id := ConversationIDFromPath(o.SourcePath); id != "" {
		return id, nil
	}
	if o.SourceScope != "" {
		return record.SyntheticNativeIDPrefix + o.SourceScope, nil
	}
	return "", ErrNoNative
}

func Parse(data []byte, base int64, o Options) (Result, error) {
	res := Result{Cursor: base}
	native, nerr := resolveNative(o, base)
	if nerr != nil && len(data) > 0 {
		return res, nerr
	}
	res.Native = native
	var err error
	res.Cursor, err = record.Scan("antigravity", data, base, o.MaxRecordBytes, func(line record.Line) error {
		rec, err := parseRecord(line, native)
		if err != nil {
			return err
		}
		res.Records = append(res.Records, rec)
		return nil
	})
	return res, err
}

func parseRecord(line record.Line, native string) (Record, error) {
	obj := line.Object
	rec := Record{Offset: line.Offset, End: line.End, Raw: line.Raw, Native: native}
	md := map[string]any{}

	rawType, _ := record.String(obj, "type")
	if mapped, ok := knownTypes[rawType]; ok {
		rec.Kind = mapped
	} else {
		rec.Kind = "unknown"
		if rawType != "" {
			md["observedType"] = rawType
		}
	}

	if src, ok := record.String(obj, "source"); ok && src != "" {
		md["source"] = src
	}
	if st, ok := record.String(obj, "status"); ok && st != "" {
		md["status"] = st
	}
	if step, ok := record.Int64(obj, "step_index"); ok {
		md["stepIndex"] = step
		rec.MessageID = "step-" + strconv.FormatInt(step, 10)
	}

	rec.TimeMS, rec.HasTime = record.TimeMS(obj, "created_at")

	switch rec.Kind {
	case "user_input":
		rec.Role = "user"
		content, _ := record.String(obj, "content")
		clean := extractUserRequest(content)
		rec.Text = clean
		rec.Prompt = clean
	case "planner_response":
		rec.Role = "assistant"
		rec.Model, _ = record.String(obj, "model")
		content, _ := record.String(obj, "content")
		text, tool, names := normalizePlannerContent(content, obj["tool_calls"])
		rec.Text = text
		rec.ToolName = tool
		if len(names) > 1 {
			md["toolNames"] = names
		}
		if usage := extractUsage(obj); len(usage) > 0 {
			rec.Usage = usage
			if rec.MessageID == "" {
				rec.MessageID = "offset-" + strconv.FormatInt(line.Offset, 10)
			}
		}
	case "generic":
		rec.Role = "tool"
		rec.Text, _ = record.String(obj, "content")
		if types := extractMediaTypes(obj["media"]); len(types) > 0 {
			md["mediaTypes"] = types
		}
	case "system_message":
		rec.Role = "system"
		if content, ok := record.String(obj, "content"); ok {
			rec.Cwd = extractWorkingDirectory(content)
		}
	case "checkpoint":
		rec.Role = "system"
		rec.Text, _ = record.String(obj, "content")
		if usage := extractUsage(obj); len(usage) > 0 {
			rec.Usage = usage
			if rec.MessageID == "" {
				rec.MessageID = "offset-" + strconv.FormatInt(line.Offset, 10)
			}
		}
	case "error_message":
		rec.Role = "system"
		content, _ := record.String(obj, "content")
		errMsg, _ := record.String(obj, "error")
		if errMsg != "" {
			md["error"] = errMsg
		}
		if content != "" {
			rec.Text = content
		} else {
			rec.Text = errMsg
		}
	}

	var err error
	rec.Metadata, err = record.Metadata(md)
	return rec, err
}

func extractUserRequest(content string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	start := strings.Index(content, openTag)
	if start >= 0 {
		rest := content[start+len(openTag):]
		if end := strings.Index(rest, closeTag); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return strings.TrimSpace(content)
}

func extractWorkingDirectory(content string) string {
	const prefix = "Command Working Directory:"
	for _, line := range strings.Split(content, "\n") {
		if after, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			dir := strings.TrimSpace(after)
			if strings.HasPrefix(dir, "/") {
				return dir
			}
		}
	}
	return ""
}

func normalizePlannerContent(content string, rawCalls any) (text string, tool string, names []string) {
	var parts []string
	if trimmed := strings.TrimSpace(content); trimmed != "" {
		parts = append(parts, content)
	}
	calls, _ := rawCalls.([]any)
	for _, item := range calls {
		call, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := record.String(call, "name")
		if name != "" {
			names = append(names, name)
		}
		args := call["args"]
		if call := record.CallText(name, args, args != nil); call != "" {
			parts = append(parts, call)
		}
	}
	if len(names) == 1 {
		tool = names[0]
	}
	return strings.Join(parts, "\n"), tool, names
}

func extractUsage(obj map[string]any) json.RawMessage {
	inTok, hasIn := record.Int64(obj, "input_tokens")
	cacheTok, hasCache := record.Int64(obj, "cache_read_tokens")
	outTok, hasOut := record.Int64(obj, "output_tokens")
	if !hasIn && !hasCache && !hasOut {
		return nil
	}
	if inTok < 0 || cacheTok < 0 || outTok < 0 {
		return nil
	}
	b, err := json.Marshal(struct {
		InputTokens     int64 `json:"input_tokens"`
		CacheReadTokens int64 `json:"cache_read_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
	}{
		InputTokens:     inTok,
		CacheReadTokens: cacheTok,
		OutputTokens:    outTok,
	})
	if err != nil {
		return nil
	}
	return b
}

func extractMediaTypes(raw any) []string {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	var types []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if mime, ok := record.String(m, "mime_type"); ok && mime != "" {
			types = append(types, mime)
		}
	}
	return types
}
