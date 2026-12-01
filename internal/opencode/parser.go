package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"
)

const AgentName = "opencode"

const OutputVersion = 1

const DefaultMaxRecordBytes = 32 << 20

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

type ParseError struct {
	Offset         int64
	Reason         string
	RecordTooLarge bool
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("opencode: source stops at offset %d: %s", e.Offset, e.Reason)
}

func Parse(data []byte, base int64, o Options) (Result, error) {
	limit := o.MaxRecordBytes
	if limit <= 0 {
		limit = DefaultMaxRecordBytes
	}
	res := Result{Cursor: base}
	rel := 0
	for rel < len(data) {
		idx := bytes.IndexByte(data[rel:], '\n')
		if idx < 0 {
			if int64(len(data)-rel) > limit {
				return res, &ParseError{
					Offset:         base + int64(rel),
					Reason:         fmt.Sprintf("incomplete record already exceeds the %d-byte record size limit", limit),
					RecordTooLarge: true,
				}
			}
			return res, nil
		}
		line := data[rel : rel+idx]
		offset := base + int64(rel)
		if int64(len(line)) > limit {
			return res, &ParseError{
				Offset:         offset,
				Reason:         fmt.Sprintf("record exceeds the %d-byte record size limit", limit),
				RecordTooLarge: true,
			}
		}
		rec, err := parseRecord(line, offset)
		if err != nil {
			return res, err
		}
		rec.End = offset + int64(len(line)) + 1
		res.Records = append(res.Records, rec)
		rel += idx + 1
		res.Cursor = rec.End
	}
	return res, nil
}

func decodeObject(line []byte, offset int64) (map[string]any, error) {
	if !utf8.Valid(line) {
		return nil, &ParseError{Offset: offset, Reason: "record is not valid UTF-8"}
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		if _, ok := err.(*json.UnmarshalTypeError); ok {
			return nil, &ParseError{Offset: offset, Reason: "record is not a JSON object"}
		}
		return nil, &ParseError{Offset: offset, Reason: "record is not valid JSON"}
	}
	if obj == nil {
		return nil, &ParseError{Offset: offset, Reason: "record is not a JSON object"}
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, &ParseError{Offset: offset, Reason: "record has content after the JSON object"}
	}
	return obj, nil
}

func parseRecord(line []byte, offset int64) (Record, error) {
	obj, err := decodeObject(line, offset)
	if err != nil {
		return Record{}, err
	}
	native, _ := stringValue(obj, "sessionID")
	if native == "" {
		return Record{}, &ParseError{Offset: offset, Reason: "record names no sessionID"}
	}
	rec := Record{Offset: offset, Raw: string(line), Native: native}
	md := map[string]any{}

	t, _ := stringValue(obj, "type")
	if knownKinds[t] {
		rec.Kind = t
	} else {
		rec.Kind = "unknown"
		if t != "" {
			md["observedType"] = t
		}
	}
	if n, ok := obj["timeCreated"].(json.Number); ok {
		if ms, err := n.Int64(); err == nil && ms >= 0 {
			rec.TimeMS, rec.HasTime = ms, true
		}
	}
	if rec.Kind == "session" {
		rec.Ordinal, rec.HasOrdinal = 0, true
	} else if n, ok := obj["seq"].(json.Number); ok {
		if seq, err := n.Int64(); err == nil && seq >= 0 && seq < math.MaxInt64 {
			rec.Ordinal, rec.HasOrdinal = seq+1, true
		}
	}
	rec.MessageID, _ = stringValue(obj, "messageID")
	data, _ := obj["data"].(map[string]any)

	switch rec.Kind {
	case "session":
		rec.Cwd, _ = stringValue(obj, "directory")
		if v, ok := stringValue(obj, "projectID"); ok {
			md["projectID"] = v
		}
	case "user":
		rec.Role = "user"
		rec.Text, _ = stringValue(data, "text")
		rec.Prompt = rec.Text
	case "assistant":
		rec.Role = "assistant"
		normalizeAssistant(&rec, data, md)
	case "idle":
		if v, ok := stringValue(data, "outcome"); ok {
			md["outcome"] = v
		}
	}

	b, err := json.Marshal(md)
	if err != nil {
		return Record{}, &ParseError{Offset: offset, Reason: "record observations cannot be serialized"}
	}
	rec.Metadata = string(b)
	return rec, nil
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
		t, _ := stringValue(block, "type")
		if t != "" && !seen[t] {
			seen[t] = true
			types = append(types, t)
		}
		if t == "text" {
			if s, ok := stringValue(block, "text"); ok && s != "" {
				parts = append(parts, s)
			}
		}
	}
	rec.Text = strings.Join(parts, "\n")
	if len(types) > 0 {
		md["blockTypes"] = types
	}
	if model, ok := data["model"].(map[string]any); ok {
		rec.Model, _ = stringValue(model, "id")
		if v, ok := stringValue(model, "providerID"); ok {
			md["providerID"] = v
		}
	}
	for _, key := range []string{"agent", "finish", "rawFinish"} {
		if v, ok := stringValue(data, key); ok {
			md[key] = v
		}
	}
	if n, ok := data["cost"].(json.Number); ok {
		md["cost"] = n
	}
	if tokens, ok := data["tokens"].(map[string]any); ok {
		if b, err := json.Marshal(tokens); err == nil {
			rec.Usage = b
		}
	}
}

func stringValue(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}
