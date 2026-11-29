package opencode

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

type fixtureDB struct {
	t    *testing.T
	db   *sql.DB
	path string
}

func newFixtureDB(t *testing.T) *fixtureDB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixtureDB{t: t, db: db, path: path}
	f.exec(`CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, directory text NOT NULL, time_created integer NOT NULL)`)
	f.exec(`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`)
	f.exec(`CREATE UNIQUE INDEX session_message_session_seq_idx ON session_message (session_id, seq)`)
	return f
}

func (f *fixtureDB) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *fixtureDB) session(id, dir string, created int64) {
	f.exec(`INSERT INTO session_v2(id, project_id, directory, time_created) VALUES(?, 'prj_1', ?, ?)`, id, dir, created)
}

func (f *fixtureDB) message(session string, seq int64, typ, data string) {
	f.exec(`INSERT INTO session_message(id, session_id, type, seq, time_created, time_updated, data) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		fmt.Sprintf("msg_%s_%d", session, seq), session, typ, seq, 1000+seq, 1000+seq, data)
}

func (f *fixtureDB) complete(session string, seq int64, data string) {
	f.exec(`UPDATE session_message SET data = ? WHERE session_id = ? AND seq = ?`, data, session, seq)
}

const (
	userData      = `{"time":{"created":1001},"text":"fix the parser <now>","files":[]}`
	runningData   = `{"time":{"created":1002},"agent":"build","model":{"id":"m1","providerID":"p1"},"content":[]}`
	completedData = `{"time":{"created":1002,"completed":1010},"agent":"build","model":{"id":"m1","providerID":"p1"},"content":[{"type":"reasoning","text":"thinking"},{"type":"text","text":"done, parser fixed"}],"finish":"stop","cost":0.5,"tokens":{"input":34,"output":3,"reasoning":15,"cache":{"read":6976,"write":0}}}`
	idleData      = `{"time":{"created":1011},"outcome":"completed"}`
)
