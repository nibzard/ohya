package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var agentHomeOverrides = []string{
	"CLAUDE_CONFIG_DIR",
	"CODEX_HOME",
	"PI_CODING_AGENT_DIR",
	"PI_CODING_AGENT_SESSION_DIR",
	"AGY_CONFIG_DIR",
	"AGY_DATA_DIR",
	"XDG_CONFIG_HOME",
	"XDG_DATA_HOME",
	"XDG_STATE_HOME",
	"XDG_CACHE_HOME",
}

var scratchHome string

func runInScratchHome(m *testing.M) int {
	home, err := os.MkdirTemp("", "ohya-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "ohya test: scratch home:", err)
		return 1
	}
	defer os.RemoveAll(home)
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, "ohya test: set HOME:", err)
		return 1
	}
	for _, name := range agentHomeOverrides {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, "ohya test: unset", name+":", err)
			return 1
		}
	}
	scratchHome = home
	return m.Run()
}

func TestSuiteUnsetsAgentHomeOverrides(t *testing.T) {
	for _, name := range agentHomeOverrides {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s = %q, want unset in the test binary", name, value)
		}
	}
}

func TestDefaultRootsResolveInScratchHome(t *testing.T) {
	want := `(default "` + filepath.Join(scratchHome, ".claude", "projects") + `")`
	code, out, errOut := runCLI("ingest", "--help")
	if code != 0 || !containsIgnoringSpace(out, want) {
		t.Fatalf("in-process ingest --help: code %d, want %s in:\n%s%s", code, want, out, errOut)
	}
	help, err := exec.Command(os.Args[0], "child-run", "ingest", "--help").CombinedOutput()
	if err != nil || !containsIgnoringSpace(string(help), want) {
		t.Fatalf("child ingest --help: %v, want %s in:\n%s", err, want, help)
	}
}

func TestChildIngestWithDefaultRootsReadsNothing(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	out, err := exec.Command(os.Args[0], "child-run", "ingest", "--once", "--json", "--allow-empty", "--db", db).Output()
	if err != nil {
		t.Fatalf("ingest --once with default roots: %v\n%s", err, out)
	}
	var report struct {
		Data struct {
			Events  int `json:"events"`
			Sources int `json:"sources"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if report.Data.Events != 0 || report.Data.Sources != 0 {
		t.Fatalf("ingest with default roots read %d events from %d sources, want none from the empty scratch home", report.Data.Events, report.Data.Sources)
	}
}

func containsIgnoringSpace(s, sub string) bool {
	return strings.Contains(strings.Join(strings.Fields(s), ""), strings.Join(strings.Fields(sub), ""))
}

func TestAgentHomeOverridesCoverEveryDirectoryVariable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			name, err := strconv.Unquote(lit.Value)
			if err == nil && (strings.HasSuffix(name, "_DIR") || strings.HasSuffix(name, "_HOME")) && !slices.Contains(agentHomeOverrides, name) {
				t.Errorf("%s reads %s; add it to agentHomeOverrides so the suite never reads the host directory", path, name)
			}
			return true
		})
	}
}
