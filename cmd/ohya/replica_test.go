package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/memory/memorytest"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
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

type cliFakeReplica struct {
	mu          sync.Mutex
	hubID       string
	token       string
	hubPath     string
	comp        []byte
	compSum     [32]byte
	dbSum       [32]byte
	committedMS int64
	deltaStatus int
	deltaCode   string
	seedStatus  int
	stallSeed   bool
	seedStarted chan struct{}
}

func (f *cliFakeReplica) setDeltas(status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deltaStatus, f.deltaCode = status, code
}

func (f *cliFakeReplica) setCommitted(ms int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.committedMS = ms
}

func setupCLIFakeReplica(t *testing.T, hubID, token string) (*cliFakeReplica, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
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

	f := &cliFakeReplica{hubID: hubID, token: token, hubPath: dbPath, committedMS: 2000,
		seedStarted: make(chan struct{}, 1)}
	f.publish(t)
	srv := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *cliFakeReplica) publish(t *testing.T) {
	t.Helper()
	snapPath := filepath.Join(t.TempDir(), "seed.db")
	if err := store.Backup(context.Background(), f.hubPath, snapPath, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := zstd.NewWriter(nil)
	comp := enc.EncodeAll(raw, nil)
	enc.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dbSum, f.comp, f.compSum = sha256.Sum256(raw), comp, sha256.Sum256(comp)
}

func (f *cliFakeReplica) addEvent(t *testing.T, offset int64, text string) {
	t.Helper()
	ctx := context.Background()
	hub, err := store.Open(ctx, f.hubPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if _, err := hub.Ingest(ctx, store.Batch{
		SourceID: "src-r1",
		DeviceID: "dev-1",
		Events: []store.Event{{
			Offset:        offset,
			End:           offset + 3,
			NativeID:      "nat-1",
			Kind:          "message",
			Role:          "user",
			Text:          text,
			RawJSON:       "{}",
			ParserVersion: 1,
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *cliFakeReplica) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v1/replica/"+f.hubID+"/seed" {
		if f.seedStatus != 0 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(f.seedStatus)
			return
		}
		w.Header().Set("X-Hub-ID", f.hubID)
		w.Header().Set("X-Generation", "1")
		w.Header().Set("X-Format-Version", "1")
		w.Header().Set("X-Schema-Version", "1")
		w.Header().Set("X-Position", "1")
		w.Header().Set("X-Committed-At-MS", strconv.FormatInt(f.committedMS, 10))
		w.Header().Set("X-Payload-SHA256", hex.EncodeToString(f.compSum[:]))
		w.Header().Set("X-DB-SHA256", hex.EncodeToString(f.dbSum[:]))
		if f.stallSeed {
			f.mu.Unlock()
			_, _ = w.Write(f.comp[:len(f.comp)/2])
			w.(http.Flusher).Flush()
			f.seedStarted <- struct{}{}
			<-r.Context().Done()
			f.mu.Lock()
			return
		}
		_, _ = w.Write(f.comp)
		return
	}
	if r.URL.Path == "/v1/replica/"+f.hubID+"/deltas" {
		if f.deltaStatus != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.deltaStatus)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"synthetic"}}`, f.deltaCode)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hub_id": f.hubID, "generation": 1, "format_version": 1, "schema_version": 1,
			"from_position": 1, "to_position": 1, "deltas": []any{},
		})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func TestReplicaCLIWorkflowRecallAndMCPBackend(t *testing.T) {
	_, srv := setupCLIFakeReplica(t, "hub-cli-1", "ohya_rep_cli")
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
	}, "SELECT count(*) FROM sessions")
	if err != nil || res.RowCount != 1 {
		t.Fatalf("expected offline fallback query to succeed cleanly, got res=%+v err=%v", res, err)
	}
	if res.Source != "replica" || res.ReplicaAgeSeconds == nil {
		t.Fatalf("expected the fallback result to name the replica and its age, got res=%+v", res)
	}
	printFallbackWarning(&fbErr, repDir, res)
	if !strings.Contains(fbErr.String(), "falling back to local read-only replica") {
		t.Fatalf("expected fallback warning on stderr, got %q", fbErr.String())
	}
	_ = fbOut

	joinDir := t.TempDir()
	b, closeB, err := openReplicaMCPBackend(repDir, joinDir, nil, memory.Options{})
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

func TestReplicaReadersServeTheFunctionsOfTheStore(t *testing.T) {
	_, srv := setupCLIFakeReplica(t, "hub-cli-functions", "ohya_rep_cli")
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-functions", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica sync: %v (%s)", err, stdout.String())
	}
	const word = "認証処理"
	const query = "SELECT cjk_bigrams('" + word + "') AS bigrams"
	want := store.CJKBigrams(word)

	stdout.Reset()
	stderr.Reset()
	if err := runSQLCommand([]string{"--replica", "--state", repDir, query}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("sql --replica with a function of the store: %v (%s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("sql --replica printed %q, want the bigrams %q", stdout.String(), want)
	}

	cmd := exec.Command(os.Args[0], "child-mcp", "--replica", "--state", repDir, "--observe", "off")
	session := connectMcpProcess(t, cmd)
	result := callSql(t, session, query)
	if result.IsError {
		t.Fatalf("mcp --replica with a function of the store: %+v", result)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), want) {
		t.Fatalf("mcp --replica returned %s, want the bigrams %q", raw, want)
	}
}

func openDeletedReplicaFiles(dir string) []string {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil
	}
	var links []string
	for _, e := range entries {
		link, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.Contains(link, dir) && strings.HasSuffix(link, "(deleted)") {
			links = append(links, link)
		}
	}
	return links
}

func TestReplicaMCPBackendServesTheFileOfTheLastPublish(t *testing.T) {
	fake, srv := setupCLIFakeReplica(t, "hub-cli-publish", "ohya_rep_cli")
	fake.setCommitted(time.Now().Add(-time.Hour).UnixMilli())
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-publish", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("first replica sync: %v (%s)", err, stdout.String())
	}
	backend, closeBackend, err := openReplicaMCPBackend(repDir, t.TempDir(), nil, memory.Options{})
	if err != nil {
		t.Fatalf("openReplicaMCPBackend: %v", err)
	}
	defer closeBackend()
	serve := func() (events int, age int64) {
		t.Helper()
		res, err := backend.Query(context.Background(), "SELECT count(*) FROM events")
		if err != nil || res.RowCount != 1 || len(res.Rows[0]) != 1 || res.ReplicaAgeSeconds == nil {
			t.Fatalf("query = (%+v, %v), want one row and an age", res, err)
		}
		return int(res.Rows[0][0].(int64)), *res.ReplicaAgeSeconds
	}
	if events, age := serve(); events != 1 || age < 3000 {
		t.Fatalf("after the first sync the server serves %d events at age %ds, want 1 event older than 3000 s", events, age)
	}

	fake.addEvent(t, 3, "the event of the second publish")
	fake.publish(t)
	fake.setCommitted(time.Now().UnixMilli())
	fake.setDeltas(http.StatusGone, "delta_history_expired")
	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil || !strings.HasPrefix(stdout.String(), "action=reseeded") {
		t.Fatalf("second replica sync: %v (%s)", err, stdout.String())
	}
	events, age := serve()
	if events != 2 || age > 60 {
		t.Fatalf("after the second publish the server serves %d events at age %ds, want 2 events at the age of the new file", events, age)
	}
	if runtime.GOOS == "linux" {
		if links := openDeletedReplicaFiles(repDir); len(links) != 0 {
			t.Fatalf("the server keeps the file of the earlier publish open: %v", links)
		}
	}
}

type gatedBackend struct {
	recallBackend
	entered chan struct{}
	proceed chan struct{}
}

func (g gatedBackend) Query(ctx context.Context, query string) (memory.Result, error) {
	close(g.entered)
	<-g.proceed
	return g.recallBackend.Query(ctx, query)
}

func TestReplicaMCPBackendKeepsTheEarlierFileForARunningQuery(t *testing.T) {
	fake, srv := setupCLIFakeReplica(t, "hub-cli-running", "ohya_rep_cli")
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-running", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("first replica sync: %v (%s)", err, stdout.String())
	}
	backend, closeBackend, err := openReplicaMCPBackend(repDir, t.TempDir(), nil, memory.Options{})
	if err != nil {
		t.Fatalf("openReplicaMCPBackend: %v", err)
	}
	defer closeBackend()

	entered, proceed := make(chan struct{}), make(chan struct{})
	backend.mu.Lock()
	backend.reader.engine = gatedBackend{backend.reader.engine, entered, proceed}
	backend.mu.Unlock()
	type answer struct {
		res memory.Result
		err error
	}
	first := make(chan answer, 1)
	go func() {
		res, err := backend.Query(context.Background(), "SELECT count(*) FROM events")
		first <- answer{res, err}
	}()
	select {
	case <-entered:
	case got := <-first:
		t.Fatalf("the first query ended before it read the file: %v", got.err)
	case <-time.After(time.Minute):
		t.Fatal("the first query did not reach the reader")
	}

	fake.addEvent(t, 3, "the event of the second publish")
	fake.publish(t)
	fake.setCommitted(time.Now().UnixMilli())
	fake.setDeltas(http.StatusGone, "delta_history_expired")
	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil || !strings.HasPrefix(stdout.String(), "action=reseeded") {
		t.Fatalf("second replica sync: %v (%s)", err, stdout.String())
	}
	second, err := backend.Query(context.Background(), "SELECT count(*) FROM events")
	if err != nil || second.RowCount != 1 || second.Rows[0][0] != int64(2) {
		t.Fatalf("the query after the publish = (%+v, %v), want the 2 events of the new file", second, err)
	}
	close(proceed)
	got := <-first
	if got.err != nil || got.res.RowCount != 1 || got.res.Rows[0][0] != int64(1) {
		t.Fatalf("the query that ran during the publish = (%+v, %v), want the 1 event of the file it started with", got.res, got.err)
	}
	if runtime.GOOS == "linux" {
		if links := openDeletedReplicaFiles(repDir); len(links) != 0 {
			t.Fatalf("the server keeps the file of the earlier publish open after its last query: %v", links)
		}
	}
}

func TestReplicaMCPBackendRecordsTheAnnotateOfTheDevice(t *testing.T) {
	repDir := t.TempDir()
	seed, err := store.Open(t.Context(), filepath.Join(repDir, "replica.db"))
	if err != nil {
		t.Fatal(err)
	}
	seed.Close()
	hub, err := store.Open(t.Context(), seedRecallDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	joinDir := serveRecallHub(t, hub, &memorytest.UsageRecorder{}, memory.Options{}, hubsync.Options{})
	usage := &memorytest.UsageRecorder{}
	metrics := observertest.New()
	backend, closeBackend, err := openReplicaMCPBackend(repDir, joinDir, tcpDialOverride, memory.Options{Usage: usage, Observer: metrics})
	if err != nil {
		t.Fatalf("openReplicaMCPBackend: %v", err)
	}
	defer closeBackend()

	annotate := func(operations string) error {
		t.Helper()
		res, err := backend.AnnotateAs(t.Context(), "", json.RawMessage(operations))
		if err == nil && res.Applied != 1 {
			t.Fatalf("annotate %s applied %d operations, want 1", operations, res.Applied)
		}
		return err
	}
	if err := annotate(`{"operations":[{"op":"upsert","event_id":2,"namespace":"tags","key":"replica-mark","value":1}]}`); err != nil {
		t.Fatalf("annotate through the replica backend: %v", err)
	}
	if err := annotate(`{"operations":[{"op":"upsert","event_id":9999,"namespace":"tags","key":"missing","value":1}]}`); err == nil {
		t.Fatal("the hub accepted an annotate for an unknown event")
	}

	records := usage.Records()
	if len(records) != 2 {
		t.Fatalf("the device wrote %d usage records for two annotate calls, want 2: %+v", len(records), records)
	}
	for i, want := range []string{observe.UsageOutcomeOK, observe.UsageOutcomeRejected} {
		record := records[i]
		if record.Tool != observe.UsageToolAnnotate || record.Path != observe.UsagePathRemote || record.Outcome != want {
			t.Fatalf("record %d holds tool %s, path %s, and outcome %s; want annotate, remote, and %s", i, record.Tool, record.Path, record.Outcome, want)
		}
		if record.DeviceID != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("record %d names device %q, want the paired device", i, record.DeviceID)
		}
		if err := record.Validate(); err != nil {
			t.Fatalf("record %d is invalid: %v", i, err)
		}
		if got := metrics.Counter("sql_requests", observe.UsageToolAnnotate, want); got != 1 {
			t.Fatalf("the device counts %d annotate calls with outcome %s, want 1", got, want)
		}
	}
}

func TestMCPReplicaAnnotateWritesADeviceSideUsageRecord(t *testing.T) {
	if os.Getenv("CI") != "" && runtime.GOOS == "darwin" {
		t.Skip("darwin CI: the pinned transport's macOS runtime behavior is unverified (backlog T046)")
	}
	if testing.Short() {
		t.Skip("end-to-end stack test")
	}
	t.Parallel()
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub-state")
	hubDB := filepath.Join(dir, "hub", "hub.db")
	devState := filepath.Join(dir, "dev-state")
	claudeRoot := filepath.Join(dir, "claude-projects")
	if err := os.MkdirAll(claudeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "claude-code", "main-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeRoot, "session.jsonl"), fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	const wantEvents = 16

	regionFile := writeDERPRegionFile(t, startLocalDERP(t))
	_, serveLog, _, _ := startServeChild(t, hubDB, hubState, regionFile)
	code := inviteCode(t, hubState)
	_, joinLog := startJoinChild(t, devState, claudeRoot, code)
	waitForEvents(t, hubDB, wantEvents, serveLog, joinLog)

	root := filepath.Join(dir, "replica-root")
	replicaDir := filepath.Join(root, "replica")
	joinDir := filepath.Join(root, "join")
	for _, p := range []string{replicaDir, joinDir} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seed, err := store.Open(t.Context(), filepath.Join(replicaDir, "replica.db"))
	if err != nil {
		t.Fatal(err)
	}
	seed.Close()
	for _, name := range []string{device.CredentialFileName, device.HubAddressFileName} {
		data, err := os.ReadFile(filepath.Join(devState, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(joinDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command(os.Args[0], "child-mcp", "--replica", "--state", replicaDir)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	session := connectMcpProcess(t, cmd)
	result := callAnnotate(t, session, `[{"op":"upsert","event_id":1,"namespace":"e2e","key":"replica-proof","value":{"status":"annotated"}}]`)
	if result.IsError {
		t.Fatalf("annotate through ohya mcp --replica failed: %+v", result)
	}
	if raw, _ := json.Marshal(result.StructuredContent); !strings.Contains(string(raw), `"applied":1`) {
		t.Fatalf("annotate through ohya mcp --replica returned %s, want applied 1", raw)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("ohya mcp --replica exited with %v after the client closed the connection; stderr:\n%s", err, stderr.String())
	}

	records, err := readUsageRecords(replicaDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("ohya mcp --replica wrote %d device-side usage records for one annotate call, want 1: %+v", len(records), records)
	}
	record := records[0]
	if record.Tool != observe.UsageToolAnnotate || record.Path != observe.UsagePathRemote || record.Outcome != observe.UsageOutcomeOK {
		t.Fatalf("device-side record holds tool %s, path %s, and outcome %s; want annotate, remote, and ok", record.Tool, record.Path, record.Outcome)
	}
	if record.DeviceID != readDeviceID(t, devState) {
		t.Fatalf("device-side record names device %q, want the joined device %q", record.DeviceID, readDeviceID(t, devState))
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("device-side record is invalid: %v", err)
	}
}

func TestReplicaCLISyncReportsTheReasonOfAReseed(t *testing.T) {
	fake, srv := setupCLIFakeReplica(t, "hub-cli-reason", "ohya_rep_cli")
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-reason", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil || !strings.HasPrefix(stdout.String(), "action=seeded ") {
		t.Fatalf("first replica sync: %v (%s)", err, stdout.String())
	}
	cases := []struct {
		name   string
		status int
		code   string
		want   string
	}{
		{"the code of the server", http.StatusGone, "delta_history_expired", "delta_history_expired"},
		{"a status without a code", http.StatusConflict, "", "status_409"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.setDeltas(c.status, c.code)
			stdout.Reset()
			if err := run([]string{"replica", "sync", "--state", repDir}, &stdout, &stderr); err != nil {
				t.Fatalf("replica sync: %v (%s)", err, stdout.String())
			}
			if line := strings.TrimSpace(stdout.String()); !strings.HasPrefix(line, "action=reseeded hub=hub-cli-reason ") || !strings.HasSuffix(line, " reason="+c.want) {
				t.Fatalf("text output = %q, want a reseed with reason %s", line, c.want)
			}
			stdout.Reset()
			if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
				t.Fatalf("replica sync --json: %v (%s)", err, stdout.String())
			}
			var env struct {
				Data struct {
					Action string `json:"action"`
					Reason string `json:"reason"`
				} `json:"data"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
				t.Fatalf("decode sync json: %v", err)
			}
			if env.Data.Action != "reseeded" || env.Data.Reason != c.want {
				t.Fatalf("json output = %s, want a reseed with reason %s", stdout.String(), c.want)
			}
		})
	}

	fake.setDeltas(0, "")
	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("replica sync without deltas: %v (%s)", err, stdout.String())
	}
	if strings.Contains(stdout.String(), `"reason"`) || !strings.Contains(stdout.String(), `"action":"up_to_date"`) {
		t.Fatalf("a sync with no reseed prints no reason: %s", stdout.String())
	}
}

func TestReplicaSyncReportsItsFailuresByClass(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
		hint string
	}{
		{"a full disk",
			fmt.Errorf("replica: sync: %w", replica.ErrDiskSpace),
			"insufficient_disk_space", "free space on the disk of the replica directory, or sync into a --state directory on a disk with more space"},
		{"a server that sends nothing",
			fmt.Errorf("replica: seed: %w", replica.ErrStalled),
			"replica_stalled", "check the connection to the server, then run the sync again"},
		{"a token that the server refuses",
			&replica.StatusError{Op: "GET seed", Status: http.StatusForbidden, Code: "forbidden", Body: "{}"},
			"replica_unauthorized", "request a new replica token, run ohya replica enroll with it, then run the sync again"},
		{"an answer of the server that ends the sync",
			&replica.StatusError{Op: "GET seed", Status: http.StatusNotFound, Code: "seed_unavailable", Body: "{}"},
			"replica_server_error", "the message has the status and the code of the server; check the server, then run the sync again"},
		{"a seed that the server did not prepare",
			fmt.Errorf("replica: wait: %w within 30m0s", replica.ErrSeedPending),
			"replica_seed_pending", "check the hub and the control plane on the server, then run the sync again"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code, hint := jsonClassOf(c.err); code != c.code || hint != c.hint {
				t.Fatalf("code %q with hint %q; want %q with %q", code, hint, c.code, c.hint)
			}
		})
	}

	t.Run("another sync of the same replica", func(t *testing.T) {
		_, srv := setupCLIFakeReplica(t, "hub-cli-busy", "ohya_rep_cli")
		repDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-busy", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
			t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
		}
		lock, err := os.OpenFile(filepath.Join(repDir, "replica.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		stdout.Reset()
		if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err == nil {
			t.Fatalf("a sync beside another sync succeeded: %s", stdout.String())
		}
		want := `"error":{"code":"replica_sync_in_progress","message":`
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("json output = %s, want the class replica_sync_in_progress", stdout.String())
		}
		if _, err := os.Stat(replica.DBPath(repDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused sync touched the replica (err = %v)", err)
		}
	})
}

func TestReplicaSyncReportsTheAnswersOfTheServer(t *testing.T) {
	fake, srv := setupCLIFakeReplica(t, "hub-cli-server", "ohya_rep_cli")
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-server", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("first sync: %v (%s)", err, stdout.String())
	}

	cases := []struct {
		name   string
		status int
		code   string
		want   string
	}{
		{"a token that the server refuses", http.StatusUnauthorized, "unauthorized", "replica_unauthorized"},
		{"an error of the server", http.StatusInternalServerError, "internal_error", "replica_server_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.setDeltas(c.status, c.code)
			stdout.Reset()
			if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err == nil {
				t.Fatalf("the sync succeeded: %s", stdout.String())
			}
			if !strings.Contains(stdout.String(), `"code":"`+c.want+`"`) || !strings.Contains(stdout.String(), fmt.Sprintf("status %d", c.status)) {
				t.Fatalf("json output = %s, want the class %s and the status %d of the server", stdout.String(), c.want, c.status)
			}
		})
	}
}

func TestReplicaSyncChildStopsOnInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("process test")
	}
	fake, srv := setupCLIFakeReplica(t, "hub-cli-signal", "ohya_rep_cli")
	repDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-cli-signal", "--token", "ohya_rep_cli", "--state", repDir}, &stdout, &stderr); err != nil {
		t.Fatalf("replica enroll: %v (%s)", err, stdout.String())
	}
	outPath := filepath.Join(t.TempDir(), "child-stdout")
	errPath := filepath.Join(t.TempDir(), "child-stderr")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	errFile, err := os.Create(errPath)
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()

	fake.mu.Lock()
	fake.stallSeed = true
	fake.mu.Unlock()
	child := exec.Command(os.Args[0], "child-run", "replica", "sync", "--state", repDir, "--json")
	child.Stdout, child.Stderr = outFile, errFile
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	select {
	case <-fake.seedStarted:
	case <-time.After(60 * time.Second):
		t.Fatalf("the child did not ask for the seed; stderr: %s", readTestFile(t, errPath))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(replica.DBPath(repDir) + ".staging"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no staging file while the seed transfers; stderr: %s", readTestFile(t, errPath))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := child.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("the interrupted sync exited with %v, want exit code 1; stderr: %s", err, readTestFile(t, errPath))
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the sync did not stop within 30 s of SIGINT; stderr: %s", readTestFile(t, errPath))
	}
	if out := readTestFile(t, outPath); !strings.Contains(out, `"code":"interrupted"`) {
		t.Fatalf("stdout of the interrupted sync = %s, want the class interrupted", out)
	}
	if out := readTestFile(t, errPath); !strings.Contains(out, "interrupted; run the sync again; it continues from the last published state") || strings.Contains(out, "panic") {
		t.Fatalf("stderr of the interrupted sync = %q", out)
	}
	requireNoReplicaFiles(t, repDir)

	fake.mu.Lock()
	fake.stallSeed = false
	fake.mu.Unlock()
	stdout.Reset()
	if err := run([]string{"replica", "sync", "--state", repDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("replica sync after the interrupt: %v (%s)", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), `"action":"seeded"`) {
		t.Fatalf("sync after the interrupt = %s", stdout.String())
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func requireNoReplicaFiles(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"replica.db", "replica_state.json", "replica.db.staging", "replica.answer.staging", "replica_state.json.next"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is there after the interrupt (err = %v)", name, err)
		}
	}
}

func TestReplicaRejectsAStrayArgument(t *testing.T) {
	state := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"enroll", []string{"replica", "enroll", "--endpoint", "https://cloud.example.com", "--hub-id", "hub-1", "--token", "ohya_rep_x", "--state", state, "stray"}},
		{"sync", []string{"replica", "sync", "--state", state, "stray"}},
		{"status", []string{"replica", "status", "--state", state, "stray"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := cliMain(tc.args, &stdout, &stderr)
			if code != 2 || stdout.Len() > 0 {
				t.Fatalf("%v exited with %d and stdout %q; want 2 and no output", tc.args, code, stdout.String())
			}
			if !strings.Contains(stderr.String(), `unexpected argument "stray"`) {
				t.Fatalf("%v printed %q; want the unexpected-argument message", tc.args, stderr.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(state, "replica_config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused enroll wrote the replica configuration: %v", err)
	}
}
