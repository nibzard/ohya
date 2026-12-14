package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	if cache == nil {
		cache = newDiscoveryCache()
	}
	var files, excluded []string
	visited := 0
	for _, d := range dirs {
		found, err := cache.walkRoot(agent, d.dir, now, &visited)
		if errors.Is(err, os.ErrNotExist) && (d.optional || allowEmpty) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, found...)
	}
	if len(excludes) > 0 {
		dirCache := make(dirEvalCache)
		kept := files[:0]
		for _, p := range files {
			match, err := excludes.matchRegular(p, dirCache)
			if err != nil {
				return nil, nil, err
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

func linkTargetMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)
}

func (c *discoveryCache) walkRoot(agent, root string, now time.Time, visited *int) ([]string, error) {
	var files []string
	err := c.walkDir(agent, root, true, now, &files, visited, nil)
	if err != nil {
		return nil, err
	}
	return files, nil
}

func (c *discoveryCache) walkDir(agent, dir string, isRoot bool, now time.Time, files *[]string, visited *int, ancestors []fs.FileInfo) error {
	info, err := os.Stat(dir)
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
	for _, ancestor := range ancestors {
		if os.SameFile(ancestor, info) {
			return nil
		}
	}
	if !isRoot && isSkippedSessionDir(agent, info.Name()) {
		return nil
	}
	*visited++
	ancestors = append(ancestors, info)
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
				if err := c.walkDir(agent, child.path, false, now, files, visited, ancestors); err != nil {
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
		sub := filepath.Join(dir, name)
		isDir, isRegular := d.IsDir(), d.Type().IsRegular()
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := os.Stat(sub)
			if err != nil {
				if linkTargetMissing(err) {
					continue
				}
				return fmt.Errorf("discover %s: %w", sub, err)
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
			if err := c.walkDir(agent, sub, false, now, files, visited, ancestors); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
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
	return nil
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
