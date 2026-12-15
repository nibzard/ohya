package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/setup"
)

func mcpArgsWithoutADatabase(dir string) []string {
	return []string{"mcp", "--db", filepath.Join(dir, "absent.db"), "--state", dir}
}

func TestBridgeFixtureCommandStopsAtItsMissingDatabase(t *testing.T) {
	t.Setenv("OHYA_TEST_FIXTURE_CHILD", "1")
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], mcpArgsWithoutADatabase(dir)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	want := "hub database " + filepath.Join(dir, "absent.db") + " does not exist"
	if err == nil || !strings.Contains(stderr.String(), want) {
		t.Fatalf("the fixture command = %v; want an exit that names %q on stderr; stdout:\n%s\nstderr:\n%s", err, want, stdout.String(), stderr.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the fixture command left %d entries under %s; want none", len(entries), dir)
	}
}

func TestBridgeRejectsUnsafeCommandsAndRequests(t *testing.T) {
	t.Setenv("OHYA_TEST_FIXTURE_CHILD", "1")
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.json")
	oversized := fmt.Sprintf(`{"tool":"sql","arguments":{"query":"SELECT '%s'"}}`, strings.Repeat("x", 1<<20))
	if len(oversized) <= 1<<20 || !json.Valid([]byte(oversized)) {
		t.Fatalf("the oversized request holds %d bytes and is valid JSON = %t; want above 1 MiB and valid", len(oversized), json.Valid([]byte(oversized)))
	}
	for _, test := range []struct {
		name    string
		args    []string
		request string
		wantErr string
	}{
		{"another command", []string{"version"}, `{"tool":"sql","arguments":{}}`, "bridge must invoke this executable's MCP command"},
		{"valid request above the bound", mcpArgsWithoutADatabase(dir), oversized, "bridge request exceeds 1 MiB"},
		{"unknown tool", mcpArgsWithoutADatabase(dir), `{"tool":"execute","arguments":{}}`, "only sql and annotate are available"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(setup.Command{Command: os.Args[0], Args: test.args})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = runBridgeCommand([]string{"--connection", path}, strings.NewReader(test.request), &out)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("bridge error = %v; want one that names %q", err, test.wantErr)
			}
			if out.Len() > 0 {
				t.Fatalf("a refused request printed %q on stdout; want nothing", out.String())
			}
		})
	}
}
