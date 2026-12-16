package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tailscale.com/envknob"
	"tailscale.com/net/netcheck"
	"tailscale.com/syncs"
	"tailscale.com/tailcfg"

	"github.com/nibzard/ohya/internal/buildinfo"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

func TestMain(m *testing.M) {
	envknob.Setenv("IN_TS_TEST", "true")
	netcheck.HookStartCaptivePortalDetection.SetForTest(func(ctx context.Context, c *netcheck.Client, dm *tailcfg.DERPMap, preferredDERP tailcfg.DERPRegionID, setCaptivePortal func(bool)) (done <-chan struct{}, stop func()) {
		return syncs.ClosedChan(), func() {}
	})
	if len(os.Args) > 1 && (strings.HasPrefix(os.Args[1], "child-") || os.Args[1] == "mcp") {
		var err error
		switch os.Args[1] {
		case "child-run":
			os.Exit(cliMain(os.Args[2:], os.Stdout, os.Stderr))
		case "mcp":
			os.Exit(cliMain(os.Args[1:], os.Stdout, os.Stderr))
		case "child-serve":
			err = runChildServe(os.Args[2:])
		case "child-join":
			err = runJoinCommand(os.Args[2:], os.Stdout, os.Stderr)
		case "child-mcp":
			err = runMcpCommand(os.Args[2:], os.Stdout, os.Stderr)
		case "child-mcp-fail":
			err = runChildMcpFail()
		case "child-rotate-stderr":
			err = runChildRotateStderr()
		case "child-main":
			os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
			stderrRotationInterval = 10 * time.Millisecond
			main()
		default:
			fmt.Fprintln(os.Stderr, "ohya test child: unknown role", os.Args[1])
			os.Exit(2)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "ohya test child:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if db := os.Getenv("OHYA_MCP_TEST_DB"); db != "" {
		if err := runMcp(context.Background(), db, os.Getenv("OHYA_MCP_TEST_STATE"), true, true, mcpserver.DefaultMaxOutputBytes); err != nil {
			fmt.Fprintln(os.Stderr, "ohya mcp test server:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("OHYA_TEST_FIXTURE_CHILD") != "" {
		fmt.Fprintln(os.Stderr, "ohya test child: a fixture command started the test suite")
		os.Exit(2)
	}
	os.Exit(runInScratchHome(m))
}

func seedMcpDatabase(t *testing.T) (dbPath, stateDir string) {
	t.Helper()
	dir := t.TempDir()
	dbPath = filepath.Join(dir, "hub", "hub.db")
	stateDir = filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt)
		 VALUES('claude:dev1:sess-1','claude','dev1','sess-1','Find primes')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude','/repo/a.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text)
		 VALUES(7,'claude:dev1:sess-1','src-1',0,'message','{}','hello stdio world')`,
	} {
		if _, err := hub.Writer().Exec(q); err != nil {
			hub.Close()
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	hub.Close()
	return dbPath, stateDir
}

func startMcpProcess(t *testing.T, dbPath, stateDir string) *mcp.ClientSession {
	t.Helper()
	return connectMcpProcess(t, mcpProcessCommand(dbPath, stateDir))
}

func mcpProcessCommand(dbPath, stateDir string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		"OHYA_MCP_TEST_DB="+dbPath,
		"OHYA_MCP_TEST_STATE="+stateDir,
	)
	return cmd
}

func connectMcpProcess(t *testing.T, cmd *exec.Cmd) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-client", Version: "v0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect over stdio: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestMcpRemoteBareFlagParses(t *testing.T) {
	err := runMcpCommand([]string{"--remote", "--state", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "pairing credential") {
		t.Fatalf("err = %v; want the unpaired state directory error", err)
	}
}

func callSql(t *testing.T, session *mcp.ClientSession, query string) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "sql",
		Arguments: map[string]any{"query": query},
	})
	if err != nil {
		t.Fatalf("CallTool(%q): %v", query, err)
	}
	return result
}

func callAnnotate(t *testing.T, session *mcp.ClientSession, operations string) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "annotate",
		Arguments: map[string]any{"operations": json.RawMessage(operations)},
	})
	if err != nil {
		t.Fatalf("CallTool(annotate, %s): %v", operations, err)
	}
	return result
}

func TestMCPStdioEndToEnd(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	session := startMcpProcess(t, dbPath, stateDir)

	serverInfo := session.InitializeResult().ServerInfo
	if serverInfo == nil || serverInfo.Name != "ohya" {
		t.Fatalf("serverInfo = %+v, want the ohya server identity", serverInfo)
	}
	version, _, _, _ := buildinfo.Identity()
	if serverInfo.Version != version {
		t.Fatalf("serverInfo version = %q over stdio, want this binary's build version %q", serverInfo.Version, version)
	}

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var descriptions = map[string]string{}
	for _, tl := range tools.Tools {
		descriptions[tl.Name] = tl.Description
	}
	if len(tools.Tools) != 2 || descriptions["sql"] == "" || descriptions["annotate"] == "" {
		t.Fatalf("tools = %+v, want exactly sql and annotate", tools.Tools)
	}
	deviceID, err := device.LoadOrCreate(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(descriptions["sql"], "Writer ID: "+deviceID) {
		t.Fatalf("sql description misses the writer ID %q", deviceID)
	}
	if !strings.Contains(descriptions["annotate"], "writer_id is hub-assigned as "+deviceID) {
		t.Fatalf("annotate description misses the writer ID %q", deviceID)
	}

	resources, err := session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources.Resources) != 3 {
		t.Fatalf("resources = %+v, want the three guide resources", resources.Resources)
	}

	result := callSql(t, session,
		`SELECT e.id, e.text FROM events_fts JOIN events e ON e.id = events_fts.rowid
		 WHERE events_fts MATCH 'stdio'`)
	if result.IsError {
		t.Fatalf("FTS query failed: %+v", result)
	}
	var payload struct {
		Columns  []string `json:"columns"`
		Rows     [][]any  `json:"rows"`
		RowCount int      `json:"row_count"`
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RowCount != 1 || fmt.Sprint(payload.Rows[0][0]) != "7" {
		t.Fatalf("payload = %s", raw)
	}

	for _, q := range []string{
		`DELETE FROM events`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json) VALUES(8,'x','y',0,'k','{}'); SELECT 1`,
		`SELECT load_extension('x')`,
	} {
		if result := callSql(t, session, q); !result.IsError {
			t.Fatalf("query %q accepted over stdio: %+v", q, result)
		}
	}

	result = callSql(t, session, `SELECT count(*) FROM events`)
	raw, _ = json.Marshal(result.StructuredContent)
	if !strings.Contains(string(raw), "[[1]]") {
		t.Fatalf("events after adversarial calls: %s", raw)
	}
}

func TestMCPStdioRedactsSecretShapedValues(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	token := "ghp_" + strings.Repeat("f", 36)
	for _, q := range []string{
		`INSERT INTO sessions(id,agent,device_id,native_id,first_prompt)
		 VALUES('claude:dev1:sess-1','claude','dev1','sess-1','deploy')`,
		`INSERT INTO sources(id,device_id,agent,path) VALUES('src-1','dev1','claude','/repo/a.jsonl')`,
		`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text)
		 VALUES(7,'claude:dev1:sess-1','src-1',0,'message','` + sqlString(`{"content":"export GITHUB_TOKEN=`+token+`"}`) + `',
		 'export GITHUB_TOKEN=` + sqlString(token) + `')`,
	} {
		if _, err := hub.Writer().Exec(q); err != nil {
			hub.Close()
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	hub.Close()

	session := startMcpProcess(t, dbPath, stateDir)
	result := callSql(t, session, `SELECT text FROM events WHERE id = 7`)
	if result.IsError {
		t.Fatalf("stdio query failed: %+v", result)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if strings.Contains(string(raw), token) {
		t.Fatalf("stdio result still holds the token: %s", raw)
	}
	if !strings.Contains(string(raw), "export GITHUB_TOKEN=[redacted:github-token]") ||
		!strings.Contains(string(raw), `"redactions":1`) {
		t.Fatalf("stdio result lacks the marker or the count: %s", raw)
	}
}

func TestMCPStdioAnnotateEndToEnd(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	session := startMcpProcess(t, dbPath, stateDir)
	deviceID, err := device.LoadOrCreate(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	result := callAnnotate(t, session, `[
		{"op":"upsert","event_id":7,"namespace":"tags","key":"keep","value":{"done": true}},
		{"op":"delete","event_id":7,"namespace":"tags","key":"absent"}]`)
	if result.IsError {
		t.Fatalf("annotate failed: %+v", result)
	}
	if raw, _ := json.Marshal(result.StructuredContent); !strings.Contains(string(raw), `"applied":1,"unchanged":1`) {
		t.Fatalf("first batch payload = %s", raw)
	}

	result = callAnnotate(t, session, `[
		{"op":"upsert","event_id":7,"namespace":"tags","key":"keep","value":{"done": true}},
		{"op":"delete","event_id":7,"namespace":"tags","key":"absent"}]`)
	if result.IsError {
		t.Fatalf("retry failed: %+v", result)
	}
	if raw, _ := json.Marshal(result.StructuredContent); !strings.Contains(string(raw), `"applied":0,"unchanged":2`) {
		t.Fatalf("retry payload = %s", raw)
	}

	result = callSql(t, session, `SELECT value, writer_id FROM event_annotations
		WHERE event_id = 7 AND namespace = 'tags' AND key = 'keep'`)
	raw, _ := json.Marshal(result.StructuredContent)
	var stored struct {
		Rows [][]any `json:"rows"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.Rows) != 1 {
		t.Fatalf("stored annotation = %s (%v)", raw, err)
	}
	if fmt.Sprint(stored.Rows[0]) != `[{"done":true} `+deviceID+`]` {
		t.Fatalf("stored annotation = %v, want compacted {\"done\":true} under writer %s", stored.Rows[0], deviceID)
	}

	for _, ops := range []string{
		`[{"op":"upsert","event_id":7,"namespace":"tags","key":"spoof","value":1,"writer_id":"attacker"}]`,
		`[{"op":"upsert","event_id":999,"namespace":"tags","key":"missing","value":1}]`,
	} {
		if result := callAnnotate(t, session, ops); !result.IsError {
			t.Fatalf("annotate accepted %s over stdio: %+v", ops, result)
		}
	}
	result = callSql(t, session, `SELECT count(*) FROM event_annotations`)
	raw, _ = json.Marshal(result.StructuredContent)
	if !strings.Contains(string(raw), "[[1]]") {
		t.Fatalf("annotations after rejections: %s", raw)
	}
}

func TestMcpRemoteUnpairedLeavesNoDeviceFile(t *testing.T) {
	stateDir := t.TempDir()
	err := runMcpRemote(context.Background(), stateDir, false, false, mcpserver.DefaultMaxOutputBytes)
	if err == nil || !strings.Contains(err.Error(), "no pairing credential") {
		t.Fatalf("runMcpRemote err = %v, want no pairing credential", err)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "device.json")); !os.IsNotExist(statErr) {
		t.Fatalf("unpaired runMcpRemote created device.json (stat err=%v)", statErr)
	}
}

func TestMCPStdioSlimSchemaFlag(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	cmd := exec.Command(os.Args[0], "child-mcp", "--db", dbPath, "--state", stateDir, "--observe", "off")
	session := connectMcpProcess(t, cmd)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tl := range tools.Tools {
		descriptions[tl.Name] = tl.Description
	}
	if len(descriptions["sql"]) > 2200 {
		t.Fatalf("default slim sql description over stdio = %d bytes, want <= 2200", len(descriptions["sql"]))
	}
	upfront := len(mcpserver.MemoryInstructions) + len(descriptions["sql"]) + len(descriptions["annotate"])
	if upfront > 3300 {
		t.Fatalf("default slim upfront prompt over stdio = %d bytes, want <= 3300", upfront)
	}
	if !strings.Contains(descriptions["sql"], mcpserver.GuideRecipesURI) {
		t.Fatalf("default slim sql description over stdio misses %s", mcpserver.GuideRecipesURI)
	}

	resources, err := session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources.Resources) != 3 {
		t.Fatalf("default slim resources = %+v, want 3 guide resources", resources.Resources)
	}
	recipes, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: mcpserver.GuideRecipesURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(recipes.Contents) != 1 || !strings.Contains(recipes.Contents[0].Text, "events_fts MATCH") {
		t.Fatalf("recipes guide over stdio = %+v", recipes.Contents)
	}

	result := callSql(t, session, `SELECT id FROM events WHERE id = 7`)
	if result.IsError {
		t.Fatalf("slim stdio query failed: %+v", result)
	}

	fullCmd := exec.Command(os.Args[0], "child-mcp", "--db", dbPath, "--state", stateDir, "--observe", "off", "--slim-schema=false")
	fullSession := connectMcpProcess(t, fullCmd)
	fullTools, err := fullSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var fullDesc string
	for _, tl := range fullTools.Tools {
		if tl.Name == "sql" {
			fullDesc = tl.Description
		}
	}
	if len(fullDesc) <= 2200 || !strings.Contains(fullDesc, "Current writer ID (for event_annotations.writer_id): ") {
		t.Fatalf("opt-out full sql description unexpected: len=%d", len(fullDesc))
	}
	fullResources, err := fullSession.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(fullResources.Resources) != 2 {
		t.Fatalf("opt-out full resources = %+v, want 2 guide resources", fullResources.Resources)
	}
}

func TestMcpSlimSchemaRemoteFlagParses(t *testing.T) {
	err := runMcpCommand([]string{"--remote", "--slim-schema", "--state", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "pairing credential") {
		t.Fatalf("err = %v; want unpaired state directory error", err)
	}
}

func TestMcpRemoteSessionCarriesTheIdentityAndTelemetry(t *testing.T) {
	cred := device.Credential{DeviceID: "device-1", Secret: "secret-1"}
	telem := startTelemetry(t.TempDir(), true, nil, observe.RoleMCP)
	t.Cleanup(telem.close)

	opts := remoteMCPSessionOptions(cred, telem)
	if opts.DeviceID != cred.DeviceID || opts.Usage == nil || opts.Observer == nil || opts.Observer == observe.Disabled {
		t.Fatalf("remote MCP session options = %+v; want the device identity, the usage sink, and the observer", opts)
	}
}

func TestMCPStdioDefaultMaxBytes(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	cmd := exec.Command(os.Args[0], "child-mcp", "--db", dbPath, "--state", stateDir, "--observe", "off")
	session := connectMcpProcess(t, cmd)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var sqlDesc string
	for _, tl := range tools.Tools {
		if tl.Name == "sql" {
			sqlDesc = tl.Description
		}
	}
	wantLimit := fmt.Sprintf("%d B JSON", mcpserver.DefaultMaxOutputBytes)
	if !strings.Contains(sqlDesc, wantLimit) {
		t.Fatalf("sql description misses %q", wantLimit)
	}

	result := callSql(t, session, `SELECT printf('%.*c', 50000, 'a') AS wide`)
	if result.IsError {
		t.Fatalf("large query returned tool error: %+v", result)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var payload memory.Result
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Truncated || payload.TruncationReason != memory.TruncationReasonBytes || payload.Hint == "" {
		t.Fatalf("large result = %+v, want byte_limit truncation with hint", payload)
	}

	overrideCmd := exec.Command(os.Args[0], "child-mcp", "--db", dbPath, "--state", stateDir, "--observe", "off", "--max-bytes", "200")
	overrideSession := connectMcpProcess(t, overrideCmd)
	overrideTools, err := overrideSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var overrideDesc string
	for _, tl := range overrideTools.Tools {
		if tl.Name == "sql" {
			overrideDesc = tl.Description
		}
	}
	if !strings.Contains(overrideDesc, "200 B JSON") {
		t.Fatalf("overridden sql description misses 200 B JSON: %s", overrideDesc)
	}
	overrideRes := callSql(t, overrideSession, `SELECT printf('%.*c', 300, 'b') AS wide`)
	if overrideRes.IsError {
		t.Fatalf("overridden query returned tool error: %+v", overrideRes)
	}
	overrideRaw, _ := json.Marshal(overrideRes.StructuredContent)
	var overridePayload memory.Result
	if err := json.Unmarshal(overrideRaw, &overridePayload); err != nil {
		t.Fatal(err)
	}
	if !overridePayload.Truncated || overridePayload.TruncationReason != memory.TruncationReasonBytes || overridePayload.RowCount != 0 {
		t.Fatalf("overridden result = %+v, want byte_limit truncation with 0 rows", overridePayload)
	}

	if err := runMcpCommand([]string{"--max-bytes", "0", "--state", t.TempDir()}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "--max-bytes must be positive") {
		t.Fatalf("--max-bytes 0 err = %v, want usage error", err)
	}
}
