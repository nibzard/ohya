package memorytest

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func SeededHub(t testing.TB) (*store.DB, *sql.DB) {
	t.Helper()
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	seed := []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt,cwd,model)
		 VALUES('claude:dev1:sess-1','claude','dev1','sess-1','Find primes','/repo','m1')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude','/repo/a.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json)
		 VALUES(1,'claude:dev1:sess-1','src-1',0,1000,'message','user','hello authentication world','{}'),
		       (2,'claude:dev1:sess-1','src-1',50,2000,'message','assistant','refresh the token','{}')`,
		`INSERT INTO session_token_usage VALUES('claude:dev1:sess-1','msg-1',10,20,30,40)`,
		`INSERT INTO event_annotations VALUES(1,'security','review','{"status":"reviewed"}','dev1',1,1)`,
		`CREATE VIEW seeded_view AS SELECT 1`,
	}
	for _, q := range seed {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	return hub, readers
}

type UsageRecorder struct {
	mu      sync.Mutex
	records []observe.UsageRecord
}

func (r *UsageRecorder) Record(u observe.UsageRecord) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, u)
	return true
}

func (r *UsageRecorder) Records() []observe.UsageRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]observe.UsageRecord(nil), r.records...)
}
