package mcpserver

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/fixgen"
	"github.com/nibzard/ohya/internal/store"
)

func TestRetrievalPerformanceCeiling(t *testing.T) {
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	ctx := context.Background()
	files := fixgen.Generate(fixgen.Corpus{
		Sessions:            4,
		MainMeanBytes:       2 << 20,
		SubagentsPerSession: 2,
		Seed:                7,
	})
	for j, f := range files {
		sourceID := fmt.Sprintf("src-%03d", j)
		if err := hub.RegisterSource(ctx, sourceID, "dev-perf",
			claudecode.AgentName, "/"+f.Path); err != nil {
			t.Fatal(err)
		}
		res, err := events.Parse(claudecode.AgentName, f.Data, 0,
			events.Options{SourceScope: sourceID})
		if err != nil {
			t.Fatalf("%s: parse: %v", f.Path, err)
		}
		if _, err := hub.Ingest(ctx, store.Batch{
			SourceID: sourceID, DeviceID: "dev-perf", Events: res.Events}); err != nil {
			t.Fatalf("%s: ingest: %v", f.Path, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	engine := NewEngine(readers, hub.Writer(), EngineOptions{WriterID: "dev-perf"})

	queries := map[string]string{
		"fts-wide": `SELECT e.id, substr(e.text, 1, 200)
			FROM events_fts JOIN events e ON e.id = events_fts.rowid
			WHERE events_fts MATCH 'session' ORDER BY events_fts.rank LIMIT 10`,
		"session-token-totals": `SELECT s.id, sum(u.input_tokens), sum(u.output_tokens)
			FROM sessions s LEFT JOIN session_token_usage u ON u.session_id = s.id
			GROUP BY s.id`,
		"project-events-recipe": `SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, substr(e.text, 1, 300) AS excerpt
			FROM events e WHERE e.id IN (
			  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
			  WHERE s.cwd LIKE '%'
			  ORDER BY ev.time_ms DESC LIMIT 5)
			ORDER BY e.time_ms DESC`,
		"annotation-paging": `SELECT e.id FROM events e
			WHERE e.id > 0 AND NOT EXISTS (
				SELECT 1 FROM event_annotations a
				WHERE a.event_id = e.id AND a.writer_id = 'dev-perf'
					AND a.namespace = 'security' AND a.key = 'review')
			ORDER BY e.id LIMIT 100`,
	}
	const ceiling = 2 * time.Second
	for name, query := range queries {
		start := time.Now()
		result, err := engine.Query(ctx, query)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.RowCount == 0 {
			t.Fatalf("%s: returned no rows; the seeded corpus must produce output", name)
		}
		if elapsed > ceiling {
			t.Fatalf("%s took %s (ceiling 2s; measured <10ms on the 2026-11-14 reference machine) — the query path likely regressed",
				name, elapsed)
		}
		t.Logf("%s: %d rows in %s", name, result.RowCount, elapsed)
	}
}

func TestBoundedFTSRecipeUnderDeadlineAt50KHits(t *testing.T) {
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	ctx := context.Background()
	tx, err := hub.Writer().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES('claude-code:dev1:s-fts','claude-code','dev1','s-fts','/repo',1000,50000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sources(id,device_id,agent,path) VALUES('src-fts','dev1','claude-code','/repo/fts.jsonl')`); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES(?,'claude-code:dev1:s-fts','src-fts',?,?,'message','assistant','budget reservation entry','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50000; i++ {
		if _, err := stmt.ExecContext(ctx, i, i*32, 1000+i); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	defer readers.Close()
	engine := NewEngine(readers, hub.Writer(), EngineOptions{WriterID: "dev1"})

	bounded := `SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'reservation' ORDER BY rowid DESC LIMIT 200)
ORDER BY e.time_ms DESC LIMIT 40`
	start := time.Now()
	res, err := engine.Query(ctx, bounded)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("bounded FTS query failed: %v", err)
	}
	if res.RowCount != 40 {
		t.Fatalf("bounded FTS rows = %d, want 40", res.RowCount)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("bounded FTS took %s on 50k hits, want well under 5s deadline", elapsed)
	}
	t.Logf("bounded FTS on 50,000 hits: %d rows in %s", res.RowCount, elapsed)
}
