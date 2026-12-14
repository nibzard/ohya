package events

import (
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
