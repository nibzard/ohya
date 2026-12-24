package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/pi"
	"github.com/nibzard/ohya/internal/record"
	"github.com/nibzard/ohya/internal/store"
)

type parser struct {
	agent         string
	outputVersion int
	parse         func(data []byte, base int64, o Options) (Parsed, error)
}

var parsers = []parser{
	{claudecode.AgentName, claudecode.OutputVersion, parseClaudeCode},
	{codex.AgentName, codex.OutputVersion, parseCodex},
	{pi.AgentName, pi.OutputVersion, parsePi},
	{antigravity.AgentName, antigravity.OutputVersion, parseAntigravity},
	{opencode.AgentName, opencode.OutputVersion, parseOpenCode},
}

var Agents = agentNames()

func agentNames() []string {
	names := make([]string, len(parsers))
	for i, p := range parsers {
		names[i] = p.agent
	}
	return names
}

func Supported(agent string) bool {
	return slices.Contains(Agents, agent)
}

type Options struct {
	SourceScope    string
	SourcePath     string
	FirstNative    string
	MaxRecordBytes int64
}

type Parsed struct {
	Events []store.Event
	Cursor int64
}

type StopError struct {
	Offset         int64
	Err            error
	RecordTooLarge bool
}

func (e *StopError) Error() string { return e.Err.Error() }
func (e *StopError) Unwrap() error { return e.Err }

func Parse(agent string, data []byte, base int64, o Options) (Parsed, error) {
	i := slices.Index(Agents, agent)
	if i < 0 {
		return Parsed{}, fmt.Errorf("events: agent %q has no parser", agent)
	}
	out, err := parsers[i].parse(data, base, o)
	var stop *record.ParseError
	if errors.As(err, &stop) {
		return out, &StopError{Offset: stop.Offset, Err: err, RecordTooLarge: stop.RecordTooLarge}
	}
	return out, err
}

func parseClaudeCode(data []byte, base int64, o Options) (Parsed, error) {
	res, err := claudecode.Parse(data, base, claudecode.Options{
		SourceScope: o.SourceScope, MaxRecordBytes: o.MaxRecordBytes})
	return Parsed{Events: eventsFrom(res.Records, FromClaudeCode), Cursor: res.Cursor}, err
}

func parseCodex(data []byte, base int64, o Options) (Parsed, error) {
	res, err := codex.Parse(data, base, codex.Options{
		SourceScope: o.SourceScope, Native: o.FirstNative, MaxRecordBytes: o.MaxRecordBytes})
	return Parsed{Events: eventsFrom(res.Records, FromCodex), Cursor: res.Cursor}, err
}

func parsePi(data []byte, base int64, o Options) (Parsed, error) {
	res, err := pi.Parse(data, base, pi.Options{
		SourceScope: o.SourceScope, Native: o.FirstNative, MaxRecordBytes: o.MaxRecordBytes})
	return Parsed{Events: eventsFrom(res.Records, FromPi), Cursor: res.Cursor}, err
}

func parseAntigravity(data []byte, base int64, o Options) (Parsed, error) {
	res, err := antigravity.Parse(data, base, antigravity.Options{
		SourceScope: o.SourceScope, SourcePath: o.SourcePath, Native: o.FirstNative, MaxRecordBytes: o.MaxRecordBytes})
	return Parsed{Events: eventsFrom(res.Records, FromAntigravity), Cursor: res.Cursor}, err
}

func parseOpenCode(data []byte, base int64, o Options) (Parsed, error) {
	res, err := opencode.Parse(data, base, opencode.Options{MaxRecordBytes: o.MaxRecordBytes})
	return Parsed{Events: eventsFrom(res.Records, FromOpenCode), Cursor: res.Cursor}, err
}

func eventsFrom[R any](records []R, from func(R) store.Event) []store.Event {
	events := make([]store.Event, len(records))
	for i, r := range records {
		events[i] = from(r)
	}
	return events
}

func decodeUsage[U interface{ usage() (store.Usage, bool) }](raw json.RawMessage) (store.Usage, bool) {
	var u U
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &u) != nil {
		return store.Usage{}, false
	}
	return u.usage()
}

type claudeCodeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

func (u claudeCodeUsage) usage() (store.Usage, bool) {
	valid := u.InputTokens >= 0 && u.CacheCreationInputTokens >= 0 &&
		u.CacheReadInputTokens >= 0 && u.OutputTokens >= 0
	if !valid {
		return store.Usage{}, false
	}
	return store.Usage{
		InputTokens:              u.InputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
		OutputTokens:             u.OutputTokens,
	}, true
}

func FromClaudeCode(r claudecode.Record) store.Event {
	e := store.Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		Cwd: r.Cwd, GitBranch: r.GitBranch, Model: r.Model,
		MessageID: r.MessageID, ParserVersion: claudecode.OutputVersion,
	}
	if r.Kind == "user" && !r.IsSidechain && r.ContentForm == "string" {
		e.Prompt = r.Text
	}
	e.Usage, e.HasUsage = decodeUsage[claudeCodeUsage](r.Usage)
	return e
}

type codexUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
}

func (u codexUsage) usage() (store.Usage, bool) {
	valid := u.CachedInputTokens >= 0 && u.OutputTokens >= 0 && u.CachedInputTokens <= u.InputTokens
	if !valid {
		return store.Usage{}, false
	}
	return store.Usage{
		InputTokens:          u.InputTokens - u.CachedInputTokens,
		CacheReadInputTokens: u.CachedInputTokens,
		OutputTokens:         u.OutputTokens,
	}, true
}

func FromCodex(r codex.Record) store.Event {
	e := store.Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		Cwd: r.Cwd, GitBranch: r.GitBranch, Repo: r.Repo, Model: r.Model,
		MessageID: r.ResponseID, Prompt: r.Prompt,
		HasOrdinal: r.HasOrdinal, Ordinal: r.Ordinal,
		ParserVersion: codex.OutputVersion,
	}
	e.Usage, e.HasUsage = decodeUsage[codexUsage](r.Usage)
	return e
}

type piUsage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheWrite  int64 `json:"cacheWrite"`
	Reasoning   int64 `json:"reasoning"`
	TotalTokens int64 `json:"totalTokens"`
}

func (u piUsage) usage() (store.Usage, bool) {
	valid := u.sumMatches()
	if !valid {
		return store.Usage{}, false
	}
	return store.Usage{
		InputTokens:              u.Input,
		CacheReadInputTokens:     u.CacheRead,
		CacheCreationInputTokens: u.CacheWrite,
		OutputTokens:             u.Output,
	}, true
}

func FromPi(r pi.Record) store.Event {
	messageID := r.MessageID
	if messageID == "" {
		messageID = r.EntryID
	}
	e := store.Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		Cwd: r.Cwd, Model: r.Model,
		MessageID: messageID, Prompt: r.Prompt,
		ParserVersion: pi.OutputVersion,
	}
	e.Usage, e.HasUsage = decodeUsage[piUsage](r.Usage)
	return e
}

func (u piUsage) sumMatches() bool {
	if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.TotalTokens < 0 {
		return false
	}
	rem := u.TotalTokens
	for _, part := range []int64{u.Input, u.CacheRead, u.CacheWrite, u.Output} {
		if part > rem {
			return false
		}
		rem -= part
	}
	return rem == 0
}

type antigravityUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
}

func (u antigravityUsage) usage() (store.Usage, bool) {
	valid := u.InputTokens >= 0 && u.CacheReadTokens >= 0 && u.OutputTokens >= 0
	if !valid {
		return store.Usage{}, false
	}
	return store.Usage{
		InputTokens:          u.InputTokens,
		CacheReadInputTokens: u.CacheReadTokens,
		OutputTokens:         u.OutputTokens,
	}, true
}

func FromAntigravity(r antigravity.Record) store.Event {
	e := store.Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, ToolName: r.ToolName, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		Cwd: r.Cwd, Model: r.Model,
		MessageID: r.MessageID, Prompt: r.Prompt,
		ParserVersion: antigravity.OutputVersion,
	}
	e.Usage, e.HasUsage = decodeUsage[antigravityUsage](r.Usage)
	return e
}

type openCodeUsage struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

func (u openCodeUsage) usage() (store.Usage, bool) {
	valid := u.Input >= 0 && u.Output >= 0 && u.Cache.Read >= 0 && u.Cache.Write >= 0
	if !valid {
		return store.Usage{}, false
	}
	return store.Usage{
		InputTokens:              u.Input,
		CacheReadInputTokens:     u.Cache.Read,
		CacheCreationInputTokens: u.Cache.Write,
		OutputTokens:             u.Output,
	}, true
}

func FromOpenCode(r opencode.Record) store.Event {
	e := store.Event{
		Offset: r.Offset, End: r.End, NativeID: r.Native,
		Kind: r.Kind, Role: r.Role, Text: r.Text,
		RawJSON: r.Raw, Metadata: r.Metadata,
		HasTime: r.HasTime, TimeMS: r.TimeMS,
		HasOrdinal: r.HasOrdinal, Ordinal: r.Ordinal,
		Cwd: r.Cwd, Model: r.Model,
		MessageID: r.MessageID, Prompt: r.Prompt,
		ParserVersion: opencode.OutputVersion,
	}
	if r.MessageID != "" {
		e.Usage, e.HasUsage = decodeUsage[openCodeUsage](r.Usage)
	}
	return e
}
