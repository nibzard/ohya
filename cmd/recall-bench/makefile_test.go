package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repositoryRoot = "../.."

func makefileRecipe(t *testing.T, target string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repositoryRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if line != target+":" && !strings.HasPrefix(line, target+": ") {
			continue
		}
		var recipe []string
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, "\t") {
				break
			}
			recipe = append(recipe, strings.TrimPrefix(next, "\t"))
		}
		return strings.ReplaceAll(strings.Join(recipe, "\n"), "\\\n", " ")
	}
	t.Fatalf("the Makefile has no target %s", target)
	return ""
}

func TestRecallBenchTargetRunsOnlyAfterPlantSucceeds(t *testing.T) {
	recipe := makefileRecipe(t, "recall-bench")
	plant := strings.Index(recipe, "recall-bench plant")
	run := strings.Index(recipe, "recall-bench run")
	if plant < 0 || run <= plant {
		t.Fatalf("the recipe of recall-bench must plant and then run:\n%s", recipe)
	}
	join := recipe[plant+len("recall-bench plant") : run]
	if !strings.Contains(join, "&&") || strings.Contains(join, ";") {
		t.Fatalf("run must start only when plant succeeds; join the two commands with &&:\n%s", recipe)
	}
}
