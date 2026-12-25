package claudecode

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nibzard/ohya/internal/record"
)

const AgentName = "claude-code"

const OutputVersion = 4

var knownKinds = map[string]bool{
	"user": true, "assistant": true, "attachment": true, "system": true,
	"queue-operation": true, "mode": true, "permission-mode": true,
	"atis-latch": true, "last-prompt": true, "ai-title": true,
	"cost-state": true, "agent-name": true,
	"started": true, "result": true, "launched": true, "failed": true,
	"fork-context-ref": true,
	"api-request":      true, "api-request-blob": true, "api-request-shape": true,
	"session-owner": true, "tools-used": true, "pr-link": true,
	"file-history-snapshot": true, "file-history-delta": true,
}

var messageKinds = map[string]bool{
	"user": true, "assistant": true,
}

var toolBlockTypes = map[string]bool{
	"tool_use": true, "server_tool_use": true, "mcp_tool_use": true,
}

var toolResultBlockTypes = map[string]bool{
	"tool_result": true, "mcp_tool_result": true,
}

type Options struct {
	SourceScope string

	MaxRecordBytes int64
}

type Record struct {
	Offset      int64
	End         int64
	Raw         string
	Native      string
	Kind        string
	Role        string
	ToolName    string
	Text        string
	HasTime     bool
	TimeMS      int64
	Cwd         string
	GitBranch   string
	Model       string
	MessageID   string
	ContentForm string
	IsSidechain bool
	Usage       json.RawMessage
	Metadata    string
}

type Result struct {
	Records []Record
	Cursor  int64
}

func Parse(data []byte, base int64, o Options) (Result, error) {
	res := Result{Cursor: base}
	var err error
	res.Cursor, err = record.Scan("claudecode", data, base, o.MaxRecordBytes, func(line record.Line) error {
		rec, err := parseRecord(line, o.SourceScope)
		if err != nil {
			return err
		}
		res.Records = append(res.Records, rec)
		return nil
	})
	return res, err
}

func parseRecord(line record.Line, scope string) (Record, error) {
	obj := line.Object
	rec := Record{Offset: line.Offset, End: line.End, Raw: line.Raw}
	md := map[string]any{}

	if sid, ok := record.String(obj, "sessionId"); ok && sid != "" {
		rec.Native = sid
	} else if scope != "" {
		rec.Native = record.SyntheticNativeIDPrefix + scope
	} else {
		return Record{}, errors.New("record has no sessionId and Options.SourceScope is empty, so no synthetic native ID can be assigned")
	}

	observed, _ := record.String(obj, "type")
	rec.Kind = record.Kind(observed, knownKinds, md)
	rec.TimeMS, rec.HasTime = record.TimeMS(obj, "timestamp")

	if v, ok := record.String(obj, "uuid"); ok {
		md["uuid"] = v
	}
	if v, ok := record.String(obj, "parentUuid"); ok {
		md["parentUuid"] = v
	}
	if v, ok := obj["isSidechain"].(bool); ok && v {
		rec.IsSidechain = true
		md["isSidechain"] = true
	}
	if v, ok := record.String(obj, "agentId"); ok {
		md["agentId"] = v
	}
	rec.Cwd, _ = record.String(obj, "cwd")
	rec.GitBranch, _ = record.String(obj, "gitBranch")
	if n, ok := obj["apiBlockIndex"].(json.Number); ok {
		md["apiBlockIndex"] = n
	}

	if msg, ok := obj["message"].(map[string]any); ok && messageKinds[rec.Kind] {
		if r, ok := record.String(msg, "role"); ok {
			rec.Role = r
		} else {
			rec.Role = rec.Kind
		}
		rec.MessageID, _ = record.String(msg, "id")
		rec.Model, _ = record.String(msg, "model")
		rec.Usage = record.ObjectJSON(msg, "usage")
		switch content := msg["content"].(type) {
		case string:
			rec.Text = content
			rec.ContentForm = contentForm(obj, "string")
			md["contentForm"] = rec.ContentForm
		case []any:
			rec.ContentForm = contentForm(obj, "array")
			md["contentForm"] = rec.ContentForm
			text, tool, blocks := normalizeContent(content)
			rec.Text = text
			rec.ToolName = tool
			md["blocks"] = blocks
		}
	}

	if v, ok := obj["toolUseResult"]; ok {
		md["toolUseResult"] = v
	}
	if v, ok := record.String(obj, "sourceToolAssistantUUID"); ok {
		md["sourceToolAssistantUUID"] = v
	}

	switch rec.Kind {
	case "attachment":
		if a, ok := obj["attachment"].(map[string]any); ok {
			if t, ok := record.String(a, "type"); ok {
				md["attachmentType"] = t
			}
			if s, ok := record.String(a, "text"); ok {
				rec.Text = s
			}
		}
	case "system":
		if s, ok := record.String(obj, "content"); ok {
			rec.Text = s
		}
		if v, ok := record.String(obj, "subtype"); ok {
			md["subtype"] = v
		}
		if v, ok := record.String(obj, "level"); ok {
			md["level"] = v
		}
	}

	var err error
	rec.Metadata, err = record.Metadata(md)
	return rec, err
}

func contentForm(obj map[string]any, shape string) string {
	meta, _ := obj["isMeta"].(bool)
	summary, _ := obj["isCompactSummary"].(bool)
	if meta || summary {
		return "meta"
	}
	return shape
}

func normalizeContent(blocks []any) (text string, tool string, blocksMD []any) {
	var parts []string
	blocksMD = []any{}
	toolBlocks := 0
	var names []string
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok {
			blocksMD = append(blocksMD, map[string]any{"type": ""})
			continue
		}
		t, _ := record.String(block, "type")
		entry := map[string]any{"type": t}
		switch {
		case t == "text":
			if s, ok := record.String(block, "text"); ok {
				parts = append(parts, s)
			}
		case t == "thinking":
			if s, ok := record.String(block, "thinking"); ok {
				parts = append(parts, s)
			}
		case toolBlockTypes[t]:
			toolBlocks++
			name, hasName := record.String(block, "name")
			if !hasName {
				name, _ = record.String(block, "tool_name")
			}
			if name != "" {
				names = append(names, name)
				entry["name"] = name
			}
			if id, ok := record.String(block, "id"); ok {
				entry["id"] = id
			}
			input, hasInput := block["input"]
			if hasInput {
				entry["input"] = input
			}
			if call := record.CallText(name, input, hasInput); call != "" {
				parts = append(parts, call)
			}
		case toolResultBlockTypes[t]:
			if id, ok := record.String(block, "tool_use_id"); ok {
				entry["tool_use_id"] = id
			}
			if isError, ok := block["is_error"].(bool); ok {
				entry["is_error"] = isError
			}
			switch content := block["content"].(type) {
			case string:
				parts = append(parts, content)
			case []any:
				for _, sub := range content {
					if m, ok := sub.(map[string]any); ok {
						if st, _ := record.String(m, "type"); st == "text" {
							if s, ok := record.String(m, "text"); ok {
								parts = append(parts, s)
							}
						}
					}
				}
			}
		}
		blocksMD = append(blocksMD, entry)
	}
	if toolBlocks == 1 && len(names) == 1 {
		tool = names[0]
	}
	return strings.Join(parts, "\n"), tool, blocksMD
}
