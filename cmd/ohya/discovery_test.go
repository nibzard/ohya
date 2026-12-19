package main

import (
	"bytes"
	"context"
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
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/watch"
)

func discoverSessionFiles(dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, []unreadablePath, error) {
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

	files, _, _, err := discoverSessionFiles([]agentDir{{dir: root}}, nil, false)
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
	rolloutA := filepath.Join(sessions, "2026", "11", "rollout-a.jsonl")
	rolloutB := filepath.Join(archived, "rollout-b.jsonl")
	for _, tc := range []struct {
		name           string
		dirs           []agentDir
		allowEmpty     bool
		want           []string
		wantUnreadable string
	}{
		{"both roots", present, false, []string{rolloutA, rolloutB}, ""},
		{"archived missing is optional", []agentDir{
			{dir: sessions, optional: true},
			{dir: filepath.Join(base, "archived-absent"), optional: true},
		}, false, []string{rolloutA}, ""},
		{"sessions missing leaves archived", []agentDir{
			{dir: filepath.Join(base, "sessions-absent"), optional: true},
			{dir: archived, optional: true},
		}, false, []string{rolloutB}, ""},
		{"required missing dir is reported, not fatal", []agentDir{
			{dir: filepath.Join(base, "sessions-absent")},
			{dir: archived, optional: true},
		}, false, []string{rolloutB}, filepath.Join(base, "sessions-absent")},
		{"allow-empty tolerates a required missing dir", []agentDir{
			{dir: filepath.Join(base, "sessions-absent")},
			{dir: archived, optional: true},
		}, true, []string{rolloutB}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, _, unreadable, err := discoverSessionFiles(tc.dirs, nil, tc.allowEmpty)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(files, tc.want) {
				t.Fatalf("files = %v, want %v", files, tc.want)
			}
			if tc.wantUnreadable == "" {
				if len(unreadable) != 0 {
					t.Fatalf("unreadable = %v, want none", unreadable)
				}
				return
			}
			if len(unreadable) != 1 || unreadable[0].path != tc.wantUnreadable || !errors.Is(unreadable[0].err, fs.ErrNotExist) {
				t.Fatalf("unreadable = %v, want only the missing root %s", unreadable, tc.wantUnreadable)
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
		got, _, _, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, dirs, nil, false, now)
		if err != nil {
			t.Fatalf("%s cached: %v", step, err)
		}
		want, _, _, err := discoverAgentSessionFiles(claudecode.AgentName, dirs, nil, false)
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
				files, excluded, _, err = discoverAgentSessionFilesCached(newDiscoveryCache(), claudecode.AgentName, []agentDir{{dir: root}}, tc.excludes, false)
			} else {
				files, excluded, _, err = discoverSessionFiles([]agentDir{{dir: root}}, tc.excludes, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(files, want) || len(excluded) != 0 {
				t.Fatalf("files = %v excluded = %v, want %v through the symlinks", files, excluded, want)
			}
		})
	}

	files, _, _, err := discoverSessionFiles([]agentDir{{dir: filepath.Join(base, "root-alias")}}, nil, false)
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
		files, _, _, err := discoverSessionFiles([]agentDir{{dir: root}}, excludes, false)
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
		files, _, _, _ := discoverSessionFiles([]agentDir{{dir: root}}, nil, false)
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

func TestDiscoverySkipsAVanishedDirectoryAndReportsAMissingRoot(t *testing.T) {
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
	files, _, _, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, []agentDir{{dir: root}}, nil, false, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("a directory that vanished since the last pass must be skipped: %v", err)
	}
	if !slices.Equal(files, []string{session}) {
		t.Fatalf("files = %v, want the session file only", files)
	}

	missing := filepath.Join(root, "missing-root")
	var unreadable []unreadablePath
	for _, excludes := range []excludeGlobs{nil, {filepath.Join(root, "nothing-*.jsonl")}} {
		_, _, unreadable, err := discoverSessionFiles([]agentDir{{dir: missing}}, excludes, false)
		if err != nil {
			t.Fatalf("excludes %v: a root that disappears after the start must end no pass: %v", excludes, err)
		}
		if len(unreadable) != 1 || !errors.Is(unreadable[0].err, fs.ErrNotExist) ||
			unreadable[0].String() != "session directory "+missing+" does not exist" {
			t.Fatalf("excludes %v: a missing root must be named as such, got %v", excludes, unreadable)
		}
	}

	_, _, unreadable, err = discoverSessionFiles([]agentDir{{dir: missing, optional: true}}, nil, false)
	if err != nil || len(unreadable) != 0 {
		t.Fatalf("an optional root that does not exist stays silent, got %v (error %v)", unreadable, err)
	}
}

func makeUnreadableDir(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skipf("root ignores file modes: cannot make %s unreadable", dir)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if entries, err := os.ReadDir(dir); err == nil {
		t.Skipf("chmod 0 left %s readable (%d entries)", dir, len(entries))
	}
}

func TestDiscoverySkipsAnUnreadableSubdirectoryUntilItCanBeRead(t *testing.T) {
	root := t.TempDir()
	open := filepath.Join(root, "open")
	locked := filepath.Join(root, "locked")
	writeFile(t, filepath.Join(open, "a.jsonl"), "{}\n")
	writeFile(t, filepath.Join(locked, "b.jsonl"), "{}\n")
	writeFile(t, filepath.Join(root, "session.jsonl"), "{}\n")
	makeUnreadableDir(t, locked)

	cache := newDiscoveryCache()
	dirs := []agentDir{{dir: root}}
	settled := time.Now().Add(time.Hour)
	for _, step := range []string{"cold walk", "cached walk"} {
		files, _, unreadable, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, dirs, nil, false, settled)
		if err != nil {
			t.Fatalf("%s: an unreadable subdirectory must end no pass: %v", step, err)
		}
		if want := []string{filepath.Join(open, "a.jsonl"), filepath.Join(root, "session.jsonl")}; !slices.Equal(files, want) {
			t.Fatalf("%s: files = %v, want %v", step, files, want)
		}
		if len(unreadable) != 1 || unreadable[0].path != locked || !errors.Is(unreadable[0].err, fs.ErrPermission) {
			t.Fatalf("%s: unreadable = %v, want only the locked directory with a permission error", step, unreadable)
		}
	}

	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	files, _, unreadable, err := discoverAgentSessionFilesAt(cache, claudecode.AgentName, dirs, nil, false, settled)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(locked, "b.jsonl"), filepath.Join(open, "a.jsonl"), filepath.Join(root, "session.jsonl")}; !slices.Equal(files, want) {
		t.Fatalf("after the directory can be read again: files = %v, want %v", files, want)
	}
	if len(unreadable) != 0 {
		t.Fatalf("after the directory can be read again: unreadable = %v, want none", unreadable)
	}
}

func TestDiscoveryReportsALinkItCannotResolve(t *testing.T) {
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	target := filepath.Join(locked, "b.jsonl")
	writeFile(t, target, "{}\n")
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(root, "session.jsonl"), "{}\n")
	symlinkOrSkip(t, target, filepath.Join(root, "alias.jsonl"))
	makeUnreadableDir(t, locked)

	_, _, unreadable, err := discoverSessionFiles([]agentDir{{dir: root}}, nil, false)
	if err != nil {
		t.Fatalf("a link that cannot be resolved must end no pass: %v", err)
	}
	if len(unreadable) != 1 || unreadable[0].path != filepath.Join(root, "alias.jsonl") || !errors.Is(unreadable[0].err, fs.ErrPermission) {
		t.Fatalf("unreadable = %v, want only the link into the locked directory", unreadable)
	}
}

func TestUnreadablePathNamesAMissingDirectoryAndOtherErrors(t *testing.T) {
	missing := unreadablePath{path: "/x/sessions", err: fs.ErrNotExist}
	if got, want := missing.String(), "session directory /x/sessions does not exist"; got != want {
		t.Fatalf("missing: %q, want %q", got, want)
	}
	denied := unreadablePath{path: "/x/sessions", err: fs.ErrPermission}
	if got, want := denied.String(), "cannot read /x/sessions: permission denied"; got != want {
		t.Fatalf("denied: %q, want %q", got, want)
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

	files, _, _, err := discoverAgentSessionFiles(antigravity.AgentName, []agentDir{{dir: brain}}, nil, false)
	if err != nil {
		t.Fatalf("discoverAgentSessionFiles: %v", err)
	}
	if len(files) != 1 || files[0] != wantPath {
		t.Fatalf("discovered = %v, want [%s]", files, wantPath)
	}
}

func TestSkipReportPrintsEachProblemOnceAndItsRecovery(t *testing.T) {
	observer := observertest.New()
	var stderr bytes.Buffer
	skips := newSkipReport(codex.AgentName, &stderr, observer)
	locked := unreadablePath{path: "/x/locked", err: fs.ErrPermission}
	gone := unreadablePath{path: "/x/gone", err: fs.ErrNotExist}
	problems := "ohya: codex: cannot read /x/locked: permission denied; ohya reads it again on a later pass\n" +
		"ohya: codex: session directory /x/gone does not exist; ohya reads it again on a later pass\n"

	if failures := skips.refresh(context.Background(), func(context.Context) int { return 1 }); failures != 1 {
		t.Fatalf("refresh failures = %d, want 1", failures)
	}
	for pass := 1; pass <= 2; pass++ {
		if n := skips.recordUnreadable([]unreadablePath{locked, gone, locked}); n != 2 {
			t.Fatalf("pass %d: unreadable = %d, want 2", pass, n)
		}
		if got := stderr.String(); got != problems {
			t.Fatalf("pass %d: stderr = %q, want each problem printed once:\n%s", pass, got, problems)
		}
		if got := observer.Gauge("source_refresh_failures", codex.AgentName); got != 3 {
			t.Fatalf("pass %d: source refresh failures = %v, want 1 refresh failure and 2 unreadable paths", pass, got)
		}
	}

	skips.refresh(context.Background(), nil)
	if n := skips.recordUnreadable(nil); n != 0 {
		t.Fatalf("unreadable = %d, want 0 after recovery", n)
	}
	want := problems + "ohya: codex: reads /x/gone again\nohya: codex: reads /x/locked again\n"
	if got := stderr.String(); got != want {
		t.Fatalf("stderr = %q, want a recovery line per path:\n%s", got, want)
	}
	if got := observer.Gauge("source_refresh_failures", codex.AgentName); got != 0 {
		t.Fatalf("source refresh failures = %v, want 0 after recovery", got)
	}
	if got := observer.Counter("discovery_errors", "read"); got != 4 {
		t.Fatalf("discovery errors = %d, want one per unreadable path per pass", got)
	}
}
