package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSetupRewritesKeepTheModeOfAUserFile(t *testing.T) {
	command := Command{Command: "/bin/ohya", Args: []string{"mcp"}}
	value, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	seedText := func(text string) func(*testing.T, string, string, os.FileMode) {
		return func(t *testing.T, _, path string, mode os.FileMode) {
			if err := os.WriteFile(path, []byte(text), mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		seed    func(*testing.T, string, string, os.FileMode)
		rewrite func(*testing.T, string, string)
	}{
		{name: "JSON entry", seed: seedText("{}"), rewrite: func(t *testing.T, dir, path string) {
			e := JSONEntry{Path: path, Parent: "mcpServers", Name: "ohya", Value: value}
			if changed, err := ApplyJSONEntry(e, filepath.Join(dir, "client.json")); err != nil || !changed {
				t.Fatalf("apply = %v, %v", changed, err)
			}
		}},
		{name: "TOML entry", seed: seedText("model = 'custom'\n"), rewrite: func(t *testing.T, dir, path string) {
			if changed, err := ApplyTOMLEntry(path, filepath.Join(dir, "codex.json"), command); err != nil || !changed {
				t.Fatalf("apply = %v, %v", changed, err)
			}
		}},
		{name: "shell profile", seed: seedText("export KEEP=yes\n"), rewrite: func(t *testing.T, dir, path string) {
			plans, err := ProfilePlan(dir, "zsh", "/bin/ohya")
			if err != nil {
				t.Fatal(err)
			}
			plans[0].Path = path
			if changed, err := ApplyProfile(dir, plans[0]); err != nil || !changed {
				t.Fatalf("apply = %v, %v", changed, err)
			}
			results, err := RemoveProfiles(dir)
			if err != nil || len(results) != 1 || results[0].Status != "removed" {
				t.Fatalf("remove = %+v %v", results, err)
			}
		}},
		{name: "owned file", seed: func(t *testing.T, dir, path string, mode os.FileMode) {
			if _, err := ApplyFile(path, filepath.Join(dir, "receipt.json"), []byte("first\n")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}, rewrite: func(t *testing.T, dir, path string) {
			if changed, err := ApplyFile(path, filepath.Join(dir, "receipt.json"), []byte("second\n")); err != nil || !changed {
				t.Fatalf("rewrite = %v, %v", changed, err)
			}
		}},
	} {
		for _, mode := range []os.FileMode{0o644, 0o664} {
			t.Run(fmt.Sprintf("%s %o", tc.name, mode), func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "file")
				tc.seed(t, dir, path, mode)
				tc.rewrite(t, dir, path)
				after, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := after.Mode().Perm(); got != mode {
					t.Fatalf("mode = %o after the rewrite, want %o", got, mode)
				}
			})
		}
	}
}

func TestSetupCreatesAUserFileOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if _, err := ApplyFile(path, filepath.Join(dir, "receipt.json"), []byte("content\n")); err != nil {
		t.Fatal(err)
	}
	if changed, err := ApplyJSONEntry(JSONEntry{Path: filepath.Join(dir, "client.json"), Parent: "mcpServers", Name: "ohya", Value: json.RawMessage(`{"command":"/bin/ohya"}`)}, filepath.Join(dir, "client-receipt.json")); err != nil || !changed {
		t.Fatalf("apply = %v, %v", changed, err)
	}
	for _, created := range []string{path, filepath.Join(dir, "client.json"), filepath.Join(dir, "receipt.json"), filepath.Join(dir, "client-receipt.json")} {
		info, err := os.Stat(created)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s has mode %o, want 600", created, got)
		}
	}
}
