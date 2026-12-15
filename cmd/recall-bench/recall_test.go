package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func writeRunTree(t *testing.T, dir string, questions []Question, records []runRecord) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "runs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(questionsSnapshotPath(dir), questions); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		leaf := filepath.Join(dir, "runs", r.Arm, r.Question, "r1")
		if err := os.MkdirAll(leaf, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(leaf, "meta.json"), r); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leaf, "stream.jsonl"), []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCompareRunsRendersTiersDeltasAndCoverage(t *testing.T) {
	q1 := Question{Key: "q1", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1, ExpectedFiles: 1}
	q2 := Question{Key: "q2", Tier: "timeboxed", Prompt: "p", AnswerContains: []string{"b"}, EvidenceMarker: "n n n", ExpectedSessions: 1, ExpectedFiles: 1}
	dirA := t.TempDir()
	writeRunTree(t, dirA, []Question{q1}, []runRecord{
		{Question: "q1", Arm: armRaw, Verdict: "correct", WallSeconds: 10, InputTokens: 100, CostUSD: 0.10},
		{Question: "q1", Arm: armOhya, Verdict: "correct", WallSeconds: 5, InputTokens: 80, CostUSD: 0.05},
	})
	dirB := t.TempDir()
	writeRunTree(t, dirB, []Question{q1, q2}, []runRecord{
		{Question: "q1", Arm: armRaw, Verdict: "wrong-answer", WallSeconds: 8, InputTokens: 90, CostUSD: 0.20},
		{Question: "q1", Arm: armOhya, Verdict: "correct", WallSeconds: 4, InputTokens: 70, CostUSD: 0.04},
		{Question: "q2", Arm: armRaw, Verdict: "correct", WallSeconds: 3, InputTokens: 50, CostUSD: 0.02},
		{Question: "q2", Arm: armOhya, Verdict: "timeout", WallSeconds: 180, InputTokens: 0, CostUSD: 0.30},
	})
	out, err := compareRuns(dirA, dirB, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| needle | raw | 1/1 | 0/1 | 10.0 | 8.0 | -20% |",
		"| needle | ohya | 1/1 | 1/1 | 5.0 | 4.0 | -20% |",
		"| timeboxed | raw | - | 1/1 |",
		"| timeboxed | ohya | - | 0/1 |",
		"only in B: q2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if !strings.Contains(out, "| raw | $0.100 | $0.220 |") {
		t.Errorf("cost per correct raw row wrong:\n%s", out)
	}
	if !strings.Contains(out, "| ohya | $0.050 | $0.340 |") {
		t.Errorf("cost per correct ohya row wrong:\n%s", out)
	}
	if !strings.Contains(out, "no manifest") {
		t.Errorf("synthetic dirs have no manifest; the header must say so")
	}
}

type fakeCounter struct {
	counts map[string]int
}

func (f fakeCounter) countSessionsWithText(_ context.Context, marker string, settled bool) (int, error) {
	if !settled {
		return f.counts[marker], nil
	}
	return f.counts[marker+"/settled"], nil
}

func TestRecalibrateRewritesDriftAndKeepsStable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "curated.json")
	original := `[{"key":"drift","tier":"needle","prompt":"p","answer_contains":["a"],"evidence_marker":"m m m","expected_sessions":1,"expected_files":1},
{"key":"stable","tier":"needle","prompt":"p","answer_contains":["b"],"evidence_marker":"n n n","expected_sessions":2,"expected_settled":1,"expected_files":2}]`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	oldFiles := filesWithText
	defer func() { filesWithText = oldFiles }()
	filesWithText = func(marker string, roots []string) (int, error) {
		if marker == "m m m" {
			return 2, nil
		}
		return 2, nil
	}
	hub := fakeCounter{counts: map[string]int{
		"m m m": 3, "m m m/settled": 3,
		"n n n": 2, "n n n/settled": 1,
	}}
	if err := recalibrateWith(context.Background(), hub, []string{path}, nil); err != nil {
		t.Fatal(err)
	}
	var qs []Question
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &qs); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Question{}
	for _, q := range qs {
		byKey[q.Key] = q
	}
	d := byKey["drift"]
	if d.ExpectedSessions != 3 || d.ExpectedSettled != 3 || d.ExpectedFiles != 2 {
		t.Errorf("drift not recalibrated: %+v", d)
	}
	s := byKey["stable"]
	if s.ExpectedSessions != 2 || s.ExpectedSettled != 1 || s.ExpectedFiles != 2 {
		t.Errorf("stable question changed: %+v", s)
	}
}

func TestRecalibrateRefusesCollidedNegative(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "curated.json")
	original := `[{"key":"neg","tier":"negative","negative":true,"prompt":"p","evidence_marker":"z z z"}]`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	oldFiles := filesWithText
	defer func() { filesWithText = oldFiles }()
	filesWithText = func(string, []string) (int, error) { return 0, nil }
	hub := fakeCounter{counts: map[string]int{"z z z": 1, "z z z/settled": 1}}
	err := recalibrateWith(context.Background(), hub, []string{path}, nil)
	if err == nil || !strings.Contains(err.Error(), "regenerate") {
		t.Fatalf("want collision refusal, got %v", err)
	}
}

func TestRecalibrateRefusesCountsThatFailValidation(t *testing.T) {
	const question = `[{"key":"k","tier":"needle","prompt":"p","answer_contains":["a"],"evidence_marker":"m m m","expected_sessions":1,"expected_files":1}]`
	cases := []struct {
		name  string
		hub   fakeCounter
		files int
		rule  string
	}{
		{"marker matches nothing", fakeCounter{}, 0, "expected_sessions"},
		{"local transcripts are gone", fakeCounter{counts: map[string]int{"m m m": 1, "m m m/settled": 1}}, 0, "expected_files"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "curated.json")
			if err := os.WriteFile(path, []byte(question), 0o600); err != nil {
				t.Fatal(err)
			}
			oldFiles := filesWithText
			defer func() { filesWithText = oldFiles }()
			files := tc.files
			filesWithText = func(string, []string) (int, error) { return files, nil }

			err := recalibrateWith(context.Background(), tc.hub, []string{path}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.rule) || !strings.Contains(err.Error(), "regenerate") {
				t.Fatalf("want a refusal that names the rule %q, got %v", tc.rule, err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != question {
				t.Fatalf("the question file changed:\n%s", after)
			}
		})
	}
}

func TestPreflightRowClassification(t *testing.T) {
	cases := []struct {
		name             string
		row              preflightRow
		ok, waitableWant bool
	}{
		{"exact match", preflightRow{total: 2, settled: 1, files: 2, wantSessions: 2, wantSettled: 1, wantFiles: 2}, true, false},
		{"settle gate pending", preflightRow{total: 2, settled: 0, files: 2, wantSessions: 2, wantSettled: 1, wantFiles: 2}, false, true},
		{"ingest lag", preflightRow{total: 1, settled: 1, files: 2, wantSessions: 2, wantSettled: 2, wantFiles: 2}, false, true},
		{"collision over count", preflightRow{total: 3, settled: 3, files: 3, wantSessions: 2, wantSettled: 2, wantFiles: 3}, false, false},
		{"local file missing", preflightRow{total: 2, settled: 2, files: 1, wantSessions: 2, wantSettled: 2, wantFiles: 2}, false, false},
	}
	for _, tc := range cases {
		if got := tc.row.ok(); got != tc.ok {
			t.Errorf("%s: ok=%v want %v", tc.name, got, tc.ok)
		}
		if got := tc.row.waitable(); got != tc.waitableWant {
			t.Errorf("%s: waitable=%v want %v", tc.name, got, tc.waitableWant)
		}
	}
}

func TestManifestHelpers(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "canary-facts.json"), map[string]any{"seed": 42}); err != nil {
		t.Fatal(err)
	}
	if got := canarySeedOf(dir); got != 42 {
		t.Fatalf("canarySeedOf: %d", got)
	}
	if got := canarySeedOf(t.TempDir()); got != 0 {
		t.Fatalf("canarySeedOf without facts: %d", got)
	}
	p := filepath.Join(dir, "q.json")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum) != 64 {
		t.Fatalf("sha256 hex length: %d", len(sum))
	}
}

func TestHubParserStateCountsRowsAndSourcesPerVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	hub, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	const device = "0123456789abcdef0123456789abcdef"
	for _, src := range []struct{ id, agent string }{{"c1", "claude-code"}, {"c2", "claude-code"}, {"x1", "codex"}} {
		if err := hub.RegisterSource(ctx, src.id, device, src.agent, "/"+src.id+".jsonl"); err != nil {
			t.Fatal(err)
		}
	}
	cursors := map[string]int64{}
	ingest := func(source, native string, version int, prompt string) {
		t.Helper()
		raw := fmt.Sprintf(`{"type":"user","sessionId":%q,"note":%d}`, native, len(cursors)+len(source))
		ev := store.Event{
			Offset: cursors[source], End: cursors[source] + int64(len(raw)+1), NativeID: native,
			Kind: "user", Role: "user", Text: "note " + native, RawJSON: raw, Prompt: prompt, ParserVersion: version,
		}
		if _, err := hub.Ingest(ctx, store.Batch{SourceID: source, DeviceID: device, Events: []store.Event{ev}}); err != nil {
			t.Fatal(err)
		}
		cursors[source] = ev.End
	}
	ingest("c1", "s-old", 2, "")
	ingest("c2", "s-new", 3, "find the parser state")
	ingest("c2", "s-new", 3, "")
	ingest("x1", "s-codex", 4, "")
	if _, err := hub.Writer().Exec(`INSERT INTO sessions (id, agent, device_id, native_id) VALUES (?, ?, ?, ?), (?, ?, ?, ?)`,
		store.SessionID(device, "claude-code", "ohya-synthetic:c1"), "claude-code", device, "ohya-synthetic:c1",
		store.SessionID(device, "claude-code", "OHYA-Synthetic:c1"), "claude-code", device, "OHYA-Synthetic:c1"); err != nil {
		t.Fatal(err)
	}

	rows, prompts := hubParserState(ctx, path)
	wantRows := []manifestParserRows{
		{Agent: "claude-code", ParserVersion: 2, Events: 1, Sources: 1},
		{Agent: "claude-code", ParserVersion: 3, Events: 2, Sources: 1},
		{Agent: "codex", ParserVersion: 4, Events: 1, Sources: 1},
	}
	wantPrompts := []manifestAgentCount{{Agent: "claude-code", Sessions: 2}, {Agent: "codex", Sessions: 1}}
	if !slices.Equal(rows, wantRows) {
		t.Fatalf("hub parser rows = %+v, want %+v", rows, wantRows)
	}
	if !slices.Equal(prompts, wantPrompts) {
		t.Fatalf("sessions without a first prompt = %+v, want %+v (the synthetic companion stays out, and the session whose native ID differs from the prefix in case counts)", prompts, wantPrompts)
	}
	if rows, prompts := hubParserState(ctx, filepath.Join(t.TempDir(), "absent.db")); rows != nil || prompts != nil {
		t.Fatalf("hubParserState on an absent database = %+v, %+v; want nothing", rows, prompts)
	}
}

func claudeArmArgs(opts benchOptions, q Question, arm, ohya, skillPath string) ([]string, []string) {
	return claudeArmArgsWithMCP(opts, q, arm, ohya, skillPath, "")
}

func writeMCPConfigs(opts benchOptions, ohya string) error {
	ohyaCfg := map[string]any{
		"mcpServers": map[string]any{
			"ohya": map[string]any{
				"command": ohya,
				"args":    []string{"mcp", "--slim-schema=false", "--db", opts.hubDB, "--state", opts.state},
			},
		},
	}
	if err := writeJSON(filepath.Join(opts.out, "mcp-ohya.json"), ohyaCfg); err != nil {
		return err
	}
	slimCfg := map[string]any{
		"mcpServers": map[string]any{
			"ohya": map[string]any{
				"command": ohya,
				"args":    []string{"mcp", "--slim-schema", "--db", opts.hubDB, "--state", opts.state},
			},
		},
	}
	return writeJSON(filepath.Join(opts.out, "mcp-ohya-slim.json"), slimCfg)
}

func TestBenchOutputFilesUseAbsolutePathsForChildDir(t *testing.T) {
	wd := t.TempDir()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	relOut := filepath.Join("recall-runs", "r1")
	if err := os.MkdirAll(relOut, 0o700); err != nil {
		t.Fatal(err)
	}
	absOut, err := filepath.Abs(relOut)
	if err != nil {
		t.Fatal(err)
	}
	opts := benchOptions{out: relOut, hubDB: filepath.Join(absOut, "hub.db"), state: filepath.Join(absOut, "state"),
		roots: []string{"/r/claude", "/r/codex", "/r/pi"}}
	if err := writeEmptyMCPConfig(opts); err != nil {
		t.Fatal(err)
	}
	if err := writeMCPConfigs(opts, "/bin/ohya"); err != nil {
		t.Fatal(err)
	}
	q := Question{Key: "q1", Tier: "needle", Prompt: "Find x"}
	for arm, want := range map[string]string{
		armOhya:     `"--slim-schema=false"`,
		armOhyaSlim: `"--slim-schema"`,
		armRaw:      `"mcpServers": {}`,
	} {
		args, _ := claudeArmArgs(opts, q, arm, "/bin/ohya", "/run/SKILL.md")
		i := slices.Index(args, "--mcp-config")
		if i < 0 || i+1 >= len(args) {
			t.Fatalf("%s args name no mcp config: %v", arm, args)
		}
		path := args[i+1]
		if filepath.Dir(path) != absOut {
			t.Fatalf("%s reads its mcp config from %s; want a file under %s", arm, path, absOut)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", arm, err)
		}
		if !strings.Contains(string(raw), want) {
			t.Fatalf("%s mcp config %s must hold %s: %s", arm, path, want, raw)
		}
	}
	skillPath, err := writeBashSkill(absOut)
	if err != nil {
		t.Fatal(err)
	}
	skillBytes, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skillBytes), "ohya sql --json") {
		t.Fatalf("written SKILL.md missing ohya sql --json")
	}
}

func TestWantSettledOf(t *testing.T) {
	if got := wantSettledOf(Question{ExpectedSessions: 3}); got != 3 {
		t.Fatalf("default: %d", got)
	}
	if got := wantSettledOf(Question{ExpectedSessions: 3, ExpectedSettled: 2}); got != 2 {
		t.Fatalf("explicit: %d", got)
	}
}

func TestCountFilesWithTextReportsAMissingRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "claude")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "s.jsonl"), []byte("HeapHelper marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, marker := range []string{"HeapHelper", "AbsentTerm"} {
		_, err := countFilesWithText(marker, []string{root, missing})
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("marker %q with a missing root: want an error that names %s, got %v", marker, missing, err)
		}
	}
	if n, err := countFilesWithText("HeapHelper", []string{root}); err != nil || n != 1 {
		t.Fatalf("one match = %d, %v; want 1", n, err)
	}
	if n, err := countFilesWithText("AbsentTerm", []string{root}); err != nil || n != 0 {
		t.Fatalf("no match = %d, %v; want 0 and no error", n, err)
	}
}

func TestCountFilesWithTextReportsAGrepFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho 'grep: simulated read failure' >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(bin, "grep"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, err := countFilesWithText("x", []string{dir})
	if err == nil || !strings.Contains(err.Error(), "simulated read failure") {
		t.Fatalf("want the stderr of grep in the error, got %v", err)
	}
}

func TestReportAndCompareFlagUnbilledTimedOutCost(t *testing.T) {
	q := Question{Key: "q1", Tier: "crossdevice", Scope: "remote-only", Prompt: "p", AnswerContains: []string{"301"}, EvidenceMarker: "m m m", ExpectedSessions: 1}
	recs := []runRecord{
		{Question: "q1", Arm: armRaw, Repeat: 1, Verdict: "correct", WallSeconds: 10, CostUSD: 0.10, ToolCalls: 3},
		{Question: "q1", Arm: armRaw, Repeat: 2, Verdict: "timeout", WallSeconds: 180, CostUSD: 0, ToolCalls: 16},
		{Question: "q1", Arm: armOhya, Repeat: 1, Verdict: "correct", WallSeconds: 5, CostUSD: 0.05, ToolCalls: 2},
		{Question: "q1", Arm: armOhya, Repeat: 2, Verdict: "correct", WallSeconds: 6, CostUSD: 0.05, ToolCalls: 2},
	}
	rep := buildReport(recs, []Question{q}, benchOptions{repeats: 2})
	for _, want := range []string{"| 0.10* |", "| 0.10 |", "*Lower bound:", "raw: 1"} {
		if !strings.Contains(rep, want) {
			t.Fatalf("report missing %q:\n%s", want, rep)
		}
	}
	if got := costPerCorrect(selectArm(recs, armRaw)); got != "$0.100+" {
		t.Fatalf("unbilled raw costPerCorrect = %q, want $0.100+", got)
	}
	if got := costPerCorrect(selectArm(recs, armOhya)); got != "$0.050" {
		t.Fatalf("billed ohya costPerCorrect = %q, want $0.050", got)
	}
}

func TestMultiArmReportAndModelTaggedCompare(t *testing.T) {
	q1 := Question{Key: "q1", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1, ExpectedFiles: 1}
	dirA := t.TempDir()
	writeRunTree(t, dirA, []Question{q1}, []runRecord{
		{Question: "q1", Arm: armOhya, Repeat: 1, Verdict: "correct", Model: "claude-opus-4-6", WallSeconds: 6, InputTokens: 500, CostUSD: 0.09},
		{Question: "q1", Arm: armOhyaSlim, Repeat: 1, Verdict: "correct", Model: "claude-opus-4-6", WallSeconds: 5, InputTokens: 300, CostUSD: 0.06},
		{Question: "q1", Arm: armOhyaBash, Repeat: 1, Verdict: "correct", Model: "claude-opus-4-6", WallSeconds: 4, InputTokens: 200, CostUSD: 0.04},
	})
	if err := writeJSON(manifestPath(dirA), manifest{
		StartedAt:   "2026-12-04T00:00:00Z",
		OhyaVersion: "v0.8.6",
		Model:       "opus",
		Arms:        []string{armOhya, armOhyaSlim, armOhyaBash},
		HubSessions: 100,
	}); err != nil {
		t.Fatal(err)
	}
	dirB := t.TempDir()
	writeRunTree(t, dirB, []Question{q1}, []runRecord{
		{Question: "q1", Arm: armOhya, Repeat: 1, Verdict: "correct", Model: "claude-sonnet-4-6", WallSeconds: 8, InputTokens: 520, CostUSD: 0.03},
		{Question: "q1", Arm: armOhyaSlim, Repeat: 1, Verdict: "wrong-answer", Model: "claude-sonnet-4-6", WallSeconds: 7, InputTokens: 310, CostUSD: 0.02},
	})
	if err := writeJSON(manifestPath(dirB), manifest{
		StartedAt:   "2026-12-04T01:00:00Z",
		OhyaVersion: "v0.8.6",
		Model:       "claude-sonnet-4-6",
		Arms:        []string{armOhya, armOhyaSlim},
		HubSessions: 100,
	}); err != nil {
		t.Fatal(err)
	}

	recsA, _, err := loadRecords(dirA)
	if err != nil {
		t.Fatal(err)
	}
	rep := buildReport(recsA, []Question{q1}, benchOptions{
		repeats: 1,
		model:   "opus",
		arms:    []string{armOhya, armOhyaSlim, armOhyaBash},
	})
	for _, want := range []string{
		"1 questions x 3 arms x 1 repeats",
		"- arms: ohya, ohya-slim, ohya-bash",
		"- requested model: opus",
		"- models seen: claude-opus-4-6",
		"| tier | ohya | ohya-slim | ohya-bash |",
		"| needle | 1/1 | 1/1 | 1/1 |",
	} {
		if !strings.Contains(rep, want) {
			t.Fatalf("multi-arm report missing %q:\n%s", want, rep)
		}
	}

	cmp, err := compareRuns(dirA, dirB, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"arms ohya+ohya-slim+ohya-bash",
		"model claude-opus-4-6 (requested opus)",
		"model claude-sonnet-4-6",
		"| needle | ohya | 1/1 | 1/1 |",
		"| needle | ohya-slim | 1/1 | 0/1 |",
		"| needle | ohya-bash | 1/1 | - |",
		"| ohya-slim | $0.060 | - |",
		"| ohya-bash | $0.040 | - |",
		"arms only in A: ohya-bash",
	} {
		if !strings.Contains(cmp, want) {
			t.Fatalf("multi-arm compare missing %q:\n%s", want, cmp)
		}
	}
}

func TestLoadRecordsSkipsARunWithoutMeta(t *testing.T) {
	q := Question{Key: "q1", Tier: "needle", Prompt: "p", AnswerContains: []string{"a"}, EvidenceMarker: "m m m", ExpectedSessions: 1, ExpectedFiles: 1}
	dir := t.TempDir()
	writeRunTree(t, dir, []Question{q}, []runRecord{
		{Question: "q1", Arm: armRaw, Verdict: "correct", WallSeconds: 10},
		{Question: "q1", Arm: armOhya, Verdict: "correct", WallSeconds: 5},
	})
	if err := os.Remove(filepath.Join(dir, "runs", armOhya, "q1", "r1", "meta.json")); err != nil {
		t.Fatal(err)
	}

	records, skipped, err := loadRecords(dir)
	if err != nil {
		t.Fatalf("a run directory with a stream and no meta.json must not stop the load: %v", err)
	}
	if skipped != 1 || len(records) != 1 || records[0].Arm != armRaw {
		t.Fatalf("records = %+v, skipped = %d; want the raw run and one skipped directory", records, skipped)
	}

	report, err := compareRuns(dir, dir, nil)
	if err != nil {
		t.Fatalf("compare with an unfinished run: %v", err)
	}
	if !strings.Contains(report, "| needle | raw | 1/1 | 1/1 |") {
		t.Errorf("compare lost the finished run:\n%s", report)
	}
	if !strings.Contains(report, "no meta.json (stopped or still running): A 1, B 1") {
		t.Errorf("compare does not state the skipped run:\n%s", report)
	}
}

func TestBuiltinToolsAndAtuinArm(t *testing.T) {
	got, err := parseArms([]string{"ohya,atuin"})
	if err != nil || !slices.Equal(got, []string{armOhya, armAtuin}) {
		t.Fatalf("parseArms(ohya,atuin) = %v, %v", got, err)
	}
	wantTools := map[string]string{
		armOhya:     "",
		armOhyaSlim: "ReadMcpResourceTool,ListMcpResourcesTool",
		armOhyaBash: "Bash,Read",
		armAtuin:    "Bash",
		armRaw:      "Bash,Grep,Read,Glob,LS",
	}
	q := Question{Key: "q1", Tier: "needle", Prompt: "Find x", AnswerContains: []string{"ok"}, EvidenceMarker: "needle", ExpectedSessions: 1, ExpectedFiles: 1}
	opts := benchOptions{
		out:   t.TempDir(),
		hubDB: "/data/hub.db",
		state: "/data/state",
		roots: []string{"/r/claude", "/r/codex", "/r/pi"},
	}
	for arm, want := range wantTools {
		if got := builtinToolsFor(arm); got != want {
			t.Errorf("builtinToolsFor(%s) = %q, want %q", arm, got, want)
		}
		args, extraEnv := claudeArmArgs(opts, q, arm, "/bin/ohya", "/run/SKILL.md")
		idx := slices.Index(args, "--tools")
		if idx < 0 || idx+1 >= len(args) || args[idx+1] != want {
			t.Errorf("%s args missing --tools %q: %v", arm, want, args)
		}
		if arm == armAtuin {
			joinedEnv := strings.Join(extraEnv, "\n")
			for _, envKey := range []string{"ATUIN_DB_PATH=", "ATUIN_CONFIG_DIR=", "ATUIN_SESSION=" + atuinSessionID} {
				if !strings.Contains(joinedEnv, envKey) {
					t.Errorf("atuin extraEnv missing %q: %v", envKey, extraEnv)
				}
			}
		}
	}
	prompt := armPromptFor(q, armAtuin, armPromptConfig{roots: opts.roots})
	for _, want := range []string{"atuin search", "evidence: <path>", q.Prompt} {
		if !strings.Contains(prompt, want) {
			t.Errorf("atuin prompt missing %q", want)
		}
	}
	dir := t.TempDir()
	evidenceFile := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(evidenceFile, []byte("contains needle here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := gradeRun(context.Background(), nil, q, armAtuin, traceMetrics{Answer: "ok\nevidence: " + evidenceFile, ToolCalls: []string{"Bash"}}); v != "correct" {
		t.Fatalf("atuin valid run = %q, want correct", v)
	}
	if v := gradeRun(context.Background(), nil, q, armAtuin, traceMetrics{Answer: "ok\nevidence: " + evidenceFile, ToolCalls: []string{"Bash", "Read"}}); v != "invalid" {
		t.Fatalf("atuin run with Read = %q, want invalid", v)
	}
}

func TestPerRunMCPConfigAndUsageCapture(t *testing.T) {
	dir := t.TempDir()
	cfgPath, stateDir, err := writeRunMCPConfig(dir, armOhya, "/opt/bin/ohya", "/data/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), stateDir) || !strings.Contains(string(cfgBytes), "--slim-schema=false") {
		t.Fatalf("unexpected ohya per-run mcp config: %s", cfgBytes)
	}

	slimDir := t.TempDir()
	slimCfgPath, slimStateDir, err := writeRunMCPConfig(slimDir, armOhyaSlim, "/opt/bin/ohya", "/data/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	slimBytes, err := os.ReadFile(slimCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(slimBytes), slimStateDir) || !strings.Contains(string(slimBytes), "--slim-schema") || strings.Contains(string(slimBytes), "--slim-schema=false") {
		t.Fatalf("unexpected slim per-run mcp config: %s", slimBytes)
	}

	rawCfg, rawState, err := writeRunMCPConfig(t.TempDir(), armRaw, "/opt/bin/ohya", "/data/hub.db")
	if err != nil || rawCfg != "" || rawState != "" {
		t.Fatalf("non-mcp arm returned (%q, %q, %v), want empty", rawCfg, rawState, err)
	}

	instDir := filepath.Join(stateDir, "observe", "inst-1")
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec1 := observe.UsageRecord{
		SchemaVersion: observe.UsageFormatVersion,
		TimeMS:        1700000001000,
		TimeBucket:    observe.HourBucket(1700000001000),
		Tool:          observe.UsageToolSQL,
		Outcome:       observe.UsageOutcomeOK,
		PhaseMS:       observe.UsagePhases{AdmissionWaitMS: 0.1, ReaderWaitMS: 0.2, FirstRowMS: 12.3, IterationMS: 0.4, TotalMS: 13.0},
	}
	rec2 := observe.UsageRecord{
		SchemaVersion: observe.UsageFormatVersion,
		TimeMS:        1700000002000,
		TimeBucket:    observe.HourBucket(1700000002000),
		Tool:          observe.UsageToolSQL,
		Outcome:       observe.UsageOutcomeTimeout,
		PhaseMS:       observe.UsagePhases{AdmissionWaitMS: 0.2, ReaderWaitMS: 1.5, FirstRowMS: 5001.2, IterationMS: 0.0, TotalMS: 5003.1},
	}
	b1, _ := json.Marshal(rec1)
	b2, _ := json.Marshal(rec2)
	if err := os.WriteFile(filepath.Join(instDir, "usage.jsonl"), append(append(b2, '\n'), append(b1, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "usage.jsonl")
	count, deadlines, err := collectRunUsage(stateDir, dest)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("usage count = %d, want 2", count)
	}
	if len(deadlines) != 1 || deadlines[0].FirstRowMS != 5001.2 || deadlines[0].ReaderWaitMS != 1.5 {
		t.Fatalf("deadlines = %+v", deadlines)
	}
	reCount, reDeadlines, err := readUsageFile(dest)
	if err != nil || reCount != 2 || len(reDeadlines) != 1 {
		t.Fatalf("readUsageFile = (%d, %+v, %v)", reCount, reDeadlines, err)
	}

	q := Question{Key: "l2-interrupt-bug", Tier: "paraphrase", Prompt: "p"}
	rep := buildReport([]runRecord{{
		Question:       q.Key,
		Arm:            armOhya,
		Repeat:         1,
		Verdict:        "correct",
		WallSeconds:    20,
		UsageRecords:   count,
		DeadlinePhases: deadlines,
	}}, []Question{q}, benchOptions{repeats: 1, arms: []string{armOhya}})
	for _, want := range []string{"## Deadline phase timings", "| l2-interrupt-bug | ohya | r1 | 0.2 | 1.5 | 5001.2 | 0.0 | 5003.1 |"} {
		if !strings.Contains(rep, want) {
			t.Fatalf("report missing %q:\n%s", want, rep)
		}
	}
}

func TestGradeRunSupportsMultipleValidBookPaths(t *testing.T) {
	q := Question{
		Key:               "l3-book-location",
		Tier:              "needle",
		Prompt:            "Where is the systems thinking book stored?",
		AnswerContainsAny: []string{"rex/uploads", "/home/agent/systems/"},
		EvidenceMarker:    "cp this book here /home/agent/.local/state/rex/uploads/",
		EvidenceMarkerAny: []string{"Thinking in Systems"},
		ExpectedSessions:  1,
		ExpectedFiles:     1,
	}
	if err := validateQuestion(q); err != nil {
		t.Fatalf("validateQuestion failed: %v", err)
	}
	res := stubEvidenceResolver{
		local: "dev1",
		events: map[int64]struct{ text, session, device string }{
			100: {text: "cp this book here /home/agent/.local/state/rex/uploads/book.epub", session: "s1", device: "dev1"},
			200: {text: "ls /home/agent/systems -> Thinking in Systems.epub", session: "s2", device: "dev1"},
			300: {text: "unrelated event", session: "s3", device: "dev1"},
		},
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{
		Answer: "It is in /home/agent/.local/state/rex/uploads/book.epub.\nevidence: 100",
	}); got != "correct" {
		t.Fatalf("uploads path = %q, want correct", got)
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{
		Answer: "It is stored at /home/agent/systems/Thinking in Systems.epub.\nevidence: 200",
	}); got != "correct" {
		t.Fatalf("systems path = %q, want correct", got)
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{
		Answer: "It is in /tmp/nowhere.epub.\nevidence: 200",
	}); got != "wrong-answer" {
		t.Fatalf("wrong path = %q, want wrong-answer", got)
	}
	if got := gradeRun(context.Background(), res, q, armOhya, traceMetrics{
		Answer: "It is stored at /home/agent/systems/Thinking in Systems.epub.\nevidence: 300",
	}); got != "bad-evidence" {
		t.Fatalf("bad evidence = %q, want bad-evidence", got)
	}
}

func TestCompareSideReportsHubEventsWhenPresent(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(manifestPath(dir), manifest{
		StartedAt:   "2026-12-04T00:00:00Z",
		OhyaVersion: "v0.8.6",
		Arms:        []string{armOhya},
		HubSessions: 8397,
		HubEvents:   3590000,
	}); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	describeSide(&b, "A", dir, nil)
	if !strings.Contains(b.String(), "8397 hub sessions, 3590000 hub events") {
		t.Fatalf("describeSide = %q", b.String())
	}
}
