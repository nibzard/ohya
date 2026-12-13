package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

func TestS0JoinReadsTheGivenTable(t *testing.T) {
	ctx := context.Background()
	const device = "t104-bench"
	hub, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	session := store.SessionID(device, "claude-code", "t104-s1")
	seed := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES(?,'claude-code',?,'t104-s1','/repo',?,1)`,
			[]any{session, device, time.Now().UnixMilli()}},
		{`INSERT INTO sources(id,device_id,agent,path) VALUES('t104-src',?,'claude-code','/repo/t104-s1.jsonl')`, []any{device}},
		{`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES(1,?,'t104-src',0,?,'message','user','t104 note','{}')`,
			[]any{session, time.Now().UnixMilli()}},
	}
	for _, q := range seed {
		if _, err := hub.Writer().ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	engine := memory.New(readers, nil, memory.Options{WriterID: device})

	for _, tc := range []struct {
		table string
		rows  int
	}{
		{"events", 1},
		{"events_settled", 0},
	} {
		sql := s0Join(tc.table)("/repo")
		if !strings.Contains(sql, "FROM "+tc.table+" e JOIN sessions s") {
			t.Errorf("s0Join(%q) does not read %s:\n%s", tc.table, tc.table, sql)
		}
		res, err := engine.Query(ctx, sql)
		if err != nil {
			t.Fatalf("s0Join(%q): %v", tc.table, err)
		}
		if len(res.Rows) != tc.rows {
			t.Errorf("s0Join(%q) over a session that still settles returned %d rows, want %d", tc.table, len(res.Rows), tc.rows)
		}
	}
}
