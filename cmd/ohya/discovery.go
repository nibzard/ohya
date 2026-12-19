package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/watch"
)

func discoverAgentSessionFiles(agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, []unreadablePath, error) {
	return discoverAgentSessionFilesCached(nil, agent, dirs, excludes, allowEmpty)
}

func discoverAgentSessionFilesCached(cache *discoveryCache, agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, []unreadablePath, error) {
	return discoverAgentSessionFilesAt(cache, agent, dirs, excludes, allowEmpty, time.Now())
}

func discoverAgentSessionFilesAt(cache *discoveryCache, agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool, now time.Time) ([]string, []string, []unreadablePath, error) {
	if cache == nil {
		cache = newDiscoveryCache()
	}
	var files, excluded []string
	var unreadable []unreadablePath
	visited := 0
	for _, d := range dirs {
		found, skipped, err := cache.walkRoot(agent, d.dir, now, &visited)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) || !(d.optional || allowEmpty) {
				unreadable = append(unreadable, unreadablePath{path: d.dir, err: err})
			}
			continue
		}
		files = append(files, found...)
		unreadable = append(unreadable, skipped...)
	}
	if len(excludes) > 0 {
		dirCache := make(dirEvalCache)
		kept := files[:0]
		for _, p := range files {
			match, err := excludes.matchRegular(p, dirCache)
			if err != nil {
				return nil, nil, nil, err
			}
			if match {
				excluded = append(excluded, p)
				continue
			}
			kept = append(kept, p)
		}
		files = kept
	}
	if len(cache.dirs) > visited*2+64 {
		clear(cache.dirs)
	}
	return files, excluded, unreadable, nil
}

type unreadablePath struct {
	path string
	err  error
}

func (p unreadablePath) String() string {
	if errors.Is(p.err, fs.ErrNotExist) {
		return fmt.Sprintf("session directory %s does not exist", p.path)
	}
	var pathErr *fs.PathError
	if errors.As(p.err, &pathErr) {
		return fmt.Sprintf("cannot read %s: %v", p.path, pathErr.Err)
	}
	return fmt.Sprintf("cannot read %s: %v", p.path, p.err)
}

type skipReport struct {
	agent         string
	stderr        io.Writer
	observer      observe.Observer
	reported      map[string]unreadablePath
	refreshFailed int
}

func newSkipReport(agent string, stderr io.Writer, observer observe.Observer) *skipReport {
	return &skipReport{agent: agent, stderr: stderr, observer: observer, reported: map[string]unreadablePath{}}
}

func (s *skipReport) refresh(ctx context.Context, refresh func(context.Context) int) int {
	s.refreshFailed = 0
	if refresh != nil {
		s.refreshFailed = refresh(ctx)
	}
	return s.refreshFailed
}

func (s *skipReport) recordUnreadable(paths []unreadablePath) int {
	current := make(map[string]unreadablePath, len(paths))
	for _, p := range paths {
		problem := p.String()
		_, repeated := current[problem]
		current[problem] = p
		if _, seen := s.reported[problem]; !seen && !repeated {
			fmt.Fprintf(s.stderr, "ohya: %s: %s; ohya reads it again on a later pass\n", s.agent, problem)
		}
	}
	var recovered []string
	for problem, p := range s.reported {
		if _, still := current[problem]; !still {
			recovered = append(recovered, p.path)
		}
	}
	slices.Sort(recovered)
	for _, path := range recovered {
		fmt.Fprintf(s.stderr, "ohya: %s: reads %s again\n", s.agent, path)
	}
	s.reported = current
	s.observer.Add("discovery_errors", uint64(len(current)), "read")
	s.observer.Set("source_refresh_failures", float64(s.refreshFailed+len(current)), s.agent)
	return len(current)
}

type cachedDirChild struct {
	path  string
	isDir bool
}

type cachedSessionDir struct {
	stamp    watch.DirStamp
	children []cachedDirChild
}

type discoveryCache struct {
	dirs map[string]cachedSessionDir
}

func newDiscoveryCache() *discoveryCache {
	return &discoveryCache{dirs: map[string]cachedSessionDir{}}
}

func isSkippedSessionDir(agent, name string) bool {
	return agent == antigravity.AgentName && antigravity.IsMirrorDir(name)
}

func isAgentSessionFile(agent, path string) bool {
	if !strings.HasSuffix(path, ".jsonl") {
		return false
	}
	if agent == antigravity.AgentName {
		return antigravity.IsTranscriptFile(path)
	}
	return true
}

func linkTargetMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)
}

func (c *discoveryCache) walkRoot(agent, root string, now time.Time, visited *int) (files []string, unreadable []unreadablePath, err error) {
	_, err = c.walkDir(agent, root, true, now, &files, &unreadable, visited, nil)
	if err != nil {
		return nil, nil, err
	}
	return files, unreadable, nil
}

func (c *discoveryCache) walkDir(agent, dir string, isRoot bool, now time.Time, files *[]string, unreadable *[]unreadablePath, visited *int, ancestors []fs.FileInfo) (vanished bool, err error) {
	skip := func(err error) (bool, error) {
		if isRoot {
			return false, err
		}
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		*unreadable = append(*unreadable, unreadablePath{path: dir, err: err})
		return false, nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return skip(err)
	}
	if !info.IsDir() {
		if isRoot && info.Mode().IsRegular() && isAgentSessionFile(agent, dir) {
			*files = append(*files, dir)
		}
		return false, nil
	}
	for _, ancestor := range ancestors {
		if os.SameFile(ancestor, info) {
			return false, nil
		}
	}
	if !isRoot && isSkippedSessionDir(agent, info.Name()) {
		return false, nil
	}
	*visited++
	ancestors = append(ancestors, info)
	stamp, ok := watch.StatDirStamp(info)
	if ok && stamp.StableAt(now) {
		if cached, hit := c.dirs[dir]; hit && cached.stamp == stamp {
			mark, skippedMark := len(*files), len(*unreadable)
			stale := false
			for _, child := range cached.children {
				if !child.isDir {
					*files = append(*files, child.path)
					continue
				}
				gone, err := c.walkDir(agent, child.path, false, now, files, unreadable, visited, ancestors)
				if err != nil {
					return false, err
				}
				if gone {
					stale = true
					break
				}
			}
			if !stale {
				return false, nil
			}
			*files = (*files)[:mark]
			*unreadable = (*unreadable)[:skippedMark]
			delete(c.dirs, dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return skip(err)
	}
	var children []cachedDirChild
	cacheable := ok && stamp.StableAt(now)
	if cacheable {
		children = make([]cachedDirChild, 0, len(entries))
	}
	for _, d := range entries {
		name := d.Name()
		sub := filepath.Join(dir, name)
		isDir, isRegular := d.IsDir(), d.Type().IsRegular()
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := os.Stat(sub)
			if err != nil {
				if !linkTargetMissing(err) {
					*unreadable = append(*unreadable, unreadablePath{path: sub, err: err})
				}
				continue
			}
			isDir, isRegular = resolved.IsDir(), resolved.Mode().IsRegular()
		}
		if isDir {
			if isSkippedSessionDir(agent, name) {
				continue
			}
			if cacheable {
				children = append(children, cachedDirChild{path: sub, isDir: true})
			}
			if _, err := c.walkDir(agent, sub, false, now, files, unreadable, visited, ancestors); err != nil {
				return false, err
			}
			continue
		}
		if !isRegular || !isAgentSessionFile(agent, sub) {
			continue
		}
		if cacheable {
			children = append(children, cachedDirChild{path: sub, isDir: false})
		}
		*files = append(*files, sub)
	}
	if cacheable {
		c.dirs[dir] = cachedSessionDir{stamp: stamp, children: children}
	} else {
		delete(c.dirs, dir)
	}
	return false, nil
}

func excludedPathSet(paths []string) map[string]bool {
	set := make(map[string]bool, len(paths))
	dirCache := make(dirEvalCache)
	for _, p := range paths {
		for _, form := range dirCache.regularPathForms(p) {
			set[form] = true
		}
	}
	return set
}
