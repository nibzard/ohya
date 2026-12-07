package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/store/storetest"
)

func TestReDeriveReportsAFailedDiskCallAsInsufficientSpace(t *testing.T) {
	next := claudecode.OutputVersion + 1
	cases := []diskFault{
		{"the sync of the database file at the checkpoint", storetest.FailSyncOf, "", 1,
			"at the checkpoint after a chunk", "disk I/O error: no space left on device"},
		{"a write to the database file at the checkpoint", storetest.FailWritesTo, "", 1,
			"at the checkpoint after a chunk", "database or disk is full"},
		{"the sync of the write-ahead log inside a chunk", storetest.FailSyncOf, "-wal", 0,
			"inside a chunk", "disk I/O error: no space left on device"},
	}
	shapes := []struct {
		name   string
		target func(real string) string
	}{
		{"a direct temp directory", nil},
		{"a temp directory through a link to an absolute path", func(real string) string { return real }},
		{"a temp directory through a link to a relative path", func(string) string { return "." }},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			if shape.target != nil {
				t.Setenv("TMPDIR", tempDirThroughALink(t, shape.target))
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					ctx := context.Background()
					hub := ingestHub(t)
					for _, id := range []string{"s1", "s2"} {
						mustRegister(t, hub, id, "/"+id+".jsonl")
						mustIngest(t, hub, Batch{SourceID: id, Events: []Event{userEvent("sess-"+id, 0, "note from "+id, claudecode.OutputVersion)}})
					}
					chunkPerSource(hub)
					path := hub.path
					parsers := []ParserDeriver{claudeDeriver(next, nil)}

					restore := c.fail(path + c.file)
					res, err := hub.ReDerive(ctx, parsers)
					restore()

					if !errors.Is(err, ErrReDeriveSpace) ||
						!strings.Contains(err.Error(), "SQLite stopped a write "+c.where+": ") ||
						!strings.Contains(err.Error(), c.sqliteText) {
						t.Fatalf("re-derive under the fault = %v; want the SQLite error below ErrReDeriveSpace and the place %q", err, c.where)
					}
					if stopped := errors.Is(err, ErrReDeriveStopped); stopped != (c.chunks > 0) {
						t.Fatalf("error = %v; want ErrReDeriveStopped = %v", err, c.chunks > 0)
					}
					if res.Chunks != c.chunks || res.Events != c.chunks {
						t.Fatalf("result = %+v; want %d committed chunks and nothing else", res, c.chunks)
					}
					if err := hub.Close(); err != nil {
						t.Fatal(err)
					}
					hub, err = Open(ctx, path)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { hub.Close() })
					chunkPerSource(hub)
					assertDatabaseIntact(t, hub)
					if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != c.chunks {
						t.Fatalf("after the next open, version-%d rows = %d, want %d: only the chunks that committed stay", next, n, c.chunks)
					}

					again, err := hub.ReDerive(ctx, parsers)
					if err != nil {
						t.Fatalf("rerun without the fault: %v", err)
					}
					if again.Events != 2-c.chunks || again.Chunks != 2-c.chunks || again.StaleSources != 0 {
						t.Fatalf("rerun = %+v; want only the %d source that did not commit, and nothing left stale", again, 2-c.chunks)
					}
					if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE parser_version = ?`, next); n != 2 {
						t.Fatalf("version-%d rows = %d, want 2", next, n)
					}
					assertDatabaseIntact(t, hub)
					assertSessionAggregatesMatch(t, hub)
				})
			}
		})
	}
}

type diskFault struct {
	name       string
	fail       func(string) func()
	file       string
	chunks     int
	where      string
	sqliteText string
}

func tempDirThroughALink(t *testing.T, target func(real string) string) string {
	t.Helper()
	real, err := os.MkdirTemp("", "ohya-linked-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(real) })
	link := filepath.Join(real, "link")
	if err := os.Symlink(target(real), link); err != nil {
		t.Fatal(err)
	}
	return link
}
