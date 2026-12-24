package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const DefaultMaxBytes = 32 << 20

const SyntheticNativeIDPrefix = "ohya-synthetic:"

type ParseError struct {
	Parser         string
	Offset         int64
	Reason         string
	RecordTooLarge bool
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("%s: source stops at offset %d: %s", e.Parser, e.Offset, e.Reason)
}

type Line struct {
	Offset int64
	End    int64
	Raw    string
	Object map[string]any
}

func Scan(parser string, data []byte, base, limit int64, accept func(Line) error) (int64, error) {
	if limit <= 0 {
		limit = DefaultMaxBytes
	}
	cursor := base
	for len(data) > 0 {
		raw, rest, complete := bytes.Cut(data, []byte{'\n'})
		if int64(len(raw)) > limit {
			reason := fmt.Sprintf("record exceeds the %d-byte record size limit", limit)
			if !complete {
				reason = fmt.Sprintf("incomplete record already exceeds the %d-byte record size limit", limit)
			}
			return cursor, &ParseError{Parser: parser, Offset: cursor, Reason: reason, RecordTooLarge: true}
		}
		if !complete {
			return cursor, nil
		}
		obj, err := decodeObject(raw)
		if err == nil {
			err = accept(Line{Offset: cursor, End: cursor + int64(len(raw)) + 1, Raw: string(raw), Object: obj})
		}
		if err != nil {
			return cursor, &ParseError{Parser: parser, Offset: cursor, Reason: err.Error()}
		}
		cursor += int64(len(raw)) + 1
		data = rest
	}
	return cursor, nil
}

func decodeObject(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("record is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	err := dec.Decode(&obj)
	var mismatch *json.UnmarshalTypeError
	switch {
	case errors.As(err, &mismatch), err == nil && obj == nil:
		return nil, errors.New("record is not a JSON object")
	case err != nil:
		return nil, errors.New("record is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("record has content after the JSON object")
	}
	return obj, nil
}

func Kind(observed string, known map[string]bool, metadata map[string]any) string {
	if known[observed] {
		return observed
	}
	if observed != "" {
		metadata["observedType"] = observed
	}
	return "unknown"
}

func Metadata(observations map[string]any) (string, error) {
	b, err := json.Marshal(observations)
	if err != nil {
		return "", errors.New("record observations cannot be serialized")
	}
	return string(b), nil
}

func String(m map[string]any, key string) (string, bool) {
	s, ok := m[key].(string)
	return s, ok
}

func Int64(m map[string]any, key string) (int64, bool) {
	n, ok := m[key].(json.Number)
	if !ok {
		return 0, false
	}
	v, err := n.Int64()
	if err != nil {
		return 0, false
	}
	return v, true
}

func TimeMS(m map[string]any, key string) (int64, bool) {
	s, ok := String(m, key)
	if !ok {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, false
	}
	return t.UnixMilli(), true
}

func ObjectJSON(m map[string]any, key string) json.RawMessage {
	obj, ok := m[key].(map[string]any)
	if !ok {
		return nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return b
}

func BlockText(content any) string {
	blocks, _ := content.([]any)
	var parts []string
	for _, item := range blocks {
		block, _ := item.(map[string]any)
		if s, _ := String(block, "text"); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func CallText(name string, input any, hasInput bool) string {
	if !hasInput {
		return name
	}
	compact := compactJSON(input)
	if name == "" {
		return compact
	}
	return name + " " + compact
}

func compactJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}
