package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
)

func settledSessionIDs(t *testing.T, hub *DB) []string {
	t.Helper()
	rows, err := hub.Writer().Query(`SELECT id FROM sessions_settled ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestSessionsSettledHoldsIdleRealSessionsOnly(t *testing.T) {
	hub := ingestHub(t)
	now := time.Now().UnixMilli()
	idle := SessionID(deviceHex, "codex", "rel-idle")
	undated := SessionID(deviceHex, "codex", "rel-undated")
	for _, row := range []struct {
		native string
		last   any
	}{
		{"rel-idle", now - 610_000},
		{"rel-active", now},
		{"rel-undated", nil},
		{"ohya-synthetic:src-idle", now - 610_000},
	} {
		if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,last_event_at_ms) VALUES(?, 'codex', ?, ?, ?)`,
			SessionID(deviceHex, "codex", row.native), deviceHex, row.native, row.last); err != nil {
			t.Fatalf("seed %s: %v", row.native, err)
		}
	}

	if got := settledSessionIDs(t, hub); !slices.Equal(got, []string{idle, undated}) {
		t.Fatalf("sessions_settled = %v, want the idle and the undated real session only", got)
	}

	if _, err := hub.Writer().Exec(`UPDATE sessions SET last_event_at_ms = ? WHERE id = ?`, now, idle); err != nil {
		t.Fatal(err)
	}
	if got := settledSessionIDs(t, hub); !slices.Equal(got, []string{undated}) {
		t.Fatalf("sessions_settled after the idle session became active = %v, want the undated session only", got)
	}
	if n := countEvents(t, hub, `SELECT count(*) FROM sessions`); n != 4 {
		t.Fatalf("sessions holds %d rows, want the four seeded ones", n)
	}
}

func TestSessionsSettledMirrorsTheSessionsColumns(t *testing.T) {
	db := setupHub(t).Writer()
	columns := func(table string) []string {
		t.Helper()
		rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		return names
	}
	if got, want := columns("sessions_settled"), columns("sessions"); !slices.Equal(got, want) {
		t.Fatalf("sessions_settled columns = %v, want the sessions columns %v", got, want)
	}
}

func TestSettledViewsPutTheCutoffAtTenMinutesOfIdle(t *testing.T) {
	hub := ingestHub(t)
	now := time.Now().UnixMilli()
	ingest := func(native string, idle int64) string {
		t.Helper()
		mustRegister(t, hub, "s-"+native, "/s-"+native+".jsonl")
		event := userEvent(native, 0, "a note from "+native, claudecode.OutputVersion)
		event.TimeMS, event.HasTime = now-idle, true
		mustIngest(t, hub, Batch{SourceID: "s-" + native, Events: []Event{event}})
		id := SessionID(deviceHex, "claude-code", native)
		var last int64
		if err := hub.Writer().QueryRow(`SELECT last_event_at_ms FROM sessions WHERE id = ?`, id).Scan(&last); err != nil || last != event.TimeMS {
			t.Fatalf("last_event_at_ms of %s = %d, %v; want the time of its event", id, last, err)
		}
		return id
	}
	for _, row := range []struct {
		name string
		idle int64
		want int
	}{
		{"a session idle for nine minutes", 9 * 60_000, 0},
		{"a session idle for ten minutes and five seconds", 10*60_000 + 5_000, 1},
		{"a session idle for eleven minutes", 11 * 60_000, 1},
	} {
		id := ingest("rel-"+strings.Join(strings.Fields(row.name)[2:], "-"), row.idle)
		if n := countEvents(t, hub, `SELECT count(*) FROM events WHERE session_id = ?`, id); n != 1 {
			t.Fatalf("events of %s = %d, want 1", row.name, n)
		}
		if n := countEvents(t, hub, `SELECT count(*) FROM sessions_settled WHERE id = ?`, id); n != row.want {
			t.Fatalf("sessions_settled holds %d rows of %s, want %d: the cutoff is 10 minutes of idle", n, row.name, row.want)
		}
		if n := countEvents(t, hub, `SELECT count(*) FROM events_settled WHERE session_id = ?`, id); n != row.want {
			t.Fatalf("events_settled holds %d rows of %s, want %d: the cutoff is 10 minutes of idle", n, row.name, row.want)
		}
	}
}
