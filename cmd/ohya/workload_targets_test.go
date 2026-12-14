package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkloadTargetsStayOutOfCheck(t *testing.T) {
	read := func(rel ...string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, rel...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	makefile := read("Makefile")
	for _, target := range []struct{ name, test, source string }{
		{"freshness-load", "TestFreshnessSmoke", "freshness_test.go"},
		{"workload-import", "TestWorkloadImport", "workload_import_test.go"},
	} {
		_, rest, ok := strings.Cut(makefile, "\n"+target.name+":")
		if !ok {
			t.Errorf("the Makefile has no target %s", target.name)
			continue
		}
		recipe, _, _ := strings.Cut(rest, "\n\n")
		if !strings.Contains(recipe, "-run '^"+target.test+"$$'") {
			t.Errorf("the target %s does not run %s", target.name, target.test)
		}
		source, err := os.ReadFile(target.source)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "func "+target.test+"(") {
			t.Errorf("%s declares no %s, so the target %s would run no test", target.source, target.test, target.name)
		}
		for _, doc := range []string{"CONTRIBUTING.md", "docs/performance.md"} {
			if !strings.Contains(read(doc), "make "+target.name) {
				t.Errorf("%s does not name make %s", doc, target.name)
			}
		}
	}
	_, check, ok := strings.Cut(makefile, "\ncheck:")
	if !ok {
		t.Fatal("the Makefile has no target check")
	}
	recipe, _, _ := strings.Cut(check, "\n\n")
	for _, knob := range []string{"OHYA_FRESH_", "OHYA_WORKLOAD_IMPORT"} {
		if strings.Contains(recipe, knob) {
			t.Errorf("the check target sets %s; the loaded workloads stay out of make check", knob)
		}
	}
}
