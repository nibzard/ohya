package opencode

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newExporter(f *fixtureDB) *Exporter {
	return &Exporter{DBPath: f.path, MirrorDir: filepath.Join(filepath.Dir(f.path), "mirror")}
}

func mirrorBytes(t *testing.T, x *Exporter, session string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(x.MirrorDir, session+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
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
	if got := strings.Count(string(mirrorBytes(t, x, "ses_a")), "\n"); got != 3 {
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
	path := filepath.Join(x.MirrorDir, "ses_a.jsonl")
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fh.WriteString(`{"type":"assistant","sessionID":"ses_a","seq":1,"da`)
	fh.Close()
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

func TestSyncRejectsInvalidMessageJSON(t *testing.T) {
	f := newFixtureDB(t)
	f.session("ses_a", "/repo", 900)
	f.message("ses_a", 0, "user", `{not json`)
	if _, err := newExporter(f).Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("error = %v, want an invalid JSON rejection", err)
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
