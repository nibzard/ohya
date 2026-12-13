package opencode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"

	_ "github.com/mattn/go-sqlite3"
)

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

var requiredTables = []string{"session_v2", "session_message"}

var errMessagesUnreadable = errors.New("opencode: messages cannot be read")

var errNoLineEnd = errors.New("opencode: mirror holds no complete record")

const mirrorChunk = 64 << 10

const mirrorFlushBytes = 4 << 20

type Exporter struct {
	DBPath    string
	MirrorDir string

	mirrors map[string]*mirrorState
	stamp   syncStamp
}

type mirrorState struct {
	size    int64
	lastSeq int64
}

type fileStamp struct {
	modNS int64
	size  int64
}

type syncStamp struct {
	db, wal, mirrorDir fileStamp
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
	db, err := statStamp(x.DBPath)
	if errors.Is(err, fs.ErrNotExist) {
		return SyncStats{}, nil
	}
	if err != nil {
		return SyncStats{}, fmt.Errorf("opencode: stat %s: %w", x.DBPath, err)
	}
	wal, err := statStamp(x.DBPath + "-wal")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return SyncStats{}, fmt.Errorf("opencode: stat %s: %w", x.DBPath+"-wal", err)
	}
	mirrorDir, err := statStamp(x.MirrorDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return SyncStats{}, fmt.Errorf("opencode: stat %s: %w", x.MirrorDir, err)
	}
	stamp := syncStamp{db: db, wal: wal, mirrorDir: mirrorDir}
	if len(x.mirrors) > 0 && stamp == x.stamp {
		return SyncStats{}, nil
	}
	handle, err := openReadOnly(x.DBPath)
	if err != nil {
		return SyncStats{}, err
	}
	defer handle.Close()
	if err := requireTables(ctx, handle); err != nil {
		return SyncStats{}, err
	}
	sessions, skipped, err := listSessions(ctx, handle)
	if err != nil {
		return SyncStats{}, err
	}
	if err := os.MkdirAll(x.MirrorDir, 0o700); err != nil {
		return SyncStats{}, fmt.Errorf("opencode: create mirror directory: %w", err)
	}
	if x.mirrors == nil {
		x.mirrors = map[string]*mirrorState{}
	}
	stats := SyncStats{Skipped: skipped}
	live := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		live[s.id] = true
		if !sessionIDRE.MatchString(s.id) {
			stats.Skipped = append(stats.Skipped, fmt.Sprintf("session id %q is not a safe file name", s.id))
			continue
		}
		n, err := x.syncSession(ctx, handle, s)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return stats, ctx.Err()
		case errors.Is(err, errMessagesUnreadable):
			return stats, err
		default:
			stats.Skipped = append(stats.Skipped, err.Error())
			continue
		}
		stats.Sessions++
		stats.Messages += n
	}
	for id := range x.mirrors {
		if !live[id] {
			delete(x.mirrors, id)
		}
	}
	after, err := statStamp(x.MirrorDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return stats, fmt.Errorf("opencode: stat %s: %w", x.MirrorDir, err)
	}
	if len(stats.Skipped) == 0 && after == stamp.mirrorDir {
		x.stamp = stamp
	}
	return stats, nil
}

func statStamp(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{modNS: info.ModTime().UnixNano(), size: info.Size()}, nil
}

func openReadOnly(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("opencode: open %s: %w", path, err)
	}
	q := url.Values{"mode": {"ro"}, "_query_only": {"1"}, "_busy_timeout": {"5000"}}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: q.Encode()}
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

func listSessions(ctx context.Context, db *sql.DB) ([]sessionRow, []string, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, directory, project_id, time_created FROM session_v2 ORDER BY time_created, id`)
	if err != nil {
		return nil, nil, fmt.Errorf("opencode: list sessions: %w", err)
	}
	defer rows.Close()
	var sessions []sessionRow
	var skipped []string
	for n := 1; rows.Next(); n++ {
		var id, directory, project sql.NullString
		var created sql.NullInt64
		if err := rows.Scan(&id, &directory, &project, &created); err != nil {
			skipped = append(skipped, fmt.Sprintf("session row %d of session_v2 cannot be read and is skipped: %v", n, err))
			continue
		}
		switch {
		case !id.Valid || id.String == "":
			skipped = append(skipped, fmt.Sprintf("session row %d of session_v2 has no id and is skipped", n))
		case !created.Valid:
			skipped = append(skipped, fmt.Sprintf("session %s has no creation time and is skipped", id.String))
		default:
			sessions = append(sessions, sessionRow{
				id:          id.String,
				directory:   directory.String,
				projectID:   project.String,
				timeCreated: created.Int64,
			})
		}
	}
	return sessions, skipped, rows.Err()
}

func (x *Exporter) mirrorPath(id string) string {
	return filepath.Join(x.MirrorDir, id+".jsonl")
}

func (x *Exporter) syncSession(ctx context.Context, db *sql.DB, s sessionRow) (int, error) {
	state, err := x.loadMirror(s.id)
	if err != nil {
		return 0, err
	}
	path := x.mirrorPath(s.id)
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
		return 0, unreadableMessages(s.id, err)
	}
	defer rows.Close()
	count, lastSeq := 0, state.lastSeq
	for rows.Next() {
		var seq int64
		var created sql.NullInt64
		var messageID, typ, data sql.NullString
		if err := rows.Scan(&seq, &messageID, &typ, &created, &data); err != nil {
			return 0, fmt.Errorf("opencode: read message row of session %s: %w", s.id, err)
		}
		switch {
		case !messageID.Valid || !typ.Valid || !created.Valid || !data.Valid:
			return 0, fmt.Errorf("opencode: message %s at seq %d of session %s holds a NULL column",
				messageID.String, seq, s.id)
		case !json.Valid([]byte(data.String)):
			return 0, fmt.Errorf("opencode: message %s of session %s holds invalid JSON", messageID.String, s.id)
		}
		if typ.String == "assistant" && !assistantComplete(data.String) {
			break
		}
		m := messageLine{
			SessionID:   s.id,
			Seq:         seq,
			MessageID:   messageID.String,
			Type:        typ.String,
			TimeCreated: created.Int64,
			Data:        json.RawMessage(data.String),
		}
		if err := writeLine(&out, m); err != nil {
			return 0, err
		}
		count++
		lastSeq = m.Seq
		if out.Len() >= mirrorFlushBytes {
			if err := flushMirror(path, state, &out, lastSeq); err != nil {
				return 0, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, unreadableMessages(s.id, err)
	}
	if err := flushMirror(path, state, &out, lastSeq); err != nil {
		return 0, err
	}
	return count, nil
}

func unreadableMessages(session string, err error) error {
	return fmt.Errorf("%w: session %s: %w", errMessagesUnreadable, session, err)
}

func flushMirror(path string, state *mirrorState, out *bytes.Buffer, lastSeq int64) error {
	if out.Len() == 0 {
		return nil
	}
	if err := appendFile(path, out.Bytes()); err != nil {
		return err
	}
	state.size += int64(out.Len())
	state.lastSeq = lastSeq
	out.Reset()
	return nil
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
	if d.Time.Completed == nil {
		return false
	}
	_, err := d.Time.Completed.Float64()
	return err == nil
}

func writeLine(out *bytes.Buffer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("opencode: encode mirror record: %w", err)
	}
	return nil
}

func (x *Exporter) loadMirror(id string) (*mirrorState, error) {
	path := x.mirrorPath(id)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		state := &mirrorState{lastSeq: -1}
		x.mirrors[id] = state
		return state, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opencode: stat mirror %s: %w", path, err)
	}
	if state, ok := x.mirrors[id]; ok && state.size == info.Size() {
		return state, nil
	}
	size, lastSeq, err := readMirrorTail(path, info.Size())
	if err != nil {
		return nil, err
	}
	state := &mirrorState{size: size, lastSeq: lastSeq}
	x.mirrors[id] = state
	return state, nil
}

func readMirrorTail(path string, size int64) (int64, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, fmt.Errorf("opencode: read mirror %s: %w", path, err)
	}
	defer f.Close()
	complete, lastSeq, err := mirrorTail(f, path, size)
	if err != nil {
		return 0, 0, err
	}
	if complete < size {
		if err := os.Truncate(path, complete); err != nil {
			return 0, 0, fmt.Errorf("opencode: trim partial mirror record in %s: %w", path, err)
		}
	}
	return complete, lastSeq, nil
}

func mirrorTail(r io.ReaderAt, path string, size int64) (int64, int64, error) {
	var complete int64
	if at, err := lastLineEnd(r, path, size); err == nil {
		complete = at + 1
	} else if !errors.Is(err, errNoLineEnd) {
		return 0, 0, err
	}
	for end := complete; end > 0; {
		start := int64(0)
		if at, err := lastLineEnd(r, path, end-1); err == nil {
			start = at + 1
		} else if !errors.Is(err, errNoLineEnd) {
			return 0, 0, err
		}
		line := make([]byte, end-1-start)
		if _, err := r.ReadAt(line, start); err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, fmt.Errorf("opencode: read mirror %s: %w", path, err)
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var m struct {
				Seq *int64 `json:"seq"`
			}
			if err := json.Unmarshal(line, &m); err != nil {
				return 0, 0, fmt.Errorf("opencode: mirror %s holds a record that is not JSON: %w", path, err)
			}
			if m.Seq != nil {
				return complete, *m.Seq, nil
			}
		}
		end = start
	}
	return complete, -1, nil
}

func lastLineEnd(r io.ReaderAt, path string, end int64) (int64, error) {
	buf := make([]byte, mirrorChunk)
	for end > 0 {
		start := max(0, end-mirrorChunk)
		n, err := r.ReadAt(buf[:end-start], start)
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i), nil
		}
		if n == 0 && err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("opencode: read mirror %s: %w", path, err)
		}
		end = start
	}
	return 0, errNoLineEnd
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
