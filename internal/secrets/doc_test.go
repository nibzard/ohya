package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func patternRow(doc, id string) string {
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "| `"+id+"` |") {
			return line
		}
	}
	return ""
}

func TestPatternTableADRNamesEachAnchor(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "adr", "0015-egress-secret-redaction.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range table {
		if p.ID == "env-assignment" || len(p.anchors) == 0 {
			continue
		}
		row := patternRow(string(raw), p.ID)
		if row == "" {
			t.Fatalf("ADR 0015 has no row for the pattern %q", p.ID)
		}
		for _, a := range p.anchors {
			if !strings.Contains(row, a) {
				t.Errorf("the row of %q in ADR 0015 misses %q", p.ID, a)
			}
		}
	}
}
