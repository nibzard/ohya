package workspace

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func repoConfig(remotes string) string {
	return "[core]\n\trepositoryformatversion = 0\n\tbare = false\n" + remotes
}

func resolve(t *testing.T, path string) string {
	t.Helper()
	o, err := Resolve(path)
	if err != nil {
		t.Fatalf("Resolve(%s): %v", path, err)
	}
	if o.Path != path {
		t.Fatalf("Resolve(%s) reports path %s", path, o.Path)
	}
	return o.Repo
}

func TestResolveRepository(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "dioclet")
	writeFile(t, filepath.Join(repo, ".git", "config"), repoConfig(
		"[remote \"upstream\"]\n\turl = https://github.com/other/dioclet.git\n"+
			"[remote \"origin\"]\n\turl = git@github.com:nibzard/dioclet.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"))
	sub := filepath.Join(repo, "web", "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{repo, sub} {
		if got := resolve(t, path); got != "github.com/nibzard/dioclet" {
			t.Errorf("Resolve(%s) = %q, want the origin remote", path, got)
		}
	}
}

func TestResolveWorktreeUsesCommonConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pointer func(admin string) string
		back    func(worktree string) string
	}{
		{"absolute pointers",
			func(admin string) string { return admin },
			func(worktree string) string { return filepath.Join(worktree, ".git") }},
		{"relative pointers",
			func(string) string { return "../../ohya/.git/worktrees/task" },
			func(string) string { return "../../../../worktrees/task/.git" }},
		{"back-pointer that names the worktree directory",
			func(admin string) string { return admin },
			func(worktree string) string { return worktree }},
		{"relative back-pointer",
			func(admin string) string { return admin },
			func(string) string { return "../../../../worktrees/task/.git" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			main := filepath.Join(root, "ohya")
			writeFile(t, filepath.Join(main, ".git", "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/ohya.git\n"))
			admin := filepath.Join(main, ".git", "worktrees", "task")
			worktree := filepath.Join(root, "worktrees", "task")
			writeFile(t, filepath.Join(admin, "commondir"), "../..\n")
			writeFile(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/task\n")
			writeFile(t, filepath.Join(admin, "gitdir"), tc.back(worktree)+"\n")
			writeFile(t, filepath.Join(worktree, ".git"), "gitdir: "+tc.pointer(admin)+"\n")
			if err := os.MkdirAll(filepath.Join(worktree, "web", "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{worktree, filepath.Join(worktree, "web", "src")} {
				if got := resolve(t, path); got != "github.com/nibzard/ohya" {
					t.Errorf("Resolve(%s) = %q, want the remote of the common config", path, got)
				}
			}
		})
	}
}

func TestResolveSubmoduleUsesOwnConfig(t *testing.T) {
	for _, tc := range []struct {
		name   string
		core   func(worktree string) string
		gitdir bool
	}{
		{"core.worktree written by current git", func(string) string { return "\tworktree = ../../../lib\n" }, false},
		{"core.worktree written as an absolute path", func(w string) string { return "\tworktree = " + w + "\n" }, false},
		{"gitdir file written by older git", func(string) string { return "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "parent")
			writeFile(t, filepath.Join(parent, ".git", "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/parent.git\n"))
			module := filepath.Join(parent, ".git", "modules", "lib")
			worktree := filepath.Join(parent, "lib")
			writeFile(t, filepath.Join(module, "config"), repoConfig(tc.core(worktree)+
				"[remote \"origin\"]\n\turl = https://github.com/nibzard/lib.git\n"))
			writeFile(t, filepath.Join(module, "HEAD"), "ref: refs/heads/main\n")
			if tc.gitdir {
				writeFile(t, filepath.Join(module, "gitdir"), worktree+"\n")
			}
			writeFile(t, filepath.Join(worktree, ".git"), "gitdir: ../.git/modules/lib\n")
			if got := resolve(t, worktree); got != "github.com/nibzard/lib" {
				t.Errorf("submodule resolves to %q, want its own remote", got)
			}
		})
	}
}

func TestResolveFollowsPointersWrittenByGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	main := filepath.Join(root, "main")
	gitRun(t, root, "init", "-q", "-b", "main", main)
	gitRun(t, main, "remote", "add", "origin", "https://github.com/nibzard/main.git")
	gitRun(t, main, "commit", "-q", "--allow-empty", "-m", "init")

	worktree := filepath.Join(root, "wt")
	gitRun(t, main, "worktree", "add", "-q", "--detach", worktree, "HEAD")
	if got := resolve(t, worktree); got != "github.com/nibzard/main" {
		t.Errorf("worktree written by git resolves to %q", got)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(worktree, link); err != nil {
		t.Fatal(err)
	}
	if got := resolve(t, link); got != "github.com/nibzard/main" {
		t.Errorf("worktree reached through a symlink resolves to %q", got)
	}

	source := filepath.Join(root, "lib.git")
	gitRun(t, root, "init", "-q", "-b", "main", "--bare", source)
	clone := filepath.Join(root, "lib")
	gitRun(t, root, "clone", "-q", source, clone)
	gitRun(t, clone, "commit", "-q", "--allow-empty", "-m", "init")
	gitRun(t, clone, "push", "-q", "origin", "HEAD:main")
	for _, parent := range []string{main, worktree} {
		gitRun(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "lib")
		gitRun(t, filepath.Join(parent, "lib"), "remote", "set-url", "origin", "https://github.com/nibzard/lib.git")
		if got := resolve(t, filepath.Join(parent, "lib")); got != "github.com/nibzard/lib" {
			t.Errorf("submodule of %s resolves to %q, want its own remote", parent, got)
		}
	}

}

func TestResolveDoesNotFollowASeparateGitDirectoryWrittenByGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	worktree := filepath.Join(root, "separate")
	gitRun(t, root, "init", "-q", "-b", "main", "--separate-git-dir", filepath.Join(root, "separate.git"), worktree)
	gitRun(t, worktree, "remote", "add", "origin", "https://github.com/nibzard/separate.git")
	if _, err := os.Stat(filepath.Join(root, "separate.git", "gitdir")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("this git version writes a link for a separate git directory: %v", err)
	}
	if got := resolve(t, worktree); got != "" {
		t.Errorf("a separate git directory without a link resolves to %q, want no repository", got)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func TestResolveRemoteChoice(t *testing.T) {
	for _, tc := range []struct {
		name, remotes, want string
	}{
		{"sole remote", "[remote \"github\"]\n\turl = https://github.com/nibzard/a.git\n", "github.com/nibzard/a"},
		{"ambiguous remotes", "[remote \"a\"]\n\turl = https://github.com/x/a\n[remote \"b\"]\n\turl = https://github.com/x/b\n", ""},
		{"no remote", "", ""},
		{"local path remote", "[remote \"origin\"]\n\turl = /srv/git/a.git\n", ""},
		{"relative path remote", "[remote \"origin\"]\n\turl = ../a.git\n", ""},
		{"file remote", "[remote \"origin\"]\n\turl = file:///srv/git/a.git\n", ""},
		{"credentials stripped", "[remote \"origin\"]\n\turl = https://bot:s3cr3t@github.com/x/a.git\n", "github.com/x/a"},
		{"quoted value and comment", "[remote \"origin\"]\n\tURL = \"git@github.com:x/a.git\" ; primary\n", "github.com/x/a"},
		{"first url wins", "[remote \"origin\"]\n\turl = https://github.com/x/first\n\turl = https://github.com/x/second\n", "github.com/x/first"},
		{"legacy section syntax", "[remote.origin]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"section name is case-insensitive", "[Remote \"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"subsection is case-sensitive", "[remote \"Origin\"]\n\turl = https://github.com/x/a\n[remote \"b\"]\n\turl = https://github.com/x/b\n", ""},
		{"trailing comment with bracket on section header", "[remote \"origin\"] # [comment]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"tab separator in section header", "[remote\t\"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"odd trailing backslash continuation", "[remote \"origin\"]\n\turl = https://github.com/x/a\\\n\t\n", "github.com/x/a"},
		{"value continued into a comment line", "[remote \"origin\"]\n\turl = https://github.com/x/a \\\n#tail\n", "github.com/x/a"},
		{"comment that ends with a backslash", "# intro \\\n[remote \"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"comment that ends with a backslash before a key", "[remote \"origin\"]\n; \\\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"lone backslash line", "\\\n[remote \"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"lone backslash before an empty line", "\\\n\n[remote \"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"continued section header", "[remote \\\n\"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"key and value after the section header", "[remote \"origin\"] url = https://github.com/x/a\n", "github.com/x/a"},
		{"key and value after a legacy header", "[remote.origin] url = https://github.com/x/a\n", "github.com/x/a"},
		{"comment after the section header", "[remote \"origin\"] ; url = https://github.com/x/a\n[remote \"b\"]\n\turl = https://github.com/x/b\n", "github.com/x/b"},
		{"value-less key after the section header", "[remote \"origin\"] bare\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"key after a header of another section", "[core] worktree = /srv\n[remote \"origin\"]\n\turl = https://github.com/x/a\n", "github.com/x/a"},
		{"upper-case key after the section header", "[remote \"origin\"] URL = https://github.com/x/a\n", "github.com/x/a"},
		{"section without a subsection", "[remote]\n\turl = https://github.com/x/a\n", ""},
		{"unterminated section header", "[remote.a\n\turl = https://github.com/x/a\n[remote \"b\"]\n\turl = https://github.com/x/b\n", "github.com/x/b"},
		{"empty url of the origin remote", "[remote \"origin\"]\n\turl =\n[remote \"b\"]\n\turl = https://github.com/x/b\n", "github.com/x/b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			writeFile(t, filepath.Join(repo, ".git", "config"), repoConfig(tc.remotes))
			if got := resolve(t, repo); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveWithoutRepository(t *testing.T) {
	root := t.TempDir()
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file.txt")
	writeFile(t, file, "x")
	prunedWorktree := filepath.Join(root, "pruned")
	writeFile(t, filepath.Join(prunedWorktree, ".git"), "gitdir: "+filepath.Join(root, "gone", ".git", "worktrees", "pruned")+"\n")
	for _, path := range []string{
		filepath.Join(root, "deleted-worktree"),
		filepath.Join(file, "below-a-file"),
		plain,
		prunedWorktree,
		"relative/path",
	} {
		if got := resolve(t, path); got != "" {
			t.Errorf("Resolve(%q) = %q, want no repository", path, got)
		}
	}
}

func TestResolveRejectsAPathThatTheHubRefuses(t *testing.T) {
	for name, path := range map[string]string{
		"empty path":             "",
		"NUL byte":               filepath.Join(t.TempDir(), "repo\x00root"),
		"invalid UTF-8":          filepath.Join(t.TempDir(), "repo\xff"),
		"more than MaxPathBytes": "/" + strings.Repeat("a", MaxPathBytes),
	} {
		t.Run(name, func(t *testing.T) {
			o, err := Resolve(path)
			if err == nil {
				t.Fatalf("Resolve(%q) = %+v, want an error for a path that the hub refuses", path, o)
			}
			if o.Repo != "" {
				t.Fatalf("Resolve(%q) reports the repository %q", path, o.Repo)
			}
		})
	}
}

func TestResolveUnreadableConfigIsTransient(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of their mode")
	}
	repo := t.TempDir()
	config := filepath.Join(repo, ".git", "config")
	writeFile(t, config, repoConfig("[remote \"origin\"]\n\turl = https://github.com/x/a\n"))
	if err := os.Chmod(config, 0); err != nil {
		t.Fatal(err)
	}
	if o, err := Resolve(repo); err == nil {
		t.Fatalf("Resolve of an unreadable config = %+v, want an error", o)
	}
}

func TestResolveOversizedConfigHasNoRepository(t *testing.T) {
	repo := t.TempDir()
	big := make([]byte, maxConfigBytes+1)
	for i := range big {
		big[i] = '#'
	}
	writeFile(t, filepath.Join(repo, ".git", "config"), "[remote \"origin\"]\n\turl = https://github.com/x/a\n"+string(big))
	if got := resolve(t, repo); got != "" {
		t.Errorf("oversized config resolves to %q", got)
	}
}

func TestResolveDoesNotHangOnFIFOConfigOrCommonDir(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(gitDir, "config"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(gitDir, "commondir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolve(t, repo); got != "" {
		t.Fatalf("FIFO git metadata resolved to %q, want empty", got)
	}
}

func TestWaitWithinEndsWhileAReadIsBlocked(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "stalled")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	const wait = 200 * time.Millisecond
	var starts atomic.Int32
	work := func() (Observation, error) {
		starts.Add(1)
		f, err := os.Open(fifo)
		if err != nil {
			return Observation{}, err
		}
		f.Close()
		return Observation{Path: fifo, Repo: "github.com/x/stalled"}, nil
	}
	type outcome struct {
		obs Observation
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		o, err := waitWithin(fifo, wait, work)
		done <- outcome{o, err}
	}()
	for starts.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, ErrStalled) || got.obs != (Observation{Path: fifo}) {
			t.Fatalf("a blocked read = %+v, %v; want the stalled error", got.obs, got.err)
		}
	case <-time.After(60 * wait):
		t.Fatal("the blocked open held its caller for 60 times the wait")
	}
	if _, err := waitWithin(fifo, wait, work); !errors.Is(err, ErrStalled) || !strings.Contains(err.Error(), "still blocked") {
		t.Fatalf("a second read of the blocked path = %v; want the error that names the earlier read", err)
	}
	if starts.Load() != 1 {
		t.Fatalf("the work started %d times; a path with a blocked read gets no second read", starts.Load())
	}

	writer, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		inflight.Lock()
		pending := len(inflight.calls)
		inflight.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the path stayed in flight after its read returned")
		}
		time.Sleep(2 * time.Millisecond)
	}
	go func() {
		if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			w.Close()
		}
	}()
	if obs, err := waitWithin(fifo, wait, work); err != nil || obs.Repo != "github.com/x/stalled" {
		t.Fatalf("a read after the block ended = %+v, %v; want the result of the work", obs, err)
	}
}

func TestResolveSharesAReadThatIsStillInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var starts atomic.Int32
		inspectPath = func(path string) (Observation, error) {
			starts.Add(1)
			<-release
			return Observation{Path: path, Repo: "github.com/x/shared"}, nil
		}
		t.Cleanup(func() { inspectPath = inspect })
		path := t.TempDir()
		type outcome struct {
			obs  Observation
			err  error
			took time.Duration
		}
		start := func() chan outcome {
			done := make(chan outcome, 1)
			go func() {
				began := time.Now()
				obs, err := Resolve(path)
				done <- outcome{obs, err, time.Since(began)}
			}()
			synctest.Wait()
			return done
		}

		first := start()
		time.Sleep(time.Second)
		second := start()
		time.Sleep(time.Second)
		close(release)
		for name, done := range map[string]chan outcome{"first": first, "second": second} {
			if got := <-done; got.err != nil || got.obs.Repo != "github.com/x/shared" {
				t.Errorf("the %s caller = %+v, %v; want the result of the shared read", name, got.obs, got.err)
			}
		}
		if starts.Load() != 1 {
			t.Errorf("the read started %d times, want one read for both callers", starts.Load())
		}

		release = make(chan struct{})
		first = start()
		time.Sleep(3 * time.Second)
		second = start()
		if got := <-first; !errors.Is(got.err, ErrStalled) || got.took != ResolveWait {
			t.Errorf("the first caller of a blocked read = %v after %v, want the stalled error after %v", got.err, got.took, ResolveWait)
		}
		if got := <-second; !errors.Is(got.err, ErrStalled) || got.took != ResolveWait-3*time.Second {
			t.Errorf("the second caller of a blocked read = %v after %v, want the stalled error at the deadline of the read", got.err, got.took)
		}
		close(release)
		synctest.Wait()
	})
}

func TestResolveStopsWaitingWhenTheFileSystemStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		inspectPath = func(string) (Observation, error) {
			<-release
			return Observation{}, nil
		}
		t.Cleanup(func() { inspectPath = inspect })
		path := t.TempDir()
		started := time.Now()
		o, err := Resolve(path)
		if !errors.Is(err, ErrStalled) || o != (Observation{Path: path}) {
			t.Fatalf("Resolve = %+v, %v; want the stalled error", o, err)
		}
		if elapsed := time.Since(started); elapsed != ResolveWait {
			t.Fatalf("Resolve returned after %v; want %v", elapsed, ResolveWait)
		}
		if _, err := Resolve(path); !errors.Is(err, ErrStalled) || time.Since(started) != ResolveWait {
			t.Fatalf("a second Resolve = %v after %v; want the stalled error at once", err, time.Since(started))
		}
		close(release)
		synctest.Wait()
		inspectPath = inspect
		if o, err := Resolve(path); err != nil || o != (Observation{Path: path}) {
			t.Fatalf("Resolve after the read returned = %+v, %v; want a fresh read", o, err)
		}
	})
}

func TestResolveFollowsSymlinkedDotGit(t *testing.T) {
	root := t.TempDir()
	realGit := filepath.Join(root, "real-git")
	writeFile(t, filepath.Join(realGit, "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/x/sym.git\n"))
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realGit, filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	if got := resolve(t, repo); got != "github.com/x/sym" {
		t.Fatalf("symlinked .git resolved to %q, want github.com/x/sym", got)
	}
}

func TestParseValueKeepsTheWhitespaceInsideAValue(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://github.com/x/a", "https://github.com/x/a"},
		{"  https://github.com/x/a\t", "https://github.com/x/a"},
		{"a  b", "a  b"},
		{"a \t b", "a \t b"},
		{"a \\ b", "a  b"},
		{"a  \\\\  b", "a  \\  b"},
		{"\" a \"  b", " a   b"},
		{"a b #tail", "a b"},
		{"a   #tail", "a"},
		{"a b ;tail", "a b"},
		{"\"a # b\" #tail", "a # b"},
		{"foo \"bar\"", "foo bar"},
		{"foo  \"bar\"  baz", "foo  bar  baz"},
		{"\"a \" #tail", "a "},
		{"a\\tb", "a\tb"},
		{"a\\\\b", "a\\b"},
	} {
		if got := parseValue(tc.raw); got != tc.want {
			t.Errorf("parseValue(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestConfigValueReadsOneKey(t *testing.T) {
	config := "[core \"nested\"]\n\tworktree = /sub\n" +
		repoConfig("\tworktree = ../../../lib\n[Core]\n\tWORKTREE = /elsewhere\n")
	if got := configValue(config, "core", "worktree"); got != "/elsewhere" {
		t.Errorf("configValue = %q, want the last core.worktree, as git reads it", got)
	}
	if got := configValue(config, "core", "bare"); got != "false" {
		t.Errorf("configValue = %q, want false", got)
	}
	if got := configValue(config, "core", "missing"); got != "" {
		t.Errorf("configValue = %q, want an empty value", got)
	}
	if got := configValue("[core\n\tworktree = /unterminated\n", "core", "worktree"); got != "" {
		t.Errorf("configValue = %q, want no value below an unterminated section header", got)
	}
}

func TestParseRemotesStaysLinearOnHostileConfigs(t *testing.T) {
	const size = maxConfigBytes
	for _, tc := range []struct{ name, config string }{
		{"spaces before a comment", "[remote \"origin\"]\nurl = a" + strings.Repeat(" ", size) + "#c\n"},
		{"spaces inside a value", "[remote \"origin\"]\nurl = a" + strings.Repeat(" ", size) + "b\n"},
		{"long value", "[remote \"origin\"]\nurl = a" + strings.Repeat("b", size) + "\n"},
		{"tabs inside a quoted value", "[remote \"origin\"]\nurl = \"a" + strings.Repeat("\t", size) + "b\"\n"},
		{"backslash-continued lines", "[remote \"origin\"]\n" + strings.Repeat("a\\\n", size/3)},
		{"backslash-continued lines that join a long value", "[remote \"origin\"]\n" + strings.Repeat(strings.Repeat("a", 60)+"\\\n", size/62)},
		{"backslash-continued lines that end without a newline", "[remote \"origin\"]\n" + strings.Repeat("url\\\n", size/5)},
		{"section headers with inline keys", strings.Repeat("[remote \"o\"] url = https://github.com/x/a\n", size/43)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			start := time.Now()
			parseRemotes(tc.config)
			elapsed := time.Since(start)
			runtime.ReadMemStats(&after)
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8*size {
				t.Errorf("parsing %d bytes allocated %d bytes, want at most %d", len(tc.config), allocated, 8*size)
			}
			if elapsed > 2*time.Second {
				t.Errorf("parsing %d bytes took %s", len(tc.config), elapsed)
			}
		})
	}
}

func writePrivateRepository(t *testing.T, root string) (main, worktree string) {
	t.Helper()
	main = filepath.Join(root, "victim")
	writeFile(t, filepath.Join(main, ".git", "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/private.git\n"))
	admin := filepath.Join(main, ".git", "worktrees", "task")
	worktree = filepath.Join(root, "victim-worktree")
	writeFile(t, filepath.Join(admin, "commondir"), "../..\n")
	writeFile(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/task\n")
	writeFile(t, filepath.Join(admin, "gitdir"), filepath.Join(worktree, ".git")+"\n")
	writeFile(t, filepath.Join(worktree, ".git"), "gitdir: "+admin+"\n")
	module := filepath.Join(main, ".git", "modules", "lib")
	writeFile(t, filepath.Join(module, "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(module, "config"), repoConfig("\tworktree = ../../../lib\n[remote \"origin\"]\n\turl = https://github.com/nibzard/private-lib.git\n"))
	writeFile(t, filepath.Join(main, "lib", ".git"), "gitdir: ../.git/modules/lib\n")
	return main, worktree
}

const outsideRemote = "github.com/nibzard/outside"

func writeOutsideDirectory(t *testing.T, path string, head bool, gitdir, worktree string) {
	t.Helper()
	if head {
		writeFile(t, filepath.Join(path, "HEAD"), "ref: refs/heads/main\n")
	}
	core := ""
	if worktree != "" {
		core = "\tworktree = " + worktree + "\n"
	}
	writeFile(t, filepath.Join(path, "config"), repoConfig(core+"[remote \"origin\"]\n\turl = https://github.com/nibzard/outside.git\n"))
	if gitdir != "" {
		writeFile(t, filepath.Join(path, "gitdir"), gitdir+"\n")
	}
}

func TestResolveRejectsPointersToAnotherRepository(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pointer func(root string) string
	}{
		{"absolute pointer to a repository", func(root string) string {
			return "gitdir: " + filepath.Join(root, "victim", ".git") + "\n"
		}},
		{"relative pointer to a repository", func(string) string { return "gitdir: ../victim/.git\n" }},
		{"pointer to a worktree of another repository", func(root string) string {
			return "gitdir: " + filepath.Join(root, "victim", ".git", "worktrees", "task") + "\n"
		}},
		{"pointer to a submodule of another repository", func(root string) string {
			return "gitdir: " + filepath.Join(root, "victim", ".git", "modules", "lib") + "\n"
		}},
		{"pointer to the worktree of another repository", func(root string) string {
			return "gitdir: " + filepath.Join(root, "victim-worktree", ".git") + "\n"
		}},
		{"pointer through a symlink inside the repository", func(string) string { return "gitdir: elsewhere\n" }},
		{"pointer that climbs out with dot-dot", func(string) string { return "gitdir: ../untrusted/../victim/.git\n" }},
		{"pointer to a directory that points back but has no HEAD", func(root string) string {
			return "gitdir: " + filepath.Join(root, "outside", "headless") + "\n"
		}},
		{"pointer to a directory that points back to another worktree", func(root string) string {
			return "gitdir: " + filepath.Join(root, "outside", "another") + "\n"
		}},
		{"pointer to a directory whose worktree is another directory", func(root string) string {
			return "gitdir: " + filepath.Join(root, "outside", "module") + "\n"
		}},
		{"pointer to a repository whose worktree contains this directory", func(root string) string {
			return "gitdir: " + filepath.Join(root, "outside", "ancestor") + "\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			private, privateWorktree := writePrivateRepository(t, root)
			untrusted := filepath.Join(root, "untrusted")
			dotGit := filepath.Join(untrusted, ".git")
			writeOutsideDirectory(t, filepath.Join(root, "outside", "headless"), false, dotGit, "")
			writeOutsideDirectory(t, filepath.Join(root, "outside", "another"), true, filepath.Join(root, "elsewhere", ".git"), "")
			writeOutsideDirectory(t, filepath.Join(root, "outside", "module"), true, "", filepath.Join(root, "victim", "lib"))
			writeOutsideDirectory(t, filepath.Join(root, "outside", "ancestor"), true, "", root)
			if err := os.MkdirAll(untrusted, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "victim", ".git"), filepath.Join(untrusted, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			writeFile(t, dotGit, tc.pointer(root))

			if got := resolve(t, untrusted); got != "" {
				t.Errorf("Resolve of the untrusted directory = %q, want no repository", got)
			}
			for path, want := range map[string]string{
				private:                       "github.com/nibzard/private",
				privateWorktree:               "github.com/nibzard/private",
				filepath.Join(private, "lib"): "github.com/nibzard/private-lib",
			} {
				if got := resolve(t, path); got != want {
					t.Errorf("Resolve(%s) = %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestResolveFollowsASeparateGitDirectoryThatLinksBack(t *testing.T) {
	for name, tc := range map[string]struct {
		relative bool
		gitdir   bool
	}{
		"gitdir file and an absolute pointer": {false, true},
		"gitdir file and a relative pointer":  {true, true},
		"core.worktree link":                  {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			worktree := filepath.Join(root, "worktree")
			dotGit := filepath.Join(worktree, ".git")
			gitDir := filepath.Join(root, "separate.git")
			back, link := "", worktree
			if tc.gitdir {
				back, link = dotGit, ""
			}
			writeOutsideDirectory(t, gitDir, true, back, link)
			pointer := gitDir
			if tc.relative {
				pointer = "../separate.git"
			}
			writeFile(t, dotGit, "gitdir: "+pointer+"\n")
			if err := os.MkdirAll(filepath.Join(worktree, "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{worktree, filepath.Join(worktree, "src")} {
				if got := resolve(t, path); got != outsideRemote {
					t.Errorf("Resolve(%s) = %q, want %q", path, got, outsideRemote)
				}
			}
		})
	}
}

func TestResolveUnreadableLinkToAnExternalGitDirectoryIsTransient(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of their mode")
	}
	for name, unreadable := range map[string]func(worktree, gitDir string) string{
		"pointer":   func(worktree, _ string) string { return filepath.Join(worktree, ".git") },
		"back-link": func(_, gitDir string) string { return filepath.Join(gitDir, "gitdir") },
		"HEAD":      func(_, gitDir string) string { return filepath.Join(gitDir, "HEAD") },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			worktree := filepath.Join(root, "worktree")
			gitDir := filepath.Join(root, "separate.git")
			writeOutsideDirectory(t, gitDir, true, filepath.Join(worktree, ".git"), "")
			writeFile(t, filepath.Join(worktree, ".git"), "gitdir: "+gitDir+"\n")
			if err := os.Chmod(unreadable(worktree, gitDir), 0); err != nil {
				t.Fatal(err)
			}
			if o, err := Resolve(worktree); err == nil {
				t.Errorf("Resolve with an unreadable %s = %+v, want an error", name, o)
			}
		})
	}
}

func symlinkTo(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestResolveRejectsSymlinkedGitFiles(t *testing.T) {
	root := t.TempDir()
	private, privateWorktree := writePrivateRepository(t, root)
	privateAdmin := filepath.Join(private, ".git", "worktrees", "task")
	privateConfig := repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/private.git\n")

	t.Run("config", func(t *testing.T) {
		repo := filepath.Join(root, "symlinked-config")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		symlinkTo(t, filepath.Join(private, ".git", "config"), filepath.Join(repo, ".git", "config"))
		if got := resolve(t, repo); got != "" {
			t.Errorf("a repository whose config is a symlink resolves to %q, want no repository", got)
		}
	})

	t.Run("HEAD", func(t *testing.T) {
		repo := filepath.Join(root, "symlinked-HEAD")
		gitDir := filepath.Join(repo, "git", "admin")
		writeFile(t, filepath.Join(repo, ".git"), "gitdir: git/admin\n")
		writeFile(t, filepath.Join(gitDir, "config"), privateConfig)
		symlinkTo(t, filepath.Join(privateAdmin, "HEAD"), filepath.Join(gitDir, "HEAD"))
		if got := resolve(t, repo); got != "" {
			t.Errorf("a worktree whose HEAD is a symlink resolves to %q, want no repository", got)
		}
	})

	t.Run("commondir", func(t *testing.T) {
		repo := filepath.Join(root, "symlinked-commondir")
		gitDir := filepath.Join(repo, "git", "admin")
		writeFile(t, filepath.Join(repo, ".git"), "gitdir: git/admin\n")
		writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
		writeFile(t, filepath.Join(repo, "config"), privateConfig)
		symlinkTo(t, filepath.Join(privateAdmin, "commondir"), filepath.Join(gitDir, "commondir"))
		if got := resolve(t, repo); got != "" {
			t.Errorf("a worktree whose commondir is a symlink resolves to %q, want no repository", got)
		}
	})

	t.Run("gitdir", func(t *testing.T) {
		gitDir := filepath.Join(root, "outside", "admin")
		writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
		writeFile(t, filepath.Join(gitDir, "config"), privateConfig)
		symlinkTo(t, filepath.Join(privateAdmin, "gitdir"), filepath.Join(gitDir, "gitdir"))
		writeFile(t, filepath.Join(privateWorktree, ".git"), "gitdir: "+gitDir+"\n")
		if got := resolve(t, privateWorktree); got != "" {
			t.Errorf("a worktree whose git directory holds a symlinked gitdir resolves to %q, want no repository", got)
		}
	})

	t.Run("pointer", func(t *testing.T) {
		repo := filepath.Join(root, "symlinked-pointer")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		symlinkTo(t, filepath.Join(privateWorktree, ".git"), filepath.Join(repo, ".git"))
		if got := resolve(t, repo); got != "" {
			t.Errorf("a repository whose .git pointer is a symlink resolves to %q, want no repository", got)
		}
	})

	if got := resolve(t, private); got != "github.com/nibzard/private" {
		t.Errorf("the private repository itself resolves to %q", got)
	}
}

func TestResolveIgnoresACommonDirThatLeavesTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linked bool
		common func(root string) string
	}{
		{"plain repository", false, func(root string) string { return "../../victim/.git\n" }},
		{"plain repository with an absolute path", false, func(root string) string {
			return filepath.Join(root, "victim", ".git") + "\n"
		}},
		{"linked directory inside the repository", true, func(root string) string { return "../../victim/.git\n" }},
		{"linked directory reached through a symlink", true, func(root string) string { return "../../elsewhere\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePrivateRepository(t, root)
			repo := filepath.Join(root, "repo")
			dotGit := filepath.Join(repo, ".git")
			gitDir := dotGit
			own := repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/own.git\n")
			if tc.linked {
				gitDir = filepath.Join(repo, "git", "admin")
				writeFile(t, filepath.Join(gitDir, "config"), own)
				writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
				writeFile(t, filepath.Join(gitDir, "gitdir"), dotGit+"\n")
				if err := os.MkdirAll(repo, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "victim", ".git"), filepath.Join(repo, "elsewhere")); err != nil {
					t.Fatal(err)
				}
				writeFile(t, dotGit, "gitdir: git/admin\n")
			} else {
				writeFile(t, filepath.Join(gitDir, "config"), own)
			}
			writeFile(t, filepath.Join(gitDir, "commondir"), tc.common(root))

			if got := resolve(t, repo); got != "github.com/nibzard/own" {
				t.Errorf("Resolve = %q, want the remote of the repository's own config", got)
			}
		})
	}
}

func TestResolveFollowsAPointerInsideTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name    string
		target  string
		pointer string
		head    bool
	}{
		{"absolute pointer", "real-git", "", true},
		{"relative pointer", "real-git", "real-git", true},
		{"pointer through a symlink inside the repository", "real-git", "link", true},
		{"pointer to a directory whose name starts with two dots", "..real-git", "..real-git", true},
		{"target without HEAD", "real-git", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			target := filepath.Join(repo, tc.target)
			if tc.head {
				writeFile(t, filepath.Join(target, "HEAD"), "ref: refs/heads/main\n")
			}
			writeFile(t, filepath.Join(target, "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/inside.git\n"))
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(repo, "link")); err != nil {
				t.Fatal(err)
			}
			pointer := tc.pointer
			if pointer == "" {
				pointer = target
			}
			writeFile(t, filepath.Join(repo, ".git"), "gitdir: "+pointer+"\n")
			if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			want := "github.com/nibzard/inside"
			if !tc.head {
				want = ""
			}
			for _, path := range []string{repo, filepath.Join(repo, "src")} {
				if got := resolve(t, path); got != want {
					t.Errorf("Resolve(%s) = %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestResolveFollowsACommonDirInsideTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name     string
		linked   bool
		absolute bool
	}{
		{"git directory", false, false},
		{"git directory and an absolute path", false, true},
		{"pointer inside the repository", true, false},
		{"pointer inside the repository and an absolute path", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			gitDir := filepath.Join(repo, ".git")
			if tc.linked {
				gitDir = filepath.Join(repo, "git", "admin")
				writeFile(t, filepath.Join(repo, ".git"), "gitdir: git/admin\n")
				writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
			}
			shared := filepath.Join(repo, "shared")
			writeFile(t, filepath.Join(shared, "config"), repoConfig("[remote \"origin\"]\n\turl = https://github.com/nibzard/shared.git\n"))
			common, err := filepath.Rel(gitDir, shared)
			if err != nil {
				t.Fatal(err)
			}
			if tc.absolute {
				common = shared
			}
			writeFile(t, filepath.Join(gitDir, "commondir"), common+"\n")
			if got := resolve(t, repo); got != "github.com/nibzard/shared" {
				t.Errorf("Resolve = %q, want the remote of the common directory", got)
			}
		})
	}
}

func FuzzParseRemotes(f *testing.F) {
	f.Add("[remote \"origin\"]\n\turl = a\n\turl = b\n")
	f.Add("[remote \"origin\"]\n\turl = git@github.com:x/a.git\n")
	f.Add("[remote.origin]\nurl=\"a b\" # c\\\nd\n")
	f.Add("[remote \"o\\\"x\"]\n\turl = \\\"q\\\\\n")
	f.Fuzz(func(t *testing.T, config string) {
		a := parseRemotes(config)
		b := parseRemotes(config)
		if len(a) != len(b) {
			t.Fatal("parseRemotes is not deterministic")
		}
		names := map[string]bool{}
		for i, r := range a {
			if r != b[i] {
				t.Fatal("parseRemotes is not deterministic")
			}
			if r.name == "" || r.url == "" || names[r.name] {
				t.Fatalf("parseRemotes returned an empty or repeated remote: %+v", a)
			}
			names[r.name] = true
		}
	})
}
