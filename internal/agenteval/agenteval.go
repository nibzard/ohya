package agenteval

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Hub struct {
	Session *mcp.ClientSession
}

func OpenHub(ctx context.Context, client, ohya, dbPath, stateDir string) (Hub, error) {
	cmd := exec.CommandContext(ctx, ohya, "mcp", "--db", dbPath, "--state", stateDir)
	session, err := mcp.NewClient(&mcp.Implementation{Name: client, Version: "0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return Hub{}, fmt.Errorf("connect the %s ohya mcp session: %w", client, err)
	}
	return Hub{Session: session}, nil
}

func (h Hub) Close() error { return h.Session.Close() }

func (h Hub) Query(ctx context.Context, query string) ([][]any, error) {
	result, err := h.Session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "sql",
		Arguments: map[string]any{"query": query},
	})
	if err != nil {
		return nil, err
	}
	if result.IsError {
		return nil, fmt.Errorf("sql tool error: %s", textOf(result))
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Rows [][]any `json:"rows"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Rows, nil
}

func textOf(result *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range result.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

var evidenceRe = regexp.MustCompile(`(?i)evidence"?:?\s*#?\s*(\d+)`)

func CitedEventID(answer string) (int64, bool) {
	matches := evidenceRe.FindAllStringSubmatch(answer, -1)
	if len(matches) == 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(matches[len(matches)-1][1], 10, 64)
	return id, err == nil
}

func ResolveExecutable(name string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		if _, err := exec.LookPath(abs); err != nil {
			return "", err
		}
		return abs, nil
	}
	return exec.LookPath(name)
}
