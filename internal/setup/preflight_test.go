package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudePolicyMatchingAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	managed := filepath.Join(dir, "managed")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "settings.json")
	command := Command{Command: "/bin/ohya", Args: []string{"mcp"}}
	cases := []struct {
		text    string
		allowed bool
	}{
		{`{}`, true}, {`{"allowedMcpServers":[]}`, false},
		{`{"allowedMcpServers":[{"serverName":"ohya"}]}`, true},
		{`{"allowedMcpServers":[{"serverName":"ohya"},{"serverCommand":["other"]}]}`, false},
		{`{"allowedMcpServers":[{"serverCommand":["/bin/ohya","mcp"]}]}`, true},
		{`{"deniedMcpServers":[{"serverName":"ohya"}]}`, false},
		{`{"deniedMcpServers":[{"serverCommand":["/bin/ohya","mcp"]}]}`, false},
	}
	for _, c := range cases {
		if err := os.WriteFile(policy, []byte(c.text), 0600); err != nil {
			t.Fatal(err)
		}
		if allowed := CheckClaudePolicy([]string{policy}, managed, command) == nil; allowed != c.allowed {
			t.Fatalf("policy %s allowed=%v", c.text, allowed)
		}
	}
	if err := os.WriteFile(filepath.Join(managed, "managed-mcp.json"), []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckClaudePolicy(nil, managed, command); err == nil {
		t.Fatal("ignored exclusive managed configuration")
	}
}

func TestProjectOverridesAreReadOnly(t *testing.T) {
	o := engineOptions(t)
	root := t.TempDir()
	cwd := filepath.Join(root, "nested")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".mcp.json")
	before := []byte(`{"mcpServers":{"ohya":{"command":"project-server"}}}`)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	c := Client{Name: "claude", Config: filepath.Join(o.Clients.Home, ".claude.json")}
	if err := PreflightClient(o.Clients, c, cwd); err == nil {
		t.Fatal("ignored project entry")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("modified project config")
	}
}

func TestPolicyBlockPreventsSetupPreparation(t *testing.T) {
	o := engineOptions(t)
	o.WorkingDirectory = t.TempDir()
	if err := os.WriteFile(filepath.Join(o.WorkingDirectory, ".mcp.json"), []byte(`{"mcpServers":{"ohya":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	o.Prepare = func(context.Context) error { t.Fatal("prepared setup despite blocked client"); return nil }
	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("policy block %+v %v", report, err)
	}
	if _, err := os.Stat(o.Clients.State); !os.IsNotExist(err) {
		t.Fatal("created state despite blocked client")
	}
}

func TestDryRunReportsBlockReason(t *testing.T) {
	o := engineOptions(t)
	o.DryRun = true
	o.WorkingDirectory = t.TempDir()
	if err := os.WriteFile(filepath.Join(o.WorkingDirectory, ".mcp.json"), []byte(`{"mcpServers":{"ohya":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range report.Results {
		if r.Status == "blocked" {
			if !strings.Contains(r.Detail, "defines ohya for this project") {
				t.Fatalf("dry run hid the block reason: %+v", r)
			}
			return
		}
	}
	t.Fatalf("dry run reported no blocked client: %+v", report.Results)
}

func TestDryRunReportsAMissingRequestedAgent(t *testing.T) {
	o := engineOptions(t)
	o.DryRun = true
	o.Clients.LookPath = func(string) (string, error) { return "", errors.New("executable not found in PATH") }
	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("dry run = %+v %v", report, err)
	}
	var failed []Result
	for _, r := range report.Results {
		if r.Status == "failed" {
			failed = append(failed, r)
		}
	}
	if len(failed) != 1 || failed[0].Component != "claude" || failed[0].Detail != "requested agent is not installed" {
		t.Fatalf("dry run hid why the requested agent failed: %+v", report.Results)
	}
}

func TestClaudePolicyFollowsSymlinkedSettings(t *testing.T) {
	dir := t.TempDir()
	managed := filepath.Join(dir, "managed")
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dotfiles, 0700); err != nil {
		t.Fatal(err)
	}
	command := Command{Command: "/bin/ohya", Args: []string{"mcp"}}
	target := filepath.Join(dotfiles, "settings.json")
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		text    string
		allowed bool
	}{
		{`{}`, true},
		{`{"deniedMcpServers":[{"serverName":"ohya"}]}`, false},
	}
	for _, c := range cases {
		if err := os.WriteFile(target, []byte(c.text), 0600); err != nil {
			t.Fatal(err)
		}
		if allowed := CheckClaudePolicy([]string{link}, managed, command) == nil; allowed != c.allowed {
			t.Fatalf("symlinked policy %s allowed=%v", c.text, allowed)
		}
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckClaudePolicy([]string{link}, managed, command); err == nil {
		t.Fatal("accepted a policy path that resolves to a directory")
	}
}

func TestProjectOverrideCheckFollowsSymlinks(t *testing.T) {
	o := engineOptions(t)
	cwd := t.TempDir()
	target := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(target, []byte(`{"mcpServers":{"ohya":{"command":"project-server"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(cwd, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	c := Client{Name: "claude", Config: filepath.Join(o.Clients.Home, ".claude.json")}
	err := PreflightClient(o.Clients, c, cwd)
	if err == nil || !strings.Contains(err.Error(), "defines ohya for this project") {
		t.Fatalf("symlinked project override not inspected: %v", err)
	}
}

func TestPreflightAllowsEmptyProjectJSONConfig(t *testing.T) {
	o := engineOptions(t)
	cwd := t.TempDir()
	agentsDir := filepath.Join(cwd, ".agents")
	if err := os.MkdirAll(agentsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "mcp_config.json"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	c := Client{Name: "agy", Config: filepath.Join(o.Clients.Home, ".gemini", "config", "mcp_config.json")}
	if err := PreflightClient(o.Clients, c, cwd); err != nil {
		t.Fatalf("empty project mcp_config.json failed preflight: %v", err)
	}
}
