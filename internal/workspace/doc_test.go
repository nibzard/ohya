package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func grouped(n int) string {
	digits := strconv.Itoa(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func resolveRules(doc string) string {
	_, rest, ok := strings.Cut(doc, "### How a device resolves a path")
	if !ok {
		return ""
	}
	rules, _, ok := strings.Cut(rest, "\n## ")
	if !ok {
		return ""
	}
	return rules
}

func TestResolveADRStatesWaitBoundAndBlockedRead(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "adr", "0009-workspace-repository-observations.md"))
	if err != nil {
		t.Fatal(err)
	}
	rules := resolveRules(string(raw))
	if rules == "" {
		t.Fatal("ADR 0009 lost its section on how a device resolves a path")
	}
	for _, want := range []string{
		fmt.Sprintf("%d seconds", int(ResolveWait/time.Second)),
		grouped(MaxPathBytes) + " bytes",
		"second read",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("the resolve section of ADR 0009 does not state %q", want)
		}
	}
}
