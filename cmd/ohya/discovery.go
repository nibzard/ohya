package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/watch"
)

func discoverSessionFiles(dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, error) {
	return discoverAgentSessionFiles("", dirs, excludes, allowEmpty)
}

func discoverAgentSessionFiles(agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, error) {
	return discoverAgentSessionFilesCached(nil, agent, dirs, excludes, allowEmpty)
}

func discoverAgentSessionFilesCached(cache *discoveryCache, agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool) ([]string, []string, error) {
	return discoverAgentSessionFilesAt(cache, agent, dirs, excludes, allowEmpty, time.Now())
}

func discoverAgentSessionFilesAt(cache *discoveryCache, agent string, dirs []agentDir, excludes excludeGlobs, allowEmpty bool, now time.Time) ([]string, []string, error) {
	var files []string
	var excluded []string
	visited := 0
	for _, d := range dirs {
		var found, skipped []string
		var err error
		if cache != nil && len(excludes) == 0 {
			found, err = cache.walkRoot(agent, d.dir, now, &visited)
		} else {
			found, skipped, err = walkSessionFiles(agent, d.dir, excludes)
		}
		if errors.Is(err, os.ErrNotExist) && (d.optional || allowEmpty) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, found...)
		excluded = append(excluded, skipped...)
	}
	if cache != nil && len(cache.dirs) > visited*2+64 {
		clear(cache.dirs)
	}
	return files, excluded, nil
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

func (c *discoveryCache) walkRoot(agent, root string, now time.Time, visited *int) ([]string, error) {
	var files []string
	err := c.walkDir(agent, root, true, now, &files, visited)
	if err != nil {
		return nil, err
	}
	return files, nil
}

func (c *discoveryCache) walkDir(agent, dir string, isRoot bool, now time.Time, files *[]string, visited *int) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if isRoot && errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("session directory %s does not exist: %w", dir, fs.ErrNotExist)
		}
		return fmt.Errorf("discover %s: %w", dir, err)
	}
	if !info.IsDir() {
		if isRoot && info.Mode().IsRegular() && isAgentSessionFile(agent, dir) {
			*files = append(*files, dir)
		}
		return nil
	}
	if !isRoot && isSkippedSessionDir(agent, info.Name()) {
		return nil
	}
	*visited++
	stamp, ok := watch.StatDirStamp(info)
	if ok && stamp.StableAt(now) {
		if cached, hit := c.dirs[dir]; hit && cached.stamp == stamp {
			mark := len(*files)
			stale := false
			for _, child := range cached.children {
				if !child.isDir {
					*files = append(*files, child.path)
					continue
				}
				if err := c.walkDir(agent, child.path, false, now, files, visited); err != nil {
					if errors.Is(err, os.ErrNotExist) {
						stale = true
						break
					}
					return err
				}
			}
			if !stale {
				return nil
			}
			*files = (*files)[:mark]
			delete(c.dirs, dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if isRoot && errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("session directory %s does not exist: %w", dir, fs.ErrNotExist)
		}
		return fmt.Errorf("discover %s: %w", dir, err)
	}
	var children []cachedDirChild
	cacheable := ok && stamp.StableAt(now)
	if cacheable {
		children = make([]cachedDirChild, 0, len(entries))
	}
	for _, d := range entries {
		name := d.Name()
		if d.IsDir() {
			if isSkippedSessionDir(agent, name) {
				continue
			}
			sub := filepath.Join(dir, name)
			if cacheable {
				children = append(children, cachedDirChild{path: sub, isDir: true})
			}
			if err := c.walkDir(agent, sub, false, now, files, visited); err != nil {
				return err
			}
			continue
		}
		if !d.Type().IsRegular() {
			continue
		}
		p := filepath.Join(dir, name)
		if !isAgentSessionFile(agent, p) {
			continue
		}
		if cacheable {
			children = append(children, cachedDirChild{path: p, isDir: false})
		}
		*files = append(*files, p)
	}
	if cacheable {
		c.dirs[dir] = cachedSessionDir{stamp: stamp, children: children}
	} else {
		delete(c.dirs, dir)
	}
	return nil
}

func walkSessionFiles(agent, root string, excludes excludeGlobs) ([]string, []string, error) {
	var files []string
	var excluded []string
	dirCache := make(dirEvalCache)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("discover %s: %w", p, err)
		}
		if d.IsDir() && p != root && isSkippedSessionDir(agent, d.Name()) {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() || !isAgentSessionFile(agent, p) {
			return nil
		}
		match, err := excludes.matchRegular(p, dirCache)
		if err != nil {
			return err
		}
		if match {
			excluded = append(excluded, p)
			return nil
		}
		files = append(files, p)
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("session directory %s does not exist: %w", root, fs.ErrNotExist)
	}
	if err != nil {
		return nil, nil, err
	}
	return files, excluded, nil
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
