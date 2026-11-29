package opencode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

var requiredTables = []string{"session_v2", "session_message"}

type Exporter struct {
	DBPath    string
	MirrorDir string

	mirrors map[string]*mirrorState
}

type mirrorState struct {
	size    int64
	lastSeq int64
}

type SyncStats struct {
	Sessions int
	Messages int
	Skipped  []string
}

type sessionRow struct {
	id          string
	directory   string
	projectID   string
	timeCreated int64
}

type headerLine struct {
	Type        string `json:"type"`
	SessionID   string `json:"sessionID"`
	Directory   string `json:"directory"`
	ProjectID   string `json:"projectID"`
	TimeCreated int64  `json:"timeCreated"`
}

type messageLine struct {
	Type        string          `json:"type"`
	SessionID   string          `json:"sessionID"`
	Seq         int64           `json:"seq"`
	MessageID   string          `json:"messageID"`
	TimeCreated int64           `json:"timeCreated"`
	Data        json.RawMessage `json:"data"`
}

func (x *Exporter) Sync(ctx context.Context) (SyncStats, error) {
	if _, err := os.Stat(x.DBPath); errors.Is(err, fs.ErrNotExist) {
		return SyncStats{}, nil
	} else if err != nil {
		return SyncStats{}, fmt.Errorf("opencode: stat %s: %w", x.DBPath, err)
	}
	db, err := openReadOnly(x.DBPath)
	if err != nil {
		return SyncStats{}, err
	}
	defer db.Close()
	if err := requireTables(ctx, db); err != nil {
		return SyncStats{}, err
	}
	sessions, err := listSessions(ctx, db)
	if err != nil {
		return SyncStats{}, err
	}
	if err := os.MkdirAll(x.MirrorDir, 0o700); err != nil {
		return SyncStats{}, fmt.Errorf("opencode: create mirror directory: %w", err)
	}
	if x.mirrors == nil {
		x.mirrors = map[string]*mirrorState{}
	}
	var stats SyncStats
	for _, s := range sessions {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if !sessionIDRE.MatchString(s.id) {
			stats.Skipped = append(stats.Skipped, fmt.Sprintf("session id %q is not a safe file name", s.id))
			continue
		}
		n, err := x.syncSession(ctx, db, s)
		if err != nil {
			return stats, err
		}
		stats.Sessions++
		stats.Messages += n
	}
	return stats, nil
}

func openReadOnly(path string) (*sql.DB, error) {
	q := url.Values{"mode": {"ro"}, "_query_only": {"1"}, "_busy_timeout": {"5000"}}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, fmt.Errorf("opencode: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func requireTables(ctx context.Context, db *sql.DB) error {
	for _, table := range requiredTables {
		var n int
		if err := db.QueryRowContext(ctx,
			`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			return fmt.Errorf("opencode: inspect schema: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("opencode: database has no %s table; this OpenCode version is not supported", table)
		}
	}
	return nil
}

func listSessions(ctx context.Context, db *sql.DB) ([]sessionRow, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, directory, project_id, time_created FROM session_v2 ORDER BY time_created, id`)
	if err != nil {
		return nil, fmt.Errorf("opencode: list sessions: %w", err)
	}
	defer rows.Close()
	var out []sessionRow
	for rows.Next() {
		var s sessionRow
		var directory, project sql.NullString
		if err := rows.Scan(&s.id, &directory, &project, &s.timeCreated); err != nil {
			return nil, fmt.Errorf("opencode: read session row: %w", err)
		}
		s.directory, s.projectID = directory.String, project.String
		out = append(out, s)
	}
	return out, rows.Err()
}

func (x *Exporter) syncSession(ctx context.Context, db *sql.DB, s sessionRow) (int, error) {
	path := filepath.Join(x.MirrorDir, s.id+".jsonl")
	state, err := x.loadMirror(path)
	if err != nil {
		return 0, err
	}
	var out bytes.Buffer
	if state.size == 0 {
		if err := writeLine(&out, headerLine{Type: "session", SessionID: s.id, Directory: s.directory, ProjectID: s.projectID, TimeCreated: s.timeCreated}); err != nil {
			return 0, err
		}
	}
	rows, err := db.QueryContext(ctx,
		`SELECT seq, id, type, time_created, data FROM session_message
		 WHERE session_id = ? AND seq > ? ORDER BY seq`, s.id, state.lastSeq)
	if err != nil {
		return 0, fmt.Errorf("opencode: read messages of %s: %w", s.id, err)
	}
	defer rows.Close()
	count, lastSeq := 0, state.lastSeq
	for rows.Next() {
		var m messageLine
		var data string
		if err := rows.Scan(&m.Seq, &m.MessageID, &m.Type, &m.TimeCreated, &data); err != nil {
			return 0, fmt.Errorf("opencode: read message row of %s: %w", s.id, err)
		}
		if !json.Valid([]byte(data)) {
			return 0, fmt.Errorf("opencode: message %s of session %s holds invalid JSON", m.MessageID, s.id)
		}
		if m.Type == "assistant" && !assistantComplete(data) {
			break
		}
		m.SessionID, m.Data = s.id, json.RawMessage(data)
		if err := writeLine(&out, m); err != nil {
			return 0, err
		}
		count++
		lastSeq = m.Seq
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("opencode: read messages of %s: %w", s.id, err)
	}
	if out.Len() == 0 {
		return 0, nil
	}
	if err := appendFile(path, out.Bytes()); err != nil {
		return 0, err
	}
	state.size += int64(out.Len())
	state.lastSeq = lastSeq
	return count, nil
}

func assistantComplete(data string) bool {
	var d struct {
		Time struct {
			Completed *json.Number `json:"completed"`
		} `json:"time"`
	}
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return false
	}
	return d.Time.Completed != nil
}

func writeLine(out *bytes.Buffer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("opencode: encode mirror record: %w", err)
	}
	return nil
}

func (x *Exporter) loadMirror(path string) (*mirrorState, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		st := &mirrorState{lastSeq: -1}
		x.mirrors[path] = st
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opencode: stat mirror %s: %w", path, err)
	}
	if st, ok := x.mirrors[path]; ok && st.size == info.Size() {
		return st, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("opencode: read mirror %s: %w", path, err)
	}
	complete := bytes.LastIndexByte(data, '\n') + 1
	if int64(complete) != int64(len(data)) {
		if err := os.Truncate(path, int64(complete)); err != nil {
			return nil, fmt.Errorf("opencode: trim partial mirror record in %s: %w", path, err)
		}
		data = data[:complete]
	}
	st := &mirrorState{size: int64(len(data)), lastSeq: -1}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var m struct {
			Seq *int64 `json:"seq"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return nil, fmt.Errorf("opencode: mirror %s holds a record that is not JSON: %w", path, err)
		}
		if m.Seq != nil && *m.Seq > st.lastSeq {
			st.lastSeq = *m.Seq
		}
	}
	x.mirrors[path] = st
	return st, nil
}

func appendFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opencode: open mirror %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("opencode: append to mirror %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("opencode: sync mirror %s: %w", path, err)
	}
	return f.Close()
}
