package pi

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/nibzard/ohya/internal/record"
)

const AgentName = "pi"

const OutputVersion = 3

var ErrNoNative = errors.New("pi: parse after offset 0 needs Options.Native from the source's session header")

var knownKinds = map[string]bool{
	"session": true, "model_change": true, "thinking_level_change": true,
	"message": true,
}

type Options struct {
	SourceScope string

	Native string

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
	EntryID   string
	MessageID string
	Usage     json.RawMessage
	Metadata  string
}

type Result struct {
	Records []Record
	Cursor  int64
	Native  string
}

func Parse(data []byte, base int64, o Options) (Result, error) {
	res := Result{Cursor: base}
	if base > 0 {
		if o.Native == "" {
			return res, ErrNoNative
		}
		res.Native = o.Native
	}
	var err error
	res.Cursor, err = record.Scan("pi", data, base, o.MaxRecordBytes, func(line record.Line) error {
		rec, err := parseRecord(line, res.Native, o.SourceScope)
		if err != nil {
			return err
		}
		res.Native = rec.Native
		res.Records = append(res.Records, rec)
		return nil
	})
	return res, err
}

func parseRecord(line record.Line, native, scope string) (Record, error) {
	obj := line.Object
	rec := Record{Offset: line.Offset, End: line.End, Raw: line.Raw, Native: native}
	md := map[string]any{}

	t, _ := record.String(obj, "type")
	rec.Kind = record.Kind(t, knownKinds, md)

	if rec.Kind != "session" {
		rec.EntryID, _ = record.String(obj, "id")
	}

	if native == "" {
		if id, ok := record.String(obj, "id"); ok && rec.Kind == "session" && id != "" {
			rec.Native = id
		} else if scope != "" {
			rec.Native = record.SyntheticNativeIDPrefix + scope
		} else {
			return Record{}, errors.New("the source's first record names no session and Options.SourceScope is empty, so no synthetic native ID can be assigned")
		}
	}

	rec.TimeMS, rec.HasTime = record.TimeMS(obj, "timestamp")

	switch rec.Kind {
	case "session":
		rec.Cwd, _ = record.String(obj, "cwd")
		if n, ok := obj["version"].(json.Number); ok {
			md["sessionVersion"] = n
		}
	case "model_change":
		rec.Model, _ = record.String(obj, "modelId")
		if v, ok := record.String(obj, "provider"); ok {
			md["provider"] = v
		}
	case "thinking_level_change":
		if v, ok := record.String(obj, "thinkingLevel"); ok {
			md["thinkingLevel"] = v
		}
	case "message":
		normalizeMessage(&rec, obj, md)
	}

	var err error
	rec.Metadata, err = record.Metadata(md)
	return rec, err
}

func normalizeMessage(rec *Record, obj map[string]any, md map[string]any) {
	msg, _ := obj["message"].(map[string]any)
	role, _ := record.String(msg, "role")
	rec.Role = role
	switch role {
	case "user":
		rec.Text = record.BlockText(msg["content"])
		rec.Prompt = rec.Text
	case "assistant":
		text, tool, names := normalizeAssistantContent(msg["content"])
		rec.Text, rec.ToolName = text, tool
		rec.Model, _ = record.String(msg, "model")
		rec.MessageID, _ = record.String(msg, "responseId")
		rec.Usage = record.ObjectJSON(msg, "usage")
		for _, key := range []string{"provider", "api", "stopReason", "rawStopReason", "thinkingLevel"} {
			if v, ok := record.String(msg, key); ok {
				md[key] = v
			}
		}
		if n, ok := msg["durationMs"].(json.Number); ok {
			md["durationMs"] = n
		}
		if len(names) > 1 {
			md["toolNames"] = names
		}
	case "toolResult":
		rec.ToolName, _ = record.String(msg, "toolName")
		rec.Text = record.BlockText(msg["content"])
		if v, ok := record.String(msg, "toolCallId"); ok {
			md["toolCallId"] = v
		}
		if v, ok := msg["isError"].(bool); ok && v {
			md["isError"] = true
		}
	case "system":
		if sections, ok := msg["sections"].(map[string]any); ok && len(sections) > 0 {
			keys := make([]string, 0, len(sections))
			for k := range sections {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			md["sections"] = keys
		}
		if tools, ok := msg["toolsAdded"].([]any); ok && len(tools) > 0 {
			names := []string{}
			for _, item := range tools {
				if tool, ok := item.(map[string]any); ok {
					if name, ok := record.String(tool, "name"); ok {
						names = append(names, name)
					}
				}
			}
			md["toolsAdded"] = names
		}
	}
}

func normalizeAssistantContent(v any) (text string, tool string, names []string) {
	blocks, ok := v.([]any)
	if !ok {
		return "", "", nil
	}
	var parts []string
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t, _ := record.String(block, "type")
		switch t {
		case "text":
			if s, ok := record.String(block, "text"); ok && s != "" {
				parts = append(parts, s)
			}
		case "toolCall":
			name, _ := record.String(block, "name")
			if name != "" {
				names = append(names, name)
			}
			args, hasArgs := block["arguments"]
			if call := record.CallText(name, args, hasArgs); call != "" {
				parts = append(parts, call)
			}
		}
	}
	if len(names) == 1 {
		tool = names[0]
	}
	return strings.Join(parts, "\n"), tool, names
}
