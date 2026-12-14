package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/storeanalysis"
)

func TestStoreAnalyzeCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "analyze", "--help"); code != 0 || !strings.Contains(out, "--ranges") {
		t.Fatal(code, out)
	}
	if code, out, _ := runCLI("store", "--help"); code != 0 || !strings.Contains(out, "--ranges 10 --repo .") {
		t.Fatal(code, out)
	}
	if code, _, _ := runCLI("store", "analyze"); code != 2 {
		t.Fatal(code)
	}
	if code, _, _ := runCLI("store", "analyze", "--deep", "--ranges", "401"); code != 2 {
		t.Fatal(code)
	}
	db := filepath.Join(t.TempDir(), "missing.db")
	if code, _, _ := runCLI("store", "analyze", "--deep", "--db", db); code != 1 {
		t.Fatal(code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestStoreBenchmarkCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "benchmark", "--help"); code != 0 || !strings.Contains(out, "--ranges") {
		t.Fatal(code, out)
	}
	for _, args := range [][]string{{"--ranges", "0"}, {"--ranges", "41"}, {"--rounds", "0"}, {"--rounds", "11"}, {"--until", "now"}, {"--repo", "."}, {"extra"}} {
		if code, _, _ := runCLI(append([]string{"store", "benchmark"}, args...)...); code != 2 {
			t.Fatal(code, args)
		}
	}
	db := filepath.Join(t.TempDir(), "missing.db")
	if code, _, _ := runCLI("store", "benchmark", "--db", db); code != 1 {
		t.Fatal(code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestStoreBenchmarkDiskCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "benchmark", "--help"); code != 0 || !strings.Contains(out, "--disk") {
		t.Fatal(code, out)
	}
	if code, _, _ := runCLI("store", "analyze", "--disk", t.TempDir()); code != 2 {
		t.Fatal(code)
	}
	if code, _, _ := runCLI("store", "benchmark", "--disk"); code != 2 {
		t.Fatal(code)
	}
}

func TestBenchmarkWeights(t *testing.T) {
	calls := []usageCall{
		{Agent: "codex", Tool: "sql", SessionID: "one", QueryText: "SELECT metadata FROM events"},
		{Agent: "codex", Tool: "sql", SessionID: "one", QueryText: "SELECT RAW_JSON FROM events"},
		{Agent: "codex", Tool: "sql", SessionID: "two", QueryText: "SELECT metadata FROM events"},
		{Agent: "claude-code", Tool: "sql", SessionID: "three", QueryText: "select json_extract(raw_json,'private') from events"},
		{Agent: "claude-code", Tool: "sql", SessionID: "three", QueryText: "select 1"},
		{Agent: "claude-code", Tool: "annotate", SessionID: "three"},
	}
	mixes := usageMixes(calls)
	all := mixes["all"]
	if all.SQLCalls != 5 || all.MatchedCalls != 4 || all.MatchedSessions != 3 || all.Sessions["metadata"] != 1.5 || all.Calls["analytics"] != 1 || mixes["codex"].MatchedSessions != 2 {
		t.Fatal(all)
	}
	b, err := json.Marshal(mixes)
	if err != nil || strings.Contains(string(b), "private") || strings.Contains(string(b), "three") {
		t.Fatal("usage details leaked")
	}
	for q, name := range map[string]string{
		"SELECT text FROM events": "conversation",
		"select * from sessions":  "sessions",
		"select session_id, max(time_ms) from events group by session_id": "events-by-session",
		"select time_ms from events":                                      "timeline",
		"select * from events_fts":                                        "search-cli",
		"select * from annotations":                                       "marker",
	} {
		if queryWorkload(q) != name {
			t.Fatal(name)
		}
	}
}

func TestPooledBenchmark(t *testing.T) {
	var layouts []storeanalysis.LayoutResult
	for _, delay := range []int64{10, 20} {
		layouts = append(layouts, storeanalysis.LayoutResult{Name: "current", Queries: []storeanalysis.QueryResult{
			{Name: "metadata", Cache: "empty", SamplesUS: []int64{delay, delay}},
			{Name: "analytics", Cache: "empty", SamplesUS: []int64{1000, 1000}},
		}})
	}
	mixes := map[string]*benchmarkMix{"all": {MatchedCalls: 100, Calls: map[string]int{"metadata": 96, "analytics": 4}, Sessions: map[string]float64{"metadata": 1, "analytics": 1}}}
	got := poolTimings(layouts, mixes)["current/memory/empty"]
	if got["metadata"].MedianUS != 15 || got["all/calls"].P95US != 20 || got["all/sessions"].P95US != 1000 {
		t.Fatal(got)
	}
}
