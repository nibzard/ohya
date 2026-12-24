package opencode

import (
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/nibzard/ohya/internal/record"
)

const AgentName = "opencode"

const OutputVersion = 1

var knownKinds = map[string]bool{
	"session": true, "user": true, "assistant": true, "idle": true,
}

type Options struct {
	MaxRecordBytes int64
}

type Record struct {
	Offset     int64
	End        int64
	Raw        string
	Native     string
	Kind       string
	Role       string
	Text       string
	Prompt     string
	HasTime    bool
	TimeMS     int64
	HasOrdinal bool
	Ordinal    int64
	Cwd        string
	Model      string
	MessageID  string
	Usage      json.RawMessage
	Metadata   string
}

type Result struct {
	Records []Record
	Cursor  int64
}

func Parse(data []byte, base int64, o Options) (Result, error) {
	res := Result{Cursor: base}
	var err error
	res.Cursor, err = record.Scan("opencode", data, base, o.MaxRecordBytes, func(line record.Line) error {
		rec, err := parseRecord(line)
		if err != nil {
			return err
		}
		res.Records = append(res.Records, rec)
		return nil
	})
	return res, err
}

func parseRecord(line record.Line) (Record, error) {
	obj := line.Object
	native, _ := record.String(obj, "sessionID")
	if native == "" {
		return Record{}, errors.New("record names no sessionID")
	}
	rec := Record{Offset: line.Offset, End: line.End, Raw: line.Raw, Native: native}
	md := map[string]any{}

	t, _ := record.String(obj, "type")
	rec.Kind = record.Kind(t, knownKinds, md)
	if ms, ok := record.Int64(obj, "timeCreated"); ok && ms >= 0 {
		rec.TimeMS, rec.HasTime = ms, true
	}
	if rec.Kind == "session" {
		rec.Ordinal, rec.HasOrdinal = 0, true
	} else if seq, ok := record.Int64(obj, "seq"); ok && seq >= 0 && seq < math.MaxInt64 {
		rec.Ordinal, rec.HasOrdinal = seq+1, true
	}
	rec.MessageID, _ = record.String(obj, "messageID")
	data, _ := obj["data"].(map[string]any)

	switch rec.Kind {
	case "session":
		rec.Cwd, _ = record.String(obj, "directory")
		if v, ok := record.String(obj, "projectID"); ok {
			md["projectID"] = v
		}
	case "user":
		rec.Role = "user"
		rec.Text, _ = record.String(data, "text")
		rec.Prompt = rec.Text
	case "assistant":
		rec.Role = "assistant"
		normalizeAssistant(&rec, data, md)
	case "idle":
		if v, ok := record.String(data, "outcome"); ok {
			md["outcome"] = v
		}
	}

	var err error
	rec.Metadata, err = record.Metadata(md)
	return rec, err
}

func normalizeAssistant(rec *Record, data map[string]any, md map[string]any) {
	var parts, types []string
	seen := map[string]bool{}
	blocks, _ := data["content"].([]any)
	for _, item := range blocks {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t, _ := record.String(block, "type")
		if t != "" && !seen[t] {
			seen[t] = true
			types = append(types, t)
		}
		if t == "text" {
			if s, ok := record.String(block, "text"); ok && s != "" {
				parts = append(parts, s)
			}
		}
	}
	rec.Text = strings.Join(parts, "\n")
	if len(types) > 0 {
		md["blockTypes"] = types
	}
	if model, ok := data["model"].(map[string]any); ok {
		rec.Model, _ = record.String(model, "id")
		if v, ok := record.String(model, "providerID"); ok {
			md["providerID"] = v
		}
	}
	for _, key := range []string{"agent", "finish", "rawFinish"} {
		if v, ok := record.String(data, key); ok {
			md[key] = v
		}
	}
	if n, ok := data["cost"].(json.Number); ok {
		md["cost"] = n
	}
	rec.Usage = record.ObjectJSON(data, "tokens")
}
