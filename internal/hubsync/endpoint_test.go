package hubsync

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
	"github.com/nibzard/ohya/internal/pi"
	"github.com/nibzard/ohya/internal/store"
)

const (
	deviceA = "0123456789abcdef0123456789abcdef"
	deviceB = "ffffffffffffffffffffffffffffffff"
)

func fixtureRecords(t *testing.T) []Record {
	t.Helper()
	recs := framedFixture(t, "claude-code", "main-session.jsonl")
	if len(recs) != 16 {
		t.Fatalf("fixture records = %d, want 16", len(recs))
	}
	return recs
}

func framedFixture(t *testing.T, agent, name string) []Record {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", agent, name))
	if err != nil {
		t.Fatal(err)
	}
	var recs []Record
	off := int64(0)
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		recs = append(recs, Record{Offset: off, JSON: data[:idx:idx]})
		off += int64(idx) + 1
		data = data[idx+1:]
	}
	return recs
}

func fixtureBatch(deviceID, sourceID string, recs []Record) Batch {
	return Batch{DeviceID: deviceID, SourceID: sourceID,
		Start: recs[0].Offset, End: recs[len(recs)-1].End(), Records: recs}
}

func rawLine(sessionID, content string) []byte {
	return []byte(fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"role":"user","content":%q}}`, sessionID, content))
}

type server struct {
	t      *testing.T
	ep     *Endpoint
	addr   string
	cancel context.CancelFunc
	done   chan error
	wait   sync.Once
}

func (s *server) stop() {
	s.cancel()
	s.wait.Do(func() {
		select {
		case err := <-s.done:
			if err != nil {
				s.t.Errorf("serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			s.t.Error("serve did not stop within 10 s")
		}
	})
}

type alwaysAuthorized struct{}

func (alwaysAuthorized) Authorize(context.Context, string) error { return nil }

func (alwaysAuthorized) WatchRevocations(ctx context.Context, _ func(string)) error {
	<-ctx.Done()
	return nil
}

type staticAuth struct {
	alwaysAuthorized
	device string
}

func (a staticAuth) Authenticate(context.Context, net.Conn) (string, error) {
	return a.device, nil
}

func startEndpoint(t *testing.T, db *store.DB, auth Authenticator, opts Options) *server {
	t.Helper()
	if auth == nil {
		auth = staticAuth{device: deviceA}
	}
	ep, err := NewEndpoint(db, auth, opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ep.Serve(ctx, ln) }()
	s := &server{t: t, ep: ep, addr: ln.Addr().String(), cancel: cancel, done: done}
	t.Cleanup(s.stop)
	return s
}

type deviceConn struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

func dial(t *testing.T, addr string) *deviceConn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	d := &deviceConn{t: t, conn: conn, br: bufio.NewReader(conn)}
	t.Cleanup(func() { conn.Close() })
	return d
}

func (d *deviceConn) deadline() {
	d.t.Helper()
	if err := d.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deviceConn) register(reg Registration) {
	d.t.Helper()
	d.deadline()
	if err := WriteRegistration(d.conn, reg); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deviceConn) send(b Batch) {
	d.t.Helper()
	d.deadline()
	if err := WriteBatch(d.conn, b); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deviceConn) sendCompressed(b Batch) {
	d.t.Helper()
	d.deadline()
	if err := WriteBatchCompressed(d.conn, b); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deviceConn) reply() (Ack, *Error) {
	d.t.Helper()
	d.deadline()
	ack, perr, err := ReadReply(d.br)
	if err != nil {
		d.t.Fatalf("read reply: %v", err)
	}
	return ack, perr
}

func (d *deviceConn) mustAck(want Ack) Ack {
	d.t.Helper()
	ack, perr := d.reply()
	if perr != nil {
		d.t.Fatalf("reply error = %+v; want ack %+v", perr, want)
	}
	if ack != want {
		d.t.Fatalf("ack = %+v; want %+v", ack, want)
	}
	return ack
}

func (d *deviceConn) wantError(code ErrorCode, sub string) *Error {
	d.t.Helper()
	ack, perr := d.reply()
	if perr == nil {
		d.t.Fatalf("reply ack = %+v; want error %v", ack, code)
	}
	if perr.Code != code {
		d.t.Fatalf("error code = %v (%q); want %v", perr.Code, perr.Message, code)
	}
	if sub != "" && !strings.Contains(perr.Message, sub) {
		d.t.Fatalf("error message = %q; want text %q", perr.Message, sub)
	}
	return perr
}

func (d *deviceConn) expectClosed() {
	d.t.Helper()
	d.deadline()
	_, _, err := ReadReply(d.br)
	var ne net.Error
	switch {
	case err == nil:
		d.t.Fatal("connection is still open; want the hub to close it")
	case errors.As(err, &ne) && ne.Timeout():
		d.t.Fatalf("the hub holds the connection open in silence until the read deadline; want a close: %v", err)
	case !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET):
		d.t.Fatalf("read after the hub closed the connection = %v; want an end of file or a reset", err)
	}
}

type peerAuth struct {
	alwaysAuthorized
	mu  sync.Mutex
	ids map[string]string
}

func newPeerAuth() *peerAuth { return &peerAuth{ids: map[string]string{}} }

func (a *peerAuth) assign(conn net.Conn, deviceID string) {
	a.mu.Lock()
	a.ids[conn.LocalAddr().String()] = deviceID
	a.mu.Unlock()
}

func (a *peerAuth) Authenticate(_ context.Context, conn net.Conn) (string, error) {
	key := conn.RemoteAddr().String()
	deadline := time.Now().Add(2 * time.Second)
	for {
		a.mu.Lock()
		id, ok := a.ids[key]
		a.mu.Unlock()
		if ok {
			return id, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("hubsync test: peer %s has no assigned identity", key)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func newTestDB(t *testing.T) *store.DB {
	t.Helper()
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	return hub
}

func mustRegisterVia(t *testing.T, d *deviceConn, deviceID, sourceID, path string) {
	t.Helper()
	d.register(Registration{DeviceID: deviceID, SourceID: sourceID,
		Agent: claudecode.AgentName, Path: path})
	d.mustAck(Ack{})
}

func queryInt(t *testing.T, hub *store.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := hub.Writer().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func dumpEvents(t *testing.T, hub *store.DB) []string {
	t.Helper()
	rows, err := hub.Writer().Query(
		`SELECT id, session_id, source_id, source_offset, time_ms, kind, role, tool_name, text, raw_json, metadata,
		        ordinal, duplicate_of
		 FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, offset int64
		var sid, sourceID, kind, raw, metadata string
		var timeMS, ordinal, duplicateOf sql.NullInt64
		var role, tool, text sql.NullString
		if err := rows.Scan(&id, &sid, &sourceID, &offset, &timeMS, &kind, &role, &tool, &text, &raw, &metadata,
			&ordinal, &duplicateOf); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d|%s|%s|%d|%+v|%s|%+v|%+v|%q|%s|%s|%+v|%+v",
			id, sid, sourceID, offset, timeMS, kind, role, tool, text.String, raw, metadata, ordinal, duplicateOf))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func dumpSessions(t *testing.T, hub *store.DB) []string {
	t.Helper()
	rows, err := hub.Writer().Query(
		`SELECT id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
		        started_at_ms, last_event_at_ms, event_count, metadata
		 FROM sessions ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, agent, device, native, metadata string
		var count int
		var repo, cwd, branch, model, firstPrompt sql.NullString
		var started, last sql.NullInt64
		if err := rows.Scan(&id, &agent, &device, &native, &repo, &cwd, &branch, &model,
			&firstPrompt, &started, &last, &count, &metadata); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%+v|%+v|%+v|%+v|%q|%+v|%+v|%d|%s",
			id, agent, device, native, repo, cwd, branch, model, firstPrompt.String,
			started, last, count, metadata))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEndpointCommitsFixtureLikeLocalIngestion(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})

	recs := fixtureRecords(t)
	batch := fixtureBatch(deviceA, "src-1", recs)

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/home/dev/s.jsonl")
	d.send(batch)
	ack := d.mustAck(Ack{Cursor: 6528, Inserted: 16})

	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != ack.Cursor {
		t.Fatalf("committed cursor = %d; want the acknowledged %d", got, ack.Cursor)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 16 {
		t.Fatalf("events = %d, want 16", got)
	}
	if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 16 {
		t.Fatalf("event_count = %d, want 16", got)
	}

	next := rawLine("00000000-0000-4000-8000-0000000000a1", "one more prompt")
	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 6528, End: 6528 + int64(len(next)) + 1,
		Records: []Record{{Offset: 6528, JSON: next}}})
	d.mustAck(Ack{Cursor: 6529 + int64(len(next)), Inserted: 1})

	if got := queryInt(t, db,
		`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'prime'`); got == 0 {
		t.Fatal("FTS holds no match for the fixture text")
	}

	local := newTestDB(t)
	if err := local.RegisterSource(context.Background(), "src-1", deviceA,
		claudecode.AgentName, "/home/dev/s.jsonl"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "claude-code", "main-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, perr := claudecode.Parse(data, 0, claudecode.Options{SourceScope: "src-1"})
	if perr != nil {
		t.Fatal(perr)
	}
	if _, err := local.Ingest(context.Background(), store.Batch{
		SourceID: "src-1", DeviceID: deviceA,
		Events: events.FromClaudeCodeRecords(parsed.Records)}); err != nil {
		t.Fatal(err)
	}
	tail := append(append([]byte{}, next...), '\n')
	parsedTail, perr := claudecode.Parse(tail, 6528, claudecode.Options{SourceScope: "src-1"})
	if perr != nil {
		t.Fatal(perr)
	}
	if _, err := local.Ingest(context.Background(), store.Batch{
		SourceID: "src-1", DeviceID: deviceA,
		Events: events.FromClaudeCodeRecords(parsedTail.Records)}); err != nil {
		t.Fatal(err)
	}

	gotEvents, wantEvents := dumpEvents(t, db), dumpEvents(t, local)
	if len(gotEvents) != len(wantEvents) {
		t.Fatalf("events via endpoint = %d rows; local = %d", len(gotEvents), len(wantEvents))
	}
	for i := range gotEvents {
		if gotEvents[i] != wantEvents[i] {
			t.Fatalf("events row %d differs:\n endpoint: %s\n local:    %s", i, gotEvents[i], wantEvents[i])
		}
	}
	gotSessions, wantSessions := dumpSessions(t, db), dumpSessions(t, local)
	if len(gotSessions) != len(wantSessions) || len(gotSessions) != 1 {
		t.Fatalf("sessions via endpoint = %d; local = %d; want 1", len(gotSessions), len(wantSessions))
	}
	if gotSessions[0] != wantSessions[0] {
		t.Fatalf("sessions row differs:\n endpoint: %s\n local:    %s", gotSessions[0], wantSessions[0])
	}
}

func TestEndpointCommitsCodexLikeLocalIngestion(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	d := dial(t, s.addr)
	register := func(source, path string) {
		d.register(Registration{DeviceID: deviceA, SourceID: source, Agent: codex.AgentName, Path: path})
		d.mustAck(Ack{})
	}

	main := framedFixture(t, "codex", "main-session.jsonl")
	page := framedFixture(t, "codex", "resumed-page.jsonl")
	register("src-main", "/main.jsonl")
	register("src-page", "/page.jsonl")
	d.send(fixtureBatch(deviceA, "src-main", main[:5]))
	d.mustAck(Ack{Cursor: main[4].End(), Inserted: 5})
	d.send(fixtureBatch(deviceA, "src-main", main[3:]))
	d.mustAck(Ack{Cursor: 4780, Inserted: 9})
	d.send(fixtureBatch(deviceA, "src-page", page))
	d.mustAck(Ack{Cursor: 2048, Inserted: 5})

	register("src-gap", "/gap.jsonl")
	d.send(fixtureBatch(deviceA, "src-gap", main[1:3]))
	d.wantError(CodeRejected, "")
	if got := queryInt(t, db, `SELECT count(*) FROM events WHERE source_id='src-gap'`); got != 0 {
		t.Fatalf("gap source stored %d events", got)
	}

	local := newTestDB(t)
	ctx := context.Background()
	for _, src := range []struct{ id, path, name string }{
		{"src-main", "/main.jsonl", "main-session.jsonl"},
		{"src-page", "/page.jsonl", "resumed-page.jsonl"},
		{"src-gap", "/gap.jsonl", ""},
	} {
		if err := local.RegisterSource(ctx, src.id, deviceA, codex.AgentName, src.path); err != nil {
			t.Fatal(err)
		}
		if src.name == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "codex", src.name))
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := events.Parse(codex.AgentName, data, 0, events.Options{SourceScope: src.id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := local.Ingest(ctx, store.Batch{SourceID: src.id, DeviceID: deviceA, Events: parsed.Events}); err != nil {
			t.Fatal(err)
		}
	}
	gotEvents, wantEvents := dumpEvents(t, db), dumpEvents(t, local)
	if len(gotEvents) != len(wantEvents) || len(gotEvents) != 19 {
		t.Fatalf("events via endpoint = %d rows; local = %d; want 19", len(gotEvents), len(wantEvents))
	}
	for i := range gotEvents {
		if gotEvents[i] != wantEvents[i] {
			t.Fatalf("events row %d differs:\n endpoint: %s\n local:    %s", i, gotEvents[i], wantEvents[i])
		}
	}
	gotSessions, wantSessions := dumpSessions(t, db), dumpSessions(t, local)
	if len(gotSessions) != 1 || len(wantSessions) != 1 || gotSessions[0] != wantSessions[0] {
		t.Fatalf("sessions differ:\n endpoint: %v\n local:    %v", gotSessions, wantSessions)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM events WHERE duplicate_of IS NOT NULL`); got != 2 {
		t.Fatalf("duplicates = %d, want the page's 2 replayed records", got)
	}

	register("src-bad", "/bad.jsonl")
	bad := framedFixture(t, "codex", "malformed-line.jsonl")
	d.send(fixtureBatch(deviceA, "src-bad", bad))
	ack, _ := d.reply()
	if !ack.Stopped || ack.StopOffset != 502 || ack.Cursor != 502 || ack.Inserted != 2 {
		t.Fatalf("malformed ack = %+v", ack)
	}
}

func TestAckFollowsDurableCommit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hub.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})

	recs := fixtureRecords(t)
	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(fixtureBatch(deviceA, "src-1", recs))
	ack := d.mustAck(Ack{Cursor: 6528, Inserted: 16})

	d.conn.Close()
	s.stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var cursor int64
	var count int
	if err := reopened.Writer().QueryRow(
		`SELECT cursor_bytes, (SELECT count(*) FROM events) FROM sources WHERE id='src-1'`).
		Scan(&cursor, &count); err != nil {
		t.Fatal(err)
	}
	if cursor != ack.Cursor || count != 16 {
		t.Fatalf("after reopen: cursor = %d, events = %d; want %d and 16", cursor, count, ack.Cursor)
	}
}

func TestReplayAndOverlap(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	recs := fixtureRecords(t)

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(fixtureBatch(deviceA, "src-1", recs))
	d.mustAck(Ack{Cursor: 6528, Inserted: 16})

	d.send(fixtureBatch(deviceA, "src-1", recs))
	d.mustAck(Ack{Cursor: 6528, Inserted: 0})
	if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 16 {
		t.Fatalf("event_count after replay = %d, want 16", got)
	}
	if got := queryInt(t, db,
		`SELECT count(*) FROM session_token_usage`); got != 2 {
		t.Fatalf("usage rows after replay = %d, want 2", got)
	}

	next := rawLine("00000000-0000-4000-8000-0000000000a1", "overlap tail")
	extended := append(append([]Record{}, recs...),
		Record{Offset: 6528, JSON: next})
	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 0, End: 6528 + int64(len(next)) + 1, Records: extended})
	d.mustAck(Ack{Cursor: 6529 + int64(len(next)), Inserted: 1})
	if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 17 {
		t.Fatalf("event_count after overlap = %d, want 17", got)
	}

	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 6529 + int64(len(next)), End: 6529 + int64(len(next))})
	d.mustAck(Ack{Cursor: 6529 + int64(len(next)), Inserted: 0})
}

func TestConflictingRetryRejected(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	recs := fixtureRecords(t)

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(fixtureBatch(deviceA, "src-1", recs))
	d.mustAck(Ack{Cursor: 6528, Inserted: 16})

	tampered := append([]Record{}, recs...)
	tampered[0].JSON = []byte(`{"type":"user","sessionId":"00000000-0000-4000-8000-0000000000ff","message":{"role":"user","content":"rewritten"}}`)
	tampered[0].JSON = append([]byte{}, tampered[0].JSON...)
	for i := 1; i < len(tampered); i++ {
		tampered[i].Offset = tampered[i-1].End()
	}
	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 0, End: tampered[len(tampered)-1].End(), Records: tampered})
	d.wantError(CodeRejected, "conflicting retry")

	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 16 {
		t.Fatalf("events after conflict = %d, want 16", got)
	}
	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != 6528 {
		t.Fatalf("cursor after conflict = %d, want 6528", got)
	}
	next := rawLine("00000000-0000-4000-8000-0000000000a1", "still works")
	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 6528, End: 6529 + int64(len(next)),
		Records: []Record{{Offset: 6528, JSON: next}}})
	d.mustAck(Ack{Cursor: 6529 + int64(len(next)), Inserted: 1})
}

func TestGapRejected(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	recs := fixtureRecords(t)

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(fixtureBatch(deviceA, "src-1", recs))
	d.mustAck(Ack{Cursor: 6528, Inserted: 16})

	next := rawLine("00000000-0000-4000-8000-0000000000a1", "ahead of the cursor")
	skipping := Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 6528 + 100, End: 6528 + 100 + int64(len(next)) + 1,
		Records: []Record{{Offset: 6528 + 100, JSON: next}}}
	d.send(skipping)
	d.wantError(CodeRejected, "bytes would be skipped")
	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != 6528 {
		t.Fatalf("cursor after gap = %d, want 6528", got)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 16 {
		t.Fatalf("events after gap = %d, want 16", got)
	}

	discontinuous := Batch{DeviceID: deviceA, SourceID: "src-1", Start: 6528, End: 6528 + 2*(int64(len(next))+1),
		Records: []Record{
			{Offset: 6528, JSON: next},
			{Offset: 6528 + int64(len(next)) + 10, JSON: next},
		}}
	d.send(discontinuous)
	d.wantError(CodeRejected, "record 1 starts at offset")

	badEnd := fixtureBatch(deviceA, "src-1", recs)
	badEnd.End += 7
	d.send(badEnd)
	d.wantError(CodeRejected, "last record ends at")
}

func TestOfflineRecoveryDropsAndReplays(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	recs := fixtureRecords(t)
	batch := fixtureBatch(deviceA, "src-1", recs)

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(batch)
	if err := d.conn.Close(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`) == 6528 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hub did not commit the batch after the connection dropped")
		}
		time.Sleep(5 * time.Millisecond)
	}

	d2 := dial(t, s.addr)
	mustRegisterVia(t, d2, deviceA, "src-1", "/p/s.jsonl")
	d2.send(batch)
	d2.mustAck(Ack{Cursor: 6528, Inserted: 0})
	if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 16 {
		t.Fatalf("event_count after replay = %d, want 16 (no duplicate events)", got)
	}

	next := rawLine("00000000-0000-4000-8000-0000000000a1", "after recovery")
	d2.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 6528, End: 6529 + int64(len(next)),
		Records: []Record{{Offset: 6528, JSON: next}}})
	d2.mustAck(Ack{Cursor: 6529 + int64(len(next)), Inserted: 1})
}

func TestRolledBackTransactionLeavesCursorUnchanged(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond, Attempts: 2}})

	l0 := rawLine("sess-1", "record zero")
	l1 := rawLine("sess-1", "record one")
	l2 := rawLine("sess-1", "record two")
	off1 := int64(len(l0) + 1)
	if _, err := db.Writer().Exec(fmt.Sprintf(
		`CREATE TRIGGER rollback_probe BEFORE INSERT ON events
		 WHEN NEW.source_offset = %d
		 BEGIN SELECT RAISE(ABORT, 'probe failure'); END`, off1)); err != nil {
		t.Fatal(err)
	}

	batch := Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 0, End: int64(len(l0) + 1 + len(l1) + 1 + len(l2) + 1),
		Records: []Record{{Offset: 0, JSON: l0}, {Offset: off1, JSON: l1}, {JSON: l2}}}
	batch.Records[2].Offset = batch.Records[1].End()

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(batch)
	d.wantError(CodeInternal, "probe failure")
	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != 0 {
		t.Fatalf("cursor after rolled-back commit = %d, want 0", got)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 0 {
		t.Fatalf("events after rolled-back commit = %d, want 0", got)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM sessions WHERE event_count > 0`); got != 0 {
		t.Fatal("a session kept an aggregate from a rolled-back commit")
	}

	if _, err := db.Writer().Exec(`DROP TRIGGER rollback_probe`); err != nil {
		t.Fatal(err)
	}
	d.send(batch)
	d.mustAck(Ack{Cursor: batch.End, Inserted: 3})
}

func TestMalformedRecordCommitsPrefixAndStops(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})

	good := rawLine("sess-1", "commits")
	bad := []byte(`{"type":"user","sessionId":`)
	after := rawLine("sess-1", "valid after the malformed record")
	off1 := int64(len(good) + 1)
	off2 := off1 + int64(len(bad)) + 1
	batch := Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: 0, End: off2 + int64(len(after)) + 1,
		Records: []Record{{Offset: 0, JSON: good}, {Offset: off1, JSON: bad}, {Offset: off2, JSON: after}}}

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/p/s.jsonl")
	d.send(batch)
	ack, perr := d.reply()
	if perr != nil {
		t.Fatalf("stopped batch was rejected: %+v", perr)
	}
	if !ack.Stopped || ack.Cursor != off1 || ack.StopOffset != off1 || ack.Inserted != 1 {
		t.Fatalf("stop ack = %+v; want stopped, cursor %d, stop offset %d, 1 insert", ack, off1, off1)
	}
	if !strings.Contains(ack.Stop, fmt.Sprintf("offset %d", off1)) {
		t.Fatalf("stop reason = %q; want offset %d in it", ack.Stop, off1)
	}
	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != off1 {
		t.Fatalf("cursor after stop = %d, want %d", got, off1)
	}
	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 1 {
		t.Fatalf("events after stop = %d, want 1", got)
	}

	d.send(batch)
	ack, perr = d.reply()
	if perr != nil || !ack.Stopped || ack.Cursor != off1 || ack.StopOffset != off1 || ack.Inserted != 0 {
		t.Fatalf("replayed stop = %+v, %+v; want the same stop with 0 inserts", ack, perr)
	}
	skip := Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: off2, End: off2 + int64(len(after)) + 1,
		Records: []Record{{Offset: off2, JSON: after}}}
	d.send(skip)
	d.wantError(CodeRejected, "bytes would be skipped")

	embedded := append(append([]byte{}, good...), '\n')
	embedded = append(embedded, []byte(`{"type":"user","sessionId":"x"}`)...)
	d.send(Batch{DeviceID: deviceA, SourceID: "src-1",
		Start: off1, End: off1 + int64(len(embedded)) + 1,
		Records: []Record{{Offset: off1, JSON: embedded}}})
	d.wantError(CodeRejected, "exactly one record")
}

func TestCapabilityNegotiationAnswersWelcome(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{})

	negotiating := dial(t, s.addr)
	negotiating.deadline()
	if err := WriteCapabilities(negotiating.conn, CapZstdBatches|CapSourceWorkspace|Capabilities(1<<15)); err != nil {
		t.Fatal(err)
	}
	caps, perr, err := ReadWelcome(negotiating.br)
	if err != nil || perr != nil {
		t.Fatalf("welcome = %+v, %v", perr, err)
	}
	if want := CapZstdBatches | CapSourceWorkspace; caps != want {
		t.Fatalf("welcome caps = %b; want %b, the offered bits that this hub honors", caps, want)
	}
	mustRegisterVia(t, negotiating, deviceA, "src-1", "/a.jsonl")

	plain := dial(t, s.addr)
	mustRegisterVia(t, plain, deviceA, "src-2", "/a.jsonl")
	recs := fixtureRecords(t)
	plain.send(fixtureBatch(deviceA, "src-2", recs))
	plain.mustAck(Ack{Cursor: 6528, Inserted: 16})
}

func TestCompressedBatchCommitsLikePlain(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})

	recs := fixtureRecords(t)
	batch := fixtureBatch(deviceA, "src-1", recs)

	compressed := dial(t, s.addr)
	mustRegisterVia(t, compressed, deviceA, "src-1", "/a.jsonl")
	compressed.sendCompressed(batch)
	compressed.mustAck(Ack{Cursor: 6528, Inserted: 16})
	compressed.sendCompressed(batch)
	compressed.mustAck(Ack{Cursor: 6528, Inserted: 0})

	plain := dial(t, s.addr)
	mustRegisterVia(t, plain, deviceA, "src-2", "/a.jsonl")
	plain.send(fixtureBatch(deviceA, "src-2", recs))
	plain.mustAck(Ack{Cursor: 6528, Inserted: 16})

	if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 32 {
		t.Fatalf("events = %d, want 16 from each path", got)
	}
	if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != 6528 {
		t.Fatalf("compressed cursor = %d, want 6528", got)
	}
}

func TestRegistrationLifecycle(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{})

	d := dial(t, s.addr)
	mustRegisterVia(t, d, deviceA, "src-1", "/a.jsonl")
	mustRegisterVia(t, d, deviceA, "src-1", "/a.jsonl")
	d.register(Registration{DeviceID: deviceA, SourceID: "src-1",
		Agent: claudecode.AgentName, Path: "/moved.jsonl"})
	d.mustAck(Ack{})
	var path string
	if err := db.Writer().QueryRow(`SELECT path FROM sources WHERE id='src-1'`).Scan(&path); err != nil || path != "/moved.jsonl" {
		t.Fatalf("path = %q, %v; want /moved.jsonl", path, err)
	}
	d.register(Registration{DeviceID: deviceA, SourceID: "src-2",
		Agent: "nonesuch", Path: "/c.jsonl"})
	d.wantError(CodeUnsupported, "no parser")
	d.register(Registration{DeviceID: deviceA, SourceID: "src-3",
		Agent: codex.AgentName, Path: "/rollout.jsonl"})
	d.mustAck(Ack{})
}

func TestOwnershipAndIdentity(t *testing.T) {
	db := newTestDB(t)
	auth := newPeerAuth()
	s := startEndpoint(t, db, auth, Options{})
	recs := fixtureRecords(t)

	a := dial(t, s.addr)
	auth.assign(a.conn, deviceA)
	mustRegisterVia(t, a, deviceA, "src-1", "/a.jsonl")
	a.send(fixtureBatch(deviceA, "src-1", recs))
	a.mustAck(Ack{Cursor: 6528, Inserted: 16})

	liar := dial(t, s.addr)
	auth.assign(liar.conn, deviceA)
	liar.register(Registration{DeviceID: deviceB, SourceID: "src-9",
		Agent: claudecode.AgentName, Path: "/lie.jsonl"})
	liar.wantError(CodeAuth, "belongs to")
	liar.expectClosed()

	b := dial(t, s.addr)
	auth.assign(b.conn, deviceB)
	b.register(Registration{DeviceID: deviceB, SourceID: "src-1",
		Agent: claudecode.AgentName, Path: "/a.jsonl"})
	b.wantError(CodeOwnership, "ownership")
	b.send(fixtureBatch(deviceB, "src-1", recs))
	b.wantError(CodeOwnership, "claims device")
	b.send(fixtureBatch(deviceB, "src-b", recs[:1]))
	b.wantError(CodeUnknownSource, "not registered")

	a2 := dial(t, s.addr)
	auth.assign(a2.conn, deviceA)
	mustRegisterVia(t, a2, deviceA, "src-1", "/a.jsonl")
	a2.send(fixtureBatch(deviceA, "src-1", recs))
	a2.mustAck(Ack{Cursor: 6528, Inserted: 0})
	if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 16 {
		t.Fatalf("event_count after foreign attempts = %d, want 16", got)
	}
}

func TestUnauthenticatedConnectionClose(t *testing.T) {
	db := newTestDB(t)
	auth := newPeerAuth()
	s := startEndpoint(t, db, auth, Options{})

	d := dial(t, s.addr)
	auth.assign(d.conn, deviceA)
	mustRegisterVia(t, d, deviceA, "src-1", "/a.jsonl")

	refused := dial(t, s.addr)
	refused.register(Registration{DeviceID: deviceA, SourceID: "src-2",
		Agent: claudecode.AgentName, Path: "/b.jsonl"})
	refused.wantError(CodeAuth, "no assigned identity")
	refused.expectClosed()
}

func TestSessionSendsNothingAfterCancellation(t *testing.T) {
	hub, device := net.Pipe()
	defer device.Close()
	defer hub.Close()
	go func() {
		_, _ = io.Copy(io.Discard, device)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	session := &connSession{ctx: ctx, conn: hub}
	if _, err := session.Write([]byte{markerAck}); err != nil {
		t.Fatalf("write before cancellation failed: %v", err)
	}
	cancel()
	if _, err := session.Write([]byte{markerAck}); !errors.Is(err, context.Canceled) {
		t.Fatalf("write after cancellation = %v; want context.Canceled", err)
	}
}

func TestBrokenFramesCloseConnection(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{})

	badVersion := func() []byte {
		var buf bytes.Buffer
		batch := fixtureBatch(deviceA, "src-1", fixtureRecords(t)[:1])
		if err := WriteBatch(&buf, batch); err != nil {
			t.Fatal(err)
		}
		frame := buf.Bytes()
		frame[1] = ProtocolVersion + 1
		return frame
	}()
	d := dial(t, s.addr)
	if _, err := d.conn.Write(badVersion); err != nil {
		t.Fatal(err)
	}
	d.wantError(CodeVersion, "version")
	d.expectClosed()

	head := []byte{'B', ProtocolVersion}
	head = appendLen16(head, deviceA)
	head = append(head, deviceA...)
	head = appendLen16(head, "src-1")
	head = append(head, "src-1"...)
	head = append(head, 0, 0, 0, 0, 0, 0, 0, 0)
	head = append(head, 0, 0, 0, 0, 0, 0, 0, 16)
	head = append(head, 0, 0, 0, 1)
	head = append(head, 0, 0, 0, 0, 0, 0, 0, 0)
	var big [4]byte
	binary.BigEndian.PutUint32(big[:], uint32(MaxRecordBytes+1))
	head = append(head, big[:]...)
	d = dial(t, s.addr)
	if _, err := d.conn.Write(head); err != nil {
		t.Fatal(err)
	}
	d.wantError(CodeTooLarge, "record")
	d.expectClosed()

	d = dial(t, s.addr)
	if _, err := d.conn.Write([]byte{'X', ProtocolVersion}); err != nil {
		t.Fatal(err)
	}
	d.wantError(CodeMalformed, "marker")
	d.expectClosed()

	d = dial(t, s.addr)
	if _, err := d.conn.Write([]byte{'B', ProtocolVersion, 0}); err != nil {
		t.Fatal(err)
	}
	if tc, ok := d.conn.(*net.TCPConn); ok {
		if err := tc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	d.wantError(CodeMalformed, "read frame")
	d.expectClosed()

	ok := dial(t, s.addr)
	mustRegisterVia(t, ok, deviceA, "src-1", "/a.jsonl")
}

func TestConcurrentSameSourceSerializes(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})

	recs := fixtureRecords(t)
	mustRegisterVia(t, dial(t, s.addr), deviceA, "src-1", "/a.jsonl")

	first := fixtureBatch(deviceA, "src-1", recs[:8])
	second := fixtureBatch(deviceA, "src-1", recs)

	for i := 0; i < 3; i++ {
		var wg sync.WaitGroup
		results := make([]Ack, 2)
		errs := make([]*Error, 2)
		var readErrs [2]error
		for j, batch := range []Batch{first, second} {
			wg.Add(1)
			go func(j int, batch Batch) {
				defer wg.Done()
				conn, err := net.Dial("tcp", s.addr)
				if err != nil {
					readErrs[j] = err
					return
				}
				defer conn.Close()
				if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
					readErrs[j] = err
					return
				}
				if err := WriteBatch(conn, batch); err != nil {
					readErrs[j] = err
					return
				}
				results[j], errs[j], readErrs[j] = ReadReply(bufio.NewReader(conn))
			}(j, batch)
		}
		wg.Wait()
		for j := range readErrs {
			if readErrs[j] != nil {
				t.Fatalf("batch %d: read reply: %v", j, readErrs[j])
			}
		}
		for j, perr := range errs {
			if perr != nil {
				t.Fatalf("batch %d rejected: %+v", j, perr)
			}
		}
		if results[0].Cursor != recs[7].End() && results[0].Cursor != 6528 {
			t.Fatalf("first batch cursor = %d", results[0].Cursor)
		}
		if results[1].Cursor != 6528 {
			t.Fatalf("second batch cursor = %d", results[1].Cursor)
		}
		if got := queryInt(t, db, `SELECT count(*) FROM events`); got != 16 {
			t.Fatalf("events = %d, want 16", got)
		}
		if got := queryInt(t, db, `SELECT event_count FROM sessions`); got != 16 {
			t.Fatalf("event_count = %d, want 16 (each record counted once)", got)
		}
		if got := queryInt(t, db, `SELECT cursor_bytes FROM sources WHERE id='src-1'`); got != 6528 {
			t.Fatalf("cursor = %d, want 6528", got)
		}
	}
}

func TestConnectionBoundRejectsBeyondMaxConns(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{MaxConns: 1, Retry: RetryPolicy{Base: time.Millisecond}})

	holder := dial(t, s.addr)
	mustRegisterVia(t, holder, deviceA, "src-1", "/a.jsonl")

	extra := dial(t, s.addr)
	extra.register(Registration{DeviceID: deviceA, SourceID: "src-2",
		Agent: claudecode.AgentName, Path: "/b.jsonl"})
	extra.wantError(CodeBusy, "connections")
	extra.expectClosed()

	recs := fixtureRecords(t)
	holder.send(fixtureBatch(deviceA, "src-1", recs))
	holder.mustAck(Ack{Cursor: 6528, Inserted: 16})
}

func TestEmptyBatchOnUnregisteredSource(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{})
	d := dial(t, s.addr)
	d.send(Batch{DeviceID: deviceA, SourceID: "ghost", Start: 0, End: 0})
	d.wantError(CodeUnknownSource, "not registered")
}

func TestEndpointCommitsPiLikeLocalIngestion(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{Retry: RetryPolicy{Base: time.Millisecond}})
	d := dial(t, s.addr)
	d.register(Registration{DeviceID: deviceA, SourceID: "src-pi", Agent: pi.AgentName, Path: "/session.jsonl"})
	d.mustAck(Ack{})

	recs := framedFixture(t, "pi", "main-session.jsonl")
	d.send(fixtureBatch(deviceA, "src-pi", recs[:4]))
	d.mustAck(Ack{Cursor: recs[3].End(), Inserted: 4})
	d.send(fixtureBatch(deviceA, "src-pi", recs[4:]))
	d.mustAck(Ack{Cursor: 2953, Inserted: 4})

	local := newTestDB(t)
	ctx := context.Background()
	if err := local.RegisterSource(ctx, "src-pi", deviceA, pi.AgentName, "/session.jsonl"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pi", "main-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := events.Parse(pi.AgentName, data, 0, events.Options{SourceScope: "src-pi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.Ingest(ctx, store.Batch{SourceID: "src-pi", DeviceID: deviceA, Events: parsed.Events}); err != nil {
		t.Fatal(err)
	}
	gotEvents, wantEvents := dumpEvents(t, db), dumpEvents(t, local)
	if len(gotEvents) != len(wantEvents) || len(gotEvents) != 8 {
		t.Fatalf("events via endpoint = %d rows; local = %d; want 8", len(gotEvents), len(wantEvents))
	}
	for i := range gotEvents {
		if gotEvents[i] != wantEvents[i] {
			t.Fatalf("events row %d differs:\n endpoint: %s\n local:    %s", i, gotEvents[i], wantEvents[i])
		}
	}
	gotSessions, wantSessions := dumpSessions(t, db), dumpSessions(t, local)
	if len(gotSessions) != 1 || len(wantSessions) != 1 || gotSessions[0] != wantSessions[0] {
		t.Fatalf("sessions differ:\n endpoint: %v\n local:    %v", gotSessions, wantSessions)
	}
	var input, output int64
	if err := db.Writer().QueryRow(`SELECT sum(input_tokens), sum(output_tokens) FROM session_token_usage`).
		Scan(&input, &output); err != nil || input != 1840+345 || output != 24+41 {
		t.Fatalf("tokens = %d/%d, %v; want %d/%d", input, output, err, 1840+345, 24+41)
	}

	d.register(Registration{DeviceID: deviceA, SourceID: "src-bad", Agent: pi.AgentName, Path: "/bad.jsonl"})
	d.mustAck(Ack{})
	bad := framedFixture(t, "pi", "malformed-line.jsonl")
	d.send(fixtureBatch(deviceA, "src-bad", bad))
	ack, _ := d.reply()
	if !ack.Stopped || ack.StopOffset != 283 || ack.Cursor != 283 || ack.Inserted != 2 {
		t.Fatalf("malformed ack = %+v", ack)
	}
}

type greetingAuth struct {
	alwaysAuthorized
	device string
}

func (a greetingAuth) Authenticate(_ context.Context, conn net.Conn) (string, error) {
	var greeting [1]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return "", err
	}
	return a.device, nil
}

func (d *deviceConn) greet() {
	d.t.Helper()
	d.deadline()
	if _, err := d.conn.Write([]byte{'H'}); err != nil {
		d.t.Fatal(err)
	}
}

type holdingAuth struct {
	greetingAuth
	holdNext atomic.Bool
	release  chan struct{}
}

func (a *holdingAuth) Authenticate(ctx context.Context, conn net.Conn) (string, error) {
	if a.holdNext.Swap(false) {
		select {
		case <-a.release:
		case <-ctx.Done():
		}
		return "", errors.New("hubsync test: the silent connection was released")
	}
	return a.greetingAuth.Authenticate(ctx, conn)
}

func awaitCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (s *server) awaitDeviceSessions(deviceID string, want int) {
	t := s.t
	t.Helper()
	awaitCondition(t, fmt.Sprintf("device %s to hold %d sessions", deviceID, want), func() bool {
		s.ep.mu.Lock()
		defer s.ep.mu.Unlock()
		return len(s.ep.byDev[deviceID]) == want
	})
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }

func (pipeAddr) String() string { return "pipe" }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) offer(t *testing.T, conn net.Conn) {
	t.Helper()
	select {
	case l.conns <- conn:
	case <-time.After(3 * time.Second):
		_ = conn.Close()
		t.Fatal("the accept loop did not take the next connection")
	}
}

type pipeServer struct {
	t      *testing.T
	cancel context.CancelFunc
	done   chan error
	wait   sync.Once
}

func (p *pipeServer) stop() {
	p.cancel()
	p.wait.Do(func() {
		select {
		case err := <-p.done:
			if err != nil {
				p.t.Errorf("serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			p.t.Error("serve did not stop within 5 s")
		}
	})
}

func startPipeEndpoint(t *testing.T, auth Authenticator, opts Options) (*Endpoint, *pipeListener, *pipeServer) {
	t.Helper()
	if auth == nil {
		auth = staticAuth{device: deviceA}
	}
	ep, err := NewEndpoint(newTestDB(t), auth, opts)
	if err != nil {
		t.Fatal(err)
	}
	ln := newPipeListener()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ep.Serve(ctx, ln) }()
	p := &pipeServer{t: t, cancel: cancel, done: done}
	t.Cleanup(p.stop)
	return ep, ln, p
}

type stalledConn struct {
	net.Conn
	timed   bool
	mu      sync.Mutex
	writes  time.Time
	writing chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func newStalledConn(t *testing.T, timed bool) *stalledConn {
	t.Helper()
	hub, device := net.Pipe()
	t.Cleanup(func() { device.Close() })
	return &stalledConn{Conn: hub, timed: timed, writing: make(chan struct{}, 1), closed: make(chan struct{})}
}

func (c *stalledConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writes = t
	c.mu.Unlock()
	return nil
}

func (c *stalledConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.writes = t
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *stalledConn) Write([]byte) (int, error) {
	select {
	case c.writing <- struct{}{}:
	default:
	}
	c.mu.Lock()
	deadline := c.writes
	c.mu.Unlock()
	if c.timed && !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case <-c.closed:
			return 0, net.ErrClosed
		case <-timer.C:
			return 0, os.ErrDeadlineExceeded
		}
	}
	<-c.closed
	return 0, net.ErrClosed
}

func (c *stalledConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type brokenWriteConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *brokenWriteConn) Write([]byte) (int, error) {
	return 0, errors.New("hubsync test: the peer stopped reading")
}

func (c *brokenWriteConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type replyingAuth struct {
	alwaysAuthorized
	device  string
	written chan error
}

func (a *replyingAuth) Authenticate(_ context.Context, conn net.Conn) (string, error) {
	_, err := conn.Write([]byte("credential"))
	a.written <- err
	if err != nil {
		return "", err
	}
	return a.device, nil
}

func TestEndpointDefaultsAdmissionLimits(t *testing.T) {
	ep, err := NewEndpoint(newTestDB(t), staticAuth{device: deviceA}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if DefaultMaxConns != 128 || DefaultMaxPendingAuth != 16 || DefaultMaxConnsPerDevice != 16 ||
		DefaultAuthTimeout != 15*time.Second {
		t.Fatalf("defaults = %d connections, %d pending, %d per device, %s authentication timeout",
			DefaultMaxConns, DefaultMaxPendingAuth, DefaultMaxConnsPerDevice, DefaultAuthTimeout)
	}
	if ep.opts.MaxConns != DefaultMaxConns || cap(ep.slots) != DefaultMaxConns {
		t.Errorf("connection limit = %d with %d slots, want %d", ep.opts.MaxConns, cap(ep.slots), DefaultMaxConns)
	}
	if ep.opts.MaxPendingAuth != DefaultMaxPendingAuth || cap(ep.pending) != DefaultMaxPendingAuth {
		t.Errorf("pending authentication limit = %d with %d slots, want %d",
			ep.opts.MaxPendingAuth, cap(ep.pending), DefaultMaxPendingAuth)
	}
	if ep.opts.MaxConnsPerDevice != DefaultMaxConnsPerDevice {
		t.Errorf("per-device limit = %d, want %d", ep.opts.MaxConnsPerDevice, DefaultMaxConnsPerDevice)
	}
	if ep.opts.AuthTimeout != DefaultAuthTimeout {
		t.Errorf("authentication timeout = %s, want %s", ep.opts.AuthTimeout, DefaultAuthTimeout)
	}
}

func TestEndpointLimitsConnectionsPerDevice(t *testing.T) {
	db := newTestDB(t)
	auth := newPeerAuth()
	obs := observertest.New()
	s := startEndpoint(t, db, auth, Options{MaxConnsPerDevice: 2, Observer: obs})

	first := dial(t, s.addr)
	auth.assign(first.conn, deviceA)
	mustRegisterVia(t, first, deviceA, "src-1", "/a.jsonl")
	second := dial(t, s.addr)
	auth.assign(second.conn, deviceA)
	mustRegisterVia(t, second, deviceA, "src-2", "/b.jsonl")

	extra := dial(t, s.addr)
	auth.assign(extra.conn, deviceA)
	extra.wantError(CodeBusy, "connections")
	extra.expectClosed()

	other := dial(t, s.addr)
	auth.assign(other.conn, deviceB)
	mustRegisterVia(t, other, deviceB, "src-3", "/c.jsonl")
	if got := obs.Counter("hub_connections", "rejected"); got != 1 {
		t.Errorf("rejected connections = %d, want 1 at the per-device limit", got)
	}

	second.conn.Close()
	s.awaitDeviceSessions(deviceA, 1)
	third := dial(t, s.addr)
	auth.assign(third.conn, deviceA)
	mustRegisterVia(t, third, deviceA, "src-4", "/d.jsonl")
}

func TestEndpointPendingAuthLimitSparesAuthenticatedConnections(t *testing.T) {
	db := newTestDB(t)
	obs := observertest.New()
	auth := &holdingAuth{greetingAuth: greetingAuth{device: deviceA}, release: make(chan struct{})}
	s := startEndpoint(t, db, auth, Options{
		MaxPendingAuth: 1, AuthTimeout: 150 * time.Millisecond, Observer: obs,
	})

	holder := dial(t, s.addr)
	holder.greet()
	mustRegisterVia(t, holder, deviceA, "src-1", "/a.jsonl")

	auth.holdNext.Store(true)
	stranger := dial(t, s.addr)
	awaitCondition(t, "the stranger to take the pending authentication slot", func() bool {
		return len(s.ep.pending) == 1
	})

	late := dial(t, s.addr)
	late.wantError(CodeBusy, "authenticating")
	late.expectClosed()
	if got := obs.Counter("hub_connections", "rejected"); got != 1 {
		t.Errorf("rejected connections = %d, want 1 at the pending authentication limit", got)
	}

	holder.send(fixtureBatch(deviceA, "src-1", fixtureRecords(t)))
	holder.mustAck(Ack{Cursor: 6528, Inserted: 16})

	close(auth.release)
	stranger.deadline()
	if _, err := io.Copy(io.Discard, stranger.conn); err != nil {
		t.Fatalf("the stranger's connection after its release = %v; want an end of file", err)
	}

	fresh := dial(t, s.addr)
	fresh.greet()
	mustRegisterVia(t, fresh, deviceA, "src-2", "/b.jsonl")
}

func TestEndpointFailedHandshakeReleasesPendingAuth(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, errAuth{err: ErrVersion}, Options{MaxPendingAuth: 1})

	for i := 0; i < 3; i++ {
		d := dial(t, s.addr)
		_ = d.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, perr, err := ReadReply(d.br)
		if err != nil {
			t.Fatalf("ReadReply: %v", err)
		}
		if perr == nil || perr.Code != CodeVersion {
			t.Fatalf("handshake %d reply = %+v; want CodeVersion, not a busy rejection", i, perr)
		}
		d.expectClosed()
	}
}

func TestEndpointOverloadRepliesNeverBlockServe(t *testing.T) {
	start := func(t *testing.T) (*pipeListener, *pipeServer) {
		t.Helper()
		ep, ln, p := startPipeEndpoint(t, greetingAuth{device: deviceA}, Options{MaxPendingAuth: 1})
		strangerHub, strangerDevice := net.Pipe()
		t.Cleanup(func() { strangerDevice.Close() })
		ln.offer(t, strangerHub)
		awaitCondition(t, "the stranger to take the pending authentication slot", func() bool {
			return len(ep.pending) == 1
		})
		return ln, p
	}
	awaitWriting := func(t *testing.T, slow *stalledConn) {
		t.Helper()
		select {
		case <-slow.writing:
		case <-time.After(3 * time.Second):
			t.Fatal("the hub did not try to answer the rejected connection")
		}
	}
	awaitClosed := func(t *testing.T, slow *stalledConn, what string) {
		t.Helper()
		select {
		case <-slow.closed:
		case <-time.After(2 * time.Second):
			t.Fatalf("the hub held a rejected connection: %s", what)
		}
	}

	t.Run("reply deadline closes a stalled rejected connection", func(t *testing.T) {
		ln, _ := start(t)
		slow := newStalledConn(t, true)
		ln.offer(t, slow)
		awaitWriting(t, slow)
		awaitClosed(t, slow, "its overload reply outlived the reply deadline")
	})

	t.Run("accept keeps running while an overload reply stalls", func(t *testing.T) {
		ln, _ := start(t)
		stalled := newStalledConn(t, true)
		ln.offer(t, stalled)
		awaitWriting(t, stalled)
		for i := 0; i < 4; i++ {
			dropped := newStalledConn(t, true)
			ln.offer(t, dropped)
			awaitClosed(t, dropped, "the accept loop stalled behind an overload reply")
		}
		awaitClosed(t, stalled, "its overload reply outlived the reply deadline")
	})

	t.Run("shutdown interrupts a stalled overload reply", func(t *testing.T) {
		ln, p := start(t)
		slow := newStalledConn(t, false)
		ln.offer(t, slow)
		awaitWriting(t, slow)
		begin := time.Now()
		p.stop()
		if elapsed := time.Since(begin); elapsed > 2*time.Second {
			t.Fatalf("Serve took %s to stop with an overload reply in flight", elapsed)
		}
	})
}

func TestEndpointBoundsPreAuthWritesByTheHandshakeDeadline(t *testing.T) {
	auth := &replyingAuth{device: deviceA, written: make(chan error, 1)}
	_, ln, _ := startPipeEndpoint(t, auth, Options{AuthTimeout: 80 * time.Millisecond})

	hub, device := net.Pipe()
	defer device.Close()
	begin := time.Now()
	ln.offer(t, hub)

	var err error
	select {
	case err = <-auth.written:
	case <-time.After(3 * time.Second):
		t.Fatal("the pre-authentication write outlived the handshake deadline")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("pre-authentication write = %v; want os.ErrDeadlineExceeded", err)
	}
	if elapsed := time.Since(begin); elapsed < 80*time.Millisecond {
		t.Errorf("pre-authentication write failed after %s, before the 80ms handshake deadline", elapsed)
	}
	_ = device.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := device.Read(make([]byte, 16)); !errors.Is(err, io.EOF) {
		t.Fatalf("device read = %v; want io.EOF after the failed handshake", err)
	}
}

type blockingDiagnostics struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingDiagnostics) RemoteStatus(ctx context.Context) (RemoteStatus, error) {
	b.started <- struct{}{}
	select {
	case <-b.release:
		return RemoteStatus{}, nil
	case <-ctx.Done():
		return RemoteStatus{}, ctx.Err()
	}
}

type oversizedEngine struct{}

func (oversizedEngine) Query(context.Context, string) (memory.Result, error) {
	return memory.Result{
		Columns: []string{"c"}, Rows: [][]any{{strings.Repeat("x", MaxQueryResultBytes)}}, RowCount: 1,
	}, nil
}

func (oversizedEngine) AnnotateAs(context.Context, string, json.RawMessage) (store.AnnotateResult, error) {
	return store.AnnotateResult{}, nil
}

func TestEndpointClosesConnectionWhenAnErrorReplyFails(t *testing.T) {
	record := rawLine("session-1", "one")
	diagnosticsRequest := func(w io.Writer) error {
		return WriteDiagnosticsRequest(w, DiagnosticsFormatVersion)
	}
	statusOK := stubDiagnosticsProvider{fn: func(context.Context) (RemoteStatus, error) {
		return RemoteStatus{}, nil
	}}
	withEngine := func(t *testing.T) Options {
		db := newTestDB(t)
		readers, err := db.Reader()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { readers.Close() })
		return Options{Remote: memory.New(readers, db, memory.Options{WriterID: "hub"})}
	}
	withDiagnostics := func(p DiagnosticsProvider) func(*testing.T) Options {
		return func(*testing.T) Options { return Options{Diagnostics: p} }
	}
	registersSource := func(t *testing.T, _ *Endpoint, open func(*testing.T) *deviceConn) {
		mustRegisterVia(t, open(t), deviceA, "src-1", "/a.jsonl")
	}
	asksDiagnostics := func(t *testing.T, _ *Endpoint, open func(*testing.T) *deviceConn) {
		d := open(t)
		if err := diagnosticsRequest(d.conn); err != nil {
			t.Fatal(err)
		}
		d.deadline()
		if _, _, err := ReadDiagnosticsReply(d.br); err != nil {
			t.Fatalf("read diagnostics reply: %v", err)
		}
	}
	holdsDiagnostics := func(t *testing.T, ep *Endpoint, open func(*testing.T) *deviceConn) {
		held := ep.diagnostics.(*blockingDiagnostics)
		t.Cleanup(func() { close(held.release) })
		for range DefaultMaxDiagnostics {
			if err := diagnosticsRequest(open(t).conn); err != nil {
				t.Fatal(err)
			}
		}
		for range DefaultMaxDiagnostics {
			select {
			case <-held.started:
			case <-time.After(3 * time.Second):
				t.Fatal("the hub did not start the diagnostics requests")
			}
		}
	}
	cases := []struct {
		name        string
		options     func(t *testing.T) Options
		closedStore bool
		before      func(t *testing.T, ep *Endpoint, open func(*testing.T) *deviceConn)
		frame       func(w io.Writer) error
		code        ErrorCode
		text        string
	}{
		{name: "registration for an unsupported agent", frame: func(w io.Writer) error {
			return WriteRegistration(w, Registration{DeviceID: deviceA, SourceID: "src-1",
				Agent: "no-such-agent", Path: "/a.jsonl"})
		}, code: CodeUnsupported},
		{name: "registration above a closed store", closedStore: true, frame: func(w io.Writer) error {
			return WriteRegistration(w, Registration{DeviceID: deviceA, SourceID: "src-1",
				Agent: claudecode.AgentName, Path: "/a.jsonl"})
		}, code: CodeInternal},
		{name: "source workspace for an unregistered source", frame: func(w io.Writer) error {
			return WriteSourceWorkspace(w, SourceWorkspace{DeviceID: deviceA, SourceID: "src-1", Path: "/repo"})
		}, code: CodeUnknownSource},
		{name: "batch with foreign bounds", frame: func(w io.Writer) error {
			return WriteBatch(w, Batch{DeviceID: deviceA, SourceID: "src-1", Start: 0, End: 8})
		}, code: CodeRejected},
		{name: "batch for an unregistered source", frame: func(w io.Writer) error {
			return WriteBatch(w, Batch{DeviceID: deviceA, SourceID: "src-1", Start: 0, End: 0})
		}, code: CodeUnknownSource},
		{name: "batch with a gap ahead of the hub cursor", before: registersSource, frame: func(w io.Writer) error {
			const start = 4096
			return WriteBatch(w, Batch{DeviceID: deviceA, SourceID: "src-1", Start: start, End: start + int64(len(record)) + 1,
				Records: []Record{{Offset: start, JSON: record}}})
		}, code: CodeRejected},
		{name: "probes above a closed store", closedStore: true, frame: func(w io.Writer) error {
			return WriteProbes(w, Probes{DeviceID: deviceA, SourceIDs: []string{"src-1"}})
		}, code: CodeInternal},
		{name: "diagnostics without a remote engine", frame: diagnosticsRequest, code: CodeNoRemote},
		{name: "diagnostics with an unsupported format version",
			options: withDiagnostics(statusOK), frame: func(w io.Writer) error {
				return WriteDiagnosticsRequest(w, DiagnosticsFormatVersion+1)
			}, code: CodeVersion},
		{name: "second diagnostics request inside the rate interval",
			options: func(*testing.T) Options {
				return Options{DiagnosticsInterval: time.Hour, Diagnostics: statusOK}
			},
			before: asksDiagnostics,
			frame:  diagnosticsRequest,
			code:   CodeBusy,
			text:   "rate limit"},
		{name: "diagnostics request above the limit of concurrent requests",
			options: func(*testing.T) Options {
				return Options{DiagnosticsInterval: -1, Diagnostics: &blockingDiagnostics{
					started: make(chan struct{}, DefaultMaxDiagnostics), release: make(chan struct{})}}
			},
			before: holdsDiagnostics, frame: diagnosticsRequest, code: CodeBusy, text: "concurrent"},
		{name: "diagnostics when the provider fails",
			options: withDiagnostics(stubDiagnosticsProvider{fn: func(context.Context) (RemoteStatus, error) {
				return RemoteStatus{}, errors.New("hubsync test: status unavailable")
			}}),
			frame: diagnosticsRequest, code: CodeInternal},
		{name: "diagnostics reply above its bound",
			options: withDiagnostics(stubDiagnosticsProvider{fn: func(context.Context) (RemoteStatus, error) {
				return RemoteStatus{Roles: []string{strings.Repeat("r", MaxDiagnosticsResultBytes)}}, nil
			}}),
			frame: diagnosticsRequest, code: CodeInternal},
		{name: "query without a remote engine", frame: func(w io.Writer) error {
			return WriteQuery(w, "SELECT 1")
		}, code: CodeNoRemote},
		{name: "query that the policy denies", options: withEngine, frame: func(w io.Writer) error {
			return WriteQuery(w, "DELETE FROM events")
		}, code: CodeRejected},
		{name: "query result above its bound",
			options: func(*testing.T) Options { return Options{Remote: oversizedEngine{}} }, frame: func(w io.Writer) error {
				return WriteQuery(w, "SELECT repeat")
			}, code: CodeInternal},
		{name: "annotate without a remote engine", frame: func(w io.Writer) error {
			return WriteAnnotate(w, []byte(`{"operations":[]}`))
		}, code: CodeNoRemote},
		{name: "annotate with an unknown operation", options: withEngine, frame: func(w io.Writer) error {
			return WriteAnnotate(w, []byte(`{"operations":[{"op":"no-such-op"}]}`))
		}, code: CodeRejected},
		{name: "workspaces for an unsupported agent", frame: func(w io.Writer) error {
			return WriteWorkspaces(w, Workspaces{DeviceID: deviceA, Agent: "no-such-agent"})
		}, code: CodeUnsupported},
		{name: "workspaces above a closed store", closedStore: true, frame: func(w io.Writer) error {
			return WriteWorkspaces(w, Workspaces{DeviceID: deviceA, Agent: claudecode.AgentName})
		}, code: CodeInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var frame bytes.Buffer
			if err := tc.frame(&frame); err != nil {
				t.Fatal(err)
			}
			options := func() Options {
				if tc.options == nil {
					return Options{}
				}
				return tc.options(t)
			}

			healthy := startEndpoint(t, newTestDB(t), nil, options())
			if tc.closedStore {
				_ = healthy.ep.db.Close()
			}
			if tc.before != nil {
				tc.before(t, healthy.ep, func(t *testing.T) *deviceConn { return dial(t, healthy.addr) })
			}
			d := dial(t, healthy.addr)
			if _, err := d.conn.Write(frame.Bytes()); err != nil {
				t.Fatal(err)
			}
			d.wantError(tc.code, tc.text)

			pipe, ln, _ := startPipeEndpoint(t, nil, options())
			if tc.closedStore {
				_ = pipe.db.Close()
			}
			if tc.before != nil {
				tc.before(t, pipe, func(t *testing.T) *deviceConn {
					hub, device := net.Pipe()
					ln.offer(t, hub)
					t.Cleanup(func() { device.Close() })
					return &deviceConn{t: t, conn: device, br: bufio.NewReader(device)}
				})
			}
			hub, device := net.Pipe()
			defer device.Close()
			broken := &brokenWriteConn{Conn: hub, closed: make(chan struct{})}
			ln.offer(t, broken)
			_ = device.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := device.Write(frame.Bytes()); err != nil {
				t.Fatal(err)
			}
			select {
			case <-broken.closed:
			case <-time.After(3 * time.Second):
				t.Fatal("the hub kept reading after its error reply failed")
			}
		})
	}
}

func TestConnectionLimitIsReleasedWhenAConnectionCloses(t *testing.T) {
	db := newTestDB(t)
	s := startEndpoint(t, db, nil, Options{MaxConns: 1, Retry: RetryPolicy{Base: time.Millisecond}})

	holder := dial(t, s.addr)
	mustRegisterVia(t, holder, deviceA, "src-1", "/a.jsonl")
	extra := dial(t, s.addr)
	extra.wantError(CodeBusy, "connections")

	holder.conn.Close()
	s.awaitDeviceSessions(deviceA, 0)
	fresh := dial(t, s.addr)
	mustRegisterVia(t, fresh, deviceA, "src-2", "/b.jsonl")
}

func TestNormalizeKeepsEachRecordIndependentOfTheNext(t *testing.T) {
	records := []string{
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":"a longer first record with more bytes"}}`,
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":"short"}}`,
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":"a third record, longer than the second"}}`,
	}
	b := Batch{DeviceID: deviceA, SourceID: "src-normalize"}
	off := int64(0)
	for _, r := range records {
		b.Records = append(b.Records, Record{Offset: off, JSON: []byte(r)})
		off += int64(len(r)) + 1
	}
	b.Start, b.End = 0, off
	e := &Endpoint{observer: observe.Disabled}
	prefix, stop, err := e.normalize(b, store.SourceState{Agent: "claude-code"})
	if err != nil || stop != nil || len(prefix) != len(records) {
		t.Fatalf("normalize = %d events, stop %v, err %v", len(prefix), stop, err)
	}
	for i, ev := range prefix {
		if ev.RawJSON != records[i] {
			t.Fatalf("event %d raw JSON = %q; want %q", i, ev.RawJSON, records[i])
		}
	}
}
