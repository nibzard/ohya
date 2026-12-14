package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/setup"
)

func TestBridgeRejectsUnsafeCommandsAndRequests(t *testing.T) {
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
		{"valid request above the bound", []string{"mcp"}, oversized, "bridge request exceeds 1 MiB"},
		{"unknown tool", []string{"mcp"}, `{"tool":"execute","arguments":{}}`, "only sql and annotate are available"},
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
