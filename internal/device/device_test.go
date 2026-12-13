package device

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestValidID(t *testing.T) {
	const valid = "0123456789abcdef0123456789abcdef"
	cases := map[string]bool{
		valid:                              true,
		"00000000000000000000000000000000": true,
		"ffffffffffffffffffffffffffffffff": true,
		"":                                 false,
		"0123456789abcdef0123456789abcde":  false,
		valid + "0":                        false,
		"0123456789ABCDEF0123456789ABCDEF": false,
		"0123456789abcdef0123456789abcdeg": false,
		" " + valid:                        false,
		"0123456789abcdef0123456789abcde ": false,
		valid + ":":                        false,
		":" + valid:                        false,
		valid + ":ohya-synthetic":          false,
		"laptop":                           false,
		"0123456789abcdef0123456789abcdé":  false,
	}
	for id, want := range cases {
		if got := ValidID(id); got != want {
			t.Errorf("ValidID(%q) = %v; want %v", id, got, want)
		}
	}
}

func TestLoadOrCreateMakesStableID(t *testing.T) {
	dir := t.TempDir()

	id, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if len(id) != 32 || strings.ToLower(id) != id {
		t.Fatalf("ID = %q, want 32 lowercase hex characters", id)
	}

	before, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("read identity file: %v", err)
	}
	again, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("second LoadOrCreate: %v", err)
	}
	if again != id {
		t.Fatalf("ID changed: %q then %q", id, again)
	}
	after, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("reread identity file: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("identity file changed across loads:\n%s\n%s", before, after)
	}
	if !strings.Contains(string(after), `"device_id": "`+id+`"`) {
		t.Fatalf("identity file does not record the ID:\n%s", after)
	}
}

func TestLoadOrCreateConcurrentStartersKeepOneIdentity(t *testing.T) {
	const trials, starters = 40, 8
	for trial := range trials {
		dir := t.TempDir()
		ids := make([]string, starters)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for g := range starters {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				<-start
				id, err := LoadOrCreate(dir)
				if err != nil {
					t.Errorf("trial %d, starter %d: %v", trial, g, err)
					return
				}
				ids[g] = id
			}(g)
		}
		close(start)
		wg.Wait()
		stored, err := Load(dir)
		if err != nil {
			t.Fatalf("trial %d: Load: %v", trial, err)
		}
		for g, id := range ids {
			if id != stored {
				t.Fatalf("trial %d: starter %d keeps identity %s, but %s holds %s", trial, g, id, FileName, stored)
			}
		}
	}
}

func TestLoadOrCreateMakesDistinctIDs(t *testing.T) {
	a, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	b, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if a == b {
		t.Fatalf("two devices share ID %q", a)
	}
}

func TestLoadOrCreateCreatesNestedStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ohya", "state")
	if _, err := LoadOrCreate(dir); err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dir, FileName)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("identity file missing under %s: %v", dir, err)
	}
}

func TestLoadOrCreateRejectsUnusableIdentityFile(t *testing.T) {
	cases := map[string]string{
		"corrupt JSON":    "{not json",
		"wrong version":   `{"version":2,"device_id":"0123456789abcdef0123456789abcdef"}`,
		"missing ID":      `{"version":1}`,
		"malformed ID":    `{"version":1,"device_id":"not-hex"}`,
		"truncated ID":    `{"version":1,"device_id":"0123"}`,
		"non-object JSON": `["version"]`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("write identity file: %v", err)
			}
			id, err := LoadOrCreate(dir)
			if !errors.Is(err, ErrUnusable) {
				t.Fatalf("error = %v, want ErrUnusable", err)
			}
			if id != "" {
				t.Fatalf("ID = %q, want none", id)
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil || string(got) != content {
				t.Fatalf("identity file was modified: %v", readErr)
			}
		})
	}
}
