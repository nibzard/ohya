package store

import (
	"testing"
)

func TestScanRawEventsPagesUpToTheStartBound(t *testing.T) {
	hub, w := openTestDB(t)
	for _, q := range []string{
		`INSERT INTO sources(id, device_id, agent, path) VALUES('src-1', 'dev1', 'claude-code', '/a.jsonl')`,
		`INSERT INTO sessions(id, agent, device_id, native_id) VALUES('claude-code:dev1:s', 'claude-code', 'dev1', 's')`,
	} {
		if _, err := w.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 * RawEventPageSize {
		if _, err := w.Exec(`INSERT INTO events(session_id, source_id, source_offset, kind, raw_json)
			VALUES('claude-code:dev1:s', 'src-1', ?, 'message', ?)`, i, `{"n":1}`); err != nil {
			t.Fatal(err)
		}
	}
	var visited []int64
	var pages [][2]int64
	err := hub.ScanRawEvents(t.Context(), func(e RawEvent) {
		if e.SessionID != "claude-code:dev1:s" || e.RawJSON != `{"n":1}` {
			t.Fatalf("event %d = %+v", e.ID, e)
		}
		visited = append(visited, e.ID)
	}, func(lastID, maxID int64) {
		pages = append(pages, [2]int64{lastID, maxID})
		if _, err := w.Exec(`INSERT INTO events(session_id, source_id, source_offset, kind, raw_json)
			VALUES('claude-code:dev1:s', 'src-1', ?, 'message', '{}')`, 10*RawEventPageSize+lastID); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(visited) != 2*RawEventPageSize || visited[0] != 1 || visited[len(visited)-1] != 2*RawEventPageSize {
		t.Fatalf("visited %d events from %d to %d; want IDs 1 to %d", len(visited), visited[0], visited[len(visited)-1], 2*RawEventPageSize)
	}
	want := [][2]int64{{RawEventPageSize, 2 * RawEventPageSize}, {2 * RawEventPageSize, 2 * RawEventPageSize}}
	if len(pages) != len(want) || pages[0] != want[0] || pages[1] != want[1] {
		t.Fatalf("progress = %v; want %v", pages, want)
	}
}
