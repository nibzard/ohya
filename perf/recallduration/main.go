package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/fixgen"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

type cwdGroup struct {
	cwd    string
	sess   int64
	events int64
	newest int64
	oldest int64
}

type sample struct {
	totalMS float64
	outcome string
	rows    int64
	bytes   int64
}

type sink struct {
	records []observe.UsageRecord
}

func (s *sink) Record(r observe.UsageRecord) bool {
	s.records = append(s.records, r)
	return true
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sorted := append([]float64(nil), xs...)
	sort.Float64s(sorted)
	idx := int(q * float64(len(sorted)-1))
	return sorted[idx]
}

func summarize(name string, samples []sample) string {
	var totals []float64
	timeouts := 0
	rows := int64(0)
	bytes := int64(0)
	max := 0.0
	for _, s := range samples {
		totals = append(totals, s.totalMS)
		if s.outcome == observe.UsageOutcomeTimeout {
			timeouts++
		}
		if s.totalMS > max {
			max = s.totalMS
		}
		rows = s.rows
		bytes = s.bytes
	}
	return fmt.Sprintf("%-26s n=%3d cold=%8.1fms p50=%8.1fms p95=%8.1fms max=%8.1fms timeouts=%d rows=%d result=%dB",
		name, len(samples), samples[0].totalMS, quantile(totals, 0.5), quantile(totals, 0.95),
		max, timeouts, rows, bytes)
}

func main() {
	dbPath := flag.String("db", "", "fixture hub database")
	mode := flag.String("mode", "measure", "build | measure | index | fts")
	scale := flag.Float64("scale", 2.8, "mix scale for build (compact fixture)")
	seed := flag.Int64("seed", 7, "corpus seed")
	runs := flag.Int("runs", 40, "warm runs per shape")
	hits := flag.Int("hits", 60000, "matching FTS events to build for -mode fts")
	term := flag.String("term", "reservation", "FTS term for -mode fts")
	flag.Parse()
	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, "recallduration: -db is required")
		os.Exit(1)
	}
	ctx := context.Background()
	switch *mode {
	case "build":
		build(ctx, *dbPath, *scale, *seed)
	case "measure":
		measure(ctx, *dbPath, *runs)
	case "index":
		indexExperiment(ctx, *dbPath, *runs)
	case "fts":
		ftsMeasure(ctx, *dbPath, *hits, *term, *runs)
	default:
		fmt.Fprintf(os.Stderr, "recallduration: unknown mode %q\n", *mode)
		os.Exit(1)
	}
}

func build(ctx context.Context, dbPath string, scale float64, seed int64) {
	mix := fixgen.Mix{Seed: seed, Scale: scale, Compact: true}
	corpora := fixgen.GenerateMix(mix)
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		panic(err)
	}
	defer hub.Close()
	start := time.Now()
	files := 0
	var eventsTotal int64
	for _, af := range corpora {
		for j, f := range af.Files {
			sourceID := fmt.Sprintf("t104-%s-%05d", af.Agent, j)
			if err := hub.RegisterSource(ctx, sourceID, "t104-bench", af.Agent, "/"+f.Path); err != nil {
				panic(err)
			}
			res, err := events.Parse(af.Agent, f.Data, 0, events.Options{SourceScope: sourceID})
			if err != nil {
				panic(fmt.Sprintf("%s: %v", f.Path, err))
			}
			ing, err := hub.Ingest(ctx, store.Batch{
				SourceID: sourceID, DeviceID: "t104-bench", Events: res.Events})
			if err != nil {
				panic(fmt.Sprintf("%s: %v", f.Path, err))
			}
			files++
			eventsTotal += int64(ing.Inserted)
			if files%2000 == 0 {
				fmt.Printf("recallduration: %d files, %d events, %s elapsed\n", files, eventsTotal, time.Since(start).Round(time.Second))
			}
		}
	}
	fmt.Printf("recallduration: built %s: %d files, %d events in %s\n",
		dbPath, files, eventsTotal, time.Since(start).Round(time.Second))
}

func measure(ctx context.Context, dbPath string, runs int) {
	hub, err := store.OpenReadOnly(dbPath)
	if err != nil {
		panic(err)
	}
	readers, err := hub.Reader()
	if err != nil {
		panic(err)
	}
	defer readers.Close()

	var total struct {
		events   int64
		sessions int64
		sources  int64
	}
	if err := readers.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM events), (SELECT count(*) FROM sessions), (SELECT count(*) FROM sources)`).
		Scan(&total.events, &total.sessions, &total.sources); err != nil {
		panic(err)
	}
	fmt.Printf("recallduration: fixture %s: %d events, %d sessions, %d sources\n",
		dbPath, total.events, total.sessions, total.sources)

	groups := readGroups(ctx, readers)
	biggest := groups[0]
	var median cwdGroup
	if len(groups) > 0 {
		median = groups[len(groups)/2]
	}
	fmt.Printf("recallduration: cwd groups: %d; largest %s (%d sessions, %d events), median %s (%d events)\n",
		len(groups), biggest.cwd, biggest.sess, biggest.events, median.cwd, median.events)

	s := &sink{}
	engine := mcpserver.NewEngine(readers, nil, mcpserver.EngineOptions{
		WriterID: "t104-bench",
		Usage:    s,
	})

	shapes := []struct {
		name string
		sql  func(cwd string) string
	}{
		{"s0-join-events", s0Join("events")},
		{"s0-join-settled", s0Join("events_settled")},
		{"s1-recipe-topk", s1Recipe},
		{"s2-recipe-bounded", s2Bounded},
	}
	for _, target := range []struct {
		label string
		group cwdGroup
	}{{"largest", biggest}, {"median", median}} {
		for _, shape := range shapes {
			evictCache(dbPath)
			s.records = s.records[:0]
			samples := runShape(ctx, engine, s, shape.sql(target.group.cwd), runs)
			fmt.Printf("%-8s %s\n", target.label, summarize(shape.name, samples))
		}
	}
	fmt.Println("recallduration: plans")
	for _, shape := range shapes {
		res, err := engine.Query(ctx, "EXPLAIN QUERY PLAN "+shape.sql(biggest.cwd))
		if err != nil {
			fmt.Printf("%s: plan error: %v\n", shape.name, err)
			continue
		}
		fmt.Printf("%s:\n", shape.name)
		for _, row := range res.Rows {
			fmt.Printf("   %v\n", row)
		}
	}
}

func readGroups(ctx context.Context, readers *sql.DB) []cwdGroup {
	rows, err := readers.QueryContext(ctx, `SELECT s.cwd, count(*), sum(s.event_count), max(s.last_event_at_ms), min(s.started_at_ms)
		FROM sessions s WHERE s.cwd IS NOT NULL GROUP BY s.cwd ORDER BY sum(s.event_count) DESC`)
	if err != nil {
		panic(err)
	}
	defer rows.Close()
	var out []cwdGroup
	for rows.Next() {
		var g cwdGroup
		var newest, oldest sql.NullInt64
		if err := rows.Scan(&g.cwd, &g.sess, &g.events, &newest, &oldest); err != nil {
			panic(err)
		}
		g.newest, g.oldest = newest.Int64, oldest.Int64
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		panic(err)
	}
	return out
}

func runShape(ctx context.Context, engine *mcpserver.Engine, s *sink, query string, runs int) []sample {
	var out []sample
	for i := 0; i < runs; i++ {
		s.records = s.records[:0]
		result, err := engine.Query(ctx, query)
		if err != nil && i == 0 {
			fmt.Printf("   first run error: %v\n", err)
		}
		for _, r := range s.records {
			out = append(out, sample{
				totalMS: r.PhaseMS.TotalMS,
				outcome: r.Outcome,
				rows:    r.Rows,
				bytes:   r.ResultBytes,
			})
		}
		_ = result
	}
	return out
}

func s0Join(table string) func(string) string {
	return func(cwd string) string {
		return fmt.Sprintf(`SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, e.tool_name, substr(e.text, 1, 300) AS text_preview
FROM events e JOIN sessions s ON e.session_id = s.id
WHERE s.cwd = '%s'
ORDER BY e.time_ms DESC LIMIT 5`, cwd)
	}
}

func s1Recipe(cwd string) string {
	return fmt.Sprintf(`SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, e.tool_name, substr(e.text, 1, 300) AS text_preview
FROM events e WHERE e.id IN (
  SELECT ev.id FROM sessions s JOIN events_settled ev ON ev.session_id = s.id
  WHERE s.cwd = '%s'
  ORDER BY ev.time_ms DESC LIMIT 5)
ORDER BY e.time_ms DESC`, cwd)
}

func s2Bounded(cwd string) string {
	return fmt.Sprintf(`SELECT e.id, e.session_id, e.time_ms, e.kind, e.role, e.tool_name, substr(e.text, 1, 300) AS text_preview
FROM events e JOIN sessions s ON e.session_id = s.id
WHERE s.cwd = '%s' AND e.time_ms > (SELECT max(last_event_at_ms) - 604800000 FROM sessions)
ORDER BY e.time_ms DESC LIMIT 5`, cwd)
}

func indexExperiment(ctx context.Context, dbPath string, runs int) {
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		panic(err)
	}
	readers, err := hub.Reader()
	if err != nil {
		panic(err)
	}
	s := &sink{}
	engine := mcpserver.NewEngine(readers, hub.Writer(), mcpserver.EngineOptions{
		WriterID: "t104-bench",
		Usage:    s,
	})
	var pageSize, before int
	if err := hub.Writer().QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		panic(err)
	}
	if err := hub.Writer().QueryRowContext(ctx, "PRAGMA page_count").Scan(&before); err != nil {
		panic(err)
	}
	groups := readGroups(ctx, readers)
	biggest := groups[0]
	missing := "/home/agent/no-such-project"

	start := time.Now()
	if _, err := hub.Writer().ExecContext(ctx, "CREATE INDEX events_time_id ON events(time_ms DESC, id)"); err != nil {
		panic(err)
	}
	buildWall := time.Since(start)
	var after int
	if err := hub.Writer().QueryRowContext(ctx, "PRAGMA page_count").Scan(&after); err != nil {
		panic(err)
	}
	fmt.Printf("recallduration: index experiment: CREATE INDEX events_time_id (time_ms DESC, id) took %s, added %d pages (%.1f MiB)\n",
		buildWall.Round(time.Millisecond), after-before, float64(after-before)*float64(pageSize)/(1<<20))

	for _, probe := range []struct {
		label string
		cwd   string
	}{{"largest", biggest.cwd}, {"missing", missing}} {
		evictCache(dbPath)
		s.records = s.records[:0]
		samples := runShape(ctx, engine, s, s0Join("events")(probe.cwd), runs)
		fmt.Printf("%-8s %s\n", probe.label, summarize("s0-join-with-index", samples))
		res, err := engine.Query(ctx, "EXPLAIN QUERY PLAN "+s0Join("events")(probe.cwd))
		if err == nil {
			fmt.Printf("%s plan:\n", probe.label)
			for _, row := range res.Rows {
				fmt.Printf("   %v\n", row)
			}
		}
	}

	if _, err := hub.Writer().ExecContext(ctx, "DROP INDEX events_time_id"); err != nil {
		panic(err)
	}
	if _, err := hub.Writer().ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		panic(err)
	}
	var restored int
	if err := hub.Writer().QueryRowContext(ctx, "PRAGMA page_count").Scan(&restored); err != nil {
		panic(err)
	}
	fmt.Printf("recallduration: index dropped; page_count restored to %d (was %d before)\n", restored, before)
	hub.Close()
}

func ftsMeasure(ctx context.Context, dbPath string, hits int, term string, runs int) {
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		buildFTSFixture(ctx, dbPath, hits, term)
	}
	hub, err := store.OpenReadOnly(dbPath)
	if err != nil {
		panic(err)
	}
	readers, err := hub.Reader()
	if err != nil {
		panic(err)
	}
	defer readers.Close()

	var totalEvents, matchHits int64
	if err := readers.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&totalEvents); err != nil {
		panic(err)
	}
	if err := readers.QueryRowContext(ctx, `SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, term).Scan(&matchHits); err != nil {
		panic(err)
	}
	fmt.Printf("recallduration: fts fixture %s: %d events, %d hits for %q\n", dbPath, totalEvents, matchHits, term)

	s := &sink{}
	engine := mcpserver.NewEngine(readers, nil, mcpserver.EngineOptions{
		WriterID: "fts-bench",
		Usage:    s,
	})
	shapes := []struct {
		name  string
		query string
	}{
		{
			"fts-before-outside-sort",
			fmt.Sprintf(`SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH '%s')
ORDER BY e.time_ms DESC LIMIT 40`, term),
		},
		{
			"fts-after-bounded-rowid",
			fmt.Sprintf(`SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, substr(e.text, 1, 400) AS excerpt
FROM events_settled e
WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH '%s' ORDER BY rowid DESC LIMIT 200)
ORDER BY e.time_ms DESC LIMIT 40`, term),
		},
		{
			"fts-after-rank-limit",
			fmt.Sprintf(`SELECT e.id, e.session_id, datetime(e.time_ms/1000, 'unixepoch') AS utc_time, snippet(events_fts, 0, '[', ']', '...', 24) AS excerpt
FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid
WHERE events_fts MATCH '%s'
ORDER BY events_fts.rank LIMIT 40`, term),
		},
	}
	for _, shape := range shapes {
		evictCache(dbPath)
		s.records = s.records[:0]
		samples := runShape(ctx, engine, s, shape.query, runs)
		fmt.Printf("fts      %s\n", summarize(shape.name, samples))
	}
	fmt.Println("recallduration: fts plans")
	for _, shape := range shapes {
		res, err := engine.Query(ctx, "EXPLAIN QUERY PLAN "+shape.query)
		if err != nil {
			fmt.Printf("%s: plan error: %v\n", shape.name, err)
			continue
		}
		fmt.Printf("%s:\n", shape.name)
		for _, row := range res.Rows {
			fmt.Printf("   %v\n", row)
		}
	}
}

func buildFTSFixture(ctx context.Context, dbPath string, hits int, term string) {
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		panic(err)
	}
	defer hub.Close()
	start := time.Now()
	const sessionCount = 50
	pad := strings.Repeat("x", 1800)
	rawPad := `{"type":"assistant","payload":"` + pad + `"}`
	tx, err := hub.Writer().BeginTx(ctx, nil)
	if err != nil {
		panic(err)
	}
	for s := 0; s < sessionCount; s++ {
		sid := fmt.Sprintf("claude-code:fts-bench:s-%03d", s)
		src := fmt.Sprintf("src-%03d", s)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES(?,'claude-code','fts-bench',?,'/repo',1000,?)`,
			sid, fmt.Sprintf("s-%03d", s), hits/sessionCount); err != nil {
			panic(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sources(id,device_id,agent,path) VALUES(?,'fts-bench','claude-code',?)`,
			src, fmt.Sprintf("/repo/%03d.jsonl", s)); err != nil {
			panic(err)
		}
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES(?,?,?,?,?,'message','assistant',?,?)`)
	if err != nil {
		panic(err)
	}
	for i := 1; i <= hits; i++ {
		s := i % sessionCount
		sid := fmt.Sprintf("claude-code:fts-bench:s-%03d", s)
		src := fmt.Sprintf("src-%03d", s)
		text := fmt.Sprintf("worker %d processed %s batch entry %d", s, term, i)
		if _, err := stmt.ExecContext(ctx, i, sid, src, i*64, 1700000000000+int64(i)*1000, text, rawPad); err != nil {
			panic(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		panic(err)
	}
	if _, err := hub.Writer().ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		panic(err)
	}
	fmt.Printf("recallduration: built fts fixture %s (%d hits for %q) in %s\n", dbPath, hits, term, time.Since(start).Round(time.Millisecond))
}
