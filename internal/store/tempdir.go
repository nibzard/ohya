package store

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const sqliteTempDirPrefix = "ohya-sqlite-"

var (
	sqliteTempDirOnce sync.Once
	sqliteTempDirPath string
	sqliteTempDirErr  error
)

func SQLiteTempDir() (string, error) {
	sqliteTempDirOnce.Do(func() {
		removeStaleSQLiteTempDirs()
		name := fmt.Sprintf("%s%d", sqliteTempDirPrefix, os.Getpid())
		sqliteTempDirPath, sqliteTempDirErr = createSQLiteTempDir(name, sqliteTempDirParents())
		if sqliteTempDirErr == nil {
			if err := os.Setenv("SQLITE_TMPDIR", sqliteTempDirPath); err != nil {
				sqliteTempDirErr = fmt.Errorf("store: select the SQLite temporary directory: %w", err)
			}
		}
	})
	return sqliteTempDirPath, sqliteTempDirErr
}

func createSQLiteTempDir(name string, parents []string) (string, error) {
	var first error
	for _, parent := range parents {
		dir := filepath.Join(parent, name)
		err := os.Mkdir(dir, 0700)
		if errors.Is(err, fs.ErrExist) {
			err = reuseSQLiteTempDir(dir)
		}
		if err == nil {
			return dir, nil
		}
		if first == nil {
			first = fmt.Errorf("store: create the SQLite temporary directory: %w", err)
		}
	}
	return "", first
}

func sqliteTempDirParents() []string {
	parents := []string{os.TempDir()}
	for _, parent := range []string{"/var/tmp", "/usr/tmp", "/tmp"} {
		if parent != parents[0] {
			parents = append(parents, parent)
		}
	}
	return parents
}

func reuseSQLiteTempDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || owner.Uid != uint32(os.Getuid()) || info.Mode().Perm() != 0700 {
		return fmt.Errorf("%s is not a private directory of this user", dir)
	}
	return nil
}

func removeStaleSQLiteTempDirs() {
	for _, parent := range sqliteTempDirParents() {
		removeStaleSQLiteTempDirsIn(parent, processAlive)
	}
}

func removeStaleSQLiteTempDirsIn(parent string, alive func(string) bool) {
	for _, dir := range staleSQLiteTempDirsIn(parent, alive, uint32(os.Getuid())) {
		_ = os.RemoveAll(dir)
	}
}

func staleSQLiteTempDirsIn(parent string, alive func(string) bool, user uint32) []string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	var stale []string
	for _, entry := range entries {
		pid, ok := strings.CutPrefix(entry.Name(), sqliteTempDirPrefix)
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.IsDir() {
			continue
		}
		owner, isOwner := info.Sys().(*syscall.Stat_t)
		if !isOwner || owner.Uid != user || alive(pid) {
			continue
		}
		stale = append(stale, filepath.Join(parent, entry.Name()))
	}
	return stale
}

func processAlive(pid string) bool {
	id, err := strconv.Atoi(pid)
	if err != nil {
		return true
	}
	if id < 1 || int64(id) > math.MaxInt32 {
		return false
	}
	err = syscall.Kill(id, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
