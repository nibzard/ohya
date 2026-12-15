package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

func TestSkillInstallIdempotencePreserveAndRemove(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "pi", "agy"} {
		t.Run(agent, func(t *testing.T) {
			o := engineOptions(t)
			o.Clients.Agents = agent
			o.Clients.LookPath = func(string) (string, error) { return "/bin/" + agent, nil }
			o.ProbePi = func(context.Context, string) error { return nil }

			clients, err := DiscoverClients(o.Clients)
			if err != nil || len(clients) != 1 {
				t.Fatalf("discover %s = %+v %v", agent, clients, err)
			}
			skillPath, err := SkillPath(o.Clients, clients[0])
			if err != nil {
				t.Fatal(err)
			}

			report, err := Run(context.Background(), o)
			if err != nil || !report.Complete() {
				t.Fatalf("first setup = %+v %v", report, err)
			}
			raw, err := os.ReadFile(skillPath)
			if err != nil {
				t.Fatalf("missing skill at %s: %v", skillPath, err)
			}
			text := string(raw)
			for _, want := range []string{
				"name: ohya",
				"events_settled",
				"sessions_settled",
				"snippet(events_fts",
				"ohya sql --json",
				"ohya annotate --json",
				"ohya purge --marked tags.garbage",
				"session_token_usage",
				"idle at least 10 minutes",
				"## Start and end of work",
				`"namespace":"session","key":"close-out"`,
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("skill misses %q", want)
				}
			}

			report, err = Run(context.Background(), o)
			if err != nil || !report.Complete() {
				t.Fatalf("second setup = %+v %v", report, err)
			}
			last := report.Results[len(report.Results)-1]
			if last.Changed {
				t.Fatalf("second setup reported changed: %+v", last)
			}

			inspected, err := Inspect(context.Background(), o.Clients.State, func(context.Context, []string) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			foundReady := false
			for _, r := range inspected {
				if r.Component == "skill:"+agent && r.Status == "ready" {
					foundReady = true
				}
			}
			if !foundReady {
				t.Fatalf("inspect did not report skill:%s ready: %+v", agent, inspected)
			}

			if err := os.WriteFile(skillPath, []byte("user customized skill"), 0o600); err != nil {
				t.Fatal(err)
			}
			report, err = Run(context.Background(), o)
			if err != nil || report.Complete() {
				t.Fatalf("setup overwrote edited skill: %+v %v", report, err)
			}
			if got, _ := os.ReadFile(skillPath); string(got) != "user customized skill" {
				t.Fatalf("edited skill changed to %q", got)
			}

			if err := os.WriteFile(skillPath, SkillContent(), 0o600); err != nil {
				t.Fatal(err)
			}
			removed, err := Remove(context.Background(), o.Clients.State, nil)
			if err != nil || !removed.Complete() {
				t.Fatalf("remove = %+v %v", removed, err)
			}
			if _, err := os.Stat(skillPath); !os.IsNotExist(err) {
				t.Fatalf("skill remained after uninstall: %v", err)
			}
			if _, err := os.Stat(filepath.Dir(skillPath)); !os.IsNotExist(err) {
				t.Fatalf("empty skill directory remained after uninstall: %v", err)
			}
		})
	}
}

func TestSkillPathsRespectHomeOverrides(t *testing.T) {
	home := t.TempDir()
	overrides := map[string]string{
		"CLAUDE_CONFIG_DIR":   filepath.Join(home, "custom-claude"),
		"CODEX_HOME":          filepath.Join(home, "custom-codex"),
		"PI_CODING_AGENT_DIR": filepath.Join(home, "custom-pi"),
		"AGY_CONFIG_DIR":      filepath.Join(home, "custom-agy"),
	}
	o := ClientOptions{
		Home:     home,
		State:    filepath.Join(home, "state"),
		Binary:   "/bin/ohya",
		Args:     []string{"mcp"},
		Agents:   "claude,codex,pi,agy",
		Getenv:   func(k string) string { return overrides[k] },
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
	}
	clients, err := DiscoverClients(o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"claude": filepath.Join(overrides["CLAUDE_CONFIG_DIR"], "skills", "ohya", "SKILL.md"),
		"codex":  filepath.Join(overrides["CODEX_HOME"], "skills", "ohya", "SKILL.md"),
		"pi":     filepath.Join(overrides["PI_CODING_AGENT_DIR"], "skills", "ohya", "SKILL.md"),
		"agy":    filepath.Join(overrides["AGY_CONFIG_DIR"], "skills", "ohya", "SKILL.md"),
	}
	for _, c := range clients {
		got, err := SkillPath(o, c)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if got != want[c.Name] {
			t.Fatalf("%s skill path = %q, want %q", c.Name, got, want[c.Name])
		}
	}
}

func TestSkillSharedThroughSymlinkedSkillDirectories(t *testing.T) {
	o := engineOptions(t)
	o.Clients.Agents = "claude,codex"
	o.Clients.LookPath = func(name string) (string, error) { return "/bin/" + name, nil }
	shared := filepath.Join(o.Clients.Home, ".agents", "skills")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{".claude", ".codex"} {
		if err := os.MkdirAll(filepath.Join(o.Clients.Home, root), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(shared, filepath.Join(o.Clients.Home, root, "skills")); err != nil {
			t.Fatal(err)
		}
	}
	sharedSkill := filepath.Join(shared, "ohya", "SKILL.md")

	for i := 0; i < 2; i++ {
		report, err := Run(context.Background(), o)
		if err != nil || !report.Complete() {
			t.Fatalf("setup run %d = %+v %v", i+1, report, err)
		}
	}
	if got, err := os.ReadFile(sharedSkill); err != nil || string(got) != string(SkillContent()) {
		t.Fatalf("shared skill = %q %v", got, err)
	}

	removed, err := Remove(context.Background(), o.Clients.State, nil)
	if err != nil || !removed.Complete() {
		t.Fatalf("remove = %+v %v", removed, err)
	}
	if _, err := os.Stat(sharedSkill); !os.IsNotExist(err) {
		t.Fatalf("shared skill remained after uninstall: %v", err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("shared skills directory removed: %v", err)
	}
}

func TestSkillFTSRecipesBoundSubqueryOrUseRank(t *testing.T) {
	text := string(SkillContent())
	for _, want := range []string{
		"ORDER BY rowid DESC LIMIT 200",
		"ingest order",
		"ev.session_id IN (",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("SkillContent missing %q", want)
		}
	}
}

func TestSkillStartAndEndOfWorkNamesRecipesThatExist(t *testing.T) {
	text := string(SkillContent())
	section, after, ok := strings.Cut(text, "## Start and end of work\n")
	if !ok {
		t.Fatal("the skill lost its section for the start and the end of work")
	}
	body, _, _ := strings.Cut(after, "## ")
	if strings.Contains(section, "## Core Recall Recipes") {
		t.Fatal("the section for the start and the end of work must come before the core recipes")
	}
	for _, title := range []string{"The last close-out note of a repository", "The handoff check at the start of work", "Session handoff", "The current session and its newest event"} {
		if !strings.Contains(body, `"`+title+`"`) {
			t.Fatalf("the section does not send the agent to %q:\n%s", title, body)
		}
		openings := 0
		for _, para := range strings.Split(text, "\n\n") {
			if strings.HasPrefix(para, title) {
				openings++
			}
		}
		if openings != 1 {
			t.Fatalf("%d paragraphs of the skill start with %q, want exactly one recipe with that name", openings, title)
		}
	}
}

func TestSkillCloseOutNoteRoundTrips(t *testing.T) {
	text := string(SkillContent())
	statement := func(first string) string {
		t.Helper()
		var found []string
		for _, para := range strings.Split(text, "\n\n") {
			if lines := strings.Split(para, "\n"); slices.Contains(lines, first) {
				found = append(found, strings.Join(lines[slices.Index(lines, first):], "\n"))
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d paragraphs of the skill hold the line %q, want exactly one recipe", len(found), first)
		}
		return found[0]
	}
	const exampleHead = `{"operations":[{"op":"upsert","event_id":123456,"namespace":"session","key":"close-out"`
	at := strings.Index(text, exampleHead)
	if at < 0 || strings.Count(text, exampleHead) != 1 {
		t.Fatalf("the skill holds %d close-out examples, want exactly one", strings.Count(text, exampleHead))
	}
	example, _, _ := strings.Cut(text[at:], "\n\n")
	var call struct {
		Operations []struct {
			Op        string
			EventID   int64
			Namespace string
			Key       string
			Value     json.RawMessage
		} `json:"operations"`
	}
	if err := json.Unmarshal([]byte(example), &call); err != nil || len(call.Operations) != 1 {
		t.Fatalf("the close-out example of the skill is not one operation: %v", err)
	}

	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	now := time.Now().UnixMilli()
	seed := []string{
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude-code','/repo/1.jsonl')`,
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s-done','claude-code','dev1','s-done','github.com/owner/name','/repo','done session',%d,2),
		 ('claude-code:dev1:s-live','claude-code','dev1','s-live','github.com/owner/name','/repo','live session',%d,2),
		 ('claude-code:dev2:s-live','claude-code','dev2','s-live','github.com/owner/name','/repo','other device',%d,1)`, now-3600_000, now, now+1000),
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		 (1,'claude-code:dev1:s-done','src-1',10,%d,'message','user','add the digest','{}'),
		 (2,'claude-code:dev1:s-done','src-1',20,%d,'message','assistant','digest added','{}'),
		 (9,'claude-code:dev1:s-live','src-1',30,%d,'message','user','ship the digest','{}'),
		 (10,'claude-code:dev1:s-live','src-1',40,%d,'message','assistant','tool output','{}'),
		 (11,'claude-code:dev2:s-live','src-1',50,%d,'message','assistant','other device output','{}')`, now-3600_000, now-3599_000, now-1000, now, now+1000),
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
	engine := memory.New(readers, hub, memory.Options{WriterID: "dev1"})
	ctx := context.Background()

	live := strings.Replace(statement(`SELECT s.id, (SELECT e.id FROM events e WHERE e.session_id = s.id ORDER BY e.time_ms DESC, e.id DESC LIMIT 1) AS event_id`), "'claude-code:dev1:s-path'", "'claude-code:dev1:s-live'", 1)
	res, err := engine.Query(ctx, live)
	if err != nil || res.RowCount != 1 || fmt.Sprint(res.Rows) != "[[claude-code:dev1:s-live 10]]" {
		t.Fatalf("the current session on device dev1 = %v, %v; want s-live and its newest event", res.Rows, err)
	}
	res, err = engine.Query(ctx, strings.Replace(live, "'claude-code:dev1:s-live'", "'claude-code:dev1:absent'", 1))
	if err != nil || res.RowCount != 0 {
		t.Fatalf("the missing current session = %v, %v; want no row", res.Rows, err)
	}
	operation := call.Operations[0]
	if operation.Op != "upsert" || operation.Namespace != "session" || operation.Key != "close-out" {
		t.Fatalf("the close-out example = %+v, want one upsert in session.close-out", operation)
	}
	body := json.RawMessage(strings.Replace(example, `"event_id":123456`, `"event_id":10`, 1))
	if applied, err := engine.AnnotateAs(ctx, "dev1", body); err != nil || applied.Applied != 1 || applied.Unchanged != 0 {
		t.Fatalf("the close-out example with the live event = %+v, %v; want one applied operation", applied, err)
	}
	if again, err := engine.AnnotateAs(ctx, "dev1", body); err != nil || again.Applied != 0 || again.Unchanged != 1 {
		t.Fatalf("the same close-out again = %+v, %v; want one unchanged operation", again, err)
	}

	notes, err := engine.Query(ctx, statement(`SELECT s.id, s.agent, s.device_id, s.cwd, s.branch, datetime(s.last_event_at_ms/1000, 'unixepoch') AS last_utc,`))
	if err != nil || notes.RowCount != 1 || fmt.Sprint(notes.Rows[0][:4]) != "[claude-code:dev1:s-live claude-code dev1 /repo]" {
		t.Fatalf("the close-out notes of the repository = %v, %v; want one row for the live session", notes.Rows, err)
	}
	note, ok := cell(t, notes, 0, "note").(string)
	if !ok {
		t.Fatalf("the note = %v, want text", cell(t, notes, 0, "note"))
	}
	var want, stored any
	if err := json.Unmarshal(operation.Value, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(note), &stored); err != nil {
		t.Fatalf("the note that the recipe reads is not JSON: %v", err)
	}
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(stored)
	if string(a) != string(b) {
		t.Fatalf("the note that the recipe reads = %s, want the value of the example %s", b, a)
	}
}

func cell(t *testing.T, res memory.Result, row int, column string) any {
	t.Helper()
	i := slices.Index(res.Columns, column)
	if i < 0 || row >= len(res.Rows) {
		t.Fatalf("column %q of row %d is missing from %v", column, row, res.Columns)
	}
	return res.Rows[row][i]
}

const skillSQLBlockCount = 9

func fencedSQLBlocks(text string) (blocks []string, stray []string) {
	var current []string
	open := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "```sql"):
			open, current = true, nil
		case open && line == "```":
			blocks = append(blocks, strings.TrimSpace(strings.Join(current, "\n"))+"\n")
			open = false
		case strings.HasPrefix(line, "```"):
			stray = append(stray, line)
			open = false
		case open:
			current = append(current, line)
		}
	}
	return blocks, stray
}

func skillSQLBlocks(t *testing.T) []string {
	t.Helper()
	blocks, stray := fencedSQLBlocks(string(SkillContent()))
	for _, fence := range stray {
		t.Fatalf("the skill holds a fence %q that closes no SQL block; mark each SQL block with sql so that this test runs it", fence)
	}
	if len(blocks) != skillSQLBlockCount {
		t.Fatalf("the skill holds %d SQL blocks, want %d; update the count pin after a deliberate example change", len(blocks), skillSQLBlockCount)
	}
	return blocks
}

func TestSkillSQLBlocksApplySessionScope(t *testing.T) {
	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	now := time.Now().UnixMilli()
	settled := now - 3600_000
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s1','claude-code','dev1','s1','github.com/owner/name','/repo','settled session',%d,3),
		 ('claude-code:dev1:s2','claude-code','dev1','s2','github.com/owner/name','/repo','live session',%d,1),
		 ('claude-code:dev1:ohya-synthetic:src-1','claude-code','dev1','ohya-synthetic:src-1','github.com/owner/name','/repo','synthetic',%d,1)`, settled, now, settled),
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,cwd,last_event_at_ms,event_count) VALUES
		 ('antigravity:dev1:walnut','antigravity','dev1','walnut','/path/to/project',%d,1),
		 ('antigravity:dev1:ohya-synthetic:test','antigravity','dev1','ohya-synthetic:test','/path/to/project',%d,1)`, now, now),
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude-code','/repo/1.jsonl'),('src-2','dev1','claude-code','/repo/2.jsonl')`,
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json,duplicate_of) VALUES
		 (1,'claude-code:dev1:s1','src-1',10,%d,'message','user','first record','{}',NULL),
		 (2,'claude-code:dev1:s1','src-1',20,%d,'message','assistant','hello authentication world, refresh the token','{}',NULL),
		 (3,'claude-code:dev1:s1','src-1',30,%d,'message','assistant','third record','{}',NULL),
		 (4,'claude-code:dev1:s2','src-1',40,%d,'message','assistant','live refresh the token authentication record','{}',NULL),
		 (5,'claude-code:dev1:ohya-synthetic:src-1','src-1',50,%d,'message','assistant','synthetic refresh the token authentication record','{}',NULL),
		 (6,'claude-code:dev1:s1','src-2',10,%d,'message','user','first record','{}',1)`,
			settled, settled+10, settled+20, now, settled, settled),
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

	run := func(i int, block string) memory.Result {
		t.Helper()
		res, err := e.Query(context.Background(), block)
		if err != nil {
			t.Fatalf("skill block %d failed: %v\n%s", i+1, err, block)
		}
		if res.Truncated || res.RowCount == 0 {
			t.Fatalf("skill block %d returned %d rows (truncated %t) over the seeded hub:\n%s", i+1, res.RowCount, res.Truncated, block)
		}
		return res
	}
	blocks := skillSQLBlocks(t)
	ran := make([]memory.Result, len(blocks))
	for i, block := range blocks {
		ran[i] = run(i, block)
	}
	column := func(res memory.Result, i int) []string {
		values := make([]string, 0, len(res.Rows))
		for _, row := range res.Rows {
			values = append(values, fmt.Sprint(row[i]))
		}
		return values
	}
	one := func(marker string) memory.Result {
		t.Helper()
		var found []memory.Result
		for i, block := range blocks {
			if strings.Contains(block, marker) {
				found = append(found, ran[i])
			}
		}
		if len(found) != 1 {
			t.Fatalf("marker %q matched %d skill blocks, want exactly 1", marker, len(found))
		}
		return found[0]
	}

	byCWD := one("WHERE cwd = '/path/to/project'")
	if got := column(byCWD, 0); !slices.Equal(got, []string{"antigravity:dev1:walnut"}) {
		t.Fatalf("working directory sessions of the skill = %v, want the live Antigravity session", got)
	}

	byRepo := one("WHERE repo = 'github.com/owner/name'")
	if got := column(byRepo, 3); !slices.Equal(got, []string{"settled session"}) {
		t.Fatalf("project sessions of the skill = %v, want the settled session and neither the live one nor the synthetic companion", got)
	}
	byAgent := one("WHERE s.agent = 'claude-code'")
	if got := column(byAgent, 0); !slices.Equal(got, []string{"claude-code:dev1:s1"}) {
		t.Fatalf("agent window of the skill = %v, want the settled session and neither the live one nor the synthetic companion", got)
	}

	eventIDs := func(marker string) []int64 {
		t.Helper()
		res := one(marker)
		ids := make([]int64, 0, len(res.Rows))
		for _, row := range res.Rows {
			id, ok := row[0].(int64)
			if !ok {
				t.Fatalf("first column = %T (%v), want an event id", row[0], row[0])
			}
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids
	}
	for _, marker := range []string{"ORDER BY events_fts.rank LIMIT 10", "ORDER BY rowid DESC LIMIT 200", "ORDER BY rowid DESC LIMIT 1000"} {
		if ids := eventIDs(marker); !slices.Equal(ids, []int64{2, 5}) {
			t.Fatalf("full-text block of the skill (%s) = %v, want the records of the settled session and of the companion, and not the record of the live session", marker, ids)
		}
	}
	for marker, want := range map[string][]int64{
		"ev.session_id IN (":       {1, 2, 3},
		"e.id BETWEEN 2-5 AND 2+5": {1, 2, 3},
	} {
		if ids := eventIDs(marker); !slices.Equal(ids, want) {
			t.Fatalf("the block of the skill with %q = %v, want %v: the records of the settled session without its replay copy; the live session and the synthetic companion stay out", marker, ids, want)
		}
	}
	counts := one("count(DISTINCT e.session_id)")
	if len(counts.Rows) != 1 || counts.Rows[0][0] != int64(2) || counts.Rows[0][1] != int64(2) {
		t.Fatalf("count block of the skill = %v, want 2 sessions and 2 events", counts.Rows)
	}
}

func TestPublishedAgentListsNameEveryStoredAgent(t *testing.T) {
	want := slices.Sorted(slices.Values(events.Agents))
	products := []string{"Antigravity", "Claude Code", "Codex", "OpenCode", "Pi"}
	if len(products) != len(want) {
		t.Fatalf("the product names of this test = %d, want one for each stored agent (%d)", len(products), len(want))
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "DB.md"))
	if err != nil {
		t.Fatal(err)
	}
	between := func(text, from, to string) string {
		t.Helper()
		_, rest, ok := strings.Cut(text, from)
		if !ok {
			t.Fatalf("the text misses %q", from)
		}
		span, _, ok := strings.Cut(rest, to)
		if !ok {
			t.Fatalf("the text misses %q after %q", to, from)
		}
		return span
	}
	plain := regexp.MustCompile(`[a-z][a-z-]+`)
	quoted := regexp.MustCompile(`'([a-z-]+)'`)
	productNames := regexp.MustCompile(`[A-Z][A-Za-z]+(?: [A-Z][A-Za-z]+)*`)
	for _, list := range []struct {
		name, text, from, to string
		names                *regexp.Regexp
		want                 []string
	}{
		{"the skill", string(SkillContent()), "Find settled sessions by agent and time window (", ")", plain, want},
		{"the recipes guide", mcpserver.RecipesGuide(), "By agent/window (", ")", plain, want},
		{"DB.md", string(doc), "`events`. Replace ", "* 1000", quoted, want},
		{"the description of the skill", string(SkillContent()), "Shared local-first memory across ", " sessions", productNames, products},
	} {
		var names []string
		for _, m := range list.names.FindAllStringSubmatch(between(list.text, list.from, list.to), -1) {
			names = append(names, m[len(m)-1])
		}
		if !slices.Equal(slices.Sorted(slices.Values(names)), list.want) {
			t.Fatalf("the list of agents in %s = %v, want %v", list.name, names, list.want)
		}
	}
}

func TestSkillSecurityReviewPageNeedsTheWriterBound(t *testing.T) {
	text := string(SkillContent())
	const marker = "Events still missing your security review"
	head := strings.Index(text, marker)
	if head < 0 {
		t.Fatalf("the skill lost its security-review page")
	}
	page := text[head:]
	from := strings.Index(page, "SELECT e.id FROM events e")
	if from < 0 {
		t.Fatalf("the skill holds no review page below %q:\n%s", marker, page)
	}
	page = page[from:]
	statement, _, _ := strings.Cut(page, ";")
	if statement == page {
		t.Fatalf("the review page of the skill does not end with a semicolon:\n%s", page)
	}

	hub, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	at := time.Now().Add(-time.Hour).UnixMilli()
	seed := []string{
		fmt.Sprintf(`INSERT INTO sessions(id,agent,device_id,native_id,repo,cwd,first_prompt,last_event_at_ms,event_count) VALUES
		 ('claude-code:dev1:s1','claude-code','dev1','s1','github.com/owner/name','/repo','settled session',%d,4)`, at),
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude-code','/repo/1.jsonl')`,
		fmt.Sprintf(`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json) VALUES
		 (100,'claude-code:dev1:s1','src-1',0,%d,'message','assistant','reviewed already','{}'),
		 (101,'claude-code:dev1:s1','src-1',1,%d,'message','assistant','reviewed without a version','{}'),
		 (102,'claude-code:dev1:s1','src-1',2,%d,'message','assistant','reviewed by another writer','{}'),
		 (103,'claude-code:dev1:s1','src-1',3,%d,'message','assistant','review still pending','{}')`, at, at+1, at+2, at+3),
		`INSERT INTO event_annotations VALUES(100,'security','review','{"analysis_version":"v1","status":"reviewed","findings":[]}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(101,'security','review','{"status":"reviewed"}','dev1',1,1)`,
		`INSERT INTO event_annotations VALUES(102,'security','review','{"analysis_version":"v1","status":"reviewed","findings":[]}','dev2',1,1)`,
		`INSERT INTO event_annotations VALUES(103,'security','review','{"analysis_version":"v1","status":"pending","findings":[]}','dev1',1,1)`,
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
	engine := memory.New(readers, hub, memory.Options{WriterID: "dev1"})

	if _, err := engine.Query(context.Background(), statement); err == nil || !strings.Contains(err.Error(), `near "<": syntax error`) {
		t.Fatalf("the page as the skill publishes it = %v; want a syntax error at the placeholder, so that it lists no event", err)
	}
	bound := strings.ReplaceAll(statement, "<your-writer-id>", "'dev1'")
	res, err := engine.Query(context.Background(), bound)
	if err != nil {
		t.Fatalf("the page with the writer of this device bound: %v", err)
	}
	if len(res.Rows) != 2 || fmt.Sprint(res.Rows[0][0]) != "102" || fmt.Sprint(res.Rows[1][0]) != "103" {
		t.Fatalf("the page = %v, want the events 102 and 103, the ones that dev1 did not review", res.Rows)
	}
}
