package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/replica"
	"github.com/nibzard/ohya/internal/store"
)

type stubRemoteAnnotator struct {
	failWith error
	calls    int
}

func (s *stubRemoteAnnotator) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	s.calls++
	if s.failWith != nil {
		return store.AnnotateResult{}, s.failWith
	}
	return store.AnnotateResult{Applied: 1}, nil
}

type failingTransportBackend struct{}

func (failingTransportBackend) Query(ctx context.Context, query string) (memory.Result, error) {
	return memory.Result{}, hubsync.ErrTransport
}

func setupCLIFakeReplica(t *testing.T, hubID, token string) (*httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	srcDir := t.TempDir()
	dbPath := filepath.Join(srcDir, "hub.db")
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.RegisterSource(ctx, "src-r1", "dev-1", "codex", "/tmp/s1.jsonl"); err != nil {
		hub.Close()
		t.Fatal(err)
	}
	if _, err := hub.Ingest(ctx, store.Batch{
		SourceID: "src-r1",
		DeviceID: "dev-1",
		Events: []store.Event{{
			Offset:        0,
			End:           3,
			NativeID:      "nat-1",
			Kind:          "message",
			Role:          "user",
			Repo:          "github.com/org/repo",
			Prompt:        "replica test",
			Text:          "local replica searchable memory",
			RawJSON:       "{}",
			HasTime:       true,
			TimeMS:        1500,
			ParserVersion: 1,
		}},
	}); err != nil {
		hub.Close()
		t.Fatal(err)
	}
	hub.Close()
	snapPath := filepath.Join(srcDir, "seed.db")
	if err := store.Backup(ctx, dbPath, snapPath, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	dbSum := sha256.Sum256(raw)
	enc, _ := zstd.NewWriter(nil)
	comp := enc.EncodeAll(raw, nil)
	enc.Close()
	compSum := sha256.Sum256(comp)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/replica/"+hubID+"/seed" {
			w.Header().Set("X-Hub-ID", hubID)
			w.Header().Set("X-Generation", "1")
			w.Header().Set("X-Format-Version", "1")
			w.Header().Set("X-Schema-Version", "1")
			w.Header().Set("X-Position", "1")
			w.Header().Set("X-Committed-At-MS", "2000")
			w.Header().Set("X-Payload-SHA256", hex.EncodeToString(compSum[:]))
			w.Header().Set("X-DB-SHA256", hex.EncodeToString(dbSum[:]))
			_, _ = w.Write(comp)
			return
		}
		if r.URL.Path == "/v1/replica/"+hubID+"/deltas" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hub_id": hubID, "generation": 1, "format_version": 1, "schema_version": 1,
				"from_position": 1, "to_position": 1, "deltas": []any{},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, snapPath
}

func TestReplicaCLIWorkflowRecallAndMCPBackend(t *testing.T) {
	srv, _ := setupCLIFakeReplica(t, "hub-cli-1", "ohya_rep_cli")
	repDir := t.TempDir()

	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-1", "--token", "ohya_rep_cli", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}

	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("replica sync: %v (%s)", err, stdout.String())
	}
	var syncEnv struct {
		Data replica.SyncResult `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &syncEnv); err != nil {
		t.Fatalf("decode sync json: %v", err)
	}
	if syncEnv.Data.Action != "seeded" || syncEnv.Data.State.HubID != "hub-cli-1" {
		t.Fatalf("unexpected sync result: %+v", syncEnv.Data)
	}

	srv.Close()

	stdout.Reset()
	if err := run([]string{"replica", "status", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("replica status offline: %v", err)
	}
	var stEnv struct {
		Data struct {
			HubID      string `json:"hub_id"`
			Generation uint64 `json:"generation"`
			Ready      bool   `json:"ready"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &stEnv); err != nil {
		t.Fatal(err)
	}
	if stEnv.Data.HubID != "hub-cli-1" || stEnv.Data.Generation != 1 || !stEnv.Data.Ready {
		t.Fatalf("unexpected replica status: %+v", stEnv.Data)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runSQLCommand([]string{"--replica", "--state", repDir, "SELECT id, repo FROM sessions"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("sql --replica: %v (%s)", err, stdout.String())
	}
	wantSessID := store.SessionID("dev-1", "codex", "nat-1")
	if !strings.Contains(stderr.String(), "serving from local replica") || !strings.Contains(stdout.String(), wantSessID) {
		t.Fatalf("expected freshness banner and %s output, stdout=%q stderr=%q", wantSessID, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"search", "--replica", "--state", repDir, "searchable"}, &stdout, &stderr); err != nil {
		t.Fatalf("search --replica: %v", err)
	}
	if !strings.Contains(stdout.String(), wantSessID) {
		t.Fatalf("expected search hit %s, got %q", wantSessID, stdout.String())
	}

	var fbOut, fbErr bytes.Buffer
	res, err := recallQueryWithFallback(context.Background(), failingTransportBackend{}, recallTarget{
		remote:     true,
		replicaDir: repDir,
	}, "SELECT count(*) FROM sessions", &fbErr, false)
	if err != nil || res.RowCount != 1 {
		t.Fatalf("expected offline fallback query to succeed cleanly, got res=%+v err=%v", res, err)
	}
	if !strings.Contains(fbErr.String(), "falling back to local read-only replica") {
		t.Fatalf("expected fallback warning on stderr, got %q", fbErr.String())
	}
	_ = fbOut

	joinDir := t.TempDir()
	b, closeB, err := openReplicaMCPBackend(repDir, joinDir, memory.Options{})
	if err != nil {
		t.Fatalf("openReplicaMCPBackend: %v", err)
	}
	defer closeB()

	qRes, err := b.Query(context.Background(), "SELECT count(*) FROM events")
	if err != nil || qRes.RowCount != 1 || qRes.Source != "replica" || qRes.ReplicaAgeSeconds == nil {
		t.Fatalf("replicaMCPBackend Query = (%+v, %v), want source=replica and non-nil age", qRes, err)
	}
	if _, err := b.AnnotateAs(context.Background(), "w1", json.RawMessage(`{"operations":[]}`)); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected explicit read-only annotate error when unpaired, got %v", err)
	}

	stub := &stubRemoteAnnotator{}
	b.remote = stub
	annRes, err := b.AnnotateAs(context.Background(), "w1", json.RawMessage(`{"operations":[]}`))
	if err != nil || annRes.Applied != 1 || stub.calls != 1 {
		t.Fatalf("expected annotate pass-through to primary, got (%+v, %v, calls=%d)", annRes, err, stub.calls)
	}

	stub.failWith = errors.New("dial timeout")
	if _, err := b.AnnotateAs(context.Background(), "w1", json.RawMessage(`{"operations":[]}`)); err == nil || !strings.Contains(err.Error(), "primary hub unreachable") {
		t.Fatalf("expected explicit offline annotate error, got %v", err)
	}
	_ = time.Second
	_ = io.Discard
}
