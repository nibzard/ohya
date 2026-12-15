package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nibzard/ohya/internal/memory"
)

func TestPromptRegistrationAndProgressiveDisclosure(t *testing.T) {
	ctx := context.Background()
	session := connect(t, memory.Options{WriterID: "dev1"})

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sqlDesc, annDesc string
	for _, tl := range tools.Tools {
		switch tl.Name {
		case ToolName:
			sqlDesc = tl.Description
		case AnnotateToolName:
			annDesc = tl.Description
		}
	}
	if len(annDesc) > 550 {
		t.Fatalf("annotate description = %d bytes, want <= 550 after removing duplicate schema/example prose", len(annDesc))
	}
	fullTotal := len(MemoryInstructions) + len(sqlDesc) + len(annDesc)
	t.Logf("full upfront prompt bytes: instructions=%d sql=%d annotate=%d total=%d",
		len(MemoryInstructions), len(sqlDesc), len(annDesc), fullTotal)
	if fullTotal > 8000 {
		t.Fatalf("full upfront prompt = %d bytes > 8000", fullTotal)
	}

	listed, err := session.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*mcp.Prompt{}
	for _, p := range listed.Prompts {
		names[p.Name] = p
	}
	for _, want := range []string{"resume-project", "recall-topic", "garbage-audit"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("ListPrompts missing %q (got %v)", want, listed.Prompts)
		}
	}

	resResume, err := session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "resume-project",
		Arguments: map[string]string{"repo": "github.com/acme/app", "cwd": "/home/agent/wal's", "agent": "antigravity"},
	})
	if err != nil || len(resResume.Messages) != 1 {
		t.Fatalf("GetPrompt(resume-project) = (%+v, %v)", resResume, err)
	}
	resumeText := resResume.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(resumeText, "github.com/acme/app") || !strings.Contains(resumeText, "FROM sessions s WHERE") ||
		!strings.Contains(resumeText, "s.cwd = '/home/agent/wal''s'") || !strings.Contains(resumeText, "s.agent = 'antigravity'") {
		t.Fatalf("resume prompt missing expected SQL: %s", resumeText)
	}

	if _, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: "recall-topic"}); err == nil {
		t.Fatalf("expected error when recall-topic omits required topic")
	}
	resTopic, err := session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "recall-topic",
		Arguments: map[string]string{"topic": "auth-refresh"},
	})
	if err != nil || len(resTopic.Messages) != 1 {
		t.Fatalf("GetPrompt(recall-topic) = (%+v, %v)", resTopic, err)
	}
	topicText := resTopic.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(topicText, "auth-refresh") || !strings.Contains(topicText, "events_fts MATCH") {
		t.Fatalf("recall-topic prompt missing topic/FTS: %s", topicText)
	}

	resAudit, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: "garbage-audit"})
	if err != nil || len(resAudit.Messages) != 1 {
		t.Fatalf("GetPrompt(garbage-audit) = (%+v, %v)", resAudit, err)
	}
	auditText := resAudit.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(auditText, "ohya purge") {
		t.Fatalf("garbage-audit prompt missing purge guidance")
	}

	badAnn, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      AnnotateToolName,
		Arguments: map[string]any{"operations": []map[string]any{{"op": "bogus", "event_id": 1, "namespace": "n", "key": "k"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !badAnn.IsError {
		t.Fatalf("expected error from invalid annotate op")
	}
	var errTxt string
	for _, c := range badAnn.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			errTxt += tc.Text
		}
	}
	if !strings.Contains(errTxt, "Example:") || !strings.Contains(errTxt, `"operations"`) {
		t.Fatalf("annotate error missing reactive example hint: %q", errTxt)
	}
}
