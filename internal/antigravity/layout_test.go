package antigravity

import (
	"path/filepath"
	"testing"
)

func TestIsTranscriptFile(t *testing.T) {
	logs := filepath.Join("brain", "11111111-2222-3333-4444-555555555555", ".system_generated", "logs")
	tests := []struct {
		path string
		want bool
	}{
		{filepath.Join(logs, "transcript_full.jsonl"), true},
		{filepath.Join(logs, "transcript.jsonl"), false},
		{filepath.Join(logs, "chunks", "transcript_full.jsonl"), false},
		{filepath.Join("brain", "transcript_full.jsonl"), false},
	}
	for _, tc := range tests {
		if got := IsTranscriptFile(tc.path); got != tc.want {
			t.Errorf("IsTranscriptFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestIsMirrorDir(t *testing.T) {
	for _, name := range []string{"chunks", "steps", "scratch", ".user_uploaded", "messages"} {
		if !IsMirrorDir(name) {
			t.Errorf("IsMirrorDir(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"logs", ".system_generated", "11111111-2222-3333-4444-555555555555"} {
		if IsMirrorDir(name) {
			t.Errorf("IsMirrorDir(%q) = true, want false", name)
		}
	}
}
