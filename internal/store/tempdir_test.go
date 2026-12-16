package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const tempDirTestName = sqliteTempDirPrefix + "424242"

func mkdirWithMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("not a directory"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func assertPrivateTempDir(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	uid := int64(-1)
	if owner, ok := info.Sys().(*syscall.Stat_t); ok {
		uid = int64(owner.Uid)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || uid != int64(os.Getuid()) {
		t.Fatalf("%s: directory %t, mode %04o, owner %d; want a directory of this user (%d) with mode 0700",
			path, info.IsDir(), info.Mode().Perm(), uid, os.Getuid())
	}
}

func TestCreateSQLiteTempDirUsesTheFirstParent(t *testing.T) {
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	for _, parent := range []string{first, second} {
		mkdirWithMode(t, parent, 0755)
	}

	dir, err := createSQLiteTempDir(tempDirTestName, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(first, tempDirTestName) {
		t.Fatalf("createSQLiteTempDir returned %s; want the directory under the first parent %s", dir, first)
	}
	assertPrivateTempDir(t, dir)
	if _, err := os.Stat(filepath.Join(second, tempDirTestName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the second parent holds %s too: %v", tempDirTestName, err)
	}
}

func TestCreateSQLiteTempDirTriesTheNextParentAfterAFailure(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, path string){
		"missing parent":   func(*testing.T, string) {},
		"parent is a file": func(t *testing.T, path string) { writeFile(t, path, 0600) },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			failing := filepath.Join(root, "failing")
			plant(t, failing)
			usable := filepath.Join(root, "usable")
			mkdirWithMode(t, usable, 0700)

			dir, err := createSQLiteTempDir(tempDirTestName, []string{failing, usable})
			if err != nil || dir != filepath.Join(usable, tempDirTestName) {
				t.Fatalf("createSQLiteTempDir = %s, %v; want the directory under the next parent %s", dir, err, usable)
			}
			assertPrivateTempDir(t, dir)
		})
	}
}

func TestCreateSQLiteTempDirReportsTheFirstFailure(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	file := filepath.Join(root, "file")
	writeFile(t, file, 0600)

	_, err := createSQLiteTempDir(tempDirTestName, []string{missing, file})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v; want the error of the first parent wrapped", err)
	}
	if err == nil || !strings.Contains(err.Error(), filepath.Join(missing, tempDirTestName)) ||
		strings.Contains(err.Error(), filepath.Join(file, tempDirTestName)) {
		t.Fatalf("err = %v; want it to name the first parent %s only", err, missing)
	}

	loose := []string{filepath.Join(root, "loose-a"), filepath.Join(root, "loose-b")}
	for _, parent := range loose {
		mkdirWithMode(t, parent, 0755)
		mkdirWithMode(t, filepath.Join(parent, tempDirTestName), 0755)
	}
	_, err = createSQLiteTempDir(tempDirTestName, loose)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(loose[0], tempDirTestName)+" is not a private directory of this user") ||
		strings.Contains(err.Error(), loose[1]) {
		t.Fatalf("err = %v; want the refusal of the first parent %s only", err, loose[0])
	}
}

func TestCreateSQLiteTempDirReusesAPrivateDirectoryOfThisUser(t *testing.T) {
	parent := t.TempDir()
	existing := filepath.Join(parent, tempDirTestName)
	mkdirWithMode(t, existing, 0700)
	left, err := os.CreateTemp(existing, "left-")
	if err != nil {
		t.Fatal(err)
	}
	left.Close()

	dir, err := createSQLiteTempDir(tempDirTestName, []string{parent})
	if err != nil || dir != existing {
		t.Fatalf("createSQLiteTempDir = %s, %v; want the existing private directory %s", dir, err, existing)
	}
	if _, err := os.Stat(left.Name()); err != nil {
		t.Fatalf("the reused directory was replaced: %v", err)
	}
}

func TestCreateSQLiteTempDirRefusesWhatIsNotAPrivateDirectoryOfThisUser(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path string)
	}{
		{"a directory with wider permissions", func(t *testing.T, path string) { mkdirWithMode(t, path, 0755) }},
		{"a directory for every user", func(t *testing.T, path string) { mkdirWithMode(t, path, 0777) }},
		{"a regular file", func(t *testing.T, path string) { writeFile(t, path, 0600) }},
		{"an executable regular file", func(t *testing.T, path string) { writeFile(t, path, 0700) }},
		{"a symlink to a private directory of this user", func(t *testing.T, path string) {
			target := path + "-target"
			mkdirWithMode(t, target, 0700)
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"a dangling symlink", func(t *testing.T, path string) {
			if err := os.Symlink(path+"-absent", path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
			for _, parent := range []string{first, second} {
				mkdirWithMode(t, parent, 0700)
			}
			planted := filepath.Join(first, tempDirTestName)
			tc.plant(t, planted)
			before, err := os.Lstat(planted)
			if err != nil {
				t.Fatal(err)
			}

			dir, err := createSQLiteTempDir(tempDirTestName, []string{first, second})
			if err != nil || dir != filepath.Join(second, tempDirTestName) {
				t.Fatalf("createSQLiteTempDir = %s, %v; want the directory under the next parent %s", dir, err, second)
			}
			after, err := os.Lstat(planted)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("the planted entry %s is gone or changed: %v", planted, err)
			}

			_, err = createSQLiteTempDir(tempDirTestName, []string{first})
			if err == nil || !strings.Contains(err.Error(), planted+" is not a private directory of this user") {
				t.Fatalf("err = %v; want %s refused as not private", err, planted)
			}
		})
	}
}

func TestRemoveStaleSQLiteTempDirsRemovesTheDirectoriesOfDeadProcesses(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	mkdirWithMode(t, target, 0700)
	for _, name := range []string{sqliteTempDirPrefix + "11", sqliteTempDirPrefix + "22", "unrelated"} {
		mkdirWithMode(t, filepath.Join(parent, name), 0700)
	}
	file := filepath.Join(parent, sqliteTempDirPrefix+"44")
	writeFile(t, file, 0600)
	link := filepath.Join(parent, sqliteTempDirPrefix+"55")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	var asked []string
	removeStaleSQLiteTempDirsIn(parent, func(pid string) bool {
		asked = append(asked, pid)
		return pid == "22"
	})

	slices.Sort(asked)
	if !slices.Equal(asked, []string{"11", "22"}) {
		t.Fatalf("the alive function saw %v; want the pid part of each ohya-sqlite directory", asked)
	}
	if _, err := os.Lstat(filepath.Join(parent, sqliteTempDirPrefix+"11")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the directory of the dead process 11 is still there: %v", err)
	}
	for _, kept := range []string{sqliteTempDirPrefix + "22", "unrelated", sqliteTempDirPrefix + "44", sqliteTempDirPrefix + "55", "target"} {
		if _, err := os.Lstat(filepath.Join(parent, kept)); err != nil {
			t.Errorf("%s was removed: %v", kept, err)
		}
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("the symlink %s now points to %q, %v; want %s", link, got, err, target)
	}
}

func TestRemoveStaleSQLiteTempDirsToleratesAMissingParent(t *testing.T) {
	asked := false
	removeStaleSQLiteTempDirsIn(filepath.Join(t.TempDir(), "absent"), func(string) bool {
		asked = true
		return false
	})
	if asked {
		t.Fatal("the alive function ran for a parent that does not exist")
	}
}

func TestProcessAlive(t *testing.T) {
	for pid, want := range map[string]bool{
		"1":                         true,
		strconv.Itoa(os.Getpid()):   true,
		"":                          true,
		"session":                   true,
		"12x":                       true,
		"-1":                        false,
		"0":                         false,
		strconv.Itoa(math.MaxInt32): false,
		"4294967296":                false,
		"4294967298":                false,
		"-4294967295":               false,
	} {
		if got := processAlive(pid); got != want {
			t.Errorf("processAlive(%q) = %t, want %t", pid, got, want)
		}
	}
}

func TestStaleSQLiteTempDirsAreTheDirectoriesOfDeadProcessesOfOneUser(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	mkdirWithMode(t, target, 0700)
	for _, name := range []string{sqliteTempDirPrefix + "11", sqliteTempDirPrefix + "22", sqliteTempDirPrefix + "loose", "unrelated"} {
		mkdirWithMode(t, filepath.Join(parent, name), 0700)
	}
	file := filepath.Join(parent, sqliteTempDirPrefix+"44")
	writeFile(t, file, 0600)
	link := filepath.Join(parent, sqliteTempDirPrefix+"55")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	alive := func(pid string) bool { return pid == "22" }

	thisUser := uint32(os.Getuid())
	if got, want := staleSQLiteTempDirsIn(parent, alive, thisUser),
		[]string{filepath.Join(parent, sqliteTempDirPrefix+"11"), filepath.Join(parent, sqliteTempDirPrefix+"loose")}; !slices.Equal(got, want) {
		t.Fatalf("stale directories of this user = %v; want %v", got, want)
	}
	if got := staleSQLiteTempDirsIn(parent, alive, thisUser+1); len(got) != 0 {
		t.Fatalf("stale directories of another user = %v; want none", got)
	}
}

func TestSQLiteTempDirParentsStartAtTheSystemTemporaryDirectory(t *testing.T) {
	parents := sqliteTempDirParents()
	if len(parents) == 0 || parents[0] != filepath.Clean(os.TempDir()) {
		t.Fatalf("the parents of the SQLite temporary directory are %v; want %s first", parents, filepath.Clean(os.TempDir()))
	}
	t.Setenv("TMPDIR", "/var/tmp")
	if got, want := sqliteTempDirParents(), []string{"/var/tmp", "/usr/tmp", "/tmp"}; !slices.Equal(got, want) {
		t.Fatalf("with TMPDIR=/var/tmp the parents of the SQLite temporary directory are %v; want %v, each once", got, want)
	}
}

func TestSQLiteTempDirIsOnePrivateDirectoryOfThisProcess(t *testing.T) {
	dir, err := SQLiteTempDir()
	if err != nil {
		t.Fatal(err)
	}
	again, err := SQLiteTempDir()
	if err != nil || again != dir {
		t.Fatalf("SQLiteTempDir returned %s, %v after %s; want the same path", again, err, dir)
	}
	if want := fmt.Sprintf("%s%d", sqliteTempDirPrefix, os.Getpid()); filepath.Base(dir) != want {
		t.Fatalf("the SQLite temporary directory is named %s; want %s", filepath.Base(dir), want)
	}
	if !slices.Contains(sqliteTempDirParents(), filepath.Dir(dir)) {
		t.Fatalf("the SQLite temporary directory %s is under none of %v", dir, sqliteTempDirParents())
	}
	assertPrivateTempDir(t, dir)
	if got := os.Getenv("SQLITE_TMPDIR"); got != dir {
		t.Fatalf("SQLITE_TMPDIR = %q; want the SQLite temporary directory %s", got, dir)
	}
}

func TestSQLiteTempDirIsCreatedAgainAfterRemoval(t *testing.T) {
	dir, err := SQLiteTempDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Skipf("remove %s: %v", dir, err)
	}
	again, err := SQLiteTempDir()
	if err != nil || again != dir {
		t.Fatalf("SQLiteTempDir returned %s, %v after the removal of %s; want the same path again", again, err, dir)
	}
	assertPrivateTempDir(t, dir)
	if got := os.Getenv("SQLITE_TMPDIR"); got != dir {
		t.Fatalf("SQLITE_TMPDIR = %q; want the SQLite temporary directory %s", got, dir)
	}
}

func TestSQLiteTempDirMovesWhenAFileTakesItsPlace(t *testing.T) {
	dir, err := SQLiteTempDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Skipf("remove %s: %v", dir, err)
	}
	writeFile(t, dir, 0600)
	t.Cleanup(func() { _ = os.Remove(dir) })
	moved, err := SQLiteTempDir()
	if err != nil {
		t.Fatalf("a file takes the place of %s: %v; want the directory under the next parent", dir, err)
	}
	if moved == dir || filepath.Dir(moved) == filepath.Dir(dir) {
		t.Fatalf("a file takes the place of %s and SQLiteTempDir returns %s; want a directory under another parent", dir, moved)
	}
	assertPrivateTempDir(t, moved)
	if got := os.Getenv("SQLITE_TMPDIR"); got != moved {
		t.Fatalf("SQLITE_TMPDIR = %q; want the SQLite temporary directory %s", got, moved)
	}
	if again, err := SQLiteTempDir(); err != nil || again != moved {
		t.Fatalf("SQLiteTempDir returned %s, %v after %s; want the same path", again, err, moved)
	}
}

func openFilesUnder(dir string) ([]string, error) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil, err
	}
	var open []string
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && strings.HasPrefix(target, dir+string(filepath.Separator)) {
			open = append(open, target)
		}
	}
	return open, nil
}

func TestSQLiteConnectionsKeepTheirTemporaryFilesInTheDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux shows a file that SQLite unlinks at its creation, through /proc/self/fd")
	}
	dir, err := SQLiteTempDir()
	if err != nil {
		t.Fatal(err)
	}
	hub, writer := openTestDB(t)
	for _, q := range []string{
		`CREATE TABLE sort_probe(n INTEGER PRIMARY KEY, k TEXT)`,
		`INSERT INTO sort_probe(k) WITH RECURSIVE c(x) AS (VALUES (1) UNION ALL SELECT x + 1 FROM c WHERE x < 20000)
		 SELECT hex(randomblob(100)) FROM c`,
	} {
		if _, err := writer.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := hub.readerPool().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `PRAGMA cache_size = 2`); err != nil {
		t.Fatal(err)
	}
	if open, err := openFilesUnder(dir); err != nil || len(open) != 0 {
		t.Fatalf("before the sort this process holds the files %v under %s, %v; want none", open, dir, err)
	}

	rows, err := conn.QueryContext(context.Background(), `SELECT n, k FROM sort_probe ORDER BY k`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("the sorted query returned no row: %v", rows.Err())
	}
	open, err := openFilesUnder(dir)
	if err != nil || len(open) == 0 {
		t.Fatalf("the sort holds the files %v under %s, %v; want its temporary file there (SQLITE_TMPDIR = %q)",
			open, dir, err, os.Getenv("SQLITE_TMPDIR"))
	}
	for _, target := range open {
		t.Logf("the sort keeps %s", target)
	}
}
