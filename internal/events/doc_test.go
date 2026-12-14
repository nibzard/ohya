package events

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func outputVersionHistory(doc string) string {
	_, rest, ok := strings.Cut(doc, "Output version history:")
	if !ok {
		return ""
	}
	_, rows, ok := strings.Cut(rest, "\n\n")
	if !ok {
		return ""
	}
	rows, _, _ = strings.Cut(rows, "\n\n")
	return rows
}

func TestOutputVersionHistoryNamesEachDeriver(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "DB.md"))
	if err != nil {
		t.Fatal(err)
	}
	history := outputVersionHistory(string(raw))
	if history == "" {
		t.Fatal("DB.md lost its output version history")
	}
	packageOf := map[string]string{"claude-code": "claudecode"}
	for _, p := range Derivers() {
		name, ok := packageOf[p.Agent]
		if !ok {
			name = p.Agent
		}
		row := "| `" + name + "` | " + strconv.Itoa(p.OutputVersion) + " |"
		if !strings.Contains(history, row) {
			t.Errorf("the output version history of DB.md has no row %q", row)
		}
	}
}

func TestIngestStageDocsNameTheRatedTarget(t *testing.T) {
	read := func(rel ...string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, rel...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	makefile := read("Makefile")
	if !strings.Contains(makefile, "\ningest-stages:") || !strings.Contains(makefile, "'^TestIngestStageAttribution$$'") {
		t.Fatalf("the Makefile has no target ingest-stages that runs TestIngestStageAttribution")
	}
	for _, doc := range []struct{ name, text string }{
		{"CONTRIBUTING.md", read("CONTRIBUTING.md")},
		{"docs/performance.md", read("docs", "performance.md")},
	} {
		for _, want := range []string{"make ingest-stages", fmt.Sprintf(" %d MiB", defaultStageMiB), fmt.Sprintf(" %d MiB", ratedStageMiB)} {
			if !strings.Contains(doc.text, want) {
				t.Errorf("%s does not name %q", doc.name, want)
			}
		}
	}
}
