package mcpserver

import (
	"context"
	"fmt"
	"github.com/nibzard/ohya/internal/memory"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

const (
	toolDescriptionSQLBlockCount = 12
	garbageGuideSQLBlockCount    = 8
	analyticsGuideSQLBlockCount  = 10
)

var sqlBlockOpeners = []string{"SELECT ", "WITH ", "PRAGMA ", "EXPLAIN ", "VALUES "}

func startsSQLStatement(line string) bool {
	for _, opener := range sqlBlockOpeners {
		if strings.HasPrefix(line, opener) {
			return true
		}
	}
	return false
}

func publishedSQLBlocks(t *testing.T, label, text string, wantCount int) []string {
	t.Helper()
	var blocks []string
	for _, para := range strings.Split(text, "\n\n") {
		lines := strings.Split(para, "\n")
		for i, line := range lines {
			if startsSQLStatement(line) {
				blocks = append(blocks, strings.TrimSuffix(strings.TrimSpace(strings.Join(lines[i:], "\n")), "\n```"))
				break
			}
		}
	}
	if len(blocks) != wantCount {
		t.Fatalf("extracted %d SQL blocks from %s, want %d; update the count pin after a deliberate example change", len(blocks), label, wantCount)
	}
	return blocks
}

func openPublishedRecipesHub(t *testing.T) *memory.Engine {
	t.Helper()
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	now := time.Now().UnixMilli()
	const hour, day = int64(3600_000), int64(86400_000)
	settled1, settled2, live, old := now-hour, now-2*hour, now, now-30*day
	fresh, stale := now-60_000, now-40*day
	digestAt := now - 10*day
	oversizedRaw := `{"type":"user","sessionId":"s-old","message":{"role":"user","content":"` + strings.Repeat("é", 5<<19) + `"}}`
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,model,first_prompt,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s1','claude-code','dev1','s1','github.com/owner/name','/repo','claude-sonnet-4-5','settled s1',%d,3),
		 ('claude-code:dev1:s2','claude-code','dev1','s2','github.com/owner/name','/repo',NULL,'settled s2',%d,2),
		 ('claude-code:dev1:s-old','claude-code','dev1','s-old','github.com/owner/name','/repo',NULL,'old session',%d,6),
		 ('claude-code:dev1:s-live','claude-code','dev1','s-live','github.com/owner/name','/repo',NULL,'live session',%d,1),
		 ('claude-code:laptop:s-lap','claude-code','laptop','s-lap','github.com/owner/demo','/demo','claude-sonnet-4-5','laptop session',%d,0),
		 ('claude-code:laptop:s-lap-live','claude-code','laptop','s-lap-live','github.com/owner/demo','/demo','claude-sonnet-4-5','live laptop session',%d,2),
		 ('claude-code:dev1:s-gone','claude-code','dev1','s-gone',NULL,'/gone','claude-3-opus-20240229','gone session',%d,0)`,
			settled1, settled2, old, live, now-3*hour, live, old),
		fmt.Sprintf(`INSERT INTO sources(id,device_id,agent,path,cursor_bytes,updated_at_ms) VALUES
		 ('src-1','dev1','claude-code','/repo/1.jsonl',1000,%d),
		 ('src-2','dev1','claude-code','/repo/2.jsonl',500,%d),
		 ('src-3','dev1','claude-code','/repo/3.jsonl',9000,%d),
		 ('src-live','dev1','claude-code','/repo/live.jsonl',100,%d)`,
			fresh, fresh, stale, fresh),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		 (1,'claude-code:dev1:s1','src-1',100,%d,'message','user','first s1 record','{}'),
		 (2,'claude-code:dev1:s1','src-1',200,%d,'message','assistant','hello authentication world, refresh the token','{}'),
		 (3,'claude-code:dev1:s1','src-1',300,%d,'message','assistant','third s1 record: refresh-the-token','{}'),
		 (4,'claude-code:dev1:s2','src-2',100,%d,'message','user','first s2 record','{}'),
		 (5,'claude-code:dev1:s2','src-2',200,%d,'message','assistant','second s2 record','{}'),
		 (6,'claude-code:dev1:s-live','src-live',100,%d,'message','user','live session record','{}'),
		 (7,'claude-code:dev1:s-old','src-3',100,%d,'message','user','thirty day old record','{}'),
		 (42,'claude-code:dev1:s-old','src-3',200,%d,'message','assistant','inspect me by id','{}'),
		 (50,'claude-code:dev1:s-old','src-3',600,%d,'message','user',NULL,'%s'),
		 (100,'claude-code:dev1:s-old','src-3',300,%d,'message','assistant','reviewed already','{}'),
		 (101,'claude-code:dev1:s-old','src-3',400,%d,'message','assistant','needs review','{}'),
		 (102,'claude-code:dev1:s-old','src-3',500,%d,'message','assistant','also needs review','{}')`,
			settled1+1000, settled1+2000, settled1+3000, settled2, settled2+1000, live,
			old, old+1000, old+5000, oversizedRaw, old+2000, old+3000, old+4000),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json,duplicate_of) VALUES
		 (51,'claude-code:dev1:s2','src-2',300,%d,'message','user',NULL,'{"type":"user","sessionId":"s2"}',4)`, old),
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,branch,first_prompt,started_at_ms,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s-digest','claude-code','dev1','s-digest','github.com/owner/name','/repo','feature/digest','add the digest',%d,%d,7)`, digestAt, digestAt+6000),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,text,metadata,raw_json) VALUES
		 (60,'claude-code:dev1:s-digest','src-3',1000,%d,'user','user',NULL,'add the digest','{"blocks":[{"type":"text"}]}','{}'),
		 (61,'claude-code:dev1:s-digest','src-3',1100,%d,'assistant','assistant','Bash','Bash {"command":"ls"}','{}','{}'),
		 (62,'claude-code:dev1:s-digest','src-3',1200,%d,'user','user',NULL,'ls output','{"blocks":[{"type":"tool_result"}]}','{}'),
		 (63,'claude-code:dev1:s-digest','src-3',1300,%d,'assistant','assistant',NULL,'digest added','{}','{}'),
		 (64,'claude-code:dev1:s-digest','src-3',1400,%d,'user','user',NULL,'now ship it','{"blocks":[{"type":"text"}]}','{}'),
		 (65,'claude-code:dev1:s-digest','src-3',1500,%d,'assistant','assistant',NULL,'shipped','{}','{}'),
		 (66,'claude-code:dev1:s-digest','src-3',1600,%d,'message','user',NULL,'認証処理を修正しました','{}','{}')`,
			digestAt, digestAt+1000, digestAt+2000, digestAt+3000, digestAt+4000, digestAt+5000, digestAt+5500),
		fmt.Sprintf(`INSERT INTO workspaces(device_id,path,repo,observed_at_ms) VALUES('dev1','/gone',NULL,%d)`, old),
		`INSERT INTO session_token_usage VALUES('claude-code:dev1:s1','msg-1',110,20,30,40)`,
		`INSERT INTO event_annotations VALUES(100,'security','review','{"status":"reviewed"}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(7,'tags','garbage','{"reason":"stale model session","evidence":7}','dev1',1,1)`,
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,model,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:ohya-synthetic:src-1','claude-code','dev1','ohya-synthetic:src-1',NULL,%d,1),
		 ('claude-code:laptop:ohya-synthetic:src-lap','claude-code','laptop','ohya-synthetic:src-lap','claude-sonnet-4-5',%d,1)`, now-30*60_000, now-3*hour),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,raw_json) VALUES
		 (70,'claude-code:dev1:ohya-synthetic:src-1','src-1',400,%d,'unknown','{}')`, now-30*60_000),
	}
	for i, q := range seed {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	return memory.New(readers, hub, memory.Options{WriterID: "dev1"})
}

func TestToolDescriptionStatesFtsTermQuoting(t *testing.T) {
	var ftsExample string
	for _, para := range strings.Split(ToolDescription(memory.Options{WriterID: "dev1"}), "\n\n") {
		if strings.Contains(para, "events_fts MATCH") {
			ftsExample = para
			break
		}
	}
	if ftsExample == "" {
		t.Fatal("tool description lacks the events_fts MATCH example")
	}
	for _, want := range []string{"double quotes", `'"auth-refresh"'`} {
		if !strings.Contains(ftsExample, want) {
			t.Fatalf("full-text search guidance lacks %q:\n%s", want, ftsExample)
		}
	}
}

func TestPublishedRecipesRunVerbatim(t *testing.T) {
	e := openPublishedRecipesHub(t)
	opts := memory.Options{WriterID: "dev1"}
	var blocks []string
	blocks = append(blocks, publishedSQLBlocks(t, "sql tool description", ToolDescription(opts), toolDescriptionSQLBlockCount)...)
	blocks = append(blocks, publishedSQLBlocks(t, GuideGarbageAuditURI, GarbageAuditGuide(), garbageGuideSQLBlockCount)...)
	blocks = append(blocks, publishedSQLBlocks(t, GuideAnalyticsReviewURI, AnalyticsReviewGuide(opts), analyticsGuideSQLBlockCount)...)
	ran := make(map[string]memory.Result, len(blocks))
	for _, block := range blocks {
		res := runPublishedRecipe(t, e, block)
		if res.Truncated {
			t.Fatalf("published recipe truncated (%s):\n%s", res.TruncationReason, block)
		}
		if res.RowCount == 0 {
			t.Fatalf("published recipe returned no rows over the seeded hub:\n%s", block)
		}
		ran[block] = res
	}
	find := func(marker string) memory.Result {
		var matches []memory.Result
		for _, block := range blocks {
			if strings.Contains(block, marker) {
				matches = append(matches, ran[block])
			}
		}
		if len(matches) != 1 {
			t.Fatalf("marker %q matched %d published blocks, want exactly 1", marker, len(matches))
		}
		return matches[0]
	}
	eventIDs := func(res memory.Result) []int64 {
		ids := make([]int64, 0, len(res.Rows))
		for _, row := range res.Rows {
			id, ok := row[0].(int64)
			if !ok {
				t.Fatalf("first result column = %T (%v), want an event id", row[0], row[0])
			}
			ids = append(ids, id)
		}
		return ids
	}
	sessionIDs := func(res memory.Result) []string {
		ids := make([]string, 0, len(res.Rows))
		for _, row := range res.Rows {
			id, ok := row[0].(string)
			if !ok {
				t.Fatalf("first result column = %T (%v), want a session id", row[0], row[0])
			}
			ids = append(ids, id)
		}
		return ids
	}

	digest := find("SUM(kind = 'user') OVER")
	if digest.RowCount != 2 {
		t.Fatalf("digest rows = %d (%v), want 2 exchanges", digest.RowCount, digest.Rows)
	}
	if digest.Rows[0][1] != int64(60) || digest.Rows[0][3] != int64(63) || digest.Rows[1][1] != int64(64) || digest.Rows[1][3] != int64(65) {
		t.Fatalf("digest = %v, want user 60 with reply 63 and user 64 with reply 65", digest.Rows)
	}
	cjk := find("events_cjk_fts MATCH")
	if cjk.RowCount != 1 || cjk.Rows[0][0] != int64(66) {
		t.Fatalf("CJK recipe = %v, want event 66", cjk.Rows)
	}
	handoff := find("AS last_user_prompt")
	if row := handoff.Rows[0]; row[3] != "feature/digest" || row[8] != "now ship it" || row[9] != "shipped" || row[10] != int64(60) || row[11] != int64(66) {
		t.Fatalf("handoff = %v, want branch feature/digest, last prompt, final reply, ids 60 to 66", row)
	}

	dateBounded := eventIDs(find("AND ev.time_ms >="))
	slices.Sort(dateBounded)
	if !slices.Equal(dateBounded, []int64{1, 2, 3, 4, 5, 70}) {
		t.Fatalf("date-bounded recipe = %v, want the five events inside the window, the synthetic companion's record among them because event recipes read sessions, and none of the 30-day-old ones", dateBounded)
	}

	recent := find("event_count FROM sessions_settled ORDER BY last_event_at_ms DESC LIMIT 5")
	recentIDs := sessionIDs(recent)
	if recent.RowCount != 5 || !slices.Equal(recentIDs[:4], []string{"claude-code:dev1:s1", "claude-code:dev1:s2", "claude-code:laptop:s-lap", "claude-code:dev1:s-digest"}) {
		t.Fatalf("recent-sessions recipe = %v, want s1, s2, s-lap, and s-digest first: settled sessions only, without the newer synthetic companion and the live session", recentIDs)
	}

	project := find("WHERE repo = 'github.com/owner/name' ORDER BY last_event_at_ms DESC LIMIT 10")
	var projectPrompts []string
	for _, row := range project.Rows {
		prompt, ok := row[3].(string)
		if !ok {
			t.Fatalf("project-sessions first_prompt = %T (%v), want text", row[3], row[3])
		}
		projectPrompts = append(projectPrompts, prompt)
	}
	if !slices.Equal(projectPrompts, []string{"settled s1", "settled s2", "add the digest", "old session"}) {
		t.Fatalf("project-sessions recipe = %v, want the four settled sessions of github.com/owner/name, newest first, and not the live one", project.Rows)
	}

	resume1 := find("FROM sessions_settled s WHERE s.repo = 'github.com/owner/name'")
	if len(resume1.Rows) != 1 || resume1.Rows[0][0] != "claude-code:dev1:s1" {
		t.Fatalf("resume step 1 = %v, want the settled session claude-code:dev1:s1 over the newer live and synthetic ones", resume1.Rows)
	}

	resume2 := eventIDs(find("ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50"))
	if !slices.Equal(resume2, []int64{1, 2, 3}) {
		t.Fatalf("resume step 2 = %v, want s1's three records oldest-first", resume2)
	}

	contextAround := eventIDs(find("e.id BETWEEN 2-5 AND 2+5"))
	if !slices.Equal(contextAround, []int64{1, 2, 3}) {
		t.Fatalf("context-around-hit recipe = %v, want s1's surrounding records 1..3", contextAround)
	}

	fts := find("ORDER BY events_fts.rank LIMIT 10;")
	if ids := eventIDs(fts); !slices.Equal(ids, []int64{2}) {
		t.Fatalf("full-text recipe = %v, want only the event seeded with both terms", ids)
	}
	if sid, ok := fts.Rows[0][1].(string); !ok || sid != "claude-code:dev1:s1" {
		t.Fatalf("full-text session_id = %v, want claude-code:dev1:s1", fts.Rows[0][1])
	}
	if agent, ok := fts.Rows[0][2].(string); !ok || agent != "claude-code" {
		t.Fatalf("full-text agent = %v, want claude-code", fts.Rows[0][2])
	}
	if utc, ok := fts.Rows[0][4].(string); !ok || len(utc) != len("2006-01-02 15:04:05") || utc[4] != '-' || utc[13] != ':' {
		t.Fatalf("full-text utc_time = %v, want formatted UTC timestamp", fts.Rows[0][4])
	}
	if excerpt, ok := fts.Rows[0][5].(string); !ok || !strings.Contains(excerpt, "[authentication]") {
		t.Fatalf("full-text snippet = %v, want highlighted match", fts.Rows[0][5])
	}

	ftsExact := find("AND e.text LIKE '%refresh the token%'")
	if ids := eventIDs(ftsExact); !slices.Equal(ids, []int64{2}) {
		t.Fatalf("bounded exact text recipe = %v, want only event 2", ids)
	}

	paged := eventIDs(find("ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2')"))
	if !slices.Equal(paged, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("session paging recipe = %v, want non-duplicate events 1..5 in id order", paged)
	}

	ftsPerSession := find("GROUP BY session_id ORDER BY best_rank")
	if ids := eventIDs(ftsPerSession); !slices.Equal(ids, []int64{2}) {
		t.Fatalf("one-hit-per-session FTS recipe = %v, want event 2", ids)
	}
	if excerpt, ok := ftsPerSession.Rows[0][5].(string); !ok || !strings.Contains(excerpt, "[authentication]") {
		t.Fatalf("one-hit-per-session FTS snippet = %v, want highlighted match", ftsPerSession.Rows[0][5])
	}

	ftsCount := find("count(DISTINCT e.session_id)")
	if len(ftsCount.Rows) != 1 || ftsCount.Rows[0][0] != int64(1) || ftsCount.Rows[0][1] != int64(1) {
		t.Fatalf("count recipe = %v, want 1 session and 1 event", ftsCount.Rows)
	}

	agentWindowIDs := sessionIDs(find("s.agent = 'claude-code'"))
	slices.Sort(agentWindowIDs)
	if !slices.Equal(agentWindowIDs, []string{"claude-code:dev1:s1", "claude-code:dev1:s2", "claude-code:laptop:s-lap"}) {
		t.Fatalf("agent-window recipe = %v, want the three settled claude-code sessions and neither the live one nor the synthetic companion", agentWindowIDs)
	}

	modelSessions := sessionIDs(find("s.model = 'claude-sonnet-4-5'"))
	slices.Sort(modelSessions)
	if !slices.Equal(modelSessions, []string{"claude-code:dev1:s1", "claude-code:laptop:s-lap"}) {
		t.Fatalf("model recipe = %v, want the two settled claude-sonnet-4-5 sessions and neither the live one nor the synthetic companion of that model", modelSessions)
	}

	device := find("s.device_id = 'laptop'")
	if device.RowCount != 1 || device.Rows[0][0] != "claude-code:laptop:s-lap" {
		t.Fatalf("device recipe = %v, want only the settled laptop session and neither the live one nor the synthetic companion on that device", device.Rows)
	}

	inspect := find("AS utc_time, text FROM events WHERE id = 42")
	if ids := eventIDs(inspect); !slices.Equal(ids, []int64{42}) {
		t.Fatalf("inspect-by-id recipe = %v, want only event 42", ids)
	}
	if text, ok := inspect.Rows[0][5].(string); !ok || text != "inspect me by id" {
		t.Fatalf("inspect-by-id recipe text = %v, want the text of the record: the recipe reads text, not raw_json", inspect.Rows[0][5])
	}

	review := eventIDs(find("json_extract(a.value"))
	if !slices.Equal(review, []int64{101, 102}) {
		t.Fatalf("security-review recipe = %v, want the two unreviewed events 101 and 102", review)
	}

	recordRead := find("substr(text, 1, 40000) AS text FROM events WHERE id = 42")
	if len(recordRead.Rows) != 1 || recordRead.Rows[0][0] != int64(42) || recordRead.Rows[0][4] != "inspect me by id" {
		t.Fatalf("record read of the security review = %v, want event 42 with its text", recordRead.Rows)
	}

	staleSources := find("src.updated_at_ms <")
	if len(staleSources.Rows) != 1 || staleSources.Rows[0][0] != "src-3" {
		t.Fatalf("stale-sources recipe = %v, want only the 40-day-idle src-3", staleSources.Rows)
	}

	biggestSources := find("ORDER BY src.cursor_bytes DESC")
	if len(biggestSources.Rows) < 1 || biggestSources.Rows[0][0] != "src-3" || biggestSources.Rows[0][4] != int64(9000) {
		t.Fatalf("largest-sources recipe = %v, want src-3 with cursor 9000 first", biggestSources.Rows)
	}

	oversizedResult := find("octet_length(e.raw_json) > 65536")
	oversized := eventIDs(oversizedResult)
	if !slices.Equal(oversized, []int64{50}) {
		t.Fatalf("oversized recipe = %v, want only the seeded event 50 above the reader limit", oversized)
	}

	if got := oversizedResult.Rows[0][5]; got != int64(5<<20)+int64(len(`{"type":"user","sessionId":"s-old","message":{"role":"user","content":""}}`)) {
		t.Fatalf("oversized recipe bytes = %v, want the byte count of the UTF-8 record", got)
	}

	noRepo := find("w.repo IS NULL")
	if len(noRepo.Rows) != 1 || noRepo.Rows[0][0] != "claude-code:dev1:s-gone" {
		t.Fatalf("no-repository recipe = %v, want only the seeded gone session", noRepo.Rows)
	}

	emptyIDs := []string{}
	for _, row := range find("ohya-synthetic:").Rows {
		emptyIDs = append(emptyIDs, row[0].(string))
	}
	slices.Sort(emptyIDs)
	if !slices.Equal(emptyIDs, []string{"claude-code:dev1:s-gone", "claude-code:dev1:s-live", "claude-code:laptop:s-lap"}) {
		t.Fatalf("empty-sessions recipe = %v, want the three sessions holding at most one event", emptyIDs)
	}

	replays := find("AS replay_copies")
	if len(replays.Rows) != 1 || replays.Rows[0][0] != int64(1) {
		t.Fatalf("replay-copies recipe = %v, want exactly the one seeded replay copy of s2", replays.Rows)
	}

	models := find("GROUP BY s.model")
	if len(models.Rows) != 2 || models.Rows[0][0] != "claude-3-opus-20240229" || models.Rows[1][0] != "claude-sonnet-4-5" {
		t.Fatalf("model-distribution recipe = %v, want the stale model (oldest activity) first and the current model second", models.Rows)
	}

	marked := find("a.key = 'garbage'")
	if len(marked.Rows) != 1 || marked.Rows[0][0] != "claude-code:dev1:s-old" || marked.Rows[0][3] != "dev1" {
		t.Fatalf("marked-sessions recipe = %v, want s-old marked by dev1", marked.Rows)
	}
}

func TestOneHitPerSessionFTSDeduplicatesSession(t *testing.T) {
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	settled := time.Now().UnixMilli() - 3600_000
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s1','claude-code','dev1','s1','/a',%d,3),
		 ('codex:dev1:s2','codex','dev1','s2','/b',%d,1)`, settled, settled),
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude-code','/a.jsonl'),('src-2','dev1','codex','/b.jsonl')`,
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		 (1,'claude-code:dev1:s1','src-1',10,%d,'message','assistant','authentication refresh','{}'),
		 (2,'claude-code:dev1:s1','src-1',20,%d,'message','assistant','authentication refresh authentication refresh','{}'),
		 (3,'claude-code:dev1:s1','src-1',30,%d,'message','assistant','long filler words before authentication and later refresh token notes','{}'),
		 (4,'codex:dev1:s2','src-2',10,%d,'message','assistant','authentication refresh in codex','{}')`, settled, settled+10, settled+20, settled+30),
	}
	for i, q := range seed {
		if _, err := hub.Writer().Exec(q); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	e := memory.New(readers, hub, memory.Options{WriterID: "dev1"})

	var recipe string
	for _, block := range publishedSQLBlocks(t, GuideAnalyticsReviewURI, AnalyticsReviewGuide(memory.Options{WriterID: "dev1"}), analyticsGuideSQLBlockCount) {
		if strings.Contains(block, "GROUP BY session_id ORDER BY best_rank") {
			recipe = block
			break
		}
	}
	if recipe == "" {
		t.Fatal("missing one-hit-per-session FTS recipe")
	}
	res := runPublishedRecipe(t, e, recipe)
	if res.RowCount != 2 {
		t.Fatalf("deduped rows = %d (%v), want exactly 1 per session (2 total)", res.RowCount, res.Rows)
	}
	seen := map[string]bool{}
	for _, row := range res.Rows {
		sid, _ := row[1].(string)
		seen[sid] = true
		if excerpt, _ := row[5].(string); !strings.Contains(excerpt, "[authentication]") {
			t.Fatalf("row %v missing highlighted snippet", row)
		}
	}
	if !seen["claude-code:dev1:s1"] || !seen["codex:dev1:s2"] {
		t.Fatalf("sessions = %v, want both s1 and s2", seen)
	}
}

func TestPublishedRecordReadSurvivesAWideRecord(t *testing.T) {
	var reads []string
	for _, src := range []struct {
		label string
		text  string
		count int
	}{
		{GuideAnalyticsReviewURI, AnalyticsReviewGuide(memory.Options{WriterID: "dev1"}), analyticsGuideSQLBlockCount},
		{"DB.md", databaseDoc(t), databaseDocSQLBlockCount},
	} {
		reads = append(reads, publishedBlockWith(t, src.label, src.text, src.count, "substr(text, 1,"))
	}
	piece := regexp.MustCompile(`substr\(text, 1, (\d+)\) AS text`)
	sizes := piece.FindStringSubmatch(reads[0])
	if sizes == nil {
		t.Fatalf("the published record read holds no first piece:\n%s", reads[0])
	}
	size, err := strconv.Atoi(sizes[1])
	if err != nil {
		t.Fatal(err)
	}

	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	settled := time.Now().UnixMilli() - 3600_000
	ascii := strings.Repeat("wide text ", 300000/len("wide text "))
	texts := []any{ascii, nil, strings.Repeat("認証", 100000), strings.Repeat("&", 240000), strings.Repeat("a", 4194304), strings.Repeat("a", 4194305)}
	raws := []any{strings.Repeat("x", 1<<20), strings.Repeat("x", 5<<20), "{}", "{}", "{}", "{}"}
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s-wide','claude-code','dev1','s-wide','/repo',%d,%d)`, settled, len(texts)),
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-wide','dev1','claude-code','/repo/wide.jsonl')`,
	}
	for i := range texts {
		seed = append(seed, fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,text,raw_json) VALUES
		 (%d,'claude-code:dev1:s-wide','src-wide',%d,%d,'assistant','assistant','Read',?,?)`, i+1, 10*(i+1), settled))
	}
	for i, q := range seed {
		var values []any
		if i >= 2 {
			values = []any{texts[i-2], raws[i-2]}
		}
		if _, err := hub.Writer().Exec(q, values...); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	readers, err := hub.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	e := memory.New(readers, hub, memory.Options{WriterID: "dev1"})

	firstPieces := []any{ascii[:size], nil, strings.Repeat("認証", size/2), strings.Repeat("&", size), strings.Repeat("a", size)}
	for _, read := range reads {
		for i, want := range firstPieces {
			res, err := e.Query(context.Background(), strings.Replace(read, "id = 42", fmt.Sprintf("id = %d", i+1), 1))
			if err != nil || res.Truncated || res.RowCount != 1 || len(res.Rows[0]) != len(firstPieces) || res.Rows[0][4] != want {
				t.Fatalf("record read over record %d = %d rows, truncated %t, %v; want one row with the first %d characters of its text, for every record with a text of at most 4194304 bytes:\n%s", i+1, res.RowCount, res.Truncated, err, size, read)
			}
		}
		res, err := e.Query(context.Background(), strings.Replace(read, "id = 42", "id = 6", 1))
		if err == nil || !strings.Contains(err.Error(), "string or blob too big") {
			t.Fatalf("record read over record 6 = %d rows, %v; want the failure that the guides name for a value above 4194304 bytes", res.RowCount, err)
		}
	}

	pieces := map[int]string{size + 1: ascii[size : 2*size], 7*size + 1: ascii[7*size:]}
	for start, want := range pieces {
		res, err := e.Query(context.Background(), fmt.Sprintf(`SELECT substr(text, %d, %d) FROM events WHERE id = 1`, start, size))
		if err != nil || res.Truncated || res.RowCount != 1 || res.Rows[0][0] != want {
			t.Fatalf("piece of the text from character %d = %d rows, %v; want 1 row of %d bytes", start, res.RowCount, err, len(want))
		}
	}
	for i := range texts {
		res, err := e.Query(context.Background(), fmt.Sprintf(`SELECT octet_length(text), octet_length(raw_json) FROM events WHERE id = %d`, i+1))
		var wantText any
		if s, ok := texts[i].(string); ok {
			wantText = int64(len(s))
		}
		if err != nil || res.RowCount != 1 || res.Rows[0][0] != wantText || res.Rows[0][1] != int64(len(raws[i].(string))) {
			t.Fatalf("octet_length of record %d = %v, %v; want the sizes of every record", i+1, res.Rows, err)
		}
	}
	for _, column := range []string{"text", "raw_json"} {
		res, err := e.Query(context.Background(), fmt.Sprintf(`SELECT id, %s FROM events WHERE id = 1`, column))
		if err != nil || res.RowCount != 0 || !res.Truncated || res.TruncationReason != memory.TruncationReasonBytes {
			t.Fatalf("whole %s of record 1 = %d rows (truncated %t, %s), %v; want no row and the byte limit", column, res.RowCount, res.Truncated, res.TruncationReason, err)
		}
	}
}

func publishedBlockWith(t *testing.T, label, text string, count int, marker string) string {
	t.Helper()
	for _, block := range publishedSQLBlocks(t, label, text, count) {
		if strings.Contains(block, marker) {
			return block
		}
	}
	t.Fatalf("%s holds no statement with %q", label, marker)
	return ""
}

func runPublishedRecipe(t *testing.T, e *memory.Engine, recipe string) memory.Result {
	t.Helper()
	result, err := e.Query(context.Background(), recipe)
	if err != nil {
		t.Fatalf("published recipe failed: %v\n%s", err, recipe)
	}
	return result
}

func ftsRecipeBoundedOrRanked(sql string) bool {
	upper := strings.ToUpper(sql)
	if !strings.Contains(upper, "EVENTS_FTS") || !strings.Contains(upper, "MATCH") {
		return true
	}
	if strings.Contains(upper, "SELECT COUNT(") && !strings.Contains(upper, "ORDER BY") {
		return true
	}
	if strings.Contains(upper, "ORDER BY EVENTS_FTS.RANK") || strings.Contains(upper, "ORDER BY RANK") {
		return true
	}
	subIdx := strings.Index(upper, "(SELECT ")
	if subIdx < 0 {
		return false
	}
	depth := 0
	for i := subIdx; i < len(upper); i++ {
		switch upper[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				sub := upper[subIdx : i+1]
				return strings.Contains(sub, "EVENTS_FTS") && strings.Contains(sub, "LIMIT ")
			}
		}
	}
	return false
}

func TestPublishedFTSRecipesBoundSubqueryOrUseRank(t *testing.T) {
	opts := memory.Options{WriterID: "dev1"}
	sources := []struct {
		label string
		text  string
		count int
	}{
		{"sql tool description", ToolDescription(opts), toolDescriptionSQLBlockCount},
		{GuideRecipesURI, RecipesGuide(), toolDescriptionSQLBlockCount},
		{GuideGarbageAuditURI, GarbageAuditGuide(), garbageGuideSQLBlockCount},
		{GuideAnalyticsReviewURI, AnalyticsReviewGuide(opts), analyticsGuideSQLBlockCount},
	}
	checked := 0
	for _, src := range sources {
		for _, block := range publishedSQLBlocks(t, src.label, src.text, src.count) {
			if strings.Contains(strings.ToUpper(block), "EVENTS_FTS") {
				checked++
				if !ftsRecipeBoundedOrRanked(block) {
					t.Fatalf("%s has unbounded FTS recipe without rank sort:\n%s", src.label, block)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one published events_fts recipe")
	}
	if ftsRecipeBoundedOrRanked(`SELECT e.id FROM events e WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'x') ORDER BY e.time_ms DESC LIMIT 40`) {
		t.Fatal("unbounded FTS outside-sort shape must fail check")
	}
}
