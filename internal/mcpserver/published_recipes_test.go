package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

const (
	toolDescriptionSQLBlockCount = 12
	garbageGuideSQLBlockCount    = 8
	analyticsGuideSQLBlockCount  = 19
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

const fillSessions = 18

func fillSessionIDs() []string {
	ids := make([]string, 0, fillSessions)
	for i := 1; i <= fillSessions; i++ {
		ids = append(ids, fmt.Sprintf("claude-code:dev1:fill-%d", i))
	}
	return ids
}

func openPublishedRecipesHub(t *testing.T) (*memory.Engine, *store.DB) {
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
	runDone, runBlocked, nextAt := now-20*day, now-13*day, now-55*day/4
	lostAt := now - 27*day/2
	planAt, ralphAt, briefAt := now-12*day, now-11*day, now-21*day/2
	longBrief := strings.Repeat("Ship the export before the demo on Friday. ", 5)
	oversizedRaw := `{"type":"user","sessionId":"s-old","message":{"role":"user","content":"` + strings.Repeat("é", 5<<19) + `"}}`
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,model,first_prompt,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s1','claude-code','dev1','s1','github.com/owner/name','/repo','claude-sonnet-4-5','settled s1',%d,3),
		 ('claude-code:dev1:s2','claude-code','dev1','s2','github.com/owner/name','/repo',NULL,'settled s2',%d,2),
		 ('claude-code:dev1:s-old','claude-code','dev1','s-old','github.com/owner/name','/repo',NULL,'old session',%d,126),
		 ('claude-code:dev1:s-live','claude-code','dev1','s-live','github.com/owner/name','/repo',NULL,'live session',%d,1),
		 ('claude-code:dev1:s-path','claude-code','dev1','s-path','github.com/owner/path','/path/to/the/repository',NULL,'live session in the path',%d,1),
		 ('codex:dev1:s-codex-live','codex','dev1','s-codex-live','github.com/owner/name','/repo',NULL,'live codex session',%d,2),
		 ('claude-code:laptop:s-lap','claude-code','laptop','s-lap','github.com/owner/demo','/demo','claude-sonnet-4-5','laptop session',%d,0),
		 ('claude-code:laptop:s-lap-live','claude-code','laptop','s-lap-live','github.com/owner/demo','/demo','claude-sonnet-4-5','live laptop session',%d,2),
		 ('claude-code:dev1:s-gone','claude-code','dev1','s-gone',NULL,'/gone','claude-3-opus-20240229','gone session',%d,0),
		 ('claude-code:dev1:s-gone-2','claude-code','dev1','s-gone-2',NULL,'/gone-2',NULL,'second gone session',%d,0)`,
			settled1, settled2, old, live, live, live+1000, now-3*hour, live, old, old+1),
		fmt.Sprintf(`INSERT INTO sources(id,device_id,agent,path,cursor_bytes,updated_at_ms) VALUES
		 ('src-1','dev1','claude-code','/repo/1.jsonl',1000,%d),
		 ('src-2','dev1','claude-code','/repo/2.jsonl',500,%d),
		 ('src-3','dev1','claude-code','/repo/3.jsonl',9000,%d),
		 ('src-live','dev1','claude-code','/repo/live.jsonl',100,%d),
		 ('src-codex-live','dev1','codex','/repo/codex-live.jsonl',100,%d)`,
			fresh, fresh, stale, fresh, fresh),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		 (1,'claude-code:dev1:s1','src-1',100,%d,'message','user','first s1 record','{}'),
		 (2,'claude-code:dev1:s1','src-1',200,%d,'message','assistant','hello authentication world, refresh the token','{}'),
		 (3,'claude-code:dev1:s1','src-1',300,%d,'message','assistant','third s1 record: refresh-the-token','{}'),
		 (4,'claude-code:dev1:s2','src-2',100,%d,'message','user','first s2 record','{}'),
		 (5,'claude-code:dev1:s2','src-2',200,%d,'message','assistant','second s2 record','{}'),
		 (6,'claude-code:dev1:s-live','src-live',100,%d,'message','user','live session record','{}'),
		 (8,'claude-code:dev1:s-path','src-live',200,%d,'message','user','live session in the path record','{}'),
		 (9,'codex:dev1:s-codex-live','src-codex-live',100,%d,'message','user','live codex record','{}'),
		 (10,'codex:dev1:s-codex-live','src-codex-live',200,%d,'message','assistant','live codex reply','{}'),
		 (7,'claude-code:dev1:s-old','src-3',100,%d,'message','user','thirty day old record','{}'),
		 (42,'claude-code:dev1:s-old','src-3',200,%d,'message','assistant','inspect me by id','{}'),
		 (50,'claude-code:dev1:s-old','src-3',600,%d,'message','user',NULL,'%s'),
		 (52,'claude-code:dev1:s-old','src-3',650,1760000030000,'message','assistant','[main abc1234] Keep the export idempotent','{}'),
		 (100,'claude-code:dev1:s-old','src-3',300,%d,'message','assistant','reviewed already','{}'),
		 (101,'claude-code:dev1:s-old','src-3',400,%d,'message','assistant','needs review','{}'),
		 (102,'claude-code:dev1:s-old','src-3',500,%d,'message','assistant','also needs review','{}'),
		 (103,'claude-code:dev1:s-old','src-3',550,%d,'message','assistant','review still pending','{}')`,
			settled1+1000, settled1+2000, settled1+3000, settled2, settled2+1000, live, live, live+500, live+1000,
			old, old+1000, old+5000, oversizedRaw, old+2000, old+3000, old+4000, old+4500),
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
		fmt.Sprintf(`INSERT INTO workspaces(device_id,path,repo,observed_at_ms) VALUES('dev1','/gone',NULL,%d),('dev1','/gone-2',NULL,%d)`, old, old),
		`INSERT INTO session_token_usage VALUES('claude-code:dev1:s1','msg-1',110,20,30,40)`,
		`INSERT INTO event_annotations VALUES(100,'security','review','{"analysis_version":"v1","status":"reviewed","findings":[]}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(101,'security','review','{"status":"reviewed"}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(102,'security','review','{"analysis_version":"v1","status":"reviewed","findings":[]}','dev2',1,1)`,
		`INSERT INTO event_annotations VALUES(103,'security','review','{"analysis_version":"v1","status":"pending","findings":["checks the error path"]}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(7,'tags','garbage','{"reason":"stale model session","evidence":7}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(102,'classification','work-type','{"label":"debugging","analysis_version":"v1","status":"reviewed"}','dev1',1,1)`,
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,started_at_ms,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s-run-done','claude-code','dev1','s-run-done','github.com/owner/loop','/workspace/runtime/worktrees/task-123','Complete task T123: Ship the export.',%d,%d,4),
		 ('codex:dev1:s-run-blocked','codex','dev1','s-run-blocked','github.com/owner/loop','/workspace/runtime/worktrees/task-123','Complete task T123: Ship the export.',%d,%d,3),
		 ('codex:dev1:s-run-lost','codex','dev1','s-run-lost','github.com/owner/loop','/workspace/runtime/worktrees/task-123','Complete task T123: Ship the export.',%d,%d,3),
		 ('claude-code:dev1:s-run-next','claude-code','dev1','s-run-next','github.com/owner/loop','/workspace/runtime/worktrees/task-1234','Complete task T1234: Paint the button.',%d,%d,3),
		 ('claude-code:dev1:s-run-open','claude-code','dev1','s-run-open','github.com/owner/loop','/loop/t124','Complete task paint the button',%d,%d,2),
		 ('claude-code:dev1:s-plan','claude-code','dev1','s-plan','github.com/owner/loop','/loop','Plan execution for Looper task T9: add the export.',%d,%d,2),
		 ('claude-code:dev1:s-ralph','claude-code','dev1','s-ralph','github.com/owner/loop','/loop','You are running in a deterministic RALF loop on the export.',%d,%d,2),
		 ('claude-code:dev1:s-brief','claude-code','dev1','s-brief','github.com/owner/loop','/loop','%s',%d,%d,2)`,
			runDone, runDone+3000, runBlocked, runBlocked+2000, lostAt, lostAt+2000, nextAt, nextAt+2000, now-1000, now, planAt, planAt+1000, ralphAt, ralphAt+1000, longBrief, briefAt, briefAt+1000),
		fmt.Sprintf(`INSERT INTO sources(id,device_id,agent,path,cursor_bytes,updated_at_ms) VALUES
		 ('src-run','dev1','claude-code','/loop/run.jsonl',800,%d),
		 ('src-codex','dev1','codex','/loop/blocked.jsonl',700,%d),
		 ('src-run-live','dev1','claude-code','/loop/open.jsonl',200,%d)`, fresh, fresh, fresh),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,tool_name,text,metadata,raw_json) VALUES
		 (400,'claude-code:dev1:s-run-done','src-run',100,%d,'user','user',NULL,'Complete task T123: Ship the export.','{"blocks":[{"type":"text"}]}','{}'),
		 (401,'claude-code:dev1:s-run-done','src-run',200,%d,'assistant','assistant','Bash','Bash {"command":"make test"}','{}','{}'),
		 (402,'claude-code:dev1:s-run-done','src-run',300,%d,'user','user',NULL,'make: ok','{"blocks":[{"type":"tool_result"}]}','{}'),
		 (403,'claude-code:dev1:s-run-done','src-run',400,%d,'assistant','assistant','StructuredOutput','Shipping. StructuredOutput {"status":"done"} Done.','{"blocks":[{"type":"text","text":"Shipping."},{"type":"tool_use","name":"StructuredOutput","input":{"task_id":"T123","status":"done","summary":"Exported."}},{"type":"text","text":"Done."}]}','{}'),
		 (404,'codex:dev1:s-run-blocked','src-codex',100,%d,'user','user',NULL,'Complete task T123: Ship the export.','{}','{}'),
		 (405,'codex:dev1:s-run-blocked','src-codex',200,%d,'assistant','assistant','exec','exec {"cmd":"make"}','{}','{}'),
		 (406,'codex:dev1:s-run-blocked','src-codex',300,%d,'assistant','assistant',NULL,'Result:' || char(10,96,96,96) || 'JSON' || char(10) || '{"task_id":"T123","status":"blocked","blockers":["The device is offline."],"unblock_when":"Attach the device."}' || char(10,96,96,96),'{}','{}'),
		 (407,'claude-code:dev1:s-run-open','src-run-live',100,%d,'user','user',NULL,'Complete task paint the button','{"blocks":[{"type":"text"}]}','{}'),
		 (415,'codex:dev1:s-run-lost','src-codex',400,%d,'user','user',NULL,'Complete task T123: Ship the export.','{}','{}'),
		 (416,'codex:dev1:s-run-lost','src-codex',500,%d,'assistant','assistant','exec','exec {"cmd":"make export"}','{}','{}'),
		 (417,'codex:dev1:s-run-lost','src-codex',600,%d,'assistant','assistant',NULL,'The export fails on the device.','{}','{}'),
		 (418,'claude-code:dev1:s-run-next','src-run',1100,%d,'user','user',NULL,'Complete task T1234: Paint the button.','{"blocks":[{"type":"text"}]}','{}'),
		 (419,'claude-code:dev1:s-run-next','src-run',1200,%d,'assistant','assistant','Bash','Bash {"command":"make ui"}','{}','{}'),
		 (420,'claude-code:dev1:s-run-next','src-run',1300,%d,'assistant','assistant','StructuredOutput','StructuredOutput {"status":"done"}','{"blocks":[{"type":"tool_use","name":"StructuredOutput","input":{"task_id":"T1234","status":"done"}}]}','{}'),
		 (408,'claude-code:dev1:s-run-open','src-run-live',200,%d,'assistant','assistant','Bash','Bash {"command":"npm run dev"}','{}','{}'),
		 (409,'claude-code:dev1:s-plan','src-run',500,%d,'user','user',NULL,'Plan execution for Looper task T9: add the export.','{"blocks":[{"type":"text"}]}','{}'),
		 (410,'claude-code:dev1:s-plan','src-run',600,%d,'assistant','assistant',NULL,'the plan has three steps','{}','{}'),
		 (411,'claude-code:dev1:s-ralph','src-run',700,%d,'user','user',NULL,'You are running in a deterministic RALF loop on the export.','{"blocks":[{"type":"text"}]}','{}'),
		 (412,'claude-code:dev1:s-ralph','src-run',800,%d,'assistant','assistant',NULL,'iteration 1','{}','{}'),
		 (413,'claude-code:dev1:s-brief','src-run',900,%d,'user','user',NULL,'%s','{"blocks":[{"type":"text"}]}','{}'),
		 (414,'claude-code:dev1:s-brief','src-run',1000,%d,'assistant','assistant',NULL,'the export is ready','{}','{}')`,
			runDone, runDone+1000, runDone+2000, runDone+3000, runBlocked, runBlocked+1000, runBlocked+2000, now-1000, now,
			lostAt, lostAt+1000, lostAt+2000, nextAt, nextAt+1000, nextAt+2000,
			planAt, planAt+1000, ralphAt, ralphAt+1000, briefAt, longBrief, briefAt+1000),
		`INSERT INTO event_annotations
		 WITH RECURSIVE n(i) AS (SELECT 400 UNION ALL SELECT i+1 FROM n WHERE i < 420)
		 SELECT i,'security','review','{"analysis_version":"v1","status":"reviewed","findings":[]}','dev1',1,1 FROM n`,
		fmt.Sprintf(`INSERT INTO event_annotations VALUES
		 (5,'session','close-out','{"status":"partial","summary":"The digest has a design.","decisions":["One table for the turns."],"lessons":[],"open_work":["Add the migration."]}','dev2',%[1]d,%[1]d),
		 (2,'session','close-out','{"status":"done","summary":"The digest ships.","decisions":["One table for the turns."],"lessons":["The full-text index needs its build tag."],"open_work":[]}','dev1',%[2]d,%[2]d),
		 (414,'session','close-out','{"status":"blocked","summary":"The demo is not ready. %[6]s"}','dev1',%[3]d,%[3]d),
		 (3,'session','other','{"status":"x"}','dev1',%[4]d,%[4]d),
		 (4,'tags','close-out','{"reason":"x"}','dev1',%[5]d,%[5]d)`,
			now-2*hour, now-hour, now-50*60_000, now-30*60_000, now-20*60_000, strings.Repeat("x", 4100)),
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,model,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:ohya-synthetic:src-1','claude-code','dev1','ohya-synthetic:src-1',NULL,%d,1),
		 ('claude-code:laptop:ohya-synthetic:src-lap','claude-code','laptop','ohya-synthetic:src-lap','claude-sonnet-4-5',%d,1)`, now-30*60_000, now-3*hour),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,raw_json) VALUES
		 (70,'claude-code:dev1:ohya-synthetic:src-1','src-1',400,%d,'unknown','{}')`, now-30*60_000),
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,last_event_at_ms,event_count)
		 WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
		 SELECT 'claude-code:dev1:fill-'||i,'claude-code','dev1','fill-'||i,'github.com/owner/fill','/fill/'||i,'fill session',%d-i*60000,0 FROM n`, fillSessions, now-6*day),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,raw_json)
		 WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i < 119)
		 SELECT 200+i,'claude-code:dev1:s-old','src-3',700+i,%d+i,'assistant','assistant','{}' FROM n`, old+10000),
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
	return memory.New(readers, hub, memory.Options{WriterID: "dev1"}), hub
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
	e, hub := openPublishedRecipesHub(t)
	opts := memory.Options{WriterID: "dev1"}
	r := publishedRecipes{}
	for _, src := range []struct {
		label string
		text  string
		count int
	}{
		{"sql tool description", ToolDescription(opts), toolDescriptionSQLBlockCount},
		{GuideGarbageAuditURI, GarbageAuditGuide(), garbageGuideSQLBlockCount},
		{GuideAnalyticsReviewURI, AnalyticsReviewGuide("'" + opts.WriterID + "'"), analyticsGuideSQLBlockCount},
	} {
		part := runPublishedBlocks(t, e, src.label, src.text, src.count, nil)
		r.blocks, r.ran = append(r.blocks, part.blocks...), append(r.ran, part.ran...)
	}
	assertRecipesThatDBMDRepeats(t, e, r)

	if rows := r.find(t, "GROUP BY s.id").RowCount; rows != 10 {
		t.Fatalf("token totals recipe = %d rows, want the 10 rows of its LIMIT over the %d sessions", rows, 21+fillSessions)
	}

	recent := r.find(t, "event_count FROM sessions_settled ORDER BY last_event_at_ms DESC LIMIT 5")
	recentIDs := firstColumnStrings(t, recent)
	if want := append([]string{"claude-code:dev1:s1", "claude-code:dev1:s2", "claude-code:laptop:s-lap"}, fillSessionIDs()[:2]...); !slices.Equal(recentIDs, want) {
		t.Fatalf("recent-sessions recipe = %v, want the five newest settled sessions: s1, s2, s-lap, and the two newest fill sessions, without the newer synthetic companion and the live session", recentIDs)
	}

	inspect := r.find(t, "AS utc_time, text FROM events WHERE id = 42")
	if ids := firstColumnIDs(t, inspect); !slices.Equal(ids, []int64{42}) {
		t.Fatalf("inspect-by-id recipe = %v, want only event 42", ids)
	}
	if text := cell(t, inspect, 0, "text"); text != "inspect me by id" {
		t.Fatalf("inspect-by-id recipe text = %v, want the text of the record: the recipe reads text, not raw_json", text)
	}

	review := firstColumnIDs(t, r.find(t, "json_extract(a.value"))
	if want := append([]int64{102, 103}, eventIDsFrom(200, 298)...); !slices.Equal(review, want) {
		t.Fatalf("security-review recipe = %d ids %v, want a page of 100 ids that starts with 102 and 103: events 100 and 101 carry a review of dev1, the review of 102 is the review of another writer, and the review of 103 is pending", len(review), review[:min(5, len(review))])
	}

	recordRead := r.find(t, "substr(text, 1, 40000) AS text FROM events WHERE id = 42")
	if ids := firstColumnIDs(t, recordRead); !slices.Equal(ids, []int64{42}) || cell(t, recordRead, 0, "text") != "inspect me by id" {
		t.Fatalf("record read of the security review = %v, want event 42 with its text", recordRead.Rows)
	}

	assertStartOfWorkRecipes(t, e, r)
	assertCloseOutRecipes(t, e, r)
	assertHandoffGuideGivesGitReadableTimes(t, e, AnalyticsReviewGuide("'"+opts.WriterID+"'"), r)
	assertFullTextRecipesSkipALiveRecord(t, e, hub, r)
}

func TestPublishedRecipesKeepASessionThatDiffersFromTheSyntheticPrefixInCaseOnly(t *testing.T) {
	e, hub := openPublishedRecipesHub(t)
	const casedID = "claude-code:dev1:OHYA-Synthetic:cased"
	const companionID = "claude-code:dev1:ohya-synthetic:src-1"
	if _, err := hub.Writer().Exec(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,event_count) VALUES (?, 'claude-code', 'dev1', 'OHYA-Synthetic:cased', '/repo', 0)`, casedID); err != nil {
		t.Fatal(err)
	}

	empty := firstColumnStrings(t, runPublishedRecipe(t, e,
		publishedBlockWith(t, GuideGarbageAuditURI, GarbageAuditGuide(), garbageGuideSQLBlockCount, "AND s.event_count <= 1")))
	if !slices.Contains(empty, casedID) || slices.Contains(empty, companionID) {
		t.Errorf("the empty-sessions recipe = %v; want %s among the sessions and %s left out: a native ID that differs from the companion prefix in case belongs to a real session", empty, casedID, companionID)
	}

	current := publishedBlockWith(t, GuideAnalyticsReviewURI, AnalyticsReviewGuide("'dev1'"), analyticsGuideSQLBlockCount, "AS event_id")
	for target, want := range map[string]int{"'" + casedID + "'": 1, "'" + companionID + "'": 0} {
		if rows := runPublishedRecipe(t, e, strings.Replace(current, "'claude-code:dev1:s-path'", target, 1)).RowCount; rows != want {
			t.Errorf("the current-session recipe for %s = %d rows, want %d", target, rows, want)
		}
	}
}

func assertHandoffGuideGivesGitReadableTimes(t *testing.T, e *memory.Engine, guide string, r publishedRecipes) {
	t.Helper()
	handoff := r.find(t, "AS last_user_prompt")
	for column, stored := range map[string]string{"started_utc": "started_at_ms", "last_utc": "last_event_at_ms"} {
		want := utcDatetime(storedMilliseconds(t, e, "SELECT "+stored+" FROM sessions WHERE id = 'claude-code:dev1:s-digest'", stored))
		if got := cell(t, handoff, 0, column); got != want {
			t.Fatalf("handoff %s = %v, want %v, the UTC date-time of the stored %s: git reads a bare number of more than eight digits as seconds", column, got, want, stored)
		}
	}
	paragraphs := strings.Split(guide, "\n\n")
	at := slices.IndexFunc(paragraphs, func(p string) bool { return strings.Contains(p, "AS last_user_prompt") })
	if at < 0 || at+1 >= len(paragraphs) {
		t.Fatal("the guide holds no sentence after the session handoff recipe")
	}
	drift := paragraphs[at+1]
	for _, want := range []string{"<started_utc>", "<last_utc", "UTC", "one second", "cwd", "as data"} {
		if !strings.Contains(drift, want) {
			t.Fatalf("the drift sentence of the session handoff lacks %q:\n%s", want, drift)
		}
	}
	for _, stale := range []string{"_ms", "<started_at>", "last_event_at"} {
		if strings.Contains(drift, stale) {
			t.Fatalf("the drift sentence of the session handoff still names %q:\n%s", stale, drift)
		}
	}
}

func storedMilliseconds(t *testing.T, e *memory.Engine, query, column string) int64 {
	t.Helper()
	value, ok := cell(t, runPublishedRecipe(t, e, query), 0, column).(int64)
	if !ok {
		t.Fatalf("%s of %q is not an epoch in milliseconds", column, query)
	}
	return value
}

func utcDatetime(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05")
}

func TestDatabaseDocRecipesRunVerbatim(t *testing.T) {
	e, hub := openPublishedRecipesHub(t)
	bind := func(block string) string {
		return strings.NewReplacer(":after_id", "0", ":writer_id", "'dev1'").Replace(block)
	}
	r := runPublishedBlocks(t, e, "DB.md", databaseDoc(t), databaseDocSQLBlockCount, bind)
	assertRecipesThatDBMDRepeats(t, e, r)

	if rows := r.find(t, "GROUP BY s.id").RowCount; rows != 21+fillSessions {
		t.Fatalf("token totals example of DB.md = %d rows, want one row per session", rows)
	}

	var models []string
	for _, row := range r.find(t, "SELECT DISTINCT model FROM sessions;").Rows {
		model, _ := row[0].(string)
		models = append(models, model)
	}
	slices.Sort(models)
	if !slices.Equal(models, []string{"", "claude-3-opus-20240229", "claude-sonnet-4-5"}) {
		t.Fatalf("model listing of DB.md = %v, want the NULL model and the two stored models", models)
	}
	devices := firstColumnStrings(t, r.find(t, "SELECT DISTINCT device_id FROM sessions;"))
	slices.Sort(devices)
	if !slices.Equal(devices, []string{"dev1", "laptop"}) {
		t.Fatalf("device listing of DB.md = %v, want dev1 and laptop", devices)
	}

	pageBlock := r.block(t, "e.id > :after_id")
	page := firstColumnIDs(t, r.find(t, "e.id > :after_id"))
	want := append([]int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 42, 50, 51, 52, 60, 61, 62, 63, 64, 65, 66, 70, 101, 102, 103}, eventIDsFrom(200, 275)...)
	if !slices.Equal(page, want) {
		t.Fatalf("security-review page of DB.md = %d ids %v, want 100 ids that start at 1: event 100 is absent because dev1 reviewed it with analysis version v1; event 101 stays because its review names no analysis version, event 102 because its review is the review of another writer, and event 103 because its review is pending", len(page), page[:min(5, len(page))])
	}
	for afterID, want := range map[string][]int64{"274": eventIDsFrom(275, 320), "319": nil} {
		next := runPublishedRecipe(t, e, bind(strings.Replace(pageBlock, ":after_id", afterID, 1)))
		if ids := firstColumnIDs(t, next); !slices.Equal(ids, want) {
			t.Fatalf("security-review page of DB.md after id %s = %v, want %v: 100 ids per page", afterID, ids, want)
		}
	}

	recordRead := r.find(t, "substr(text, 1, 40000) AS text FROM events WHERE id = 42")
	if ids := firstColumnIDs(t, recordRead); !slices.Equal(ids, []int64{42}) || cell(t, recordRead, 0, "text") != "inspect me by id" {
		t.Fatalf("record read of DB.md = %v, want event 42 with its text", recordRead.Rows)
	}
	widest := strings.Replace(r.block(t, "substr(text, 1, 40000) AS text FROM events WHERE id = 42"), "id = 42", "id = 50", 1)
	if res := runPublishedRecipe(t, e, widest); res.RowCount != 1 || cell(t, res, 0, "id") != int64(50) || cell(t, res, 0, "text") != nil {
		t.Fatalf("record read of DB.md over the widest record = %v, want one row of event 50 with no text: its raw_json holds more than 4 MiB", res.Rows)
	}
	if _, err := e.Query(context.Background(), `SELECT id, raw_json FROM events WHERE id = 50`); err == nil || !strings.Contains(err.Error(), "string or blob too big") {
		t.Fatalf("raw_json of the widest record = %v; want the failure that DB.md names", err)
	}

	assertFullTextRecipesSkipALiveRecord(t, e, hub, r)
	newest := firstColumnIDs(t, runPublishedRecipe(t, e, r.block(t, "ORDER BY rowid DESC LIMIT 200")))
	if !slices.Equal(newest, []int64{2}) {
		t.Fatalf("newest full-text recipe of DB.md with a matching record in a live session = %v, want only event 2", newest)
	}
}

func assertRecipesThatDBMDRepeats(t *testing.T, e *memory.Engine, r publishedRecipes) {
	t.Helper()
	ids := func(marker string) []int64 { return firstColumnIDs(t, r.find(t, marker)) }
	sessions := func(marker string) []string { return firstColumnStrings(t, r.find(t, marker)) }

	digest := r.find(t, "SUM(kind = 'user') OVER")
	if digest.RowCount != 2 || cell(t, digest, 0, "user_event_id") != int64(60) || cell(t, digest, 0, "reply_event_id") != int64(63) ||
		cell(t, digest, 1, "user_event_id") != int64(64) || cell(t, digest, 1, "reply_event_id") != int64(65) {
		t.Fatalf("digest = %v, want user 60 with reply 63 and user 64 with reply 65", digest.Rows)
	}
	if cell(t, digest, 0, "user_text") != "add the digest" || cell(t, digest, 0, "final_reply") != "digest added" {
		t.Fatalf("digest texts = %v, want the user prompt and the text reply of the exchange", digest.Rows[0])
	}

	if got := ids("events_cjk_fts MATCH"); !slices.Equal(got, []int64{66}) {
		t.Fatalf("CJK recipe = %v, want event 66", got)
	}

	handoff := r.find(t, "AS last_user_prompt")
	if row := handoff.RowCount; row != 1 {
		t.Fatalf("handoff rows = %d, want 1", row)
	}
	if branch := cell(t, handoff, 0, "branch"); branch != "feature/digest" {
		t.Fatalf("handoff branch = %v, want feature/digest", branch)
	}
	for column, want := range map[string]any{
		"first_prompt": "add the digest", "last_user_prompt": "now ship it", "final_reply": "shipped",
		"first_event_id": int64(60), "last_event_id": int64(66),
	} {
		if got := cell(t, handoff, 0, column); got != want {
			t.Fatalf("handoff %s = %v, want %v", column, got, want)
		}
	}

	dateBounded := ids("AND ev.time_ms >=")
	slices.Sort(dateBounded)
	if !slices.Equal(dateBounded, []int64{1, 2, 3, 4, 5, 70}) {
		t.Fatalf("date-bounded recipe = %v, want the five events inside the window, the synthetic companion's record among them because event recipes read sessions, and none of the 30-day-old ones", dateBounded)
	}
	if got := ids("ORDER BY ev.time_ms DESC LIMIT 5) ORDER BY e.time_ms DESC;"); !slices.Equal(got, []int64{3, 2, 1, 5, 4}) {
		t.Fatalf("project events recipe = %v, want the five newest events of the repository's sessions, newest first, and not a record of the live session or of the 30-day-old session", got)
	}

	project := r.find(t, "WHERE repo = 'github.com/owner/name' ORDER BY last_event_at_ms DESC LIMIT 10")
	var projectPrompts []string
	for i := range project.RowCount {
		prompt, ok := cell(t, project, i, "first_prompt").(string)
		if !ok {
			t.Fatalf("project-sessions first_prompt of row %d = %v, want text", i, cell(t, project, i, "first_prompt"))
		}
		projectPrompts = append(projectPrompts, prompt)
	}
	if !slices.Equal(projectPrompts, []string{"settled s1", "settled s2", "add the digest", "old session"}) {
		t.Fatalf("project-sessions recipe = %v, want the four settled sessions of github.com/owner/name, newest first, and not the live one", project.Rows)
	}

	resume1 := sessions("FROM sessions_settled s WHERE s.repo = 'github.com/owner/name'")
	if !slices.Equal(resume1, []string{"claude-code:dev1:s1"}) {
		t.Fatalf("resume step 1 = %v, want the settled session claude-code:dev1:s1 over the newer live and synthetic ones", resume1)
	}
	if got := ids("ORDER BY ev.time_ms DESC, ev.id DESC LIMIT 50"); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("resume step 2 = %v, want s1's three records oldest-first", got)
	}
	context := r.block(t, "e.id BETWEEN 2-5 AND 2+5")
	if got := ids("e.id BETWEEN 2-5 AND 2+5"); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("context-around-hit recipe = %v, want s1's surrounding records 1..3", got)
	}
	aroundAReplayCopy := strings.NewReplacer("'claude-code:dev1:s1'", "'claude-code:dev1:s2'", "2-5 AND 2+5", "51-5 AND 51+5").Replace(context)
	if ids := firstColumnIDs(t, runPublishedRecipe(t, e, aroundAReplayCopy)); len(ids) != 0 {
		t.Fatalf("context-around-hit recipe around the replay copy of s2 = %v, want no record: the recipe hides replay copies", ids)
	}

	pagingOfALiveSession := strings.Replace(r.block(t, "ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2')"), "'claude-code:dev1:s2'", "'claude-code:dev1:s-live'", 1)
	if got := firstColumnIDs(t, runPublishedRecipe(t, e, pagingOfALiveSession)); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("session paging recipe over a live session = %v, want only the three records of s1: the page reads settled sessions only", got)
	}

	fts := r.find(t, "ORDER BY events_fts.rank LIMIT 10;")
	if got := firstColumnIDs(t, fts); !slices.Equal(got, []int64{2}) {
		t.Fatalf("full-text recipe = %v, want only the event seeded with both terms", got)
	}
	if sid := cell(t, fts, 0, "session_id"); sid != "claude-code:dev1:s1" {
		t.Fatalf("full-text session_id = %v, want claude-code:dev1:s1", sid)
	}
	if agent := cell(t, fts, 0, "agent"); agent != "claude-code" {
		t.Fatalf("full-text agent = %v, want claude-code", agent)
	}
	if want := utcDatetime(storedMilliseconds(t, e, "SELECT time_ms FROM events WHERE id = 2", "time_ms")); cell(t, fts, 0, "utc_time") != want {
		t.Fatalf("full-text utc_time = %v, want %v, the UTC date-time of event 2", cell(t, fts, 0, "utc_time"), want)
	}
	if excerpt, ok := cell(t, fts, 0, "excerpt").(string); !ok || !strings.Contains(excerpt, "[authentication]") {
		t.Fatalf("full-text snippet = %v, want highlighted match", excerpt)
	}
	if got := ids("AND e.text LIKE '%refresh the token%'"); !slices.Equal(got, []int64{2}) {
		t.Fatalf("bounded exact text recipe = %v, want only event 2", got)
	}
	if got := ids("ev.session_id IN ('claude-code:dev1:s1', 'claude-code:dev1:s2')"); !slices.Equal(got, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("session paging recipe = %v, want non-duplicate events 1..5 in id order", got)
	}

	ftsPerSession := r.find(t, "GROUP BY session_id ORDER BY best_rank")
	if got := firstColumnIDs(t, ftsPerSession); !slices.Equal(got, []int64{2}) {
		t.Fatalf("one-hit-per-session FTS recipe = %v, want event 2", got)
	}
	if excerpt, ok := cell(t, ftsPerSession, 0, "excerpt").(string); !ok || !strings.Contains(excerpt, "[authentication]") {
		t.Fatalf("one-hit-per-session FTS snippet = %v, want highlighted match", excerpt)
	}
	ftsCount := r.find(t, "count(DISTINCT e.session_id)")
	if len(ftsCount.Rows) != 1 || ftsCount.Rows[0][0] != int64(1) || ftsCount.Rows[0][1] != int64(1) {
		t.Fatalf("count recipe = %v, want 1 session and 1 event", ftsCount.Rows)
	}

	agentWindowIDs := sessions("WHERE s.agent = 'claude-code'")
	if want := append([]string{"claude-code:dev1:s1", "claude-code:dev1:s2", "claude-code:laptop:s-lap"}, fillSessionIDs()[:fillSessions-1]...); !slices.Equal(agentWindowIDs, want) {
		t.Fatalf("agent-window recipe = %d sessions %v, want the 20 rows of its LIMIT: the three named settled claude-code sessions and then the newest fill sessions, without the live one, the synthetic companion, and the one fill session beyond the limit", len(agentWindowIDs), agentWindowIDs[:min(4, len(agentWindowIDs))])
	}
	modelSessions := sessions("s.model = 'claude-sonnet-4-5'")
	slices.Sort(modelSessions)
	if !slices.Equal(modelSessions, []string{"claude-code:dev1:s1", "claude-code:laptop:s-lap"}) {
		t.Fatalf("model recipe = %v, want the two settled claude-sonnet-4-5 sessions and neither the live one nor the synthetic companion of that model", modelSessions)
	}
	device := sessions("s.device_id = 'laptop'")
	if !slices.Equal(device, []string{"claude-code:laptop:s-lap"}) {
		t.Fatalf("device recipe = %v, want only the settled laptop session and neither the live one nor the synthetic companion on that device", device)
	}

	totals := r.find(t, "GROUP BY s.id")
	withUsage := false
	for i := range totals.RowCount {
		id, input, output := cell(t, totals, i, "id"), cell(t, totals, i, "input_tokens"), cell(t, totals, i, "output_tokens")
		if id == "claude-code:dev1:s1" {
			withUsage = true
			if input != int64(110) || output != int64(40) {
				t.Fatalf("token totals of claude-code:dev1:s1 = %v, %v, want 110 input and 40 output", input, output)
			}
			continue
		}
		if input != nil || output != nil {
			t.Fatalf("token totals of %v = %v, %v, want NULL: only s1 holds token rows", id, input, output)
		}
	}
	if !withUsage {
		t.Fatal("token totals recipe holds no row of claude-code:dev1:s1, the session with the most input tokens")
	}

	staleSources := r.find(t, "src.updated_at_ms <")
	if len(staleSources.Rows) != 1 || staleSources.Rows[0][0] != "src-3" {
		t.Fatalf("stale-sources recipe = %v, want only the 40-day-idle src-3", staleSources.Rows)
	}
	biggestSources := r.find(t, "ORDER BY src.cursor_bytes DESC")
	if len(biggestSources.Rows) < 1 || biggestSources.Rows[0][0] != "src-3" || biggestSources.Rows[0][4] != int64(9000) {
		t.Fatalf("largest-sources recipe = %v, want src-3 with cursor 9000 first", biggestSources.Rows)
	}
	oversizedResult := r.find(t, "octet_length(e.raw_json) > 65536")
	oversized := firstColumnIDs(t, oversizedResult)
	if !slices.Equal(oversized, []int64{50}) {
		t.Fatalf("oversized recipe = %v, want only the seeded event 50 above the reader limit", oversized)
	}
	if got := oversizedResult.Rows[0][5]; got != int64(5<<20)+int64(len(`{"type":"user","sessionId":"s-old","message":{"role":"user","content":""}}`)) {
		t.Fatalf("oversized recipe bytes = %v, want the byte count of the UTF-8 record", got)
	}

	noRepo := firstColumnStrings(t, r.find(t, "w.repo IS NULL"))
	slices.Sort(noRepo)
	if !slices.Equal(noRepo, []string{"claude-code:dev1:s-gone", "claude-code:dev1:s-gone-2"}) {
		t.Fatalf("no-repository recipe = %v, want the two seeded sessions of a directory without a repository", noRepo)
	}
	emptyIDs := sessions("AND s.event_count <= 1")
	slices.Sort(emptyIDs)
	if want := append([]string{"claude-code:dev1:s-gone", "claude-code:dev1:s-gone-2", "claude-code:dev1:s-live", "claude-code:dev1:s-path", "claude-code:laptop:s-lap"}, fillSessionIDs()...); !slices.Equal(emptyIDs, slices.Sorted(slices.Values(want))) {
		t.Fatalf("empty-sessions recipe = %d sessions %v, want the sessions that hold at most one event: the five named ones and the fill sessions", len(emptyIDs), emptyIDs[:min(5, len(emptyIDs))])
	}
	replays := r.find(t, "AS replay_copies")
	if len(replays.Rows) != 1 || replays.Rows[0][0] != int64(1) {
		t.Fatalf("replay-copies recipe = %v, want exactly the one seeded replay copy of s2", replays.Rows)
	}
	models := r.find(t, "GROUP BY s.model")
	if len(models.Rows) != 2 || models.Rows[0][0] != "claude-3-opus-20240229" || models.Rows[1][0] != "claude-sonnet-4-5" {
		t.Fatalf("model-distribution recipe = %v, want the stale model (oldest activity) first and the current model second", models.Rows)
	}
	marked := r.find(t, "a.key = 'garbage'")
	if len(marked.Rows) != 1 || marked.Rows[0][0] != "claude-code:dev1:s-old" || marked.Rows[0][3] != "dev1" {
		t.Fatalf("marked-sessions recipe = %v, want s-old marked by dev1", marked.Rows)
	}
}

func rowsOf(t *testing.T, res memory.Result, columns ...string) []string {
	t.Helper()
	var rows []string
	for i := range res.RowCount {
		cells := make([]any, len(columns))
		for j, column := range columns {
			cells[j] = cell(t, res, i, column)
		}
		row, err := json.Marshal(cells)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, string(row))
	}
	return rows
}

func assertStartOfWorkRecipes(t *testing.T, e *memory.Engine, r publishedRecipes) {
	t.Helper()

	handoff := r.find(t, "AS days_idle")
	if got := rowsOf(t, handoff, "id", "agent", "device_id", "branch", "first_prompt", "days_idle"); !slices.Equal(got, []string{`["claude-code:dev1:s1","claude-code","dev1",null,"settled s1",0]`}) {
		t.Fatalf("handoff check = %s, want the newest session that a person started on github.com/owner/name, with an idle time of 0 days", got[0])
	}
	orchestrated := strings.Replace(r.block(t, "AS days_idle"), "'github.com/owner/name'", "'github.com/owner/loop'", 1)
	if got := rowsOf(t, runPublishedRecipe(t, e, orchestrated), "id"); len(got) != 0 {
		t.Fatalf("handoff check over a repository with only machine-written first prompts = %v, want no row", got)
	}
	for condition, want := range map[string]string{
		"AND length(first_prompt) BETWEEN 1 AND 200":                                "claude-code:dev1:s-brief",
		"AND first_prompt NOT LIKE 'Complete task %'":                               "codex:dev1:s-run-blocked",
		"AND first_prompt NOT LIKE 'You are running in a deterministic RALF loop%'": "claude-code:dev1:s-ralph",
		"AND first_prompt NOT LIKE 'Plan execution for Looper%'":                    "claude-code:dev1:s-plan",
	} {
		without := strings.Replace(orchestrated, condition, "", 1)
		if got := rowsOf(t, runPublishedRecipe(t, e, without), "id"); !slices.Equal(got, []string{`["` + want + `"]`}) {
			t.Fatalf("handoff check without %q = %v, want only the newest session that this condition excludes, %s", condition, got, want)
		}
	}

	for _, marker := range []string{"AS outcome", "AS unblock_when"} {
		if block := r.block(t, marker); !strings.Contains(flattened(block), flattened(store.TaskRunCloseOutJoin)) {
			t.Fatalf("the recipe of %q does not hold the close-out join of ohya fleet:\n%s", marker, block)
		}
	}
	if got, want := r.block(t, "AS unblock_when"), strings.ReplaceAll(store.TaskRunEarlierSQL, "'<current-device-id>'", "'dev1'"); flattened(got) != flattened(want) {
		t.Fatalf("the earlier-runs recipe differs from the device-scoped template:\n%s", got)
	}
	ledger := r.find(t, "AS outcome")
	if got := rowsOf(t, ledger, "id", "task", "outcome", "blockers"); !slices.Equal(got, []string{
		`["claude-code:dev1:s-run-open",null,"in_progress",null]`,
		`["codex:dev1:s-run-blocked","T123","blocked","[\"The device is offline.\"]"]`,
		`["codex:dev1:s-run-lost","T123","no_close_out",null]`,
		`["claude-code:dev1:s-run-next","T1234","done",null]`,
	}) {
		t.Fatalf("ledger = %v, want newest first the four runs inside the window: the live run in progress without a task id, the blocked Codex run with its blockers, the run that ended with prose, and the done run", got)
	}
	if got := rowsOf(t, ledger, "id"); slices.Contains(got, `["claude-code:dev1:s-run-done"]`) {
		t.Fatalf("ledger holds the done run of 20 days before; the window of the recipe is 14 days, because about 300 rows fit in the default byte limit of the tool")
	}
	if got := rowsOf(t, r.find(t, "AS unblock_when"), "id", "status", "blockers", "unblock_when"); !slices.Equal(got, []string{
		`["codex:dev1:s-run-blocked","blocked","[\"The device is offline.\"]","Attach the device."]`,
		`["codex:dev1:s-run-lost",null,null,null]`,
		`["claude-code:dev1:s-run-done","done",null,null]`,
	}) {
		t.Fatalf("earlier runs of one task = %v, want newest first: the blocked run with its blockers and unblock condition, the run without a close-out, and the done run", got)
	}
	if got := rowsOf(t, r.find(t, "FROM picked;"), "sessions", "events"); !slices.Equal(got, []string{`[4,13]`}) {
		t.Fatalf("size of the picked set = %v, want the four settled Looper runs with their thirteen events, without the live run", got)
	}
	calls := rowsOf(t, r.find(t, "AS calls"), "tool_name", "calls")
	slices.Sort(calls)
	if !slices.Equal(calls, []string{`["Bash",2]`, `["StructuredOutput",2]`, `["exec",2]`}) {
		t.Fatalf("tool calls by name in the picked set = %v, want two calls each of Bash, StructuredOutput, and exec, and no row for a text reply", calls)
	}
	plan := r.find(t, "EXPLAIN QUERY PLAN")
	var details []string
	for i := range plan.RowCount {
		detail, ok := cell(t, plan, i, "detail").(string)
		if !ok {
			t.Fatalf("plan line %d = %v, want text", i, cell(t, plan, i, "detail"))
		}
		details = append(details, detail)
	}
	if len(details) != 3 || details[0] != "SEARCH e USING INDEX events_session_time (session_id=?)" || details[2] != "SEARCH s USING INDEX sessions_repo_recent (repo=?)" {
		t.Fatalf("plan of the example = %v, want a search of the sessions by repository and a search of the events by session id", details)
	}
}

func assertCloseOutRecipes(t *testing.T, e *memory.Engine, r publishedRecipes) {
	t.Helper()
	notes := r.block(t, "AS note")
	sizes := strings.Replace(notes, "substr(a.value, 1, 4000) AS note", "length(substr(a.value, 1, 4000)) AS note", 1)
	over := func(repo string) memory.Result {
		t.Helper()
		return runPublishedRecipe(t, e, strings.Replace(sizes, "'github.com/owner/name'", "'"+repo+"'", 1))
	}
	if got := rowsOf(t, r.find(t, "AS note"), "id", "agent", "device_id", "cwd", "branch", "writer_id", "note"); !slices.Equal(got, []string{
		`["claude-code:dev1:s1","claude-code","dev1","/repo",null,"dev1","{\"status\":\"done\",\"summary\":\"The digest ships.\",\"decisions\":[\"One table for the turns.\"],\"lessons\":[\"The full-text index needs its build tag.\"],\"open_work\":[]}"]`,
	}) {
		t.Fatalf("the last close-out note of a repository = %v, want the newest note of github.com/owner/name: the one by dev1 on s1", got)
	}
	if got := rowsOf(t, runPublishedRecipe(t, e, strings.Replace(notes, "LIMIT 1;", "LIMIT 3;", 1)), "id", "writer_id"); !slices.Equal(got, []string{`["claude-code:dev1:s1","dev1"]`, `["claude-code:dev1:s2","dev2"]`}) {
		t.Fatalf("the close-out notes of a repository with a larger limit = %v, want the notes of s1 and s2, newest first", got)
	}
	if got := rowsOf(t, over("github.com/owner/loop"), "id", "note"); !slices.Equal(got, []string{`["claude-code:dev1:s-brief",4000]`}) {
		t.Fatalf("the last close-out note of github.com/owner/loop = %v, want the note of s-brief, cut at 4000 characters", got)
	}
	if got := rowsOf(t, over("github.com/owner/demo"), "id"); len(got) != 0 {
		t.Fatalf("the last close-out note of a repository without a note = %v, want no row", got)
	}
	for _, c := range []struct{ condition, want string }{
		{"a.namespace = 'session' AND ", `["claude-code:dev1:s2","dev1",14]`},
		{"AND a.key = 'close-out' ", `["claude-code:dev1:s1","dev1",14]`},
		{"AND s.repo = 'github.com/owner/name'", `["claude-code:dev1:s-brief","dev1",4000]`},
	} {
		without := strings.Replace(sizes, c.condition, "", 1)
		if without == sizes {
			t.Fatalf("the note recipe lost the condition %q", c.condition)
		}
		if got := rowsOf(t, runPublishedRecipe(t, e, without), "id", "writer_id", "note"); !slices.Equal(got, []string{c.want}) {
			t.Fatalf("the note recipe without %q = %v, want the newest note among the rows that the other conditions leave: %s", c.condition, got, c.want)
		}
	}
	oldest := strings.Replace(sizes, "ORDER BY a.updated_at_ms DESC", "ORDER BY a.updated_at_ms ASC", 1)
	if got := rowsOf(t, runPublishedRecipe(t, e, oldest), "id"); !slices.Equal(got, []string{`["claude-code:dev1:s2"]`}) {
		t.Fatalf("the note recipe from the oldest note = %v, want s2, the session with the oldest note", got)
	}

	const eventMarker = "AS event_id"
	const sessionID = "'claude-code:dev1:s-path'"
	live := r.block(t, eventMarker)
	if got := rowsOf(t, r.find(t, eventMarker), "id", "event_id"); !slices.Equal(got, []string{`["claude-code:dev1:s-path",8]`}) {
		t.Fatalf("current session = %v, want s-path and its event", got)
	}
	for target, want := range map[string][]string{
		"'codex:dev1:s-codex-live'": {`["codex:dev1:s-codex-live",10]`},
		"'claude-code:dev1:s-gone'": {`["claude-code:dev1:s-gone",null]`},
		"'claude-code:dev1:absent'": nil,
	} {
		statement := strings.Replace(live, sessionID, target, 1)
		if got := rowsOf(t, runPublishedRecipe(t, e, statement), "id", "event_id"); !slices.Equal(got, want) {
			t.Fatalf("current session %s = %v, want %v", target, got, want)
		}
	}
}

func TestCommitRecipeFindsTheSessionOfARebasedCommit(t *testing.T) {
	e, hub := openPublishedRecipesHub(t)
	const authoredAt = int64(1760000000000)
	for i, record := range []struct {
		session string
		timeMS  int64
		text    string
	}{
		{"claude-code:dev1:s1", authoredAt + 90_000, "git log: def5678 Keep the export idempotent"},
		{"claude-code:dev1:s1", authoredAt + 60_000, "git commit -m 'Keep the export idempotent'"},
		{"claude-code:dev1:s2", authoredAt + 600_001, "Keep the export idempotent"},
		{"codex:dev1:s-codex-live", authoredAt, "Keep the export idempotent"},
		{"claude-code:dev1:s-digest", authoredAt, "Keep the import idempotent"},
	} {
		if _, err := hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES(?,?,'src-3',?,?,'message','assistant',?,'{}')`,
			900+i, record.session, 9000+i, record.timeMS, record.text); err != nil {
			t.Fatal(err)
		}
	}
	recipe := publishedBlockWith(t, GuideAnalyticsReviewURI, AnalyticsReviewGuide("'dev1'"), analyticsGuideSQLBlockCount, "AS seconds_from_commit")
	rebased := strings.Replace(recipe, "abc1234", "fff9999", 1)
	want := []string{`[52,"claude-code:dev1:s-old",30]`, `[901,"claude-code:dev1:s1",60]`}
	for label, query := range map[string]string{"original hash": recipe, "rebased hash": rebased} {
		if got := rowsOf(t, runPublishedRecipe(t, e, query), "id", "session_id", "seconds_from_commit"); !slices.Equal(got, want) {
			t.Errorf("commit recipe with the %s = %v, want the nearest event of each settled session within 10 minutes: %v", label, got, want)
		}
	}
	reworded := strings.Replace(recipe, "Keep the export idempotent", "Make the export repeatable", 1)
	if got := rowsOf(t, runPublishedRecipe(t, e, reworded), "id"); !slices.Equal(got, []string{`[52]`}) {
		t.Errorf("commit recipe with a reworded subject = %v, want event 52 by its hash", got)
	}
}

func assertFullTextRecipesSkipALiveRecord(t *testing.T, e *memory.Engine, hub *store.DB, r publishedRecipes) {
	t.Helper()
	largest := runPublishedRecipe(t, e, `SELECT max(id) FROM events`)
	live := largest.Rows[0][0].(int64) + 100
	if _, err := hub.Writer().Exec(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
	 (?, 'claude-code:dev1:s-live', 'src-live', 900, ?, 'message', 'assistant', 'live authentication refresh record: refresh the token. 認証処理を修正しました', '{}')`, live, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for marker, want := range map[string][]int64{
		"ORDER BY events_fts.rank LIMIT 10;":     {2},
		"GROUP BY session_id ORDER BY best_rank": {2},
		"AND e.text LIKE '%refresh the token%'":  {2},
		"events_cjk_fts MATCH":                   {66},
	} {
		if ids := firstColumnIDs(t, runPublishedRecipe(t, e, r.block(t, marker))); !slices.Equal(ids, want) {
			t.Fatalf("full-text recipe %q with a matching record in a live session = %v, want %v: the recipe reads settled sessions only", marker, ids, want)
		}
	}
	if counts := runPublishedRecipe(t, e, r.block(t, "count(DISTINCT e.session_id)")); len(counts.Rows) != 1 || counts.Rows[0][0] != int64(1) || counts.Rows[0][1] != int64(1) {
		t.Fatalf("count recipe with a matching record in a live session = %v, want 1 session and 1 event", counts.Rows)
	}
}

func TestPublishedRecordReadSurvivesAWideRecord(t *testing.T) {
	var reads []string
	for _, src := range []struct {
		label string
		text  string
		count int
	}{
		{GuideAnalyticsReviewURI, AnalyticsReviewGuide("'dev1'"), analyticsGuideSQLBlockCount},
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

func eventIDsFrom(from, to int64) []int64 {
	ids := make([]int64, 0, to-from)
	for id := from; id < to; id++ {
		ids = append(ids, id)
	}
	return ids
}

type publishedRecipes struct {
	blocks []string
	ran    []memory.Result
}

func runPublishedBlocks(t *testing.T, e *memory.Engine, label, text string, count int, prepare func(string) string) publishedRecipes {
	t.Helper()
	blocks := publishedSQLBlocks(t, label, text, count)
	r := publishedRecipes{blocks: blocks}
	for _, block := range blocks {
		query := block
		if prepare != nil {
			query = prepare(block)
		}
		res := runPublishedRecipe(t, e, query)
		if res.Truncated {
			t.Fatalf("%s recipe truncated (%s):\n%s", label, res.TruncationReason, query)
		}
		if res.RowCount == 0 {
			t.Fatalf("%s recipe returned no rows over the seeded hub:\n%s", label, query)
		}
		r.ran = append(r.ran, res)
	}
	return r
}

func (r publishedRecipes) block(t *testing.T, marker string) string {
	t.Helper()
	for i, block := range r.blocks {
		if strings.Contains(flattened(block), flattened(marker)) {
			return r.blocks[i]
		}
	}
	t.Fatalf("marker %q matched no published block", marker)
	return ""
}

func (r publishedRecipes) find(t *testing.T, marker string) memory.Result {
	t.Helper()
	var found []memory.Result
	for i, block := range r.blocks {
		if strings.Contains(flattened(block), flattened(marker)) {
			found = append(found, r.ran[i])
		}
	}
	if len(found) != 1 {
		t.Fatalf("marker %q matched %d published blocks, want exactly 1", marker, len(found))
	}
	return found[0]
}

func flattened(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func firstColumnIDs(t *testing.T, res memory.Result) []int64 {
	t.Helper()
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

func firstColumnStrings(t *testing.T, res memory.Result) []string {
	t.Helper()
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

func cell(t *testing.T, res memory.Result, row int, column string) any {
	t.Helper()
	i := slices.Index(res.Columns, column)
	if i < 0 || row >= len(res.Rows) {
		t.Fatalf("column %q of row %d is missing from %v", column, row, res.Columns)
	}
	return res.Rows[row][i]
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
	for _, block := range publishedSQLBlocks(t, GuideAnalyticsReviewURI, AnalyticsReviewGuide("'dev1'"), analyticsGuideSQLBlockCount) {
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

func runPublishedRecipe(t *testing.T, e *memory.Engine, recipe string) memory.Result {
	t.Helper()
	result, err := e.Query(context.Background(), recipe)
	if err != nil {
		t.Fatalf("published recipe failed: %v\n%s", err, recipe)
	}
	return result
}

var (
	ftsTableRE   = regexp.MustCompile(`\bEVENTS_(?:CJK_)?FTS\b`)
	rankOrderRE  = regexp.MustCompile(`\bORDER BY (?:\w+\.)?RANK\b`)
	outerLimitRE = regexp.MustCompile(`\bLIMIT\s+\d+\s*;?\s*$`)
	innerLimitRE = regexp.MustCompile(`\bLIMIT\s+\d+`)
)

func ftsRecipeBoundedOrRanked(sql string) bool {
	upper := strings.ToUpper(flattened(sql))
	if !ftsTableRE.MatchString(upper) || !strings.Contains(upper, " MATCH ") {
		return true
	}
	if strings.HasPrefix(upper, "SELECT COUNT(") && !strings.Contains(upper, "LIMIT ") {
		return true
	}
	if !outerLimitRE.MatchString(upper) {
		return false
	}
	return matchIsBounded(upper, strings.Index(upper, " MATCH "))
}

func matchIsBounded(sql string, at int) bool {
	depth := 0
	for i := at - 1; i >= 0; i-- {
		switch sql[i] {
		case ')':
			depth++
		case '(':
			if depth > 0 {
				depth--
			} else if strings.HasPrefix(strings.TrimLeft(sql[i+1:], " "), "SELECT") {
				return innerLimitRE.MatchString(sql[i : matchingParen(sql, i)+1])
			}
		}
	}
	return rankOrderRE.MatchString(sql)
}

func matchingParen(sql string, open int) int {
	depth := 0
	for i := open; i < len(sql); i++ {
		switch sql[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(sql) - 1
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
		{GuideAnalyticsReviewURI, AnalyticsReviewGuide("'" + opts.WriterID + "'"), analyticsGuideSQLBlockCount},
		{"DB.md", databaseDoc(t), databaseDocSQLBlockCount},
	}
	checked := 0
	for _, src := range sources {
		for _, block := range publishedSQLBlocks(t, src.label, src.text, src.count) {
			if ftsTableRE.MatchString(strings.ToUpper(block)) {
				checked++
				if !ftsRecipeBoundedOrRanked(block) {
					t.Fatalf("%s has an unbounded full-text recipe:\n%s", src.label, block)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one published events_fts recipe")
	}
	const cte = `WITH hits AS (%s) SELECT id FROM hits GROUP BY session_id ORDER BY best_rank LIMIT 10;`
	bounded := []string{
		`SELECT e.id FROM events e WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'x' ORDER BY rowid DESC LIMIT 1000) ORDER BY e.time_ms DESC LIMIT 40`,
		`SELECT e.id FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY events_fts.rank LIMIT 10;`,
		`SELECT e.id FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_cjk_fts MATCH '"x"' ORDER BY f.rank LIMIT 10;`,
		fmt.Sprintf(cte, `SELECT e.id, events_fts.rank AS rk FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY events_fts.rank LIMIT 100`),
		`SELECT count(DISTINCT e.session_id) FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x';`,
		`SELECT e.id FROM events_fts WHERE (events_fts MATCH 'x') ORDER BY events_fts.rank LIMIT 10;`,
	}
	unbounded := []string{
		`SELECT e.id FROM events e WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'x') ORDER BY e.time_ms DESC LIMIT 40`,
		`SELECT e.id FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY events_fts.rank;`,
		`SELECT e.id FROM events_fts JOIN events e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY e.time_ms DESC LIMIT 40;`,
		`SELECT e.id FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_cjk_fts MATCH '"x"' ORDER BY f.rank;`,
		fmt.Sprintf(cte, `SELECT e.id, events_fts.rank AS rk FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY events_fts.rank`),
		`SELECT e.id FROM events e WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'x') AND (SELECT count(*) FROM sessions) > 0 ORDER BY e.time_ms DESC;`,
		`SELECT e.id FROM events_fts JOIN events_settled e ON e.id = events_fts.rowid WHERE events_fts MATCH 'x' ORDER BY events_fts.rank LIMIT -1;`,
		`SELECT e.id FROM events e WHERE e.id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH 'x' ORDER BY rowid DESC LIMIT -1000) ORDER BY e.time_ms DESC LIMIT 40`,
	}
	for _, sql := range bounded {
		if !ftsRecipeBoundedOrRanked(sql) {
			t.Fatalf("bounded full-text recipe fails the check:\n%s", sql)
		}
	}
	for _, sql := range unbounded {
		if ftsRecipeBoundedOrRanked(sql) {
			t.Fatalf("unbounded full-text recipe passes the check:\n%s", sql)
		}
	}
}
