package setup

import (
	"path/filepath"
	"testing"
)

func TestPreferencesRejectSecretsAndUnsafePaths(t *testing.T) {
	for _, p := range []Preferences{
		{Flags: map[string]string{"join-code": "secret"}},
		{Homes: map[string]string{"OPENAI_API_KEY": "secret"}},
		{Flags: map[string]string{"codex-root": "relative"}},
		{Flags: map[string]string{"codex-archived-root": "relative"}},
		{Flags: map[string]string{"no-service": "yes"}},
		{Homes: map[string]string{"CODEX_HOME": "relative"}},
	} {
		if err := SavePreferences(t.TempDir(), p); err == nil {
			t.Fatalf("accepted %+v", p)
		}
	}
	state := filepath.Join(t.TempDir(), "absent")
	if _, err := LoadPreferences(state); err != nil {
		t.Fatal(err)
	}
}

func TestPreferencesKeepTheCodexArchivedRoot(t *testing.T) {
	state := t.TempDir()
	for _, archived := range []string{filepath.Join(state, "codex", "archived_sessions"), ""} {
		saved := Preferences{Flags: map[string]string{"codex-archived-root": archived}, Homes: map[string]string{}}
		if err := SavePreferences(state, saved); err != nil {
			t.Fatalf("save the archived root %q: %v", archived, err)
		}
		loaded, err := LoadPreferences(state)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Flags["codex-archived-root"] != archived {
			t.Fatalf("loaded archived root = %q, want %q", loaded.Flags["codex-archived-root"], archived)
		}
	}
}
