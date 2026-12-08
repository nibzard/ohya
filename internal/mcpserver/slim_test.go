package mcpserver

import (
	"context"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectWithOptions(t *testing.T, o memory.Options, slimSchema bool) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	hub, readers := memorytest.SeededHub(t)
	server := New(memory.New(readers, hub, o), o, slimSchema)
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

func TestSlimServerPromptBudgetAndResources(t *testing.T) {
	const releaseWriterID = "0123456789abcdef0123456789abcdef"
	const maxSlimToolBytes = 2200
	const maxSlimUpfrontBytes = 3300

	session := connectWithOptions(t, memory.Options{WriterID: releaseWriterID}, true)
	ctx := context.Background()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sqlTool, annotateTool *mcp.Tool
	for _, tl := range tools.Tools {
		switch tl.Name {
		case ToolName:
			sqlTool = tl
		case AnnotateToolName:
			annotateTool = tl
		}
	}
	if sqlTool == nil || annotateTool == nil {
		t.Fatalf("tool list = %v, want both sql and annotate", tools.Tools)
	}

	if got := len(sqlTool.Description); got > maxSlimToolBytes {
		t.Fatalf("slim sql description = %d bytes, want <= %d", got, maxSlimToolBytes)
	}
	upfront := len(MemoryInstructions) + len(sqlTool.Description) + len(annotateTool.Description)
	if upfront > maxSlimUpfrontBytes {
		t.Fatalf("slim upfront MCP prompt = %d bytes, want <= %d (instructions=%d sql=%d annotate=%d)",
			upfront, maxSlimUpfrontBytes, len(MemoryInstructions), len(sqlTool.Description), len(annotateTool.Description))
	}
	t.Logf("slim prompt bytes: instructions=%d sql=%d annotate=%d total=%d",
		len(MemoryInstructions), len(sqlTool.Description), len(annotateTool.Description), upfront)

	for _, want := range []string{
		"SELECT or read-only PRAGMA",
		"truncated",
		"truncation_reason",
		"[redacted:",
		"redactions",
		"ohya purge",
		releaseWriterID,
		"sessions",
		"events",
		"events_settled",
		"sessions_settled",
		"duplicate_of IS NULL",
		"filter duplicate_of IS NULL.",
		"with duplicates",
		"idle >=10m",
		"events_fts",
		"events_cjk_fts",
		"cjk_bigrams",
		"workspaces",
		"sources",
		"session_token_usage",
		"event_annotations",
		"schema_migrations",
		"repo = host/path",
		"NULL",
		"*_ms",
		"datetime(col/1000,'unixepoch')",
		"LIKE",
		"count(*)",
		"5s deadline",
		"sum(event_count)",
		`'"auth-refresh"'`,
		"sqlite_master",
		"PRAGMA table_info",
		"EXPLAIN QUERY PLAN",
		"Keep results compact",
		"substr()",
		"first_prompt",
		GuideRecipesURI,
		GuideGarbageAuditURI,
		GuideAnalyticsReviewURI,
	} {
		if !strings.Contains(sqlTool.Description, want) {
			t.Fatalf("slim sql description misses %q:\n%s", want, sqlTool.Description)
		}
	}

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
	wantURIs := []string{GuideAnalyticsReviewURI, GuideGarbageAuditURI, GuideRecipesURI}
	if !slices.Equal(uris, wantURIs) {
		t.Fatalf("slim listed resources = %v, want %v", uris, wantURIs)
	}

	recipes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: GuideRecipesURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(recipes.Contents) != 1 || recipes.Contents[0].Text != RecipesGuide() {
		t.Fatalf("recipes resource contents mismatch")
	}

	result := call(t, session, `SELECT count(*) AS events FROM events`)
	if result.IsError {
		t.Fatalf("slim server query failed: %+v", result)
	}
}

func TestSlimRecipesGuideRunsVerbatim(t *testing.T) {
	e, _ := openPublishedRecipesHub(t)
	blocks := publishedSQLBlocks(t, GuideRecipesURI, RecipesGuide(), toolDescriptionSQLBlockCount)
	for _, block := range blocks {
		res := runPublishedRecipe(t, e, block)
		if res.Truncated {
			t.Fatalf("recipes guide block truncated (%s):\n%s", res.TruncationReason, block)
		}
		if res.RowCount == 0 {
			t.Fatalf("recipes guide block returned no rows over seeded hub:\n%s", block)
		}
	}
}

func TestServerWithoutSlimSchemaKeepsFullDescription(t *testing.T) {
	o := memory.Options{WriterID: "dev1"}
	session := connectWithOptions(t, o, false)
	ctx := context.Background()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sqlDescription string
	for _, tl := range tools.Tools {
		if tl.Name == ToolName {
			sqlDescription = tl.Description
		}
	}
	if sqlDescription != ToolDescription(o.WithDefaults()) {
		t.Fatalf("sql description without slim schema is not the full description")
	}
	res, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Resources) != 2 {
		t.Fatalf("server without slim schema listed %d resources, want 2", len(res.Resources))
	}
}
