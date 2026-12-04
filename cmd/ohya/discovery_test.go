package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
)

func TestDiscoverSessionFiles(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "p", "session.jsonl")
	sub := filepath.Join(root, "p", "session", "subagents", "agent-1.jsonl")
	for _, extra := range []string{
		filepath.Join(root, "p", "session", "tool-results", "out.txt"),
		filepath.Join(root, "p", "memory", "MEMORY.md"),
	} {
		writeFile(t, extra, "x")
	}
	writeFile(t, main, "{}\n")
	writeFile(t, sub, "{}\n")

	files, _, err := discoverSessionFiles([]agentDir{{dir: root}}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{sub, main}
	if len(files) != len(want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("files = %v, want %v", files, want)
		}
	}
}

func TestDiscoverSessionFilesAcrossDirs(t *testing.T) {
	base := t.TempDir()
	sessions := filepath.Join(base, "sessions")
	archived := filepath.Join(base, "archived_sessions")
	writeFile(t, filepath.Join(sessions, "2026", "11", "rollout-a.jsonl"), "{}\n")
	writeFile(t, filepath.Join(archived, "rollout-b.jsonl"), "{}\n")
	present := []agentDir{
		{dir: sessions, optional: true},
		{dir: archived, optional: true},
	}
	for _, tc := range []struct {
		name       string
		dirs       []agentDir
		allowEmpty bool
		want       []string
		wantErr    string
	}{
		{"both roots", present, false,
			[]string{filepath.Join(sessions, "2026", "11", "rollout-a.jsonl"), filepath.Join(archived, "rollout-b.jsonl")}, ""},
		{"archived missing is optional", []agentDir{
			{dir: sessions, optional: true},
			{dir: filepath.Join(base, "archived-absent"), optional: true},
		}, false,
			[]string{filepath.Join(sessions, "2026", "11", "rollout-a.jsonl")}, ""},
		{"sessions missing leaves archived", []agentDir{
			{dir: filepath.Join(base, "sessions-absent"), optional: true},
			{dir: archived, optional: true},
		}, false,
			[]string{filepath.Join(archived, "rollout-b.jsonl")}, ""},
		{"required missing dir fails", []agentDir{
			{dir: filepath.Join(base, "sessions-absent")},
			{dir: archived, optional: true},
		}, false, nil, "does not exist"},
		{"allow-empty tolerates a required missing dir", []agentDir{
			{dir: filepath.Join(base, "sessions-absent")},
			{dir: archived, optional: true},
		}, true,
			[]string{filepath.Join(archived, "rollout-b.jsonl")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, _, err := discoverSessionFiles(tc.dirs, nil, tc.allowEmpty)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to mention %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(files, tc.want) {
				t.Fatalf("files = %v, want %v", files, tc.want)
			}
		})
	}
}

func TestDiscoveryCacheDetectsNewRenamedAndDeletedSessionFiles(t *testing.T) {
	root := t.TempDir()
	coldDir := filepath.Join(root, "2026", "01", "15")
	hotDir := filepath.Join(root, "2026", "11", "26")
	for _, d := range []string{coldDir, hotDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	coldFile := filepath.Join(coldDir, "cold.jsonl")
	hotFile := filepath.Join(hotDir, "hot.jsonl")
	for _, f := range []string{coldFile, hotFile} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-10 * time.Second)
	for _, d := range []string{coldDir, filepath.Dir(coldDir), filepath.Dir(filepath.Dir(coldDir)), root} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}

	cache := newDiscoveryCache()
	dirs := []agentDir{{dir: root}}
	checkMatchesUncached := func(step string, now time.Time) {
		t.Helper()
		got, _, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, dirs, nil, false, now)
		if err != nil {
			t.Fatalf("%s cached: %v", step, err)
		}
		want, _, err := discoverAgentSessionFiles(claudecode.AgentName, dirs, nil, false)
		if err != nil {
			t.Fatalf("%s uncached: %v", step, err)
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s mismatch:\ngot:  %v\nwant: %v", step, got, want)
		}
	}

	settled := time.Now().Add(3 * time.Second)
	checkMatchesUncached("initial", settled)
	if len(cache.dirs) == 0 {
		t.Fatal("settled directories were not cached")
	}
	checkMatchesUncached("second-pass", settled)

	addedInCold := filepath.Join(coldDir, "added.jsonl")
	if err := os.WriteFile(addedInCold, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("added-in-cold-dir", time.Now().Add(3*time.Second))

	renamedHot := filepath.Join(hotDir, "renamed.jsonl")
	if err := os.Rename(hotFile, renamedHot); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("renamed-in-hot-dir", time.Now())

	if err := os.Remove(coldFile); err != nil {
		t.Fatal(err)
	}
	checkMatchesUncached("deleted-cold-file", time.Now())
}

func TestAntigravityDiscoveryFiltersToTranscriptFullOnly(t *testing.T) {
	brain := t.TempDir()
	convID := "11111111-2222-4333-8444-555555555555"
	logsDir := filepath.Join(brain, convID, ".system_generated", "logs")
	chunksDir := filepath.Join(logsDir, "chunks", "transcript_full")
	scratchDir := filepath.Join(brain, convID, "scratch")
	for _, d := range []string{logsDir, chunksDir, scratchDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wantPath := filepath.Join(logsDir, "transcript_full.jsonl")
	for _, p := range []string{
		wantPath,
		filepath.Join(logsDir, "transcript.jsonl"),
		filepath.Join(chunksDir, "00000000.jsonl"),
		filepath.Join(scratchDir, "notes.jsonl"),
	} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, _, err := discoverAgentSessionFiles(antigravity.AgentName, []agentDir{{dir: brain}}, nil, false)
	if err != nil {
		t.Fatalf("discoverAgentSessionFiles: %v", err)
	}
	if len(files) != 1 || files[0] != wantPath {
		t.Fatalf("discovered = %v, want [%s]", files, wantPath)
	}
}
