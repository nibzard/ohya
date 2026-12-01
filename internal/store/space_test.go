package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
)

func TestReDeriveSpaceCheck(t *testing.T) {
	const size = 10 << 30
	need := uint64(size + size/10 + reDeriveSpaceMarginBytes)
	cases := []struct {
		name  string
		space ReDeriveSpace
		names string
	}{
		{"shared filesystem passes", ReDeriveSpace{Size: size, DatabaseFree: 2 * need, TempFree: 2 * need, SameFilesystem: true}, ""},
		{"shared filesystem needs both parts", ReDeriveSpace{Size: size, DatabaseDir: "/db", DatabaseFree: 2*need - 1, TempFree: 2*need - 1, SameFilesystem: true}, "share the filesystem of /db"},
		{"separate filesystems pass", ReDeriveSpace{Size: size, DatabaseFree: need, TempFree: need}, ""},
		{"database filesystem is short", ReDeriveSpace{Size: size, DatabaseDir: "/db", DatabaseFree: need - 1, TempFree: need}, "next to the database in /db"},
		{"temporary filesystem is short", ReDeriveSpace{Size: size, TempDir: "/scratch", DatabaseFree: need, TempFree: need - 1}, "temporary files need about"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.space.Check()
			if c.names == "" {
				if err != nil {
					t.Fatalf("check = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, ErrReDeriveSpace) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("check = %v, want ErrReDeriveSpace naming %q", err, c.names)
			}
		})
	}
}

func TestSQLiteTempDirFollowsSQLiteOrder(t *testing.T) {
	sqliteDir, tmpDir := t.TempDir(), t.TempDir()
	t.Setenv("SQLITE_TMPDIR", sqliteDir)
	t.Setenv("TMPDIR", tmpDir)
	if got := SQLiteTempDir(); got != sqliteDir {
		t.Fatalf("temp dir = %s, want SQLITE_TMPDIR %s", got, sqliteDir)
	}
	t.Setenv("SQLITE_TMPDIR", filepath.Join(sqliteDir, "absent"))
	if got := SQLiteTempDir(); got != tmpDir {
		t.Fatalf("temp dir = %s, want TMPDIR %s", got, tmpDir)
	}
	t.Setenv("SQLITE_TMPDIR", "")
	t.Setenv("TMPDIR", "")
	if got := SQLiteTempDir(); got == "" || got == tmpDir {
		t.Fatalf("temp dir = %q, want a system directory", got)
	}
}

func TestReDeriveRefusesWithoutFreeSpaceAndChangesNothing(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hub, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	mustRegister(t, hub, "s1", "/main-session.jsonl")
	events, err := parseFixture(t, "main-session.jsonl", "s1")
	if err != nil {
		t.Fatal(err)
	}
	mustIngest(t, hub, Batch{SourceID: "s1", Events: events})
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(dbPath, 5<<40); err != nil {
		t.Fatal(err)
	}
	hub, err = Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	before := dumpHub(t, hub)

	if res, err := hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion, nil)}); err != nil || res.Events != 0 {
		t.Fatalf("an up-to-date hub without free space: result %+v, err %v; want a no-op", res, err)
	}
	_, err = hub.ReDerive(ctx, []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, nil)})
	if !errors.Is(err, ErrReDeriveSpace) {
		t.Fatalf("re-derive = %v, want ErrReDeriveSpace", err)
	}
	if after := dumpHub(t, hub); after != before {
		t.Fatalf("a refused re-derive changed the hub:\n%s", diffSnip(before, after))
	}
}
