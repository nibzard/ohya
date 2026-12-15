package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/secrets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nibzard/ohya/internal/buildinfo"
	"github.com/nibzard/ohya/internal/store"
)

func connect(t *testing.T, o memory.Options) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	hub, readers := memorytest.SeededHub(t)
	server := New(memory.New(readers, hub, o), o, false)
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func call(t *testing.T, session *mcp.ClientSession, query string) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolName,
		Arguments: map[string]any{"query": query},
	})
	if err != nil {
		t.Fatalf("CallTool(%q): %v", query, err)
	}
	return result
}

func TestServerServesSQLTool(t *testing.T) {
	const releaseWriterID = "0123456789abcdef0123456789abcdef"
	session := connect(t, memory.Options{WriterID: releaseWriterID})

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 2 {
		t.Fatalf("tool list = %v, want exactly sql and annotate", tools.Tools)
	}
	var sql, annotate *mcp.Tool
	for _, tl := range tools.Tools {
		switch tl.Name {
		case ToolName:
			sql = tl
		case AnnotateToolName:
			annotate = tl
		}
	}
	if sql == nil || annotate == nil {
		t.Fatalf("tool list = %v, want both sql and annotate", tools.Tools)
	}
	description := sql.Description
	for _, want := range []string{
		"Current writer ID", releaseWriterID, "events_fts", "events_settled", "sessions_settled", "event_annotations",
		"session_token_usage", "sqlite_master", "one statement per call", "search text with MATCH",
		"truncated", "MATCH", "Secret redaction", "[redacted:", "redactions",
		"Best-effort risk reduction, never a guarantee", "ohya purge",
		"Date-bounded recall", "strftime('%s','now')",
		"Resume, step 1", "Resume, step 2", "duplicate_of IS NULL",
		"snippet(events_fts", "count(DISTINCT e.session_id)",
		GuideGarbageAuditURI, GuideAnalyticsReviewURI, "ohya purge --marked tags.garbage",
	} {
		if !strings.Contains(description, want) {
			t.Fatalf("tool description misses %q:\n%s", want, description)
		}
	}

	const maxUpfrontPromptBytes = 8000
	upfront := len(MemoryInstructions) + len(sql.Description) + len(annotate.Description)
	if upfront > maxUpfrontPromptBytes {
		t.Fatalf("upfront MCP prompt = %d bytes, want <= %d (instructions=%d sql=%d annotate=%d)",
			upfront, maxUpfrontPromptBytes, len(MemoryInstructions), len(sql.Description), len(annotate.Description))
	}

	result := call(t, session, `SELECT count(*) AS events FROM events`)
	if result.IsError {
		t.Fatalf("select failed: %+v", result)
	}
	var payload memory.Result
	if err := redecode(result, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RowCount != 1 || fmt.Sprint(payload.Rows) != "[[2]]" || payload.Columns[0] != "events" {
		t.Fatalf("payload = %+v", payload)
	}

	result = call(t, session, `SELECT id FROM events WHERE id > 99`)
	if err := redecode(result, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RowCount != 0 || payload.Rows == nil || len(payload.Columns) != 1 {
		t.Fatalf("empty payload = %+v", payload)
	}
}

func TestServerReportsToolErrorsForBadSQL(t *testing.T) {
	session := connect(t, memory.Options{Deadline: 500 * time.Millisecond})
	for _, q := range []string{
		`DELETE FROM events`,
		`SELECT 1; SELECT 2`,
		``,
		`SELECT * FROM missing_table`,
		`ATTACH '/tmp/x.db' AS x`,
		`SELECT load_extension('x')`,
		`PRAGMA journal_mode = DELETE`,
		`WITH RECURSIVE c(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM c) SELECT sum(n) FROM c`,
	} {
		result := call(t, session, q)
		if !result.IsError {
			t.Fatalf("query %q: result = %+v, want a tool error", q, result)
		}
		if len(result.Content) == 0 {
			t.Fatalf("query %q: error carries no content the agent can read", q)
		}
	}
	result := call(t, session, `SELECT 1 AS ok`)
	if result.IsError {
		t.Fatalf("session unusable after errors: %+v", result)
	}
}

func redecode(result *mcp.CallToolResult, payload *memory.Result) error {
	if result.IsError {
		return fmt.Errorf("unexpected tool error: %+v", result)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, payload)
}

func TestServerProtocolCompatibility(t *testing.T) {
	for _, version := range mcp.SupportedProtocolVersions() {
		if version != "2025-06-18" && version != "2025-03-26" && version != "2024-11-05" {
			continue
		}
		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		hub, readers := memorytest.SeededHub(t)
		server := New(memory.New(readers, hub, memory.Options{WriterID: "dev1"}), memory.Options{WriterID: "dev1"}, false)
		serverSession, err := server.Connect(context.Background(), serverTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { serverSession.Close() })
		client := mcp.NewClient(&mcp.Implementation{Name: "pinned", Version: "v0"}, nil)
		session, err := client.Connect(context.Background(), clientTransport,
			&mcp.ClientSessionOptions{ProtocolVersion: version})
		if err != nil {
			t.Fatalf("handshake at %s: %v", version, err)
		}
		t.Cleanup(func() { session.Close() })
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: ToolName, Arguments: map[string]any{"query": "SELECT 41 + 1"},
		})
		if err != nil {
			t.Fatalf("call at %s: %v", version, err)
		}
		var payload memory.Result
		if err := redecode(result, &payload); err != nil || payload.RowCount != 1 {
			t.Fatalf("call at %s = %+v (%v)", version, result, err)
		}
	}
	if !slices.Contains(mcp.SupportedProtocolVersions(), "2025-06-18") {
		t.Fatal("SDK no longer supports 2025-06-18; re-check protocol compatibility")
	}
}

func TestMemoryGuidanceDeliveredAtInitialization(t *testing.T) {
	session := connect(t, memory.Options{})
	if got := session.InitializeResult().Instructions; got != MemoryInstructions {
		t.Fatalf("server instructions = %q", got)
	}
}

func TestInstructionsSendEachSessionToTheHandoffCheckOnce(t *testing.T) {
	const trigger = "At the start of work in a repository, load the ohya skill and run its handoff check once."
	if !strings.Contains(MemoryInstructions, trigger) || strings.Count(MemoryInstructions, "ohya skill") != 1 {
		t.Fatalf("the instructions must hold the trigger for the handoff check, and only one trigger for the skill:\n%s", MemoryInstructions)
	}
}

func TestServerServesGuideResources(t *testing.T) {
	session := connect(t, memory.Options{WriterID: "dev1"})
	ctx := context.Background()

	listed, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	uris := make([]string, 0, len(listed.Resources))
	for _, r := range listed.Resources {
		uris = append(uris, r.URI)
		if r.MIMEType != "text/markdown" || r.Size <= 0 {
			t.Fatalf("resource %q metadata = %+v, want text/markdown with positive size", r.URI, r)
		}
	}
	slices.Sort(uris)
	wantURIs := []string{GuideAnalyticsReviewURI, GuideGarbageAuditURI}
	if !slices.Equal(uris, wantURIs) {
		t.Fatalf("listed resources = %v, want %v", uris, wantURIs)
	}

	garbage, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: GuideGarbageAuditURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(garbage.Contents) != 1 {
		t.Fatalf("garbage resource contents = %d, want 1", len(garbage.Contents))
	}
	for _, want := range []string{
		"Garbage audit", "ohya purge --marked tags.garbage", "octet_length(e.raw_json) > 65536",
		"AS replay_copies", "GROUP BY s.model", "a.key = 'garbage'", "never run them yourself",
	} {
		if !strings.Contains(garbage.Contents[0].Text, want) {
			t.Fatalf("garbage guide misses %q", want)
		}
	}

	analytics, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: GuideAnalyticsReviewURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(analytics.Contents) != 1 {
		t.Fatalf("analytics resource contents = %d, want 1", len(analytics.Contents))
	}
	for _, want := range []string{
		"SELECT DISTINCT model FROM sessions", "SELECT DISTINCT device_id FROM sessions",
		"session_token_usage", "a.writer_id = 'dev1'",
	} {
		if !strings.Contains(analytics.Contents[0].Text, want) {
			t.Fatalf("analytics guide misses %q", want)
		}
	}

	if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ohya://guides/does-not-exist"}); err == nil {
		t.Fatal("reading an unknown guide URI succeeded, want an error")
	}
}

func TestInitializeReportsBuildVersion(t *testing.T) {
	session := connect(t, memory.Options{WriterID: "dev1"})
	info := session.InitializeResult().ServerInfo
	if info == nil {
		t.Fatal("initialize result carries no serverInfo")
	}
	if info.Name != "ohya" {
		t.Fatalf("serverInfo name = %q, want ohya", info.Name)
	}
	version, _, _, _ := buildinfo.Identity()
	if info.Version != version {
		t.Fatalf("serverInfo version = %q, want the build version %q that ohya version prints", info.Version, version)
	}
}

func TestServerReturnsMeterInStructuredAndTextContent(t *testing.T) {
	session := connect(t, memory.Options{WriterID: "dev1"})

	res := call(t, session, `SELECT id, text FROM events ORDER BY id`)
	var payload memory.Result
	if err := redecode(res, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OutputBytes != 55 || payload.ElapsedMS < 0 {
		t.Fatalf("mcp structured payload = %+v", payload)
	}
	if len(res.Content) == 0 {
		t.Fatal("mcp result has no text content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("mcp content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &obj); err != nil {
		t.Fatalf("decode mcp text content %q: %v", tc.Text, err)
	}
	if _, ok := obj["elapsed_ms"]; !ok {
		t.Fatalf("mcp text content lacks elapsed_ms: %s", tc.Text)
	}
	if got, ok := obj["output_bytes"].(float64); !ok || int(got) != 55 {
		t.Fatalf("mcp text content output_bytes = %v (%s), want 55", obj["output_bytes"], tc.Text)
	}

	emptyRes := call(t, session, `SELECT id FROM events WHERE id > 99`)
	var emptyPayload memory.Result
	if err := redecode(emptyRes, &emptyPayload); err != nil {
		t.Fatal(err)
	}
	if emptyPayload.OutputBytes != 0 || emptyPayload.ElapsedMS < 0 {
		t.Fatalf("mcp empty payload = %+v", emptyPayload)
	}
}

const ingestAgeSlackSeconds = 5

func TestSQLToolResultCarriesTheIngestState(t *testing.T) {
	observeDir := filepath.Join(t.TempDir(), "observe")
	session := connect(t, memory.Options{WriterID: "dev1", ObserveDir: observeDir})
	const id = "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(observeDir, id), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	progress := observe.IngestProgress{LastCompletedAtMS: now.UnixMilli(), FailedSources: 1}
	snapshot := observe.Snapshot{
		FormatVersion: observe.SnapshotFormatVersion,
		Instance: observe.Instance{
			InstanceID:  id,
			PID:         os.Getpid(),
			Roles:       []string{string(observe.RoleIngest)},
			StartWallMS: now.Add(-time.Minute).UnixMilli(),
		},
		UptimeMS:       int64(time.Minute / time.Millisecond),
		SampledWallMS:  now.UnixMilli(),
		Counters:       map[string]uint64{},
		IngestProgress: &progress,
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(observeDir, id, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	res := call(t, session, `SELECT count(*) AS n FROM events`)
	var payload memory.Result
	if err := redecode(res, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Ingest == nil || payload.Ingest.State != observe.IngestFresh || payload.Ingest.AgeSeconds == nil {
		t.Fatalf("mcp structured content holds ingest %+v; want state %s with an age", payload.Ingest, observe.IngestFresh)
	}
	if age := *payload.Ingest.AgeSeconds; age > ingestAgeSlackSeconds {
		t.Fatalf("mcp structured content holds ingest age %d; want 0 to %d", age, ingestAgeSlackSeconds)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("mcp content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	for label, ingest := range map[string]*observe.Ingest{"structured": payload.Ingest, "text": decodeTextIngest(t, tc.Text)} {
		if ingest == nil || ingest.State != observe.IngestFresh || ingest.Progress == nil || *ingest.Progress != progress {
			t.Fatalf("MCP %s content holds ingest %+v, want fresh with progress %+v", label, ingest, progress)
		}
	}
}

func decodeTextIngest(t *testing.T, text string) *observe.Ingest {
	t.Helper()
	var result memory.Result
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode MCP text content: %v", err)
	}
	return result.Ingest
}

func TestQueryRedactionServesThroughTheMcpTool(t *testing.T) {
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	hub, readers := memorytest.SeededHub(t)
	secretText := "ANTHROPIC_API_KEY=sk-ant-api03-" + strings.Repeat("C", 40)
	if _, err := hub.Writer().Exec(
		`INSERT INTO events(id,session_id,source_id,source_offset,time_ms,kind,role,text,raw_json)
		 VALUES(3,'claude:dev1:sess-1','src-1',100,3000,'message','user',?,'{}')`, secretText); err != nil {
		t.Fatal(err)
	}
	server := New(memory.New(readers, hub, memory.Options{WriterID: "dev1"}), memory.Options{WriterID: "dev1"}, false)
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "redact-test", Version: "v0"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: ToolName, Arguments: map[string]any{"query": "SELECT text FROM events WHERE id = 3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload memory.Result
	if err := redecode(result, &payload); err != nil {
		t.Fatal(err)
	}
	got, _ := payload.Rows[0][0].(string)
	if strings.Contains(got, "sk-ant-") {
		t.Fatalf("tool result still holds the key: %q", got)
	}
	if !strings.Contains(got, "ANTHROPIC_API_KEY="+secrets.Marker("anthropic-api-key")) {
		t.Fatalf("tool result = %q; want the kept name and the marker", got)
	}
	if payload.Redactions != 1 {
		t.Fatalf("redactions = %d; want 1", payload.Redactions)
	}
}

func TestUsageRecordsClientFromMCPInitialize(t *testing.T) {
	sink := &memorytest.UsageRecorder{}
	hub, readers := memorytest.SeededHub(t)
	server := New(memory.New(readers, hub, memory.Options{WriterID: "dev1", Usage: sink}),
		memory.Options{WriterID: "dev1"}, false)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "2.1.280"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })

	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      ToolName,
		Arguments: map[string]any{"query": "SELECT count(*) FROM events"},
	}); err != nil {
		t.Fatal(err)
	}
	record := onlyUsageRecord(t, sink, 1)
	if record.Client != observe.UsageClientClaudeCode {
		t.Fatalf("client = %s, want claude-code from initialize", record.Client)
	}
	if record.ClientVersion != "2.1" {
		t.Fatalf("client_version = %s, want 2.1", record.ClientVersion)
	}
	if record.Path != observe.UsagePathLocal || record.Tool != observe.UsageToolSQL {
		t.Fatalf("path/tool = %s/%s", record.Path, record.Tool)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}

	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: AnnotateToolName,
		Arguments: map[string]any{"operations": []any{
			map[string]any{"op": "upsert", "event_id": 1, "namespace": "t", "key": "mcp", "value": 1},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	record = onlyUsageRecord(t, sink, 2)
	if record.Tool != observe.UsageToolAnnotate || record.Client != observe.UsageClientClaudeCode {
		t.Fatalf("tool/client = %s/%s", record.Tool, record.Client)
	}
}

func onlyUsageRecord(t *testing.T, sink *memorytest.UsageRecorder, want int) observe.UsageRecord {
	t.Helper()
	records := sink.Records()
	if len(records) != want {
		t.Fatalf("usage records = %d, want %d: %+v", len(records), want, records)
	}
	return records[want-1]
}

type oversizedResultBackend struct {
	result memory.Result
}

func (b oversizedResultBackend) Query(_ context.Context, _ string) (memory.Result, error) {
	return b.result, nil
}

func (b oversizedResultBackend) AnnotateAs(_ context.Context, _ string, _ json.RawMessage) (store.AnnotateResult, error) {
	return store.AnnotateResult{}, nil
}

func TestServerCapsOversizedBackendResult(t *testing.T) {
	backend := oversizedResultBackend{
		result: memory.Result{
			Columns:     []string{"text"},
			Rows:        [][]any{{strings.Repeat("a", 30)}, {strings.Repeat("b", 30)}, {strings.Repeat("c", 30)}},
			RowCount:    3,
			OutputBytes: 102,
		},
	}
	opts := memory.Options{WriterID: "dev1", MaxOutputBytes: 70}
	server := New(backend, opts, false)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })

	result := call(t, session, "SELECT text FROM events")
	var payload memory.Result
	if err := redecode(result, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Truncated || payload.TruncationReason != memory.TruncationReasonBytes {
		t.Fatalf("payload = %+v, want byte_limit truncation", payload)
	}
	if payload.RowCount != 2 || payload.OutputBytes > opts.MaxOutputBytes || payload.Hint == "" {
		t.Fatalf("payload = %+v, want 2 rows <= %d bytes with hint", payload, opts.MaxOutputBytes)
	}
}
