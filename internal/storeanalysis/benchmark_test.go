package storeanalysis

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/events"
)

func benchmarkHub(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,agent TEXT,native_id TEXT);
 CREATE TABLE sources(id TEXT PRIMARY KEY,path TEXT);
 CREATE TABLE events(id INTEGER PRIMARY KEY,session_id,source_id,source_offset,time_ms,kind,role,tool_name,ordinal,duplicate_of,parser_version,raw_json,text,metadata);`)
	for _, agent := range events.Agents {
		source := "private-source-" + agent
		path := "/brain/abc-123/.system_generated/logs/transcript_full.jsonl"
		data := []byte("{\"sessionID\":\"private-session\",\"type\":\"session\"}\n")
		if agent != "opencode" {
			data, err = os.ReadFile("../../testdata/" + agent + "/main-session.jsonl")
			if err != nil {
				t.Fatal(err)
			}
		}
		parsed, err := events.Parse(agent, data, 0, events.Options{SourceScope: source, SourcePath: path})
		if err != nil || len(parsed.Events) == 0 {
			t.Fatal(agent, err)
		}
		exec("INSERT INTO sources VALUES(?,?)", source, path)
		for _, ev := range parsed.Events {
			session := agent + ev.NativeID
			exec("INSERT OR IGNORE INTO sessions VALUES(?,?,?)", session, agent, ev.NativeID)
			exec("INSERT INTO events VALUES(NULL,?,?,?,?,?,?,?,NULL,NULL,?,?,NULLIF(?,''),?)", session, source, ev.Offset, ev.TimeMS, ev.Kind, ev.Role, ev.ToolName, ev.ParserVersion, ev.RawJSON, ev.Text, ev.Metadata)
		}
	}
	exec("PRAGMA query_only=ON")
	return db
}

func TestBenchmarkReaders(t *testing.T) {
	db := benchmarkHub(t)
	report, err := RunBenchmark(t.Context(), db, BenchmarkOptions{Ranges: 1, Rounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Layouts) != 22 || report.Events < 5 {
		t.Fatal("missing layout or records")
	}
	byName := map[string]LayoutResult{}
	for _, l := range report.Layouts {
		byName[l.Name] = l
	}
	for _, l := range report.Layouts {
		p := l.Pages
		directSplit := l.Name == "split-64KiB-direct" || l.Name == "split-64KiB-direct-factored"
		if p.Search <= 0 || p.Events <= 0 || p.Other <= 0 || p.Free < 0 || (p.Blocks > 0) != (l.Name != "current") || (p.Texts > 0) != directSplit || p.Search+p.Blocks+p.Texts+p.Events+p.Free+p.Other != l.DatabaseBytes {
			t.Fatalf("%s: inconsistent page counts %+v", l.Name, p)
		}
		if strings.HasSuffix(l.Name, "-factored") {
			base := strings.TrimSuffix(l.Name, "-factored")
			plain, ok := byName[base+"-no-dict"]
			if !ok {
				plain = byName[base]
			}
			if plain.TextFrameBytes != l.TextFrameBytes || plain.Pages.Search != p.Search {
				t.Fatalf("factoring changed text or search in %s", l.Name)
			}
		}
		if (l.BlockFrameBytes > 0) != (l.Name != "current") || (l.TextFrameBytes > 0) != strings.HasPrefix(l.Name, "split-") {
			t.Fatalf("unexpected frame sizes for %s", l.Name)
		}
		if l.Rejected != "" || l.Verified != report.Events || l.DatabaseBytes <= 0 || len(l.Queries) != 2*len(workloads()) {
			t.Fatalf("%+v", l)
		}
		for _, q := range l.Queries {
			if strings.HasPrefix(l.Name, "split-") && q.Name == "search-cli" && (q.Parsed != 0 || q.Blocks > q.Rows) {
				t.Fatal(q)
			}
			if strings.HasPrefix(l.Name, "split-") && q.Name == "conversation" && q.Cache == "empty" && q.TextFrames > q.Rows {
				t.Fatal(q)
			}
			if q.Name == "search-ranked" && (q.Blocks > q.Rows || q.Parsed > q.Rows) {
				t.Fatal(q)
			}
			if (q.Name == "timeline" || q.Name == "sessions" || q.Name == "events-by-session") && q.Blocks != 0 {
				t.Fatalf("decoded %s: %+v", q.Name, q)
			}
			if q.Name == "record" && l.Name != "current" {
				if q.Cache == "empty" && q.Blocks-q.TextFrames != q.Runs || q.Cache == "repeat" && q.Blocks != 0 {
					t.Fatal(q)
				}
			}
		}
	}
	for _, suffix := range []string{"", "-no-dict"} {
		reference := byName["split-1024KiB"+suffix]
		for _, size := range []string{"16KiB", "64KiB", "256KiB", "1024KiB"} {
			split := byName["split-"+size+suffix]
			if split.Name == "" || split.TextFrameBytes != reference.TextFrameBytes || (split.DictionaryBytes > 0) != (suffix == "") {
				t.Fatalf("inconsistent split layout for %s%s", size, suffix)
			}
			if raw, ok := byName["raw-"+size]; ok && suffix == "-no-dict" && split.BlockFrameBytes != raw.BlockFrameBytes {
				t.Fatalf("separate text changed raw blocks for %s", size)
			}
		}
	}
	out, _ := json.Marshal(report)
	if strings.Contains(string(out), "private-") {
		t.Fatal("leaked sample")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := RunBenchmark(ctx, db, BenchmarkOptions{Ranges: 1, Rounds: 1}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBenchmarkRejectsStaleParserAndCorruptBlock(t *testing.T) {
	ctx := t.Context()
	records, err := readSample(ctx, benchmarkHub(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	records[0].version++
	result, err := runLayout(ctx, layout{name: "raw", size: 256 << 10}, records, nil, "")
	if err != nil || result.Rejected == "" || len(result.Queries) != 0 {
		t.Fatal(err, result)
	}
	l := layout{size: 256 << 10, joint: true}
	r, err := newReader(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.decoder.Close()
	db := sql.OpenDB(scratchConnector{driver: &sqlite3.SQLiteDriver{ConnectHook: r.register}})
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := populate(ctx, db, l, records, &LayoutResult{}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE blocks SET checksum=zeroblob(32)"); err != nil {
		t.Fatal(err)
	}
	if _, err = verifyLayout(ctx, db, records); err == nil {
		t.Fatal("accepted corrupt block")
	}
}

func FuzzBenchmarkFrame(f *testing.F) {
	f.Add([]byte{1, 'x', 0, 2, '{', '}'}, true)
	f.Add([]byte{255, 0}, false)
	f.Fuzz(func(t *testing.T, data []byte, joint bool) {
		if len(data) > 65536 {
			return
		}
		rows, err := unpack(data, joint)
		if err != nil {
			return
		}
		var frame []byte
		for _, p := range rows {
			frame = p.appendTo(frame, joint)
		}
		again, err := unpack(frame, joint)
		if err != nil || len(again) != len(rows) {
			t.Fatal("frame did not round-trip")
		}
		for i, p := range again {
			if p != rows[i] {
				t.Fatal("field did not round-trip")
			}
		}
	})
}

func TestSplitText(t *testing.T) {
	ctx := t.Context()
	records, err := readSample(ctx, benchmarkHub(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	records[0].text = sql.NullString{Valid: true}
	records[1].text = sql.NullString{}
	l := layout{size: 1 << 20, split: true, dict: []byte("sample dictionary")}
	r, err := newReader(false, l.dict)
	if err != nil {
		t.Fatal(err)
	}
	defer r.decoder.Close()
	db := sql.OpenDB(scratchConnector{driver: &sqlite3.SQLiteDriver{ConnectHook: r.register}})
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := populate(ctx, db, l, records, &LayoutResult{}); err != nil {
		t.Fatal(err)
	}
	var empty, missing int
	if err := db.QueryRow("SELECT sum(text=''),sum(text IS NULL) FROM events WHERE id IN (?,?)", records[0].id, records[1].id).Scan(&empty, &missing); err != nil || empty != 1 || missing != 1 {
		t.Fatal(empty, missing, err)
	}
	if _, err := db.Exec("UPDATE directory SET packed=x'ff' WHERE id=?", records[0].id); err != nil {
		t.Fatal(err)
	}
	r.resetCache()
	var value string
	if err := db.QueryRow("SELECT text FROM events WHERE id=?", records[0].id).Scan(&value); err == nil {
		t.Fatal("accepted corrupt text")
	}
}

func TestRepeatedBenchmark(t *testing.T) {
	db := benchmarkHub(t)
	opt := BenchmarkOptions{Rounds: 3, Seed: 14, Ranges: 1, Layouts: []string{"split-64KiB-factored", "raw-64KiB"}}
	var order []string
	for run := range 2 {
		report, err := RunBenchmark(t.Context(), db, opt)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Layouts) != 9 || report.Environment.SQLite == "" || report.AnalyticsVisits == 0 || report.Factored > report.WithText || report.Factored == 0 {
			t.Fatal("missing report data")
		}
		for i, l := range report.Layouts {
			if l.Round != i/3+1 || l.OccupiedBytes != l.DatabaseBytes-l.Pages.Free || l.Verified != report.Events {
				t.Fatal(l.Name, l.Round)
			}
			if run == 0 {
				order = append(order, l.Name)
			} else if order[i] != l.Name {
				t.Fatal("inconsistent seed")
			}
			for _, q := range l.Queries {
				if len(q.SamplesUS) != trials || q.SamplesUS[18] != q.P95US {
					t.Fatal(q)
				}
				if strings.HasSuffix(l.Name, "-factored") && q.Name == "analytics" && q.Cache == "empty" && q.TextFrames != report.AnalyticsMatches {
					t.Fatal(q.TextFrames, report.AnalyticsMatches)
				}
			}
		}
	}
	if order[0] != "current" || slices.Equal(order[:3], order[3:6]) && slices.Equal(order[:3], order[6:]) {
		t.Fatal(order)
	}
	for _, names := range [][]string{{"bad"}, {"raw-64KiB", "raw-64KiB"}} {
		opt.Layouts = names
		if _, err := RunBenchmark(t.Context(), db, opt); err == nil {
			t.Fatal(names)
		}
	}
}
