package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

func TestCIJobOutlivesTheGoTestLimit(t *testing.T) {
	workflow, err := os.ReadFile(filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	if os.IsNotExist(err) {
		t.Skip("the repository has no CI workflow")
	}
	if err != nil {
		t.Fatal(err)
	}
	job := regexp.MustCompile(`(?m)^\s*timeout-minutes:\s*(\d+)`).FindSubmatch(workflow)
	if job == nil {
		t.Fatal("ci.yml states no timeout-minutes")
	}
	jobMinutes, err := strconv.Atoi(string(job[1]))
	if err != nil {
		t.Fatal(err)
	}
	timeout := regexp.MustCompile(`-timeout (\d+)m`).FindStringSubmatch(makefileRecipe(t, "check"))
	if timeout == nil {
		t.Fatal("the check target of the Makefile states no -timeout for go test")
	}
	testMinutes, err := strconv.Atoi(string(timeout[1]))
	if err != nil {
		t.Fatal(err)
	}
	const roomForTheDump = 10
	if jobMinutes < testMinutes+roomForTheDump {
		t.Fatalf("the CI job stops after %d minutes; a hung package of make check ends at %d minutes and then prints its goroutine dump, so the job needs at least %d minutes",
			jobMinutes, testMinutes, testMinutes+roomForTheDump)
	}
}
