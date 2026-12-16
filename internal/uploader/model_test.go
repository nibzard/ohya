package uploader

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/store"
)

const (
	modelSeeds = 24
	modelSteps = 30
)

type modelSource struct {
	path    string
	session string
	records []string
	tail    string
	hub     int64
	ack     int64
}

func (s *modelSource) complete() int64 {
	var n int64
	for _, r := range s.records {
		n += int64(len(r))
	}
	return n
}

func (s *modelSource) recordsWithin(offset int64) int {
	var end int64
	for i, r := range s.records {
		end += int64(len(r))
		if end > offset {
			return i
		}
	}
	return len(s.records)
}

func (s *modelSource) isBoundary(offset int64) bool {
	var end int64
	if offset == 0 {
		return true
	}
	for _, r := range s.records {
		end += int64(len(r))
		if end == offset {
			return true
		}
	}
	return false
}

type syncModel struct {
	t       *testing.T
	f       *fixture
	hubPath string
	db      *store.DB
	hub     *testHub
	sources []*modelSource
	trace   []string
	seen    map[string]int
}

func TestSyncMatchesModel(t *testing.T) {
	seen := map[string]int{}
	for seed := range modelSeeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			m := newSyncModel(t)
			m.seen = seen
			rng := rand.New(rand.NewPCG(uint64(seed), 0x5eed))
			for range modelSteps {
				m.step(rng)
				m.checkInvariants()
			}
			m.settle()
		})
	}
	for _, action := range []string{"AppendRecord", "AppendHalfRecord", "Sync", "DropAck", "DropAck disconnected", "DropBatch disconnected", "HubUnreachable disconnected", "CrashClient", "CrashHub"} {
		if seen[action] == 0 {
			t.Errorf("no seed exercised %s; the model test no longer covers it (seen: %v)", action, seen)
		}
	}
}

func newSyncModel(t *testing.T) *syncModel {
	f := newFixture(t, Options{})
	m := &syncModel{t: t, f: f, hubPath: filepath.Join(t.TempDir(), "hub.db")}
	m.startHub()
	for i, session := range []string{sessA, sessB} {
		s := &modelSource{path: filepath.Join(f.dir, fmt.Sprintf("s%d.jsonl", i)), session: session}
		writeFile(t, s.path, "")
		m.sources = append(m.sources, s)
	}
	return m
}

func (m *syncModel) startHub() {
	m.db = openHubDB(m.t, m.hubPath)
	m.hub = serve(m.t, m.db, m.f.reg, hubsync.Options{})
	m.f.dialer.point(m.hub.addr)
}

func (m *syncModel) step(rng *rand.Rand) {
	s := m.sources[rng.IntN(len(m.sources))]
	switch action := rng.IntN(11); {
	case action < 3:
		m.appendRecord(s, fmt.Sprintf("r%d", len(s.records)))
	case action < 4:
		m.appendHalfRecord(s, fmt.Sprintf("r%d", len(s.records)))
	case action < 6:
		m.record("Sync")
		m.f.mustSync()
	case action < 7:
		m.syncWithFault("DropAck", loseAck)
	case action < 8:
		m.syncWithFault("DropBatch", dropBatch)
	case action < 9:
		m.syncWithFault("HubUnreachable", closedHub)
	case action < 10:
		m.record("CrashClient")
		m.f.up.Close()
		m.f.up = m.f.newUploader(Options{})
	default:
		m.record("CrashHub")
		m.hub.stop()
		if err := m.db.Close(); err != nil {
			m.t.Fatal(err)
		}
		m.startHub()
	}
}

func (m *syncModel) record(action string) {
	m.trace = append(m.trace, action)
	name, _, _ := strings.Cut(action, "(")
	m.seen[name]++
}

func (m *syncModel) appendRecord(s *modelSource, content string) {
	m.record("AppendRecord(" + filepath.Base(s.path) + ")")
	full := line(s.session, content)
	if !strings.HasPrefix(full, s.tail) {
		m.t.Fatalf("model: tail %q is not a prefix of %q", s.tail, full)
	}
	appendFile(m.t, s.path, full[len(s.tail):])
	s.records = append(s.records, full)
	s.tail = ""
}

func (m *syncModel) appendHalfRecord(s *modelSource, content string) {
	if s.tail != "" {
		m.appendRecord(s, content)
		return
	}
	m.record("AppendHalfRecord(" + filepath.Base(s.path) + ")")
	full := line(s.session, content)
	s.tail = full[:len(full)/2]
	appendFile(m.t, s.path, s.tail)
}

func (m *syncModel) syncWithFault(action string, f fault) {
	m.record(action)
	m.f.dialer.fault.Store(int32(f))
	_, err := m.f.sync()
	m.f.dialer.fault.Store(int32(noFault))
	if err != nil && !errors.Is(err, ErrDisconnected) {
		m.fail("%s: Sync error = %v; want nil or ErrDisconnected", action, err)
	}
	if err != nil {
		m.seen[action+" disconnected"]++
	}
}

func (m *syncModel) checkInvariants() {
	for _, s := range m.sources {
		hub := m.hubCursor(s)
		ack := m.f.checkpoint(s.path)
		name := filepath.Base(s.path)
		if hub < s.hub {
			m.fail("HubCursorNeverRegresses: %s hub cursor %d < %d", name, hub, s.hub)
		}
		if ack < s.ack {
			m.fail("CheckpointNeverRegresses: %s checkpoint %d < %d", name, ack, s.ack)
		}
		if ack > hub {
			m.fail("AckLeCommit: %s checkpoint %d > hub cursor %d", name, ack, hub)
		}
		if hub > s.complete() || !s.isBoundary(hub) {
			m.fail("HubWithinFile: %s hub cursor %d is not a record boundary within %d complete bytes", name, hub, s.complete())
		}
		m.checkStoredPrefix(s, hub)
		s.hub, s.ack = hub, ack
	}
}

func (m *syncModel) checkStoredPrefix(s *modelSource, hub int64) {
	name := filepath.Base(s.path)
	rows, err := m.db.Writer().Query(`SELECT e.source_offset FROM events e JOIN sources src ON src.id = e.source_id WHERE src.path = ? ORDER BY e.source_offset`, s.path)
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	var offsets []int64
	for rows.Next() {
		var off int64
		if err := rows.Scan(&off); err != nil {
			m.t.Fatal(err)
		}
		offsets = append(offsets, off)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatal(err)
	}
	want := s.recordsWithin(hub)
	if len(offsets) != want {
		m.fail("EventsCountedOnce: %s holds %d events below hub cursor %d; want %d", name, len(offsets), hub, want)
	}
	var end int64
	for i, off := range offsets {
		if i < len(s.records) && off != end {
			m.fail("StoredPrefixContiguous: %s event %d at offset %d; want %d", name, i, off, end)
		}
		if i < len(s.records) {
			end += int64(len(s.records[i]))
		}
	}
	var counted int64
	if len(offsets) > 0 {
		if err := m.db.Writer().QueryRow(`SELECT event_count FROM sessions WHERE native_id = ?`, s.session).Scan(&counted); err != nil {
			m.t.Fatal(err)
		}
		if counted != int64(len(offsets)) {
			m.fail("EventsCountedOnce: %s session event_count %d; want %d", name, counted, len(offsets))
		}
	}
}

func (m *syncModel) hubCursor(s *modelSource) int64 {
	var cursor int64
	err := m.db.Writer().QueryRow(`SELECT cursor_bytes FROM sources WHERE path = ?`, s.path).Scan(&cursor)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		m.t.Fatal(err)
	}
	return cursor
}

func (m *syncModel) settle() {
	m.record("Settle")
	m.f.mustSync()
	m.checkInvariants()
	for _, s := range m.sources {
		if want := s.complete(); s.hub != want || s.ack != want {
			m.fail("EventualSync: %s hub cursor %d, checkpoint %d; want both at %d", filepath.Base(s.path), s.hub, s.ack, want)
		}
	}
}

func (m *syncModel) fail(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf(format+"\ntrace: %s\nlog:\n%s", append(args, strings.Join(m.trace, " → "), m.f.log)...)
}
