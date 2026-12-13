package replica

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func sqliteURI(path string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_busy_timeout=5000"}
	return u.String()
}

func onlyEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != len(want) {
		t.Fatalf("entries of %s = %v; want only %v", dir, names, want)
	}
	for i, name := range names {
		if name != want[i] {
			t.Fatalf("entries of %s = %v; want only %v", dir, names, want)
		}
	}
}

func TestVerifySQLiteAndFTSOpensTheFileItIsGiven(t *testing.T) {
	for _, name := range []string{"plain", "hash # mark", "question ? mark", "percent % mark", "bracket [ and ] space"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, name)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "replica.db")

			if err := os.WriteFile(path, []byte("not a sqlite database\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := VerifySQLiteAndFTS(context.Background(), path); err == nil {
				t.Fatalf("VerifySQLiteAndFTS accepted a file that is not a database:\n%s", entriesOf(t, root))
			}
			onlyEntries(t, root, name)
			onlyEntries(t, dir, "replica.db")

			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", sqliteURI(path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`CREATE VIRTUAL TABLE events_fts USING fts5(body)`); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := VerifySQLiteAndFTS(context.Background(), path); err != nil {
				t.Fatalf("VerifySQLiteAndFTS = %v for a database with events_fts", err)
			}
			onlyEntries(t, root, name)
			onlyEntries(t, dir, "replica.db")
		})
	}
}

func TestVerifySQLiteAndFTSAcceptsARelativePath(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir("state # dir", 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("state # dir", "replica.db")

	if err := os.WriteFile(path, []byte("not a sqlite database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifySQLiteAndFTS(context.Background(), path); err == nil {
		t.Fatal("VerifySQLiteAndFTS accepted a relative path to a file that is not a database")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", sqliteURI(abs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t(x)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := VerifySQLiteAndFTS(context.Background(), path); err != nil {
		t.Fatalf("VerifySQLiteAndFTS = %v for a database at a relative path", err)
	}
	onlyEntries(t, root, "state # dir")
}

func entriesOf(t *testing.T, dir string) string {
	t.Helper()
	var out string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err.Error()
	}
	for _, e := range entries {
		out += e.Name() + "\n"
	}
	return out
}
