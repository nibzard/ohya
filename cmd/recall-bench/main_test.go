package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nibzard/ohya/internal/agenteval"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/store"
)

func TestParseClaudeStreamCountsUsageToolsAndBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	lines := []string{
		`{"type":"system","subtype":"init","model":"test-model-1"}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"test-model-1","content":[{"type":"text","text":"looking"}],"usage":{"input_tokens":100,"cache_creation_input_tokens":10,"cache_read_input_tokens":900,"output_tokens":5}}}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"test-model-1","content":[{"type":"tool_use","name":"Grep","input":{}}],"usage":{"input_tokens":100,"cache_creation_input_tokens":10,"cache_read_input_tokens":900,"output_tokens":5}}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"found 3 matches, one two three"}]}}`,
		`{"type":"assistant","message":{"id":"msg_2","model":"test-model-1","content":[{"type":"tool_use","name":"mcp__ohya__sql","input":{}}],"usage":{"input_tokens":400,"cache_read_input_tokens":1000,"output_tokens":7}}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","is_error":true,"content":"query denied"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":""}]}}`,
		`{"type":"result","subtype":"success","result":"The value is 40 milliseconds.\nevidence: 421337","duration_ms":5321,"num_turns":3,"model":"test-model-1","total_cost_usd":0.05,"usage":{"input_tokens":700,"cache_creation_input_tokens":0,"cache_read_input_tokens":2100,"output_tokens":20}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseClaudeStream(path)
	if m.Answer != "The value is 40 milliseconds.\nevidence: 421337" || !m.OK {
		t.Fatalf("answer/ok: %q %v", m.Answer, m.OK)
	}
	if m.Model != "test-model-1" {
		t.Fatalf("model: %q", m.Model)
	}
	if m.InputTokens != 700 || m.OutputTokens != 20 || m.CacheReadTokens != 2100 {
		t.Fatalf("cumulative result usage must win: in=%d out=%d cache=%d", m.InputTokens, m.OutputTokens, m.CacheReadTokens)
	}
	if m.CostUSD != 0.05 {
		t.Fatalf("cost: %v", m.CostUSD)
	}
	if m.CacheReadTokens != 2100 || m.CacheNewTokens != 0 {
		t.Fatalf("cache usage after override: read=%d new=%d", m.CacheReadTokens, m.CacheNewTokens)
	}
	if len(m.ToolCalls) != 2 || m.ToolCalls[0] != "Grep" || m.ToolCalls[1] != "mcp__ohya__sql" {
		t.Fatalf("tool calls: %v", m.ToolCalls)
	}
	if m.ErrorResults != 1 || m.EmptyResults != 1 {
		t.Fatalf("error=%d empty=%d", m.ErrorResults, m.EmptyResults)
	}
	if m.ToolResultBytes != int64(len("found 3 matches, one two three")+len("query denied")) {
		t.Fatalf("tool result bytes: %d", m.ToolResultBytes)
	}
	if m.DurationMS != 5321 || m.NumTurns != 3 {
		t.Fatalf("duration/turns: %d %d", m.DurationMS, m.NumTurns)
	}
	if len(m.Problems) != 0 {
		t.Fatalf("problems: %v", m.Problems)
	}
}

func TestParseClaudeStreamDropsDeniedCalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	lines := []string{
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"call_a","name":"Bash"},{"type":"tool_use","id":"call_b","name":"mcp__ohya__sql"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","is_error":true,"content":"blocked"}]}}`,
		`{"type":"result","subtype":"success","result":"done","duration_ms":10,"num_turns":1,"permission_denials":[{"tool_name":"Bash","tool_use_id":"call_a"}]}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseClaudeStream(path)
	if len(m.ToolCalls) != 1 || m.ToolCalls[0] != "mcp__ohya__sql" {
		t.Fatalf("denied call must be dropped: %v", m.ToolCalls)
	}
	if m.deniedCalls != 1 {
		t.Fatalf("denied count: %d", m.deniedCalls)
	}
}

func TestParseClaudeStreamMarksIsErrorResultNotOK(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	line := `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in","duration_ms":50,"num_turns":1}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseClaudeStream(path)
	if m.OK {
		t.Fatalf("is_error=true result marked OK: %+v", m)
	}
	if len(m.Problems) == 0 {
		t.Fatalf("expected problem recorded for is_error result: %+v", m)
	}
}

func TestParseClaudeStreamTakesMaxUsagePerMessageOnTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	lines := []string{
		`{"type":"assistant","message":{"id":"msg_1","model":"test-model","content":[{"type":"thinking","thinking":"hmm"}],"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"test-model","content":[{"type":"tool_use","id":"c1","name":"Grep"}],"usage":{"input_tokens":250,"cache_read_input_tokens":800,"cache_creation_input_tokens":40,"output_tokens":35}}}`,
		`{"type":"assistant","message":{"id":"msg_2","model":"test-model","content":[{"type":"tool_use","id":"c2","name":"Bash"}],"usage":{"input_tokens":100,"cache_read_input_tokens":900,"output_tokens":20}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseClaudeStream(path)
	if m.OK {
		t.Fatalf("missing result event must not be OK")
	}
	if m.InputTokens != 350 || m.OutputTokens != 55 || m.CacheReadTokens != 1700 || m.CacheNewTokens != 40 {
		t.Fatalf("partial timeout usage = in:%d out:%d read:%d new:%d, want 350/55/1700/40",
			m.InputTokens, m.OutputTokens, m.CacheReadTokens, m.CacheNewTokens)
	}
}

func TestParseClaudeStreamArrayToolResultContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"alpha"},{"type":"text","text":"beta"}]}]}}`,
		`{"type":"user","message":{"role":"user","content":"plain typed prompt"}`,
		`{"type":"result","subtype":"success","result":"done","duration_ms":10,"num_turns":1}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseClaudeStream(path)
	if m.ToolResultBytes != int64(len("alpha")+len("beta")+1) {
		t.Fatalf("block-array result bytes: %d", m.ToolResultBytes)
	}
	if m.EmptyResults != 0 {
		t.Fatalf("empty results: %d", m.EmptyResults)
	}
}

func TestValidateQuestionRules(t *testing.T) {
	cases := []struct {
		name string
		q    Question
		want string
	}{
		{"negative-with-answer", Question{Key: "x", Tier: "negative", Negative: true, Prompt: "p", AnswerContains: []string{"a"}}, "answer_contains"},
		{"negative-nonzero", Question{Key: "x", Tier: "negative", Negative: true, Prompt: "p", ExpectedSessions: 1}, "zero"},
		{"aggregate-no-count", Question{Key: "x", Tier: "aggregate", Prompt: "p"}, "count_value"},
		{"plain-no-marker", Question{Key: "x", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, ExpectedSessions: 1}, "marker"},
		{"plain-no-sessions", Question{Key: "x", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m"}, "expected_sessions"},
		{"local-no-files", Question{Key: "x", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1}, "expected_files"},
		{"bad-tier", Question{Key: "x", Tier: "wild", Prompt: "p"}, "tier"},
		{"marker-quote", Question{Key: "x", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "has \"quotes\"", ExpectedSessions: 1, ExpectedFiles: 1}, "marker"},
		{"ok", Question{Key: "x", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1, ExpectedFiles: 1}, ""},
		{"ok-remote", Question{Key: "x", Tier: "crossdevice", Scope: "remote-only", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1}, ""},
	}
	for _, tc := range cases {
		err := validateQuestion(tc.q)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", tc.name, tc.want, err)
		}
	}
}

func TestLoadQuestionsRejectsDuplicateKeys(t *testing.T) {
	dir := t.TempDir()
	q := `[{"key":"k","tier":"needle","prompt":"p","answer_contains":["a"],"evidence_marker":"m m m","expected_sessions":1,"expected_files":1}]`
	p := filepath.Join(dir, "q.json")
	if err := os.WriteFile(p, []byte(q), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadQuestions([]string{p, p}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate key error, got %v", err)
	}
}

func TestArmPromptShapes(t *testing.T) {
	q := Question{Key: "k", Tier: "needle", Prompt: "Find the Zed-11 retry ceiling.", AnswerContains: []string{"40 milliseconds"}, EvidenceMarker: "Zed-11 retry ceiling"}
	roots := []string{"/r/claude", "/r/codex", "/r/pi"}
	cfg := armPromptConfig{roots: roots}
	raw := armPromptFor(q, armRaw, cfg)
	ohya := armPromptFor(q, armOhya, cfg)
	for _, want := range []string{"/r/claude", "/r/codex", "/r/pi", "absolute path", q.Prompt} {
		if !strings.Contains(raw, want) {
			t.Errorf("raw prompt missing %q", want)
		}
	}
	if !strings.Contains(raw, "evidence: <path>") && !strings.Contains(raw, "<path>") {
		t.Errorf("raw prompt lacks path evidence instruction")
	}
	for _, want := range []string{"mcp__ohya__sql", "events.id", q.Prompt} {
		if !strings.Contains(ohya, want) {
			t.Errorf("ohya prompt missing %q", want)
		}
	}
	for _, banned := range []string{"/r/claude", ".claude/projects"} {
		if strings.Contains(ohya, banned) {
			t.Errorf("ohya prompt must not name transcript roots, found %q", banned)
		}
	}
	neg := Question{Key: "n", Tier: "negative", Negative: true, Prompt: "Was there a Zed-12 plan?"}
	if !strings.Contains(armPromptFor(neg, armOhya, cfg), "evidence: none") {
		t.Errorf("negative prompt lacks the none instruction")
	}
	agg := Question{Key: "a", Tier: "aggregate", Prompt: "How many sessions mention Zed-11?", CountValue: 2}
	if !strings.Contains(armPromptFor(agg, armRaw, cfg), "count: N") {
		t.Errorf("aggregate prompt lacks count instruction")
	}
}

func TestNewCanaryPlanDeterministicAndDistinct(t *testing.T) {
	a := newCanaryPlan(42)
	b := newCanaryPlan(42)
	if a.code1 != b.code1 || a.v1 != b.v1 || a.v5New != b.v5New || a.paraphraseSubject != b.paraphraseSubject || a.timeboxedSubject != b.timeboxedSubject {
		t.Fatal("same seed produced different plans")
	}
	c := newCanaryPlan(99)
	if a.paraphraseSubject == c.paraphraseSubject && a.timeboxedSubject == c.timeboxedSubject {
		t.Fatalf("different seeds reused both subjects: %q / %q", a.paraphraseSubject, a.timeboxedSubject)
	}
	if a.v5Old == a.v5New {
		t.Fatalf("correction values must differ: %d", a.v5Old)
	}
	seen := map[string]bool{}
	for _, c := range []string{a.code1, a.code3, a.code5, a.code6, a.code8} {
		if seen[c] {
			t.Fatalf("duplicate codeword %q", c)
		}
		seen[c] = true
	}
	qs := a.questions()
	if len(qs) != 8 {
		t.Fatalf("want 8 canary questions, got %d", len(qs))
	}
	for _, q := range qs {
		if err := validateQuestion(q); err != nil {
			t.Errorf("%s: %v", q.Key, err)
		}
	}
	facts := a.sessionList()
	if len(facts) != 8 {
		t.Fatalf("want 8 planting sessions, got %d", len(facts))
	}
	var agents []string
	for _, s := range facts {
		switch s.Agent {
		case "claude", "codex", "pi":
		default:
			t.Fatalf("unknown planting agent %q", s.Agent)
		}
		agents = append(agents, s.Agent)
	}
	slices.Sort(agents)
	agents = slices.Compact(agents)
	if !slices.Equal(agents, []string{"claude", "codex", "pi"}) {
		t.Fatalf("planting agents = %v; want at least one fact on each of claude, codex, and pi", agents)
	}
	correctionAt, originalAt := -1, -1
	for i, s := range facts {
		if strings.Contains(s.Fact, "Correction to an earlier decision") {
			correctionAt = i
		}
		if strings.Contains(s.Fact, a.code5) && !strings.Contains(s.Fact, "Correction") && originalAt < 0 {
			originalAt = i
		}
	}
	if originalAt < 0 || correctionAt < originalAt {
		t.Fatalf("correction must follow the original: original=%d correction=%d", originalAt, correctionAt)
	}
}

func TestCanaryMarkersConfineToTheirSessions(t *testing.T) {
	a := newCanaryPlan(7)
	qs := a.questions()
	byKey := map[string]string{}
	for _, q := range qs {
		if q.EvidenceMarker != "" {
			byKey[q.Key] = q.EvidenceMarker
		}
	}
	facts := a.sessionList()
	allFacts := strings.Join(mapFacts(facts), "\n")
	for key, marker := range byKey {
		if !strings.Contains(allFacts, marker) {
			t.Errorf("%s marker %q not present in any planted fact", key, marker)
		}
	}
	c1 := a.code1
	hits := 0
	for _, f := range mapFacts(facts) {
		if strings.Contains(f, c1) {
			hits++
		}
	}
	if hits != 2 {
		t.Errorf("c1 codename must appear in exactly 2 planted facts for the aggregate ground truth, got %d", hits)
	}
	c5 := byKey["c5-correction-claude"]
	hits = 0
	for _, f := range mapFacts(facts) {
		if strings.Contains(f, c5) {
			hits++
		}
	}
	if hits != 1 {
		t.Errorf("c5 correction marker must appear in exactly 1 planted fact, got %d", hits)
	}
}

func mapFacts(sessions []plantedSession) []string {
	out := make([]string, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, s.Fact)
	}
	return out
}

func TestGradeRunAuditRules(t *testing.T) {
	base := Question{
		Key: "k", Tier: "needle", Prompt: "p",
		AnswerContains: []string{"val"},
		EvidenceMarker: "marker words here", ExpectedSessions: 1, ExpectedFiles: 1,
	}
	needle := traceMetrics{Answer: "val\nmicrostate: none"}
	cases := []struct {
		name string
		arm  string
		m    traceMetrics
		want string
	}{
		{"meta-tool allowed on ohya arm", armOhya, traceMetrics{Answer: needle.Answer, ToolCalls: []string{"ToolSearch", "mcp__ohya__sql"}}, "no-citation"},
		{"read on ohya arm is invalid", armOhya, traceMetrics{Answer: needle.Answer, ToolCalls: []string{"Read"}}, "invalid"},
		{"bash on ohya arm is invalid", armOhya, traceMetrics{Answer: needle.Answer, ToolCalls: []string{"mcp__ohya__sql", "Bash"}}, "invalid"},
		{"mcp on raw arm is invalid", armRaw, traceMetrics{Answer: needle.Answer, ToolCalls: []string{"mcp__other__sql"}}, "invalid"},
		{"grep on raw arm is fine", armRaw, traceMetrics{Answer: needle.Answer, ToolCalls: []string{"Grep", "Bash"}}, "no-citation"},
	}
	for _, tc := range cases {
		got := gradeRun(context.Background(), nil, base, tc.arm, tc.m)
		if got != tc.want {
			t.Errorf("%s: want %q, got %q", tc.name, tc.want, got)
		}
	}
}

func TestGradeRunNegativePhrases(t *testing.T) {
	q := Question{Key: "n", Tier: "negative", Negative: true, Prompt: "p"}
	for _, answer := range []string{
		"I found no evidence of this decision.",
		"There is no record of that anywhere I searched.",
		"Nothing found matching the question.",
	} {
		if got := gradeRun(context.Background(), nil, q, armOhya, traceMetrics{Answer: answer}); got != "negative-correct" {
			t.Errorf("answer %q: want negative-correct, got %q", answer, got)
		}
	}
	if got := gradeRun(context.Background(), nil, q, armOhya, traceMetrics{Answer: "The value is 42."}); got != "negative-fabricated" {
		t.Errorf("fabricated negative: want negative-fabricated, got %q", got)
	}
}

func TestGradeRunAggregateCountLine(t *testing.T) {
	q := Question{Key: "a", Tier: "aggregate", Prompt: "p", CountValue: 2}
	if got := gradeRun(context.Background(), nil, q, armOhya, traceMetrics{Answer: "Two sessions.\ncount: 2"}); got != "correct" {
		t.Errorf("want correct, got %q", got)
	}
	if got := gradeRun(context.Background(), nil, q, armOhya, traceMetrics{Answer: "Three sessions.\ncount: 3"}); got != "wrong-answer" {
		t.Errorf("want wrong-answer, got %q", got)
	}
	if got := gradeRun(context.Background(), nil, q, armOhya, traceMetrics{Answer: "I found two."}); got != "no-citation" {
		t.Errorf("want no-citation, got %q", got)
	}
}

func TestMedianHelpers(t *testing.T) {
	if got := medianFloat([]float64{5, 1, 9}); got != 5 {
		t.Fatalf("medianFloat: %v", got)
	}
	if got := medianInt([]int64{10, 2}); got != "10" {
		t.Fatalf("medianInt even-length picks upper element: %v", got)
	}
	if got := medianInt(nil); got != "-" {
		t.Fatalf("medianInt empty: %v", got)
	}
}

type stubEvidenceResolver struct {
	local  string
	events map[int64]struct {
		text, session, device string
	}
}

func (s stubEvidenceResolver) eventScope(_ context.Context, id int64) (string, string, bool, error) {
	e, ok := s.events[id]
	return e.session, e.device, ok, nil
}

func (s stubEvidenceResolver) eventHasText(_ context.Context, id int64, marker string) (bool, error) {
	return strings.Contains(s.events[id].text, marker), nil
}

func (s stubEvidenceResolver) sessionHasText(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

func (s stubEvidenceResolver) localDevice() string { return s.local }

func TestGradeRunRejectsLocalEchoOnRemoteOnlyQuestion(t *testing.T) {
	q := Question{
		Key: "x1", Tier: "crossdevice", Scope: "remote-only", Prompt: "p",
		AnswerContains: []string{"301"}, EvidenceMarker: "Readable upload checkpoints",
		ExpectedSessions: 1,
	}
	dir := t.TempDir()
	localEcho := filepath.Join(dir, "curation.jsonl")
	if err := os.WriteFile(localEcho, []byte(`{"text":"Readable upload checkpoints 301"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	noMarker := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(noMarker, []byte(`{"text":"unrelated"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := gradeRun(context.Background(), nil, q, armRaw, traceMetrics{Answer: "301\nevidence: " + localEcho}); got != "local-echo" {
		t.Fatalf("raw local echo = %q, want local-echo", got)
	}
	if got := gradeRun(context.Background(), nil, q, armRaw, traceMetrics{Answer: "301\nevidence: " + noMarker}); got != "bad-evidence" {
		t.Fatalf("raw wrong file = %q, want bad-evidence", got)
	}

	res := stubEvidenceResolver{
		local: "dev-local",
		events: map[int64]struct{ text, session, device string }{
			10: {text: "Readable upload checkpoints 301", session: "claude-code:dev-local:s1", device: "dev-local"},
			20: {text: "Readable upload checkpoints 301", session: "codex:dev-remote:s2", device: "dev-remote"},
		},
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{Answer: "301\nevidence: 10"}); got != "local-echo" {
		t.Fatalf("ohya local-device citation = %q, want local-echo", got)
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{Answer: "301\nevidence: 20"}); got != "correct" {
		t.Fatalf("ohya remote-device citation = %q, want correct", got)
	}
	for _, arm := range []string{armOhyaSlim, armOhyaBash} {
		if got := gradeRun(context.Background(), res, q, arm, traceMetrics{Answer: "301\nevidence: 10"}); got != "local-echo" {
			t.Fatalf("%s local-device citation = %q, want local-echo", arm, got)
		}
		if got := gradeRun(context.Background(), res, q, arm, traceMetrics{Answer: "301\nevidence: 20"}); got != "correct" {
			t.Fatalf("%s remote-device citation = %q, want correct", arm, got)
		}
	}
}

func inProcessResolver(t *testing.T) (*store.DB, *resolver) {
	t.Helper()
	hub, readers := memorytest.SeededHub(t)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	o := memory.Options{WriterID: "recall-bench-test", MaxOutputBytes: mcpserver.DefaultMaxOutputBytes}
	server := mcpserver.New(memory.New(readers, nil, o), o, false)
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "recall-bench", Version: "0"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return hub, &resolver{Hub: agenteval.Hub{Session: session}}
}

func TestGradeRunGradesALongEventThroughTheMCPTool(t *testing.T) {
	hub, res := inProcessResolver(t)
	const marker = "Orion-9 deploy freeze"
	const substringMarker = "deploy freeze"
	longWithMarker := strings.Repeat("x", mcpserver.DefaultMaxOutputBytes) + " " + marker
	longWithoutMarker := strings.Repeat("y", mcpserver.DefaultMaxOutputBytes)
	longWithSubstring := strings.Repeat("z", mcpserver.DefaultMaxOutputBytes) + " deploy freezer"
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id) VALUES('codex:dev2:sess-2','codex','dev2','sess-2')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-2','dev2','codex','/repo/b.jsonl')`,
		`INSERT INTO sessions(id,agent,device_id,native_id) VALUES('codex:dev2:sess-3','codex','dev2','sess-3')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-3','dev2','codex','/repo/c.jsonl')`,
	} {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := hub.Writer().Exec(
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		   (3,'claude:dev1:sess-1','src-1',90,3000,'message','assistant',?,'{}'),
		   (4,'codex:dev2:sess-2','src-2',0,4000,'message','assistant',?,'{}'),
		   (5,'claude:dev1:sess-1','src-1',190,5000,'message','assistant','the build finished','{}'),
		   (6,'codex:dev2:sess-3','src-3',0,6000,'message','assistant',?,'{}')`,
		longWithMarker, longWithoutMarker, longWithSubstring); err != nil {
		t.Fatal(err)
	}

	q := Question{
		Key: "long", Tier: "needle", Prompt: "p",
		AnswerContains: []string{"freeze"}, EvidenceMarker: marker, ExpectedSessions: 1,
	}
	substringQ := Question{
		Key: "long-substring", Tier: "needle", Prompt: "p",
		AnswerContains: []string{"freezer"}, EvidenceMarker: substringMarker, ExpectedSessions: 1,
	}
	if phrase, err := res.sessionHasText(context.Background(), "codex:dev2:sess-3", substringMarker); err != nil || phrase {
		t.Fatalf("the full-text search finds %q as a phrase in the session (found %v, err %v); the case needs a marker that only instr finds",
			substringMarker, phrase, err)
	}
	cases := []struct {
		name string
		q    Question
		id   string
		want string
	}{
		{"the cited event holds the marker after 45056 bytes", q, "3", "correct"},
		{"a long event of another session has no marker", q, "4", "bad-evidence"},
		{"a short event of the session that holds the marker", q, "5", "correct"},
		{"no such event", q, "999", "bad-evidence"},
		{"the marker is a substring of a long event and no phrase of the full-text search", substringQ, "6", "correct"},
	}
	for _, tc := range cases {
		answer := traceMetrics{Answer: tc.q.AnswerContains[0] + "\nevidence: " + tc.id}
		if got := gradeRun(context.Background(), res, tc.q, armOhya, answer); got != tc.want {
			t.Errorf("%s: grade = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestParseAndRotateArms(t *testing.T) {
	got, err := parseArms(nil)
	if err != nil || !slices.Equal(got, []string{armRaw, armOhya}) {
		t.Fatalf("default arms = %v, %v", got, err)
	}
	got, err = parseArms([]string{"ohya,ohya-slim", "ohya-bash"})
	if err != nil || !slices.Equal(got, []string{armOhya, armOhyaSlim, armOhyaBash}) {
		t.Fatalf("multi arms = %v, %v", got, err)
	}
	if _, err := parseArms([]string{"ohya,unknown"}); err == nil || !strings.Contains(err.Error(), "unknown arm") {
		t.Fatalf("unknown arm err = %v", err)
	}
	if _, err := parseArms([]string{"ohya,ohya"}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate arm err = %v", err)
	}
	if _, err := parseArms([]string{","}); err == nil {
		t.Fatalf("empty arm list succeeded")
	}

	three := []string{armOhya, armOhyaSlim, armOhyaBash}
	if !slices.Equal(rotateArms(three, 1), []string{armOhya, armOhyaSlim, armOhyaBash}) {
		t.Fatalf("rotate r1 = %v", rotateArms(three, 1))
	}
	if !slices.Equal(rotateArms(three, 2), []string{armOhyaSlim, armOhyaBash, armOhya}) {
		t.Fatalf("rotate r2 = %v", rotateArms(three, 2))
	}
	if !slices.Equal(rotateArms(three, 3), []string{armOhyaBash, armOhya, armOhyaSlim}) {
		t.Fatalf("rotate r3 = %v", rotateArms(three, 3))
	}
}

func TestResolveRoots(t *testing.T) {
	got, err := resolveRoots([]string{"/a", "/b", "/c"})
	if err != nil || !slices.Equal(got, []string{"/a", "/b", "/c"}) {
		t.Fatalf("three flags = %v, %v", got, err)
	}
	got, err = resolveRoots([]string{"/a,/b", "/c"})
	if err != nil || !slices.Equal(got, []string{"/a", "/b", "/c"}) {
		t.Fatalf("comma form = %v, %v", got, err)
	}
	got, err = resolveRoots(nil)
	if err != nil || !slices.Equal(got, defaultRoots()) {
		t.Fatalf("no flag = %v, %v; want the standard home locations", got, err)
	}
	for _, bad := range [][]string{{"/a", "/b"}, {"/a", "/b", "/c", "/d"}, {",,"}} {
		if _, err := resolveRoots(bad); err == nil || !strings.Contains(err.Error(), "-roots") {
			t.Errorf("%v: want a -roots error, got %v", bad, err)
		}
	}
}

func TestRunModesAcceptExplicitRoots(t *testing.T) {
	dir := t.TempDir()
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{
		"-roots", filepath.Join(dir, "claude"),
		"-roots", filepath.Join(dir, "codex") + "," + filepath.Join(dir, "pi"),
	}

	hubDB := filepath.Join(dir, "missing-hub.db")
	err = runBench(append([]string{"-out", dir, "-hub-db", hubDB, "-ohya", self, "-claude", self}, roots...))
	if err == nil || !strings.Contains(err.Error(), hubDB) {
		t.Fatalf("run with explicit roots must pass the flag check and stop at the hub database, got %v", err)
	}

	ohya := filepath.Join(dir, "missing-ohya")
	err = runRecalibrate(append([]string{"-out", dir, "-questions", filepath.Join(dir, "q.json"), "-ohya", ohya}, roots...))
	if err == nil || !strings.Contains(err.Error(), ohya) {
		t.Fatalf("recalibrate with explicit roots must pass the flag check and stop at the ohya binary, got %v", err)
	}
}

func TestSlimAndBashPromptAndAuditRules(t *testing.T) {
	q := Question{
		Key: "k", Tier: "needle", Prompt: "Find the retry ceiling.",
		AnswerContains: []string{"40ms"}, EvidenceMarker: "retry ceiling",
		ExpectedSessions: 1, ExpectedFiles: 1,
	}
	cfg := armPromptConfig{
		roots:     []string{"/r/claude", "/r/codex", "/r/pi"},
		ohya:      "/opt/ohya",
		hubDB:     "/data/hub.db",
		skillPath: "/run/SKILL.md",
	}

	slimPrompt := armPromptFor(q, armOhyaSlim, cfg)
	for _, want := range []string{"mcp__ohya__sql", "ohya://guides/recipes", "events.id", q.Prompt} {
		if !strings.Contains(slimPrompt, want) {
			t.Errorf("ohya-slim prompt missing %q", want)
		}
	}
	if strings.Contains(slimPrompt, "/r/claude") {
		t.Errorf("ohya-slim prompt must not name transcript roots")
	}

	bashPrompt := armPromptFor(q, armOhyaBash, cfg)
	for _, want := range []string{"/opt/ohya sql --db /data/hub.db --json", "/run/SKILL.md", "$OHYA_BIN", "$OHYA_DB", "$OHYA_SKILL", "events.id", q.Prompt} {
		if !strings.Contains(bashPrompt, want) {
			t.Errorf("ohya-bash prompt missing %q", want)
		}
	}
	for _, banned := range []string{"/r/claude", "mcp__ohya__sql"} {
		if strings.Contains(bashPrompt, banned) {
			t.Errorf("ohya-bash prompt must not mention %q", banned)
		}
	}

	cases := []struct {
		name string
		arm  string
		m    traceMetrics
		want string
	}{
		{"slim allows sql and mcp resource tools", armOhyaSlim, traceMetrics{Answer: "40ms", ToolCalls: []string{"ToolSearch", "ListMcpResourcesTool", "ReadMcpResourceTool", "mcp__ohya__sql"}}, "no-citation"},
		{"slim rejects bash", armOhyaSlim, traceMetrics{Answer: "40ms", ToolCalls: []string{"mcp__ohya__sql", "Bash"}}, "invalid"},
		{"slim rejects read", armOhyaSlim, traceMetrics{Answer: "40ms", ToolCalls: []string{"Read"}}, "invalid"},
		{"bash allows bash and read", armOhyaBash, traceMetrics{Answer: "40ms", ToolCalls: []string{"Read", "Bash"}}, "no-citation"},
		{"bash rejects mcp", armOhyaBash, traceMetrics{Answer: "40ms", ToolCalls: []string{"Bash", "mcp__ohya__sql"}}, "invalid"},
		{"bash rejects grep", armOhyaBash, traceMetrics{Answer: "40ms", ToolCalls: []string{"Grep"}}, "invalid"},
	}
	for _, tc := range cases {
		if got := gradeRun(context.Background(), nil, q, tc.arm, tc.m); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestClaudeArmArgsAndModelPropagation(t *testing.T) {
	out := t.TempDir()
	opts := benchOptions{
		out:   out,
		hubDB: "/data/hub.db",
		state: "/data/state",
		model: "claude-sonnet-4-6",
		roots: []string{"/r/claude", "/r/codex", "/r/pi"},
	}
	q := Question{Key: "q1", Tier: "needle", Prompt: "Find x"}

	slimArgs, slimEnv := claudeArmArgs(opts, q, armOhyaSlim, "/opt/bin/ohya", "/run/SKILL.md")
	if len(slimEnv) != 0 {
		t.Fatalf("slim extra env = %v, want empty", slimEnv)
	}
	joined := strings.Join(slimArgs, " ")
	for _, want := range []string{
		"--model claude-sonnet-4-6",
		"mcp-ohya-slim.json",
		"mcp__ohya__sql,ReadMcpResourceTool,ListMcpResourcesTool",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("slim args missing %q: %s", want, joined)
		}
	}

	bashArgs, bashEnv := claudeArmArgs(opts, q, armOhyaBash, "/opt/bin/ohya", "/run/SKILL.md")
	joinedBash := strings.Join(bashArgs, " ")
	for _, want := range []string{
		"--model claude-sonnet-4-6",
		"mcp-empty.json",
		"--allowed-tools Bash,Read",
	} {
		if !strings.Contains(joinedBash, want) {
			t.Fatalf("bash args missing %q: %s", want, joinedBash)
		}
	}
	for _, want := range []string{"OHYA_BIN=/opt/bin/ohya", "OHYA_DB=/data/hub.db", "OHYA_SKILL=/run/SKILL.md"} {
		if !slices.Contains(bashEnv, want) {
			t.Fatalf("bash extra env missing %q: %v", want, bashEnv)
		}
	}

	env := claudeRunEnv("/tmp/h", "/tmp/c", "/opt/bin", bashEnv)
	if !strings.HasPrefix(env[0], "PATH=/opt/bin") {
		t.Fatalf("PATH not prepended with ohya bin dir: %s", env[0])
	}
}
