package storeanalysis

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/store"
)

type BenchmarkReport struct {
	Environment                                           Environment
	Rounds, Ranges                                        int
	Seed                                                  uint64
	Agents                                                map[string]int
	WithText, Factored, AnalyticsVisits, AnalyticsMatches int
	Events                                                int
	Sessions                                              int
	Sources                                               int
	SampleRawBytes                                        int64
	Layouts                                               []LayoutResult
}

type LayoutResult struct {
	Round                                  int
	OccupiedBytes, FreeBeforeOptimizeBytes int64
	Pages                                  PageUsage
	Name                                   string
	DatabaseBytes                          int64
	BlockFrameBytes                        int64 `json:",omitempty"`
	TextFrameBytes                         int64 `json:",omitempty"`
	DictionaryBytes                        int   `json:",omitempty"`
	BuildMS                                int64
	Verified                               int
	Rejected                               string        `json:",omitempty"`
	Queries                                []QueryResult `json:",omitempty"`
	Disk                                   *DiskResult   `json:",omitempty"`
}

type QueryResult struct {
	SamplesUS       []int64
	Name            string
	Cache           string
	Runs, Rows      int
	MedianUS, P95US int64
	reads
}

type workload struct {
	name, query string
	args        func(sampleEvent, int) []any
	directory   bool
}

func workloads() []workload {
	session := func(e sampleEvent, _ int) []any { return []any{e.session} }
	id := func(e sampleEvent, _ int) []any { return []any{e.id} }
	term := func(_ sampleEvent, i int) []any {
		terms := [...]string{"test", "error", "file", "code", "function"}
		return []any{terms[i%len(terms)]}
	}
	return []workload{
		{"sessions", "SELECT id,agent,last_event_at_ms FROM sessions ORDER BY last_event_at_ms DESC,id LIMIT 10", func(sampleEvent, int) []any { return nil }, true},
		{"events-by-session", "SELECT session_id,max(time_ms) AS last_seen FROM events GROUP BY session_id ORDER BY last_seen DESC,session_id LIMIT 10", func(sampleEvent, int) []any { return nil }, true},
		{"marker", "SELECT e.id,e.kind FROM markers m JOIN events e ON e.id=m.event_id WHERE e.session_id=? ORDER BY e.id LIMIT 1", session, true},
		{"timeline", "SELECT id,time_ms,kind,role,tool_name FROM events WHERE session_id=? ORDER BY time_ms DESC,id DESC LIMIT 20", session, true},
		{"record", "SELECT raw_json FROM events WHERE id=?", id, false},
		{"conversation", "SELECT id,substr(text,1,512) FROM events WHERE session_id=? AND text IS NOT NULL ORDER BY time_ms DESC,id DESC LIMIT 12", session, false},
		{"metadata", "SELECT id,metadata FROM events WHERE id=?", id, false},
		{"analytics", "SELECT count(*),sum(json_extract(raw_json,'$.isSidechain') IS NOT NULL),sum(json_extract(raw_json,'$.payload.type') IS NOT NULL) FROM events WHERE id>=? AND id<?", func(e sampleEvent, _ int) []any { return []any{e.id, e.id + 500} }, false},
		{"search-cli", `SELECT e.id,s.id,s.agent,e.time_ms,substr(snippet(events_fts,0,'','','...',32),1,200)
 FROM events_fts JOIN events e ON e.id=events_fts.rowid JOIN sessions s ON s.id=e.session_id
 WHERE events_fts MATCH ? ORDER BY events_fts.rank LIMIT 20`, term, false},
		{"search", `SELECT rowid,rank,snippet(events_fts,0,'[',']','...',16) FROM events_fts
 WHERE events_fts MATCH ? ORDER BY rank,rowid LIMIT 8`, term, false},
		{"search-ranked", `WITH winners AS MATERIALIZED (
 SELECT rowid,rank AS score FROM events_fts WHERE events_fts MATCH ?1 ORDER BY rank,rowid LIMIT 8
 )
 SELECT w.rowid,w.score,snippet(events_fts,0,'[',']','...',16)
 FROM winners w CROSS JOIN events_fts
 WHERE events_fts.rowid=w.rowid AND events_fts MATCH ?1 ORDER BY w.score,w.rowid`, term, false},
	}
}

var errMismatch = errors.New("reconstructed Event differs from sample")

func verifyLayout(ctx context.Context, db *sql.DB, records []sampleEvent) (int, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,ordinal,duplicate_of,parser_version,raw_json,text,metadata FROM events ORDER BY id")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var e sampleEvent
		if err := rows.Scan(&e.id, &e.session, &e.source, &e.offset, &e.stamp, &e.kind, &e.role, &e.tool, &e.ordinal, &e.duplicate, &e.version, &e.raw, &e.text, &e.meta); err != nil {
			return n, errors.New("invalid reconstructed row")
		}
		if n >= len(records) {
			return n, errors.New("unexpected extra Event")
		}
		want := records[n]
		want.agent = ""
		want.path = ""
		want.native = ""
		if e.meta != want.meta || e.text != want.text {
			return n, errMismatch
		}
		if e != want {
			return n, errors.New("sampled directory or raw record changed")
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	if n != len(records) {
		return n, errors.New("missing reconstructed Event")
	}
	return n, nil
}

type answer struct {
	hash [32]byte
	rows int
}

func execute(ctx context.Context, stmt *sql.Stmt, args []any) (answer, error) {
	rows, err := stmt.QueryContext(ctx, args...)
	if err != nil {
		return answer{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return answer{}, err
	}
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = &values[i]
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	n := 0
	for rows.Next() {
		if err = rows.Scan(dest...); err != nil {
			return answer{}, err
		}
		if err = enc.Encode(values); err != nil {
			return answer{}, err
		}
		n++
	}
	return answer{[32]byte(h.Sum(nil)), n}, rows.Err()
}

type preparer interface {
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

func measure(ctx context.Context, db preparer, r *blockReader, w workload, records []sampleEvent, expected map[string][]answer, control bool) ([]QueryResult, error) {
	stmt, err := db.PrepareContext(ctx, w.query)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	var results []QueryResult

	var times [2][]int64
	pair := [2]QueryResult{{Name: w.name, Cache: "empty"}, {Name: w.name, Cache: "repeat"}}
	for i := range trials {
		e := records[len(records)*(2*i+1)/(2*trials)]
		args := w.args(e, i)
		r.resetCache()
		for j := range pair {
			r.reads = reads{}
			start := time.Now()
			got, err := execute(ctx, stmt, args)
			elapsed := time.Since(start).Microseconds()
			if err != nil {
				return nil, err
			}
			if w.name == "search-ranked" && got != expected["search"][i] {
				return nil, errors.New("ranking first changed search results")
			}
			if control && j == 0 {
				expected[w.name] = append(expected[w.name], got)
			} else if got != expected[w.name][i] {
				return nil, errors.New("query results differ from current rows")
			}
			if w.directory && r.reads.Blocks != 0 {
				return nil, errors.New("directory query decoded payloads")
			}
			q := &pair[j]
			q.Runs++
			q.Rows += got.rows
			q.Blocks += r.reads.Blocks
			q.TextFrames += r.reads.TextFrames
			q.DecodedBytes += r.reads.DecodedBytes
			q.Parsed += r.reads.Parsed
			times[j] = append(times[j], elapsed)
		}
	}
	for j, q := range pair {
		slices.Sort(times[j])
		q.SamplesUS = times[j]
		q.MedianUS = (times[j][trials/2-1] + times[j][trials/2]) / 2
		q.P95US = times[j][(trials*95+99)/100-1]
		results = append(results, q)
	}
	return results, nil
}

func runLayout(ctx context.Context, l layout, records []sampleEvent, expected map[string][]answer, path string) (LayoutResult, error) {
	result := LayoutResult{Name: l.name}
	start := time.Now()
	r, err := newReader(l.joint, l.dict)
	if err != nil {
		return result, err
	}
	defer r.decoder.Close()
	r.factored = l.factored
	db := sql.OpenDB(scratchConnector{driver: &sqlite3.SQLiteDriver{ConnectHook: r.register}, dsn: scratchDSN(path)})
	db.SetMaxOpenConns(1)
	defer db.Close()
	if path != "" {
		if err = configureDisk(ctx, db); err != nil {
			return result, err
		}
	}
	if err = populate(ctx, db, l, records, &result); err != nil {
		return result, err
	}
	result.BuildMS = time.Since(start).Milliseconds()
	if err = db.QueryRowContext(ctx, "SELECT page_count*page_size FROM pragma_page_count,pragma_page_size").Scan(&result.DatabaseBytes); err != nil {
		return result, err
	}
	result.Pages, err = scratchPages(ctx, db, l.size > 0, l.direct && l.split && !l.inline)
	if err != nil {
		return result, err
	}
	result.OccupiedBytes = result.DatabaseBytes - result.Pages.Free
	result.DictionaryBytes = len(l.dict)
	if l.size > 0 {
		if err = db.QueryRowContext(ctx, "SELECT coalesce(sum(length(frame)),0) FROM blocks").Scan(&result.BlockFrameBytes); err != nil {
			return result, err
		}
	}
	if l.split {
		query := "SELECT coalesce(sum(length(packed)),0) FROM directory"
		if l.direct && !l.inline {
			query = "SELECT coalesce(sum(length(frame)),0) FROM event_texts"
		}
		if err = db.QueryRowContext(ctx, query).Scan(&result.TextFrameBytes); err != nil {
			return result, err
		}
	}
	var buildBytes int64
	if path != "" {
		buildBytes, err = store.DatabaseBytes(path)
		if err != nil {
			return result, err
		}
		if err = checkpoint(ctx, db); err != nil {
			return result, err
		}
	}
	if _, err = db.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return result, err
	}
	result.Verified, err = verifyLayout(ctx, db, records)
	if err != nil {
		if l.size > 0 && !l.joint && ctx.Err() == nil && (r.deriveFailed || errors.Is(err, errMismatch)) {
			result.Rejected = "raw parser did not reproduce stored fields"
			return result, nil
		}
		return result, err
	}
	if path != "" {
		result.Disk, err = benchmarkDisk(ctx, path, db, r, l, records, expected)
		if err == nil {
			result.Disk.BuildBytes = buildBytes
			result.Disk.PeakObservedBytes = max(result.Disk.PeakObservedBytes, buildBytes)
		}

		return result, err
	}
	for _, w := range workloads() {
		measurements, err := measure(ctx, db, r, w, records, expected, l.size == 0 && len(expected[w.name]) == 0)
		if err != nil {
			return result, fmt.Errorf("%s: %w", w.name, err)
		}
		result.Queries = append(result.Queries, measurements...)
	}
	return result, nil
}

func Benchmark(ctx context.Context, hub *sql.DB, ranges int) (BenchmarkReport, error) {
	return RunBenchmark(ctx, hub, BenchmarkOptions{Ranges: ranges, Rounds: 1})
}

const trials = 20

type BenchmarkOptions struct {
	Ranges, Rounds int
	Seed           uint64
	Disk           string
	Layouts        []string
}

func RunBenchmark(ctx context.Context, hub *sql.DB, opt BenchmarkOptions) (BenchmarkReport, error) {
	if opt.Rounds < 1 || opt.Rounds > 10 {
		return BenchmarkReport{}, errors.New("benchmark requires 1 to 10 rounds")
	}
	dir, err := scratchDirectory(opt.Disk)
	if err != nil {
		return BenchmarkReport{}, err
	}
	ranges := opt.Ranges
	records, err := readSample(ctx, hub, ranges)
	if err != nil {
		return BenchmarkReport{}, err
	}
	report := BenchmarkReport{Events: len(records), Ranges: ranges, Rounds: opt.Rounds, Seed: opt.Seed, Environment: environment(dir != ""), Agents: map[string]int{}}
	matched := make([]bool, len(records))
	sessions, sources := map[string]bool{}, map[string]bool{}
	var dict []byte
	for i, e := range records {
		report.Agents[e.agent]++
		if e.text.Valid {
			report.WithText++
			if factor(e.raw, e.text.String)[0] != 0 {
				matched[i] = true
				report.Factored++
			}
		}
		sessions[e.session] = true
		sources[e.source] = true
		report.SampleRawBytes += int64(len(e.raw))
		dict = append(dict, e.raw[:min(len(e.raw), (64<<10)-len(dict))]...)
	}
	for i := range trials {
		start := records[len(records)*(2*i+1)/(2*trials)].id
		for j, e := range records {
			if e.id >= start && e.id < start+500 {
				report.AnalyticsVisits++
				if matched[j] {
					report.AnalyticsMatches++
				}
			}
		}
	}
	report.Sessions = len(sessions)
	report.Sources = len(sources)
	layouts := []layout{{name: "current"}}
	for _, size := range []int{64 << 10, 256 << 10, 1 << 20} {
		layouts = append(layouts, layout{name: fmt.Sprintf("raw-%dKiB", size>>10), size: size}, layout{name: fmt.Sprintf("joint-%dKiB", size>>10), size: size, joint: true})
	}
	layouts = append(layouts, layout{name: "record-dictionary", size: 1, joint: true, dict: dict})
	for _, kib := range []int{16, 64, 256, 1024} {
		name := fmt.Sprintf("split-%dKiB", kib)
		layouts = append(layouts,
			layout{name: name + "-no-dict", size: kib << 10, split: true},
			layout{name: name, size: kib << 10, split: true, dict: dict},
		)
	}
	for _, kib := range []int{64, 256} {
		layouts = append(layouts, layout{name: fmt.Sprintf("split-%dKiB-factored", kib), size: kib << 10, split: true, factored: true})
	}
	layouts = append(layouts,
		layout{name: "joint-64KiB-direct", size: 64 << 10, joint: true, direct: true},
		layout{name: "split-64KiB-direct", size: 64 << 10, split: true, direct: true},
		layout{name: "split-64KiB-direct-inline", size: 64 << 10, split: true, direct: true, inline: true},
		layout{name: "split-64KiB-direct-factored", size: 64 << 10, split: true, direct: true, factored: true},
	)
	if len(opt.Layouts) > 0 {
		selected := slices.Clone(layouts[:1])
		for _, name := range opt.Layouts {
			if name == "current" {
				continue
			}
			idx := slices.IndexFunc(layouts, func(l layout) bool { return l.name == name })
			if idx < 0 {
				return BenchmarkReport{}, fmt.Errorf("unknown benchmark layout %q", name)
			}
			if slices.ContainsFunc(selected, func(l layout) bool { return l.name == name }) {
				return BenchmarkReport{}, fmt.Errorf("duplicate layout %q", name)
			}
			selected = append(selected, layouts[idx])
		}
		layouts = selected
	}
	expected := map[string][]answer{}
	rng := rand.New(rand.NewPCG(opt.Seed, 0))
	for round := 1; round <= opt.Rounds; round++ {
		start := 0
		if round == 1 {
			start = 1
		}
		order := slices.Clone(layouts)
		rng.Shuffle(len(order)-start, func(i, j int) { order[start+i], order[start+j] = order[start+j], order[start+i] })
		for _, l := range order {
			result, err := benchmarkLayout(ctx, dir, l, records, expected)
			if err != nil {
				return BenchmarkReport{}, fmt.Errorf("%s: %w", l.name, err)
			}
			result.Round = round
			report.Layouts = append(report.Layouts, result)
		}
	}
	return report, nil
}
