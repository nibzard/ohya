package events

import (
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/pi"
	"github.com/nibzard/ohya/internal/store"
)

func TestParserDefaultMaxRecordBytesAligned(t *testing.T) {
	const want = 32 << 20
	for agent, got := range map[string]int64{
		claudecode.AgentName:  claudecode.DefaultMaxRecordBytes,
		codex.AgentName:       codex.DefaultMaxRecordBytes,
		pi.AgentName:          pi.DefaultMaxRecordBytes,
		antigravity.AgentName: antigravity.DefaultMaxRecordBytes,
		opencode.AgentName:    opencode.DefaultMaxRecordBytes,
	} {
		if got != want {
			t.Errorf("%s DefaultMaxRecordBytes = %d, want %d", agent, got, want)
		}
	}
}

func TestDeriversCoverEverySupportedAgent(t *testing.T) {
	byAgent := map[string]store.ParserDeriver{}
	for _, p := range Derivers() {
		if p.OutputVersion < 1 {
			t.Errorf("%s deriver OutputVersion = %d, want >= 1", p.Agent, p.OutputVersion)
		}
		if p.Derive == nil {
			t.Errorf("%s deriver has nil Derive func", p.Agent)
		}
		byAgent[p.Agent] = p
	}
	if len(byAgent) != len(Agents) {
		t.Fatalf("Derivers() covers %d agents, Agents has %d", len(byAgent), len(Agents))
	}
	for _, agent := range Agents {
		if !Supported(agent) {
			t.Errorf("Supported(%q) = false", agent)
		}
		if _, ok := byAgent[agent]; !ok {
			t.Errorf("agent %q missing from Derivers()", agent)
		}
	}
}

func TestDeriversReproduceFreshParse(t *testing.T) {
	byAgent := map[string]store.ParserDeriver{}
	for _, p := range Derivers() {
		byAgent[p.Agent] = p
	}

	agySourcePath := "/home/dev/.gemini/antigravity-cli/brain/11111111-2222-4333-8444-555555555555/.system_generated/logs/transcript_full.jsonl"
	tests := []struct {
		agent      string
		scope      string
		sourcePath string
		fixture    string
		inline     []byte
	}{
		{agent: "claude-code", scope: "src-cc", fixture: "../../testdata/claude-code/main-session.jsonl"},
		{agent: "claude-code", scope: "src-cc-sub", fixture: "../../testdata/claude-code/subagent-session.jsonl"},
		{agent: "claude-code", scope: "src-cc-req", fixture: "../../testdata/claude-code/request-log.jsonl"},
		{agent: "codex", scope: "src-cx", fixture: "../../testdata/codex/main-session.jsonl"},
		{agent: "codex", scope: "src-cx-page", fixture: "../../testdata/codex/resumed-page.jsonl"},
		{agent: "codex", scope: "src-cx-item", fixture: "../../testdata/codex/user-message-item.jsonl"},
		{agent: "pi", scope: "src-pi", fixture: "../../testdata/pi/main-session.jsonl"},
		{agent: "pi", scope: "src-pi-err", fixture: "../../testdata/pi/error-session.jsonl"},
		{agent: "antigravity", scope: "src-agy", sourcePath: agySourcePath, fixture: "../../testdata/antigravity/main-session.jsonl"},
		{agent: "opencode", scope: "src-oc", inline: []byte(`{"id":"m1","sessionID":"ses_1","type":"user","seq":1,"directory":"/repo","timeCreated":1700000000000,"data":{"role":"user","text":"hello"}}` + "\n" +
			`{"id":"m2","sessionID":"ses_1","type":"assistant","seq":2,"directory":"/repo","timeCreated":1700000001000,"data":{"role":"assistant","text":"world"}}` + "\n")},
	}
	for _, tc := range tests {
		data := tc.inline
		if len(data) == 0 {
			var err error
			data, err = os.ReadFile(tc.fixture)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.agent, tc.fixture, err)
			}
		}
		fresh, err := parseFixtureBytes(tc.agent, data, tc.scope, tc.sourcePath)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.agent, tc.fixture, err)
		}
		deriver := byAgent[tc.agent]
		if deriver.OutputVersion != fresh.version {
			t.Fatalf("%s: deriver version %d, parser version %d", tc.agent, deriver.OutputVersion, fresh.version)
		}
		native := ""
		for i, ev := range fresh.events {
			derived, err := deriver.Derive(store.DeriveInput{
				Agent: tc.agent, SourceID: tc.scope, SourcePath: tc.sourcePath, SourceOffset: ev.Offset,
				RawJSON: ev.RawJSON, FirstNativeID: native,
			})
			if err != nil {
				t.Fatalf("%s %s: record %d at offset %d: %v", tc.agent, tc.fixture, i, ev.Offset, err)
			}
			if !reflect.DeepEqual(derived, ev) {
				t.Fatalf("%s %s: record %d at offset %d re-derived differently:\n got %+v\nwant %+v",
					tc.agent, tc.fixture, i, ev.Offset, derived, ev)
			}
			native = ev.NativeID
		}
	}
}

func TestDeriversRejectUnfaithfulRecords(t *testing.T) {
	byAgent := map[string]store.ParserDeriver{}
	for _, p := range Derivers() {
		byAgent[p.Agent] = p
	}
	for agent, raw := range map[string]string{
		"claude-code": `{"type":"user",`,
		"codex":       `{"type":"response_item","payload":{"type":"mess`,
		"pi":          `{"type":"message","id":"ab0000`,
		"antigravity": `{"role":"user","text":`,
		"opencode":    `{"sessionID":"ses_1","type":`,
	} {
		p := byAgent[agent]
		if _, err := p.Derive(store.DeriveInput{Agent: agent, SourceID: "s", SourceOffset: 0, RawJSON: raw}); err == nil {
			t.Fatalf("%s: a record the parser refuses re-derived without error", agent)
		}
		double := `{"type":"user","sessionId":"s1","message":{"role":"user","content":"a"}}` + "\n" +
			`{"type":"user","sessionId":"s1","message":{"role":"user","content":"b"}}`
		switch agent {
		case "codex":
			double = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"a"}]},"timestamp":"2026-11-13T09:00:00Z"}` + "\n" +
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"b"}]},"timestamp":"2026-11-13T09:00:01Z"}`
		case "pi":
			double = `{"type":"message","id":"ab000001","parentId":null,"timestamp":"2026-11-13T09:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":"a"}]}}` + "\n" +
				`{"type":"message","id":"ab000002","parentId":"ab000001","timestamp":"2026-11-13T09:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"b"}]}}`
		case "antigravity":
			double = `{"role":"user","text":"a"}` + "\n" + `{"role":"user","text":"b"}`
		case "opencode":
			double = `{"id":"m1","sessionID":"ses_1","type":"user","seq":1,"data":{"text":"a"}}` + "\n" +
				`{"id":"m2","sessionID":"ses_1","type":"user","seq":2,"data":{"text":"b"}}`
		}
		if _, err := p.Derive(store.DeriveInput{Agent: agent, SourceID: "s", SourceOffset: 0, RawJSON: double}); err == nil {
			t.Fatalf("%s: two records in one RawJSON re-derived without error", agent)
		}
	}
}

type parsedFile struct {
	events  []store.Event
	version int
}

func parseFixtureBytes(agent string, data []byte, scope, sourcePath string) (parsedFile, error) {
	switch agent {
	case "claude-code":
		res, err := claudecode.Parse(data, 0, claudecode.Options{SourceScope: scope})
		if err != nil {
			return parsedFile{}, err
		}
		return parsedFile{events: FromClaudeCodeRecords(res.Records), version: claudecode.OutputVersion}, nil
	case "codex":
		res, err := codex.Parse(data, 0, codex.Options{SourceScope: scope})
		if err != nil {
			return parsedFile{}, err
		}
		return parsedFile{events: FromCodexRecords(res.Records), version: codex.OutputVersion}, nil
	case "pi":
		res, err := pi.Parse(data, 0, pi.Options{SourceScope: scope})
		if err != nil {
			return parsedFile{}, err
		}
		return parsedFile{events: FromPiRecords(res.Records), version: pi.OutputVersion}, nil
	case "antigravity":
		res, err := antigravity.Parse(data, 0, antigravity.Options{SourceScope: scope, SourcePath: sourcePath})
		if err != nil {
			return parsedFile{}, err
		}
		return parsedFile{events: FromAntigravityRecords(res.Records), version: antigravity.OutputVersion}, nil
	case "opencode":
		res, err := opencode.Parse(data, 0, opencode.Options{})
		if err != nil {
			return parsedFile{}, err
		}
		return parsedFile{events: FromOpenCodeRecords(res.Records), version: opencode.OutputVersion}, nil
	}
	return parsedFile{}, fmt.Errorf("no parser for %q", agent)
}
