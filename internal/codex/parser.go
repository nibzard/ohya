package codex

import (
	"encoding/json"
	"errors"

	"github.com/nibzard/ohya/internal/record"
	"github.com/nibzard/ohya/internal/workspace"
)

const AgentName = "codex"

const OutputVersion = 6

var ErrNoNative = errors.New("codex: parse after offset 0 needs Options.Native from the source's first record")

var knownKinds = map[string]bool{
	"session_meta": true, "response_item": true, "event_msg": true,
	"turn_context": true, "token_usage_record": true, "world_state": true,
	"compacted": true, "inter_agent_communication_metadata": true,
}

type Options struct {
	SourceScope string

	Native string

	MaxRecordBytes int64
}

type Record struct {
	Offset     int64
	End        int64
	Raw        string
	Native     string
	Kind       string
	Role       string
	ToolName   string
	Text       string
	Prompt     string
	HasTime    bool
	TimeMS     int64
	HasOrdinal bool
	Ordinal    int64
	Cwd        string
	GitBranch  string
	Repo       string
	Model      string
	ResponseID string
	Usage      json.RawMessage
	Metadata   string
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
	res.Cursor, err = record.Scan("codex", data, base, o.MaxRecordBytes, func(line record.Line) error {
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
	payload, _ := obj["payload"].(map[string]any)

	t, _ := record.String(obj, "type")
	rec.Kind = record.Kind(t, knownKinds, md)
	if pt, ok := record.String(payload, "type"); ok && pt != "" {
		md["payloadType"] = pt
	}

	if native == "" {
		if id, ok := record.String(payload, "id"); ok && rec.Kind == "session_meta" && id != "" {
			rec.Native = id
		} else if scope != "" {
			rec.Native = record.SyntheticNativeIDPrefix + scope
		} else {
			return Record{}, errors.New("the source's first record names no thread and Options.SourceScope is empty, so no synthetic native ID can be assigned")
		}
	}

	rec.TimeMS, rec.HasTime = record.TimeMS(obj, "timestamp")
	if v, ok := record.Int64(obj, "ordinal"); ok && v >= 0 && rec.Kind != "session_meta" {
		rec.Ordinal, rec.HasOrdinal = v, true
	}

	switch rec.Kind {
	case "session_meta":
		normalizeSessionMeta(&rec, payload, md)
	case "response_item":
		normalizeResponseItem(&rec, payload, md)
	case "event_msg":
		rec.Prompt = eventPrompt(payload)
	case "turn_context":
		rec.Cwd, _ = record.String(payload, "cwd")
		rec.Model, _ = record.String(payload, "model")
		if v, ok := record.String(payload, "turn_id"); ok {
			md["turnId"] = v
		}
	case "token_usage_record":
		rec.ResponseID, _ = record.String(payload, "response_id")
		rec.Usage = record.ObjectJSON(payload, "usage")
		if v, ok := record.String(payload, "turn_id"); ok {
			md["turnId"] = v
		}
	}

	var err error
	rec.Metadata, err = record.Metadata(md)
	return rec, err
}

func normalizeSessionMeta(rec *Record, payload map[string]any, md map[string]any) {
	id, _ := record.String(payload, "id")
	if id != "" {
		md["threadId"] = id
	}
	if id != rec.Native {
		md["embedded"] = true
		return
	}
	rec.Cwd, _ = record.String(payload, "cwd")
	if git, ok := payload["git"].(map[string]any); ok {
		rec.GitBranch, _ = record.String(git, "branch")
		if u, ok := record.String(git, "repository_url"); ok {
			rec.Repo = workspace.NormalizeRemote(u)
		}
	}
	for _, key := range []string{"originator", "cli_version", "history_mode", "parent_thread_id", "forked_from_id"} {
		if v, ok := record.String(payload, key); ok {
			md[key] = v
		}
	}
	switch src := payload["source"].(type) {
	case string:
		md["source"] = src
	case map[string]any:
		if _, ok := src["subagent"]; ok {
			md["source"] = "subagent"
		}
	}
}

func normalizeResponseItem(rec *Record, payload map[string]any, md map[string]any) {
	pt, _ := record.String(payload, "type")
	switch pt {
	case "message":
		rec.Role, _ = record.String(payload, "role")
		rec.Text = record.BlockText(payload["content"])
		if v, ok := record.String(payload, "phase"); ok {
			md["phase"] = v
		}
	case "reasoning":
		rec.Text = joinNonEmpty("\n", record.BlockText(payload["summary"]), record.BlockText(payload["content"]))
	case "function_call", "custom_tool_call":
		rec.ToolName, _ = record.String(payload, "name")
		input, _ := record.String(payload, "arguments")
		if pt == "custom_tool_call" {
			input, _ = record.String(payload, "input")
		}
		rec.Text = joinNonEmpty(" ", rec.ToolName, input)
	case "function_call_output", "custom_tool_call_output":
		switch out := payload["output"].(type) {
		case string:
			rec.Text = out
		case []any:
			rec.Text = record.BlockText(out)
		}
	case "web_search_call":
		if action, ok := payload["action"].(map[string]any); ok {
			rec.Text, _ = record.String(action, "query")
		}
	}
	if v, ok := record.String(payload, "call_id"); ok {
		md["callId"] = v
	}
	if v, ok := record.String(payload, "id"); ok {
		md["itemId"] = v
	}
}

func eventPrompt(payload map[string]any) string {
	switch pt, _ := record.String(payload, "type"); pt {
	case "user_message":
		prompt, _ := record.String(payload, "message")
		return prompt
	case "item_completed":
		item, _ := payload["item"].(map[string]any)
		if itemType, _ := record.String(item, "type"); itemType == "UserMessage" {
			return record.BlockText(item["content"])
		}
	}
	return ""
}

func joinNonEmpty(sep, first, second string) string {
	if first == "" || second == "" {
		return first + second
	}
	return first + sep + second
}
