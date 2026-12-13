package opencode

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newExporter(f *fixtureDB) *Exporter {
	return &Exporter{DBPath: f.path, MirrorDir: filepath.Join(filepath.Dir(f.path), "mirror")}
}

func newLooseFixtureDB(t *testing.T) *fixtureDB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixtureDB{t: t, db: db, path: path}
	f.exec(`CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text, directory text, time_created integer)`)
	f.exec(`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text, seq integer, time_created integer, time_updated integer, data text)`)
	f.exec(`CREATE UNIQUE INDEX session_message_session_seq_idx ON session_message (session_id, seq)`)
	return f
}

func mirrorBytes(t *testing.T, x *Exporter, session string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(x.MirrorDir, session+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func appendToFile(t *testing.T, path, text string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
}

func recordCount(t *testing.T, x *Exporter, session string) int {
	t.Helper()
	return strings.Count(string(mirrorBytes(t, x, session)), "\n")
}

func syncUntilSkipped(t *testing.T, x *Exporter) {
	t.Helper()
	for pass := 0; pass < 4; pass++ {
		stats, err := x.Sync(context.Background())
		if err != nil {
			t.Fatalf("sync = %v, want it to reach a skipped pass", err)
		}
		if stats.Sessions == 0 {
			return
		}
	}
	t.Fatal("the exporter never reached a skipped pass")
}

func TestSyncMirrorsCompleteMessagesOnly(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	f.message("ses_a", 1, "assistant", runningData)
	f.message("ses_a", 2, "idle", idleData)
	x := newExporter(f)

	stats, err := x.Sync(context.Background())
	if err != nil || stats.Sessions != 1 || stats.Messages != 1 {
		t.Fatalf("first sync = %+v, %v; want only the user message", stats, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(mirrorBytes(t, x, "ses_a")), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"type":"session"`) || !strings.Contains(lines[1], `"type":"user"`) {
		t.Fatalf("mirror = %q, want a header and the user message", lines)
	}
	if !strings.Contains(lines[1], "<now>") {
		t.Fatalf("mirror escaped HTML characters: %q", lines[1])
	}

	f.complete("ses_a", 1, completedData)
	stats, err = x.Sync(context.Background())
	if err != nil || stats.Messages != 2 {
		t.Fatalf("second sync = %+v, %v; want the completed assistant and the idle record", stats, err)
	}
	stats, err = x.Sync(context.Background())
	if err != nil || stats.Messages != 0 {
		t.Fatalf("third sync = %+v, %v; want no new messages", stats, err)
	}
}

func TestSyncResumesFromMirrorAfterRestart(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	x := newExporter(f)
	if _, err := x.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.message("ses_a", 1, "assistant", completedData)
	restarted := newExporter(f)
	stats, err := restarted.Sync(context.Background())
	if err != nil || stats.Messages != 1 {
		t.Fatalf("restarted sync = %+v, %v; want only the new message", stats, err)
	}
	if got := recordCount(t, x, "ses_a"); got != 3 {
		t.Fatalf("mirror holds %d records, want header, user, assistant", got)
	}
}

func TestSyncRebuildsIdenticalMirror(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	f.message("ses_a", 1, "assistant", completedData)
	f.message("ses_a", 2, "idle", idleData)
	x := newExporter(f)
	if _, err := x.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := bytes.Clone(mirrorBytes(t, x, "ses_a"))
	if err := os.RemoveAll(x.MirrorDir); err != nil {
		t.Fatal(err)
	}
	rebuilt := newExporter(f)
	if _, err := rebuilt.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, mirrorBytes(t, rebuilt, "ses_a")) {
		t.Fatal("a rebuilt mirror differs byte for byte; hub offsets would diverge")
	}
}

func TestSyncTrimsPartialMirrorRecordAfterCrash(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	x := newExporter(f)
	if _, err := x.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	complete := bytes.Clone(mirrorBytes(t, x, "ses_a"))
	appendToFile(t, filepath.Join(x.MirrorDir, "ses_a.jsonl"), `{"type":"assistant","sessionID":"ses_a","seq":1,"da`)
	f.message("ses_a", 1, "assistant", completedData)

	restarted := newExporter(f)
	if _, err := restarted.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := mirrorBytes(t, restarted, "ses_a")
	if !bytes.HasPrefix(got, complete) || !bytes.HasSuffix(got, []byte("\n")) {
		t.Fatalf("mirror = %q, want the complete records kept and the partial one replaced", got)
	}
	if _, err := Parse(got, 0, Options{}); err != nil {
		t.Fatalf("repaired mirror does not parse: %v", err)
	}
}

func TestSyncReportsUnsupportedAndUnsafeInput(t *testing.T) {
	x := &Exporter{DBPath: filepath.Join(t.TempDir(), "absent.db"), MirrorDir: t.TempDir()}
	if stats, err := x.Sync(context.Background()); err != nil || stats.Sessions != 0 {
		t.Fatalf("absent database: %+v, %v; want a quiet no-op", stats, err)
	}

	f := newFixtureDB(t)
	f.exec(`DROP TABLE session_message`)
	if _, err := newExporter(f).Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "session_message") {
		t.Fatalf("missing table error = %v, want it to name session_message", err)
	}

	g := newFixtureDB(t)
	g.session("../escape", "/repo", 1)
	g.session("ses_ok", "/repo", 2)
	gx := newExporter(g)
	stats, err := gx.Sync(context.Background())
	if err != nil || len(stats.Skipped) != 1 || stats.Sessions != 1 {
		t.Fatalf("unsafe id sync = %+v, %v; want one skipped and one exported", stats, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(gx.MirrorDir), "escape.jsonl")); err == nil {
		t.Fatal("an unsafe session id wrote outside the mirror directory")
	}
}

func TestSyncAcceptsARelativeDatabasePath(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	dir := filepath.Dir(f.path)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, workdir, dbPath, mirror string
	}{
		{name: "file name", workdir: dir, dbPath: "opencode.db", mirror: "mirror-a"},
		{name: "dot segment", workdir: dir, dbPath: "./opencode.db", mirror: "mirror-b"},
		{name: "parent segment", workdir: filepath.Join(dir, "sub"), dbPath: "../opencode.db", mirror: "mirror-c"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.workdir)
			x := &Exporter{DBPath: tc.dbPath, MirrorDir: filepath.Join(dir, tc.mirror)}
			stats, err := x.Sync(context.Background())
			if err != nil || stats.Sessions != 1 {
				t.Fatalf("sync of %s from %s = %+v, %v; want one exported session", tc.dbPath, tc.workdir, stats, err)
			}
			if got := recordCount(t, x, "ses_a"); got != 2 {
				t.Fatalf("mirror holds %d records; want the session header and one message", got)
			}
		})
	}
}

func TestSyncNeverOpensCredentialTables(t *testing.T) {
	f := newFixtureDB(t)
	f.exec(`CREATE TABLE credential (id text PRIMARY KEY, value text NOT NULL)`)
	f.exec(`INSERT INTO credential VALUES('c1', 'sk-secret-value-should-never-appear')`)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	x := newExporter(f)
	if _, err := x.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(mirrorBytes(t, x, "ses_a"), []byte("secret-value")) {
		t.Fatal("the mirror holds credential table content")
	}
}

func TestSyncSkipsACorruptSessionAndKeepsSyncingOthers(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_old", "/repo", 100)
	f.message("ses_old", 0, "user", `{not json`)
	f.session("ses_new", "/repo", 200)
	f.message("ses_new", 0, "user", userData)
	x := newExporter(f)
	ctx := context.Background()

	stats, err := x.Sync(ctx)
	if err != nil {
		t.Fatalf("first sync = %v, want the corrupt session isolated", err)
	}
	if stats.Sessions != 1 || stats.Messages != 1 || len(stats.Skipped) != 1 {
		t.Fatalf("first sync = %+v, want one session mirrored and one skipped", stats)
	}
	if skip := stats.Skipped[0]; !strings.Contains(skip, "ses_old") || !strings.Contains(skip, "invalid JSON") {
		t.Fatalf("skip = %q, want it to name the session and the cause", skip)
	}
	if _, err := os.Stat(filepath.Join(x.MirrorDir, "ses_old.jsonl")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the corrupt session left a mirror behind: %v", err)
	}

	f.message("ses_new", 1, "assistant", completedData)
	stats, err = x.Sync(ctx)
	if err != nil {
		t.Fatalf("second sync = %v", err)
	}
	if stats.Sessions != 1 || stats.Messages != 1 || len(stats.Skipped) != 1 {
		t.Fatalf("second sync = %+v, want the newer session synced past the corrupt one", stats)
	}
	if got := recordCount(t, x, "ses_new"); got != 3 {
		t.Fatalf("the newer session holds %d records, want a header and two messages", got)
	}
}

func TestSyncSkipsACorruptMirrorAndRetriesItWithoutADatabaseChange(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_old", "/repo", 100)
	f.message("ses_old", 0, "user", userData)
	f.session("ses_new", "/repo", 200)
	f.message("ses_new", 0, "user", userData)
	x := newExporter(f)
	ctx := context.Background()
	syncUntilSkipped(t, x)
	path := filepath.Join(x.MirrorDir, "ses_old.jsonl")
	complete := bytes.Clone(mirrorBytes(t, x, "ses_old"))
	appendToFile(t, path, "not json\n")
	f.message("ses_new", 1, "assistant", completedData)

	stats, err := x.Sync(ctx)
	if err != nil {
		t.Fatalf("sync with a corrupt mirror = %v, want that session isolated", err)
	}
	if stats.Sessions != 1 || stats.Messages != 1 || len(stats.Skipped) != 1 {
		t.Fatalf("sync = %+v, want the newer session mirrored and the corrupt mirror skipped", stats)
	}
	if skip := stats.Skipped[0]; !strings.Contains(skip, path) || !strings.Contains(skip, "not JSON") {
		t.Fatalf("skip = %q, want it to name the mirror and the cause", skip)
	}

	if err := os.WriteFile(path, complete, 0o600); err != nil {
		t.Fatal(err)
	}
	stats, err = x.Sync(ctx)
	if err != nil {
		t.Fatalf("sync after the repair = %v", err)
	}
	if stats.Sessions != 2 || stats.Messages != 0 || len(stats.Skipped) != 0 {
		t.Fatalf("sync after the repair = %+v, %v; want the repaired session read again", stats, err)
	}
}

func TestSyncSkipsRowsThatHoldNullAndKeepsSyncingOthers(t *testing.T) {
	cases := []struct {
		name, insert, want string
		wantSessions       int
		wantSkips          int
	}{
		{
			name:         "session without id",
			insert:       `INSERT INTO session_v2 VALUES(NULL, 'prj_1', '/repo', 50)`,
			want:         "session row 1 of session_v2 has no id and is skipped",
			wantSessions: 2,
			wantSkips:    1,
		},
		{
			name:         "session without creation time",
			insert:       `INSERT INTO session_v2 VALUES('ses_bad', 'prj_1', '/repo', NULL)`,
			want:         "session ses_bad has no creation time and is skipped",
			wantSessions: 2,
			wantSkips:    1,
		},
		{
			name:         "session with a creation time that is not a number",
			insert:       `INSERT INTO session_v2 VALUES('ses_bad', 'prj_1', '/repo', 'abc'), ('ses_worse', 'prj_1', '/repo', 'def')`,
			want:         "of session_v2 cannot be read and is skipped",
			wantSessions: 2,
			wantSkips:    2,
		},
		{
			name:         "message without data",
			insert:       `INSERT INTO session_message VALUES('msg_bad', 'ses_old', 'user', 0, 1000, 1000, NULL)`,
			want:         "message msg_bad at seq 0 of session ses_old holds a NULL column",
			wantSessions: 1,
			wantSkips:    1,
		},
		{
			name:         "message without type",
			insert:       `INSERT INTO session_message VALUES('msg_bad', 'ses_old', NULL, 0, 1000, 1000, '{"time":{"created":1}}')`,
			want:         "message msg_bad at seq 0 of session ses_old holds a NULL column",
			wantSessions: 1,
			wantSkips:    1,
		},
		{
			name:         "message without creation time",
			insert:       `INSERT INTO session_message VALUES('msg_bad', 'ses_old', 'user', 0, NULL, 1000, '{"time":{"created":1}}')`,
			want:         "message msg_bad at seq 0 of session ses_old holds a NULL column",
			wantSessions: 1,
			wantSkips:    1,
		},
		{
			name:         "message with data that is not text",
			insert:       `INSERT INTO session_message VALUES('msg_bad', 'ses_old', 'user', 0, 1000, 1000, x'00ff')`,
			want:         "message msg_bad of session ses_old holds invalid JSON",
			wantSessions: 1,
			wantSkips:    1,
		},
		{
			name:         "message without a sequence number",
			insert:       `INSERT INTO session_message VALUES('msg_bad', 'ses_old', 'user', NULL, 1000, 1000, '{"time":{"created":1}}')`,
			wantSessions: 2,
			wantSkips:    0,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newLooseFixtureDB(t)
			f.session("ses_old", "/repo", 100)
			f.exec(c.insert)
			f.session("ses_new", "/repo", 200)
			f.message("ses_new", 0, "user", userData)

			stats, err := newExporter(f).Sync(context.Background())
			if err != nil {
				t.Fatalf("sync = %v, want the invalid row isolated", err)
			}
			if stats.Sessions != c.wantSessions || stats.Messages != 1 || len(stats.Skipped) != c.wantSkips {
				t.Fatalf("sync = %+v, want %d sessions mirrored, one message and %d skips", stats, c.wantSessions, c.wantSkips)
			}
			for _, skip := range stats.Skipped {
				if !strings.Contains(skip, c.want) {
					t.Fatalf("skip = %q, want it to contain %q", skip, c.want)
				}
			}
		})
	}
}

func TestSyncMirrorsASessionWithoutDirectoryOrProject(t *testing.T) {
	f := newLooseFixtureDB(t)
	f.exec(`INSERT INTO session_v2 VALUES('ses_bare', NULL, NULL, 100)`)
	f.message("ses_bare", 0, "user", userData)

	stats, err := newExporter(f).Sync(context.Background())
	if err != nil || stats.Sessions != 1 || stats.Messages != 1 || len(stats.Skipped) != 0 {
		t.Fatalf("sync = %+v, %v; want the session mirrored", stats, err)
	}
	header, _, _ := strings.Cut(string(mirrorBytes(t, newExporter(f), "ses_bare")), "\n")
	if !strings.Contains(header, `"directory":""`) || !strings.Contains(header, `"projectID":""`) {
		t.Fatalf("header = %q, want the absent directory and project mirrored as empty", header)
	}
}

func TestAssistantCompleteRequiresANumber(t *testing.T) {
	cases := map[string]bool{
		`{"time":{"created":1,"completed":1010}}`: true,
		`{"time":{"completed":0}}`:                true,
		`{"time":{"completed":1.5}}`:              true,
		`{"time":{"completed":1.0e3}}`:            true,
		`{"time":{"completed":"1010"}}`:           true,
		`{"time":{"completed":1e999}}`:            false,
		`{"time":{"completed":-1e999}}`:           false,
		`{"time":{"created":1}}`:                  false,
		`{}`:                                      false,
		`{"time":{"completed":null}}`:             false,
		`{"time":{"completed":""}}`:               false,
		`{"time":{"completed":"pending"}}`:        false,
		`{"time":{"completed":true}}`:             false,
		`{"time":{"completed":{}}}`:               false,
		`{not json`:                               false,
	}
	for data, want := range cases {
		if got := assistantComplete(data); got != want {
			t.Errorf("assistantComplete(%s) = %v, want %v", data, got, want)
		}
	}
}

func TestSyncWaitsForANumericCompletion(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	f.message("ses_a", 1, "assistant", `{"time":{"created":1002,"completed":""},"agent":"build","content":[]}`)
	f.message("ses_a", 2, "assistant", `{"time":{"created":1003,"completed":"pending"},"agent":"build","content":[]}`)
	x := newExporter(f)
	ctx := context.Background()

	stats, err := x.Sync(ctx)
	if err != nil || stats.Messages != 1 {
		t.Fatalf("first sync = %+v, %v; want only the user message", stats, err)
	}
	f.complete("ses_a", 1, completedData)
	stats, err = x.Sync(ctx)
	if err != nil || stats.Messages != 1 {
		t.Fatalf("second sync = %+v, %v; want only the first assistant message", stats, err)
	}
	f.complete("ses_a", 2, `{"time":{"created":1003,"completed":1020},"agent":"build","content":[]}`)
	stats, err = x.Sync(ctx)
	if err != nil || stats.Messages != 1 {
		t.Fatalf("third sync = %+v, %v; want the second assistant message", stats, err)
	}
	if got := recordCount(t, x, "ses_a"); got != 4 {
		t.Fatalf("mirror holds %d records, want a header and three messages", got)
	}
}

func TestSyncSkipsAnUnchangedDatabase(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	x := newExporter(f)
	ctx := context.Background()
	if stats, err := x.Sync(ctx); err != nil || stats.Sessions != 1 {
		t.Fatalf("first sync = %+v, %v", stats, err)
	}
	syncUntilSkipped(t, x)
	if stats, err := newExporter(f).Sync(ctx); err != nil || stats.Sessions != 1 {
		t.Fatalf("a fresh exporter = %+v, %v; want one full pass before it can skip", stats, err)
	}

	scrambleDatabase(t, f.path)
	stats, err := x.Sync(ctx)
	if err != nil || stats.Sessions != 0 || stats.Messages != 0 || len(stats.Skipped) != 0 {
		t.Fatalf("unchanged sync = %+v, %v; want a skipped pass that never opens the database", stats, err)
	}

	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(f.path, later, later); err != nil {
		t.Fatal(err)
	}
	if stats, err := x.Sync(ctx); err == nil {
		t.Fatalf("sync after a change = %+v, want the scrambled database to be read and to fail", stats)
	}
}

func scrambleDatabase(t *testing.T, path string) {
	t.Helper()
	for _, name := range []string{path, path + "-wal"} {
		before, err := statStamp(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, bytes.Repeat([]byte("x"), int(before.size)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if after, err := statStamp(name); err != nil || after != before {
			t.Fatalf("the stamp of %s changed from %+v to %+v (%v); the test cannot hold it", name, before, after, err)
		}
	}
}

func TestSyncRebuildsDeletedMirrorsOfAnUnchangedDatabase(t *testing.T) {
	cases := []struct {
		name   string
		delete func(t *testing.T, x *Exporter)
	}{
		{name: "deleted mirror", delete: func(t *testing.T, x *Exporter) {
			if err := os.Remove(filepath.Join(x.MirrorDir, "ses_a.jsonl")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "deleted mirror directory", delete: func(t *testing.T, x *Exporter) {
			if err := os.RemoveAll(x.MirrorDir); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixtureDB(t)
			f.session("ses_a", "/repo", 900)
			f.message("ses_a", 0, "user", userData)
			x := newExporter(f)
			ctx := context.Background()
			syncUntilSkipped(t, x)
			first := bytes.Clone(mirrorBytes(t, x, "ses_a"))

			c.delete(t, x)
			stats, err := x.Sync(ctx)
			if err != nil || stats.Sessions != 1 || stats.Messages != 1 {
				t.Fatalf("sync = %+v, %v; want the mirror rebuilt", stats, err)
			}
			if !bytes.Equal(first, mirrorBytes(t, x, "ses_a")) {
				t.Fatal("the rebuilt mirror differs byte for byte; hub offsets would diverge")
			}
			syncUntilSkipped(t, x)
		})
	}
}

func TestSyncForgetsSessionsRemovedFromOpenCode(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 100)
	f.message("ses_a", 0, "user", userData)
	f.session("ses_b", "/repo", 200)
	f.message("ses_b", 0, "user", userData)
	x := newExporter(f)
	ctx := context.Background()
	if _, err := x.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(x.mirrors) != 2 {
		t.Fatalf("the exporter holds %d mirrors, want two", len(x.mirrors))
	}

	f.exec(`DELETE FROM session_message WHERE session_id = 'ses_a'`)
	f.exec(`DELETE FROM session_v2 WHERE id = 'ses_a'`)
	if _, err := x.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(x.mirrors) != 1 || x.mirrors["ses_b"] == nil {
		t.Fatalf("the exporter holds %d mirrors, want only ses_b", len(x.mirrors))
	}
	if _, err := os.Stat(filepath.Join(x.MirrorDir, "ses_a.jsonl")); err != nil {
		t.Fatalf("a mirror of a removed session was deleted from disk: %v", err)
	}
}

type countingReaderAt struct {
	data []byte
	read int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	c.read += int64(len(p))
	return bytes.NewReader(c.data).ReadAt(p, off)
}

const mirrorHeader = `{"type":"session","sessionID":"ses_a","directory":"/repo","projectID":"prj_1","timeCreated":900}` + "\n"

func mirrorRecord(seq int, text string) string {
	return fmt.Sprintf(`{"type":"user","sessionID":"ses_a","seq":%d,"messageID":"msg_%d","timeCreated":1000,"data":{"time":{"created":1001},"text":"%s"}}`, seq, seq, text) + "\n"
}

func TestMirrorTailReadsTheLastRecordOfASmallMirror(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		trim      int
		wantSeq   int64
		wantError string
	}{
		{name: "complete mirror", body: mirrorHeader + mirrorRecord(1, "x") + mirrorRecord(2, "x") + mirrorRecord(3, "x"), wantSeq: 3},
		{name: "partial last record", body: mirrorHeader + mirrorRecord(1, "x") + mirrorRecord(2, "x") + `{"type":"assist`, trim: len(`{"type":"assist`), wantSeq: 2},
		{name: "header only", body: mirrorHeader, wantSeq: -1},
		{name: "header and a partial record", body: mirrorHeader + `{"type":`, trim: len(`{"type":`), wantSeq: -1},
		{name: "empty mirror", body: "", wantSeq: -1},
		{name: "blank last line", body: mirrorHeader + mirrorRecord(1, "x") + "\n", wantSeq: 1},
		{name: "only a partial record", body: `{"type":"user","seq":1}`, trim: len(`{"type":"user","seq":1}`), wantSeq: -1},
		{name: "record that is not JSON", body: mirrorHeader + mirrorRecord(1, "x") + "not json\n", wantError: "not JSON"},
		{name: "record whose sequence number is not a number", body: mirrorHeader + mirrorRecord(1, "x") + `{"seq":"two"}` + "\n", wantError: "not JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(c.body)
			complete, seq, err := mirrorTail(bytes.NewReader(body), "mirror", int64(len(body)))
			if c.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantError) {
					t.Fatalf("error = %v, want it to contain %q", err, c.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("mirrorTail = %v", err)
			}
			if complete != int64(len(body)-c.trim) || seq != c.wantSeq {
				t.Fatalf("mirrorTail = (%d, %d), want (%d, %d)", complete, seq, len(body)-c.trim, c.wantSeq)
			}
		})
	}
}

func TestMirrorTailReadsOnlyTheEndOfALargeMirror(t *testing.T) {
	const records, partial = 40000, 150000
	last := mirrorRecord(records, strings.Repeat("z", 200000))
	var body strings.Builder
	body.WriteString(mirrorHeader)
	for seq := 1; seq < records; seq++ {
		body.WriteString(mirrorRecord(seq, "x"))
	}
	body.WriteString(last)
	prefix := `{"type":"assistant","sessionID":"ses_a","seq":`
	body.WriteString(prefix + strings.Repeat("y", partial-len(prefix)))

	r := &countingReaderAt{data: []byte(body.String())}
	complete, seq, err := mirrorTail(r, "mirror", int64(len(r.data)))
	if err != nil {
		t.Fatalf("mirrorTail = %v", err)
	}
	if complete != int64(len(r.data)-partial) || seq != records {
		t.Fatalf("mirrorTail = (%d, %d), want (%d, %d)", complete, seq, len(r.data)-partial, records)
	}
	limit := int64(partial) + 2*int64(len(last)) + 2*mirrorChunk
	if r.read > limit {
		t.Fatalf("the tail read touched %d of %d bytes, want at most %d", r.read, len(r.data), limit)
	}
}

func TestSyncRestartsAMirrorThatHoldsOnlyPartOfAHeader(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", userData)
	x := newExporter(f)
	if err := os.MkdirAll(x.MirrorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(x.MirrorDir, "ses_a.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session","sessionID":"ses_a","dir`), 0o600); err != nil {
		t.Fatal(err)
	}

	stats, err := x.Sync(context.Background())
	if err != nil || stats.Sessions != 1 || stats.Messages != 1 {
		t.Fatalf("sync = %+v, %v; want the session mirrored from its start", stats, err)
	}
	got := mirrorBytes(t, x, "ses_a")
	if !bytes.HasPrefix(got, []byte(`{"type":"session","sessionID":"ses_a"`)) || recordCount(t, x, "ses_a") != 2 {
		t.Fatalf("mirror = %q, want a complete header and the message", got)
	}
	if _, err := Parse(got, 0, Options{}); err != nil {
		t.Fatalf("the restarted mirror does not parse: %v", err)
	}
	assertMirrorState(t, x, "ses_a", 0)
}

func TestSyncResumesALargeMirrorFromItsTail(t *testing.T) {
	const records = 4000
	f := newFixtureDB(t)
	f.session("ses_big", "/repo", 900)
	var rows strings.Builder
	for seq := 0; seq < records; seq++ {
		if seq > 0 {
			rows.WriteByte(',')
		}
		fmt.Fprintf(&rows, `('msg_big_%d','ses_big','user',%d,1000,1000,'%s')`, seq, seq, `{"time":{"created":1001},"text":"x"}`)
	}
	f.exec(`INSERT INTO session_message(id, session_id, type, seq, time_created, time_updated, data) VALUES ` + rows.String())
	x := newExporter(f)
	ctx := context.Background()
	if stats, err := x.Sync(ctx); err != nil || stats.Messages != records {
		t.Fatalf("first sync = %+v, %v; want %d records", stats, err, records)
	}
	complete := bytes.Clone(mirrorBytes(t, x, "ses_big"))
	if len(complete) <= 4*mirrorChunk {
		t.Fatalf("the mirror is %d bytes, want more than four read chunks", len(complete))
	}

	appendToFile(t, filepath.Join(x.MirrorDir, "ses_big.jsonl"),
		`{"type":"assistant","sessionID":"ses_big","seq":`+strings.Repeat("y", 150000))
	f.message("ses_big", records, "user", userData)

	stats, err := newExporter(f).Sync(ctx)
	if err != nil || stats.Sessions != 1 || stats.Messages != 1 {
		t.Fatalf("resumed sync = %+v, %v; want only the record after the partial one", stats, err)
	}
	got := mirrorBytes(t, x, "ses_big")
	if !bytes.HasPrefix(got, complete) {
		t.Fatal("the complete records before the partial one were rewritten")
	}
	rest := got[len(complete):]
	if strings.Count(string(rest), "\n") != 1 || !strings.Contains(string(rest), fmt.Sprintf(`"seq":%d,`, records)) {
		t.Fatalf("the mirror ends with %q, want one record for seq %d", rest, records)
	}
	if _, err := Parse(got, 0, Options{}); err != nil {
		t.Fatalf("the resumed mirror does not parse: %v", err)
	}
}

func TestSyncKeepsWhatItFlushedWhenALaterRowIsCorrupt(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	payload := strings.Repeat("x", 3<<19)
	for seq := int64(0); seq < 4; seq++ {
		f.message("ses_a", seq, "user", fmt.Sprintf(`{"time":{"created":1001},"text":"%s"}`, payload))
	}
	f.message("ses_a", 4, "user", `{not json`)
	x := newExporter(f)
	ctx := context.Background()

	stats, err := x.Sync(ctx)
	if err != nil || stats.Sessions != 0 || len(stats.Skipped) != 1 {
		t.Fatalf("first sync = %+v, %v; want the session stopped at the corrupt row", stats, err)
	}
	if got := recordCount(t, x, "ses_a"); got != 4 {
		t.Fatalf("the mirror holds %d records after the failed pass, want the header and the three records already flushed", got)
	}
	assertMirrorState(t, x, "ses_a", 2)

	f.complete("ses_a", 4, `{"time":{"created":1001},"text":"repaired"}`)
	stats, err = x.Sync(ctx)
	if err != nil || stats.Sessions != 1 || stats.Messages != 2 || len(stats.Skipped) != 0 {
		t.Fatalf("second sync = %+v, %v; want the two records after the flushed ones", stats, err)
	}
	got := mirrorBytes(t, x, "ses_a")
	lines := strings.Split(string(got), "\n")
	if len(lines) != 7 {
		t.Fatalf("the mirror holds %d lines, want a header and five records", len(lines)-1)
	}
	for seq := 0; seq < 5; seq++ {
		if !strings.Contains(lines[seq+1], fmt.Sprintf(`"seq":%d,`, seq)) {
			t.Fatalf("line %d = %.120q, want seq %d", seq+1, lines[seq+1], seq)
		}
	}
	if _, err := Parse(got, 0, Options{}); err != nil {
		t.Fatalf("the resumed mirror does not parse: %v", err)
	}
	assertMirrorState(t, x, "ses_a", 4)
}

func assertMirrorState(t *testing.T, x *Exporter, session string, lastSeq int64) {
	t.Helper()
	info, err := os.Stat(filepath.Join(x.MirrorDir, session+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	state := x.mirrors[session]
	if state == nil || state.size != info.Size() || state.lastSeq != lastSeq {
		t.Fatalf("the exporter remembers %+v, want size %d and seq %d", state, info.Size(), lastSeq)
	}
}

func TestSyncReportsAMessageQueryFailureOnce(t *testing.T) {
	f := newFixtureDB(t)
	f.exec(`DROP TABLE session_message`)
	f.exec(`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL)`)
	f.session("ses_a", "/repo", 100)
	f.session("ses_b", "/repo", 200)

	stats, err := newExporter(f).Sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no such column") {
		t.Fatalf("sync error = %v, want the failed query on session_message", err)
	}
	if len(stats.Skipped) != 0 {
		t.Fatalf("sync = %+v, want the failure reported once and not once per session", stats)
	}
}
