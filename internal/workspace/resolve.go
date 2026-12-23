package workspace

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const maxConfigBytes = 1 << 20

const maxPointerBytes = 4 << 10

const MaxRepoBytes = 1024

const MaxPathBytes = 4096

type Observation struct {
	Path string
	Repo string
}

type repository struct {
	root   string
	gitDir string
	linked bool
}

func PathProblem(path string) error {
	switch {
	case path == "":
		return errors.New("empty path")
	case len(path) > MaxPathBytes:
		return fmt.Errorf("path of %d bytes exceeds %d", len(path), MaxPathBytes)
	case !utf8.ValidString(path) || strings.ContainsRune(path, 0):
		return errors.New("path is not valid text")
	}
	return nil
}

const ResolveWait = 5 * time.Second

var ErrStalled = errors.New("workspace: the file system is stalled")

var inspectPath = inspect

func Resolve(path string) (Observation, error) {
	none := Observation{Path: path}
	if problem := PathProblem(path); problem != nil {
		return none, fmt.Errorf("workspace: resolve %q: %w", path, problem)
	}
	if !filepath.IsAbs(path) {
		return none, nil
	}
	return waitWithin(path, ResolveWait, func() (Observation, error) { return inspectPath(path) })
}

type readCall struct {
	done     chan struct{}
	deadline time.Time
	obs      Observation
	err      error
}

var inflight struct {
	sync.Mutex
	calls map[string]*readCall
}

func waitWithin(path string, wait time.Duration, work func() (Observation, error)) (Observation, error) {
	stalled := Observation{Path: path}
	inflight.Lock()
	call := inflight.calls[path]
	if call == nil {
		call = &readCall{done: make(chan struct{}), deadline: time.Now().Add(wait)}
		if inflight.calls == nil {
			inflight.calls = map[string]*readCall{}
		}
		inflight.calls[path] = call
		go func() {
			call.obs, call.err = work()
			inflight.Lock()
			delete(inflight.calls, path)
			inflight.Unlock()
			close(call.done)
		}()
	}
	inflight.Unlock()
	remaining := time.Until(call.deadline)
	if remaining <= 0 {
		return stalled, fmt.Errorf("workspace: resolve %q: %w: an earlier read is still blocked", path, ErrStalled)
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-call.done:
		return call.obs, call.err
	case <-timer.C:
		return stalled, fmt.Errorf("workspace: resolve %q: %w: no answer within %s", path, ErrStalled, wait)
	}
}

func inspect(path string) (Observation, error) {
	none := Observation{Path: path}
	if _, err := os.Stat(path); err != nil {
		if gone(err) {
			return none, nil
		}
		return none, fmt.Errorf("workspace: %s: %w", path, err)
	}
	repo, err := findGitDir(filepath.Clean(path))
	if err != nil || repo == nil {
		return none, err
	}
	config, err := readBounded(filepath.Join(repo.commonDir(), "config"), maxConfigBytes)
	switch {
	case absent(err):
		return none, nil
	case err != nil:
		return none, fmt.Errorf("workspace: %s: read git config: %w", path, err)
	}
	if repo := repoFromRemote(remoteURL(parseRemotes(string(config)))); len(repo) <= MaxRepoBytes {
		none.Repo = repo
	}
	return none, nil
}

func findGitDir(start string) (*repository, error) {
	for dir := start; ; {
		dotGit := filepath.Join(dir, ".git")
		info, err := os.Stat(dotGit)
		switch {
		case err == nil && info.IsDir():
			return &repository{root: dir, gitDir: dotGit}, nil
		case err == nil && info.Mode().IsRegular():
			gitDir, err := pointedGitDir(dir, dotGit)
			if err != nil || gitDir == "" {
				return nil, err
			}
			return &repository{root: dir, gitDir: gitDir, linked: true}, nil
		case err != nil && !gone(err):
			return nil, fmt.Errorf("workspace: inspect %s: %w", dotGit, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, nil
		}
		dir = parent
	}
}

func pointedGitDir(root, dotGit string) (string, error) {
	data, err := readBounded(dotGit, maxPointerBytes)
	switch {
	case absent(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("workspace: read %s: %w", dotGit, err)
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	target = strings.TrimSpace(target)
	if !ok || target == "" {
		return "", nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	gitDir := filepath.Clean(target)
	if !within(root, gitDir) {
		back, err := pointsBack(gitDir, dotGit)
		if err != nil || !back {
			return "", err
		}
	}
	head := filepath.Join(gitDir, "HEAD")
	_, err = readBounded(head, maxPointerBytes)
	switch {
	case absent(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("workspace: read %s: %w", head, err)
	}
	return gitDir, nil
}

func pointsBack(gitDir, dotGit string) (bool, error) {
	worktree := filepath.Dir(dotGit)
	back, err := readBounded(filepath.Join(gitDir, "gitdir"), maxPointerBytes)
	switch {
	case err == nil:
		target := strings.TrimSpace(string(back))
		if !filepath.IsAbs(target) {
			target = filepath.Join(gitDir, target)
		}
		return samePath(target, dotGit) || samePath(target, worktree), nil
	case !absent(err):
		return false, fmt.Errorf("workspace: read %s: %w", filepath.Join(gitDir, "gitdir"), err)
	}
	config, err := readBounded(filepath.Join(gitDir, "config"), maxConfigBytes)
	switch {
	case absent(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("workspace: read %s: %w", filepath.Join(gitDir, "config"), err)
	}
	target := configValue(string(config), "core", "worktree")
	if target == "" {
		return false, nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(gitDir, target)
	}
	return samePath(target, worktree), nil
}

func (r *repository) commonDir() string {
	data, err := readBounded(filepath.Join(r.gitDir, "commondir"), maxPointerBytes)
	common := strings.TrimSpace(string(data))
	if err != nil || common == "" {
		return r.gitDir
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(r.gitDir, common)
	}
	common = filepath.Clean(common)
	worktrees := filepath.Join(common, "worktrees")
	if within(r.root, common) || (r.linked && samePath(filepath.Dir(r.gitDir), worktrees)) {
		return common
	}
	return r.gitDir
}

func remoteURL(remotes []remote) string {
	for _, r := range remotes {
		if r.name == "origin" {
			return r.url
		}
	}
	if len(remotes) == 1 {
		return remotes[0].url
	}
	return ""
}

func repoFromRemote(url string) string {
	if strings.HasPrefix(url, "/") || strings.HasPrefix(url, ".") ||
		strings.HasPrefix(url, "~") || strings.HasPrefix(strings.ToLower(url), "file:") {
		return ""
	}
	return NormalizeRemote(url)
}

var errTooLarge = errors.New("workspace: file exceeds its size bound")

var errNotRegular = errors.New("workspace: path is not a regular file")

func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errNotRegular
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errTooLarge
	}
	return data, nil
}

func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

func absent(err error) bool {
	return gone(err) || errors.Is(err, errTooLarge) || errors.Is(err, errNotRegular)
}

func samePath(a, b string) bool {
	x, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	y, err := filepath.EvalSymlinks(b)
	return err == nil && x == y
}

func within(base, path string) bool {
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realBase, realPath)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
