package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/watch"
)

func discoverSessionFiles(dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, error) {
	return discoverAgentSessionFiles("", dirs, excludes, allowEmpty)
}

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

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
}

func TestDiscoverSessionFilesFollowsSymlinks(t *testing.T) {
	base := t.TempDir()
	realProjects := filepath.Join(base, "real-projects")
	writeFile(t, filepath.Join(realProjects, "session.jsonl"), "{}\n")
	nested := filepath.Join(base, "elsewhere", "nested")
	writeFile(t, filepath.Join(nested, "agent-1.jsonl"), "{}\n")
	linkedFile := filepath.Join(base, "elsewhere", "linked.jsonl")
	writeFile(t, linkedFile, "{}\n")
	root := filepath.Join(base, "projects")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, nested, filepath.Join(root, "alias"))
	symlinkOrSkip(t, linkedFile, filepath.Join(root, "linked.jsonl"))
	symlinkOrSkip(t, realProjects, filepath.Join(base, "root-alias"))
	want := []string{filepath.Join(root, "alias", "agent-1.jsonl"), filepath.Join(root, "linked.jsonl")}

	cases := []struct {
		name     string
		excludes excludeGlobs
		cached   bool
	}{
		{"fresh walk", nil, false},
		{"cached walk", nil, true},
		{"with --exclude", excludeGlobs{filepath.Join(nested, "nothing-*.jsonl")}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var files, excluded []string
			var err error
			if tc.cached {
				files, excluded, err = discoverAgentSessionFilesCached(newDiscoveryCache(), claudecode.AgentName, []agentDir{{dir: root}}, tc.excludes, false)
			} else {
				files, excluded, err = discoverSessionFiles([]agentDir{{dir: root}}, tc.excludes, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(files, want) || len(excluded) != 0 {
				t.Fatalf("files = %v excluded = %v, want %v through the symlinks", files, excluded, want)
			}
		})
	}

	files, _, err := discoverSessionFiles([]agentDir{{dir: filepath.Join(base, "root-alias")}}, nil, false)
	if err != nil {
		t.Fatalf("a symlinked root: %v", err)
	}
	if want := []string{filepath.Join(base, "root-alias", "session.jsonl")}; !slices.Equal(files, want) {
		t.Fatalf("files through a symlinked root = %v, want %v", files, want)
	}
}

func TestDiscoverSessionFilesSkipsABrokenSymlinkEntry(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "session.jsonl")
	writeFile(t, session, "{}\n")
	symlinkOrSkip(t, filepath.Join(root, "nowhere"), filepath.Join(root, "dangling.jsonl"))
	symlinkOrSkip(t, filepath.Join(root, "nowhere-dir"), filepath.Join(root, "dangling-dir"))
	symlinkOrSkip(t, filepath.Join(root, "y"), filepath.Join(root, "x"))
	symlinkOrSkip(t, filepath.Join(root, "x"), filepath.Join(root, "y"))
	plain := filepath.Join(root, "notes.txt")
	writeFile(t, plain, "x")
	symlinkOrSkip(t, filepath.Join(plain, "child.jsonl"), filepath.Join(root, "through.jsonl"))

	for _, excludes := range []excludeGlobs{nil, {filepath.Join(root, "nothing-*.jsonl")}} {
		files, _, err := discoverSessionFiles([]agentDir{{dir: root}}, excludes, false)
		if err != nil {
			t.Fatalf("excludes %v: %v", excludes, err)
		}
		if !slices.Equal(files, []string{session}) {
			t.Fatalf("excludes %v: files = %v, want only the real session file", excludes, files)
		}
	}
}

func TestDiscoverSessionFilesStopsAtASymlinkLoop(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "p")
	session := filepath.Join(project, "session.jsonl")
	writeFile(t, session, "{}\n")
	symlinkOrSkip(t, root, filepath.Join(project, "loop"))
	symlinkOrSkip(t, project, filepath.Join(project, "self"))

	done := make(chan []string, 1)
	go func() {
		files, _, _ := discoverSessionFiles([]agentDir{{dir: root}}, nil, false)
		done <- files
	}()
	select {
	case files := <-done:
		if !slices.Equal(files, []string{session}) {
			t.Fatalf("files = %v, want only the real session file", files)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("discovery did not finish: the symlink loop is followed")
	}
}

func TestDiscoverySkipsAVanishedDirectoryAndNamesAMissingRoot(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "session.jsonl")
	writeFile(t, session, "{}\n")
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	stamp, _ := watch.StatDirStamp(info)
	cache := newDiscoveryCache()
	cache.dirs[root] = cachedSessionDir{stamp: stamp, children: []cachedDirChild{
		{path: filepath.Join(root, "vanished"), isDir: true},
		{path: session, isDir: false},
	}}
	files, _, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, []agentDir{{dir: root}}, nil, false, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("a directory that vanished since the last pass must be skipped: %v", err)
	}
	if !slices.Equal(files, []string{session}) {
		t.Fatalf("files = %v, want the session file only", files)
	}

	missing := filepath.Join(root, "missing-root")
	for _, excludes := range []excludeGlobs{nil, {filepath.Join(root, "nothing-*.jsonl")}} {
		_, _, err := discoverSessionFiles([]agentDir{{dir: missing}}, excludes, false)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "session directory "+missing+" does not exist") {
			t.Fatalf("excludes %v: a missing root must be named as such, got %v", excludes, err)
		}
	}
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
