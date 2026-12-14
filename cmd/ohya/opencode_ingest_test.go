package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/store"
)

type openCodeFixture struct {
	t     *testing.T
	db    *sql.DB
	path  string
	state string
	hub   string
}

func newOpenCodeFixture(t *testing.T) *openCodeFixture {
	t.Helper()
	dir := t.TempDir()
	f := &openCodeFixture{t: t, path: filepath.Join(dir, "opencode.db"), state: filepath.Join(dir, "state"), hub: filepath.Join(dir, "hub.db")}
	db, err := sql.Open("sqlite3", "file:"+f.path+"?_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	f.exec(`CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL, time_created integer NOT NULL)`)
	f.exec(`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`)
	f.exec(`INSERT INTO session_v2 VALUES('ses_a', 'prj', '/work/app', 900)`)
	return f
}

func (f *openCodeFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *openCodeFixture) message(seq int64, typ, data string) {
	f.exec(`INSERT INTO session_message VALUES(?, 'ses_a', ?, ?, ?, ?, ?)`, fmt.Sprintf("msg_%d", seq), typ, seq, 1000+seq, 1000+seq, data)
}

func (f *openCodeFixture) ingest() string {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	err := runIngest(context.Background(), ingestOptions{
		dbPath: f.hub, stateDir: f.state,
		roots:    []agentRoot{{agent: opencode.AgentName, flag: "opencode-db", dirs: []agentDir{{dir: f.path, optional: true}}, database: f.path}},
		interval: time.Second, once: true, allowEmpty: true, maxRecordBytes: opencode.DefaultMaxRecordBytes,
		stdout: &stdout, stderr: &stderr,
	})
	if err != nil {
		f.t.Fatalf("ingest: %v (stderr %q)", err, stderr.String())
	}
	return stdout.String()
}

func (f *openCodeFixture) query(q string, dest ...any) {
	f.t.Helper()
	hub, err := store.OpenReadOnly(f.hub)
	if err != nil {
		f.t.Fatal(err)
	}
	defer hub.Close()
	readers, err := hub.Reader()
	if err != nil {
		f.t.Fatal(err)
	}
	defer readers.Close()
	if err := readers.QueryRow(q).Scan(dest...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

const (
	ocUser      = `{"time":{"created":1001},"text":"add the exporter","files":[]}`
	ocRunning   = `{"time":{"created":1002},"agent":"build","model":{"id":"m1","providerID":"p1"},"content":[]}`
	ocCompleted = `{"time":{"created":1002,"completed":1010},"agent":"build","model":{"id":"m1","providerID":"p1"},"content":[{"type":"text","text":"exporter added"}],"finish":"stop","tokens":{"input":34,"output":3,"reasoning":15,"cache":{"read":6976,"write":2}}}`
)

func TestIngestOpenCodeIsIncrementalAndIdempotent(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.message(0, "user", ocUser)
	f.message(1, "assistant", ocRunning)

	if got, want := f.ingest(), "ohya: imported 2 events from 1 sources\n"; got != want {
		t.Fatalf("first ingest = %q, want %q", got, want)
	}
	if got, want := f.ingest(), "ohya: imported 0 events from 1 sources\n"; got != want {
		t.Fatalf("replay ingest = %q, want %q", got, want)
	}

	f.exec(`UPDATE session_message SET data = ? WHERE seq = 1`, ocCompleted)
	if got, want := f.ingest(), "ohya: imported 1 events from 1 sources\n"; got != want {
		t.Fatalf("completion ingest = %q, want %q", got, want)
	}

	var agent, cwd, firstPrompt, model string
	var events, output, cacheCreation int
	f.query(`SELECT agent, cwd, first_prompt, model, event_count FROM sessions`, &agent, &cwd, &firstPrompt, &model, &events)
	if agent != "opencode" || cwd != "/work/app" || firstPrompt != "add the exporter" || model != "m1" || events != 3 {
		t.Fatalf("session = %s %s %q %s %d events", agent, cwd, firstPrompt, model, events)
	}
	f.query(`SELECT output_tokens, cache_creation_input_tokens FROM session_token_usage`, &output, &cacheCreation)
	if output != 3 || cacheCreation != 2 {
		t.Fatalf("usage = output %d, cache write %d", output, cacheCreation)
	}
	var found int
	f.query(`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'exporter'`, &found)
	if found != 2 {
		t.Fatalf("search matched %d events, want the prompt and the reply", found)
	}
}

func TestIngestOpenCodeSurvivesStateLossWithoutDuplicates(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.message(0, "user", ocUser)
	f.message(1, "assistant", ocCompleted)
	f.ingest()
	if err := os.RemoveAll(filepath.Join(f.state, "opencode")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.state, "sources")); err != nil {
		t.Fatal(err)
	}
	f.message(2, "idle", `{"time":{"created":1011},"outcome":"completed"}`)
	f.ingest()
	var settled, sessionCount, hits int
	f.query(`SELECT count(*) FROM events WHERE duplicate_of IS NULL`, &settled)
	if settled != 4 {
		t.Fatalf("hub holds %d non-duplicate events after state loss, want header plus 3 messages", settled)
	}
	f.query(`SELECT event_count FROM sessions WHERE native_id = 'ses_a'`, &sessionCount)
	if sessionCount != 4 {
		t.Fatalf("session event_count = %d after state loss, want 4", sessionCount)
	}
	f.query(`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'exporter'`, &hits)
	if hits != 2 {
		t.Fatalf("FTS matches %d events after state loss, want 2", hits)
	}
	var output, cacheCreation int
	f.query(`SELECT output_tokens, cache_creation_input_tokens FROM session_token_usage`, &output, &cacheCreation)
	if output != 3 || cacheCreation != 2 {
		t.Fatalf("usage = (%d, %d) after state loss, want (3, 2)", output, cacheCreation)
	}
}

func TestIngestOpenCodeMirrorLossWithoutCheckpointLossHasNoDuplicates(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.message(0, "user", ocUser)
	f.message(1, "assistant", ocCompleted)
	f.ingest()
	if err := os.RemoveAll(filepath.Join(f.state, "opencode")); err != nil {
		t.Fatal(err)
	}
	filler := filepath.Join(t.TempDir(), "filler")
	if err := os.WriteFile(filler, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	f.message(2, "idle", `{"time":{"created":1011},"outcome":"completed"}`)
	f.ingest()
	var settled, sessionCount, hits int
	f.query(`SELECT count(*) FROM events WHERE duplicate_of IS NULL`, &settled)
	if settled != 4 {
		t.Fatalf("hub holds %d non-duplicate events after mirror loss, want header plus 3 messages", settled)
	}
	f.query(`SELECT event_count FROM sessions WHERE native_id = 'ses_a'`, &sessionCount)
	if sessionCount != 4 {
		t.Fatalf("session event_count = %d after mirror loss, want 4", sessionCount)
	}
	f.query(`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'exporter'`, &hits)
	if hits != 2 {
		t.Fatalf("FTS matches %d events after mirror loss, want 2", hits)
	}
}

func TestIngestOpenCodeReportsUnsupportedDatabaseAndKeepsGoing(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.exec(`DROP TABLE session_message`)
	var stdout, stderr bytes.Buffer
	err := runIngest(context.Background(), ingestOptions{
		dbPath: f.hub, stateDir: f.state,
		roots:    []agentRoot{{agent: opencode.AgentName, flag: "opencode-db", dirs: []agentDir{{dir: f.path, optional: true}}, database: f.path}},
		interval: time.Second, once: true, allowEmpty: true, maxRecordBytes: opencode.DefaultMaxRecordBytes,
		stdout: &stdout, stderr: &stderr,
	})
	if err != errDegraded {
		t.Fatalf("ingest = %v; want degraded", err)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("session_message")) {
		t.Fatalf("stderr = %q, want the unsupported table named", stderr.String())
	}
}

func TestIngestOpenCodeHonorsExclude(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.message(0, "user", ocUser)
	var stdout, stderr bytes.Buffer
	err := runIngest(context.Background(), ingestOptions{
		dbPath: f.hub, stateDir: f.state,
		roots:    []agentRoot{{agent: opencode.AgentName, flag: "opencode-db", dirs: []agentDir{{dir: f.path, optional: true}}, database: f.path}},
		excludes: excludeGlobs{filepath.Join(filepath.Dir(f.path), "*.db")},
		interval: time.Second, once: true, allowEmpty: true, maxRecordBytes: opencode.DefaultMaxRecordBytes,
		stdout: &stdout, stderr: &stderr,
	})
	if err == nil {
		t.Fatalf("ingest with only an excluded root succeeded; stdout %q", stdout.String())
	}
	if _, statErr := os.Stat(filepath.Join(f.state, "opencode")); statErr == nil {
		t.Fatal("an excluded database was mirrored")
	}
}

func TestOpenCodeSkippedSessionDegradesIngestAndStatus(t *testing.T) {
	f := newOpenCodeFixture(t)
	f.message(0, "user", "invalid JSON")
	f.exec(`INSERT INTO session_v2 VALUES('ses_b', 'prj', '/work/app', 901)`)
	f.exec(`INSERT INTO session_message VALUES('msg_b', 'ses_b', 'user', 0, 1002, 1002, ?)`, ocUser)
	var stdout, stderr bytes.Buffer
	observer := observertest.New()
	err := runIngest(t.Context(), ingestOptions{
		dbPath: f.hub, stateDir: f.state, once: true, jsonOut: true, maxRecordBytes: opencode.DefaultMaxRecordBytes,
		roots:  []agentRoot{{agent: opencode.AgentName, database: f.path}},
		stdout: &stdout, stderr: &stderr, observer: observer,
	})
	if err != errDegraded {
		t.Fatalf("ingest error = %v; output %q", err, stdout.String())
	}
	var report struct{ Data ingestJSONData }
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Data.Failed != 1 || report.Data.Events != 2 {
		t.Fatalf("ingest report = %+v", report.Data)
	}
	if got := observer.Gauge("source_refresh_failures", opencode.AgentName); got != 1 {
		t.Fatalf("source refresh failures = %v", got)
	}
	findings := instanceFindings([]statusInstance{{
		InstanceID: "review", Process: "running", Fresh: true, SampledWallMS: new(int64),
		Gauges: map[string]float64{"source_refresh_failures{agent=opencode}": 1},
	}}, 0)
	if len(findings) != 1 || findings[0].Code != "source_refresh_failed" {
		t.Fatalf("status findings = %+v", findings)
	}
}

func TestIngestRejectsAnExplicitMissingOpenCodeDatabase(t *testing.T) {
	missingMessage := func(missing string) string { return "opencode database " + missing + " does not exist" }
	cases := []struct {
		name       string
		explicit   bool
		withClaude bool
		allowEmpty bool
		wantErr    func(string) string
	}{
		{name: "explicit missing database", explicit: true, wantErr: missingMessage},
		{name: "explicit missing database beside a present root", explicit: true, withClaude: true, wantErr: missingMessage},
		{name: "explicit missing database with --allow-empty", explicit: true, allowEmpty: true},
		{name: "default database path that does not exist", wantErr: func(string) string { return "no agent session directory exists" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newSliceEnv(t)
			missing := filepath.Join(e.root, "absent", "opencode.db")
			roots := []agentRoot{{agent: opencode.AgentName, flag: "opencode-db",
				dirs: []agentDir{{dir: missing, optional: !tc.explicit}}, database: missing}}
			if tc.withClaude {
				copyFixture(t, e.session("main-session.jsonl"), "main-session.jsonl")
				roots = append(roots, e.claudeRoots()...)
			}
			var stdout, stderr bytes.Buffer
			err := runIngest(context.Background(), ingestOptions{
				dbPath: e.dbPath, stateDir: e.stateDir, roots: roots,
				interval: time.Second, once: true, allowEmpty: tc.allowEmpty, maxRecordBytes: opencode.DefaultMaxRecordBytes,
				stdout: &stdout, stderr: &stderr,
			})
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("ingest: %v (stderr %q)", err, stderr.String())
				}
				return
			}
			want := tc.wantErr(missing)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want it to name %q", err, want)
			}
			if tc.explicit {
				if code, _ := jsonClassOf(err); code != "missing_agent_root" {
					t.Fatalf("error %v has class %s, want missing_agent_root", err, code)
				}
			}
		})
	}
}
