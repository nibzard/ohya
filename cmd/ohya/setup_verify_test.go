package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/setup"
	"github.com/nibzard/ohya/internal/store"
)

const failingSetupQuery = "fixture: the database of this server rejects every query"

type failingQueryBackend struct{}

func (failingQueryBackend) Query(context.Context, string) (memory.Result, error) {
	return memory.Result{}, errors.New(failingSetupQuery)
}

func (failingQueryBackend) AnnotateAs(context.Context, string, json.RawMessage) (store.AnnotateResult, error) {
	return store.AnnotateResult{}, errors.New("annotations are unavailable")
}

func runChildMcpFail() error {
	return mcpserver.Run(context.Background(), mcpserver.New(failingQueryBackend{}, memory.Options{}, false))
}

func TestSetupVerifiesRealMemoryTools(t *testing.T) {
	dir := t.TempDir()
	command := setup.Command{Command: os.Args[0], Args: []string{"child-run", "mcp", "--db", filepath.Join(dir, "hub.db"), "--state", dir}}
	if err := setup.VerifyCommand(context.Background(), command); err == nil {
		t.Fatal("verified the memory tools although the database does not exist")
	}
	hub, err := store.Open(context.Background(), filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()
	if err := setup.VerifyCommand(context.Background(), command); err != nil {
		t.Fatal(err)
	}
	command.Args = []string{"child-run", "version"}
	if err := setup.VerifyCommand(context.Background(), command); err == nil {
		t.Fatal("accepted a command that does not serve MCP")
	}
	command.Args = []string{"child-mcp-fail"}
	err = setup.VerifyCommand(context.Background(), command)
	if err == nil || !strings.Contains(err.Error(), failingSetupQuery) {
		t.Fatalf("verification of a server that lists the tools and fails the setup query = %v; want the failure of the query %q", err, failingSetupQuery)
	}
}
