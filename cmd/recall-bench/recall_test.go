package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestWriteMCPConfigsUsesAbsolutePathsForChildDir(t *testing.T) {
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
	opts := benchOptions{out: absOut, hubDB: filepath.Join(absOut, "hub.db"), state: filepath.Join(absOut, "state")}
	if err := writeMCPConfigs(opts, "/bin/ohya"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mcp-empty.json", "mcp-ohya.json", "mcp-ohya-slim.json"} {
		if _, err := os.Stat(filepath.Join(absOut, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
	fullCfg, err := os.ReadFile(filepath.Join(absOut, "mcp-ohya.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fullCfg), "--slim-schema") {
		t.Fatalf("mcp-ohya.json must not pass --slim-schema: %s", fullCfg)
	}
	slimCfg, err := os.ReadFile(filepath.Join(absOut, "mcp-ohya-slim.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(slimCfg), "--slim-schema") {
		t.Fatalf("mcp-ohya-slim.json must pass --slim-schema: %s", slimCfg)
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

	recsA, err := loadRecords(dirA)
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
