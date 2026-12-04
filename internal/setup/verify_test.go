package setup

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nibzard/ohya/internal/mcpserver"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

type verifyQuery func(context.Context, string) (memory.Result, error)

func (q verifyQuery) Query(ctx context.Context, sql string) (memory.Result, error) {
	return q(ctx, sql)
}

func (verifyQuery) AnnotateAs(context.Context, string, json.RawMessage) (store.AnnotateResult, error) {
	return store.AnnotateResult{}, errors.New("annotations are unavailable")
}

func TestVerifySetupQueryRetriesTemporaryErrors(t *testing.T) {
	var calls atomic.Int32
	session := setupQuerySession(t, func(context.Context, string) (memory.Result, error) {
		switch calls.Add(1) {
		case 1:
			return memory.Result{}, mcpserver.ErrOpening
		case 2:
			return memory.Result{}, memory.ErrBusy
		default:
			return memory.Result{Columns: []string{"ohya_setup_check"}, Rows: [][]any{{1}}}, nil
		}
	})
	if err := verifySetupQuery(t.Context(), session); err != nil || calls.Load() != 3 {
		t.Fatalf("verification = %v after %d calls", err, calls.Load())
	}
}

func TestVerifySetupQueryKeepsPermanentError(t *testing.T) {
	session := setupQuerySession(t, func(context.Context, string) (memory.Result, error) {
		return memory.Result{}, errors.New("unexpected schema version")
	})
	if err := verifySetupQuery(t.Context(), session); err == nil || !strings.Contains(err.Error(), "unexpected schema version") {
		t.Fatalf("verification = %v; want the tool diagnostic", err)
	}
}

func setupQuerySession(t *testing.T, query verifyQuery) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server := mcpserver.New(query, memory.Options{}, false)
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "setup-test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}
