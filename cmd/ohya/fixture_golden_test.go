package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	driveOut     = flag.String("drive-out", "", "write each TestFixtureGolden report under this absolute directory")
	updateGolden = flag.Bool("update-golden", false, "rewrite testdata/golden from TestFixtureGolden")
)

var fixtureLayouts = map[string]func(name string) string{
	"claude-code": func(name string) string {
		return filepath.Join(".claude", "projects", "fixture-project", name+".jsonl")
	},
	"codex": func(name string) string {
		return filepath.Join(".codex", "sessions", "2026", "11", "13", "rollout-2026-11-13T10-00-00-"+name+".jsonl")
	},
	"pi": func(name string) string {
		return filepath.Join(".pi", "agent", "sessions", "fixture-project", name+".jsonl")
	},
	"antigravity": func(string) string {
		return filepath.Join(".gemini", "antigravity-cli", "brain", "00000000-0000-4000-8000-0000000000d1", ".system_generated", "logs", "transcript_full.jsonl")
	},
}

const goldenSessionsQuery = `SELECT agent, native_id, repo, cwd, branch, model, first_prompt, started_at_ms, last_event_at_ms, event_count, json_remove(metadata, '$.firstPromptRef.sourceId') AS metadata FROM sessions ORDER BY agent, native_id`

const goldenEventsQuery = `SELECT s.agent, e.source_offset, e.time_ms, e.kind, e.role, e.tool_name, e.ordinal, e.duplicate_of IS NOT NULL AS duplicate, e.parser_version, e.metadata, substr(replace(replace(e.text, char(13), ' '), char(10), ' '), 1, 80) AS text FROM events e JOIN sessions s ON s.id = e.session_id ORDER BY s.agent, e.source_offset`

var sourceIDPattern = regexp.MustCompile(`\b[0-9a-f]{32}\b`)

func TestFixtureGolden(t *testing.T) {
	agents := make([]string, 0, len(fixtureLayouts))
	for agent := range fixtureLayouts {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	for _, agent := range agents {
		fixtures, err := filepath.Glob(filepath.Join("..", "..", "testdata", agent, "*.jsonl"))
		if err != nil || len(fixtures) == 0 {
			t.Fatalf("fixtures of %s: %v, %d files", agent, err, len(fixtures))
		}
		for _, fixture := range fixtures {
			name := strings.TrimSuffix(filepath.Base(fixture), ".jsonl")
			t.Run(agent+"/"+name, func(t *testing.T) {
				report := driveFixture(t, fixture, fixtureLayouts[agent](name))
				if *driveOut != "" {
					writeReport(t, filepath.Join(*driveOut, agent, name+".txt"), report)
				}
				golden := filepath.Join("..", "..", "testdata", "golden", agent, name+".txt")
				if *updateGolden {
					writeReport(t, golden, report)
					return
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("%v; run make golden and review the new file", err)
				}
				if line, ok := firstDifference(string(want), report); ok {
					t.Errorf("report differs from %s at line %d; run make golden and review git diff testdata/golden\ngot:\n%s", golden, line, report)
				}
			})
		}
	}
}

func driveFixture(t *testing.T, fixture, layout string) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	placed := filepath.Join(home, layout)
	if err := os.MkdirAll(filepath.Dir(placed), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(placed, data, 0o644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(state, "hub.db")
	var report strings.Builder
	fmt.Fprintf(&report, "fixture: testdata/%s/%s\nplaced: $HOME/%s\n", filepath.Base(filepath.Dir(fixture)), filepath.Base(fixture), filepath.ToSlash(layout))
	for _, args := range [][]string{
		{"ingest", "--once", "--json", "--allow-empty", "--db", db},
		{"sql", "--db", db, goldenSessionsQuery},
		{"sql", "--db", db, goldenEventsQuery},
	} {
		report.WriteString(runFixtureCommand(t, home, args))
	}
	scrubbed := strings.NewReplacer(home, "$HOME", state, "$STATE").Replace(sourceIDPattern.ReplaceAllString(report.String(), "<source-id>"))
	lines := strings.Split(scrubbed, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(lines, "\n")
}

func runFixtureCommand(t *testing.T, home string, args []string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"child-run"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("ohya %s: %v", args[0], err)
		}
		code = exit.ExitCode()
	}
	return fmt.Sprintf("\n$ ohya %s\nexit %d\n--- stdout\n%s--- stderr\n%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
}

func writeReport(t *testing.T, path, report string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
}

func firstDifference(want, got string) (int, bool) {
	if want == got {
		return 0, false
	}
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range min(len(wantLines), len(gotLines)) {
		if wantLines[i] != gotLines[i] {
			return i + 1, true
		}
	}
	return min(len(wantLines), len(gotLines)) + 1, true
}
