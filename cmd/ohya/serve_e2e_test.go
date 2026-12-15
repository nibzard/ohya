package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tailscale.com/derp/derpserver"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/store"
)

func transportTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ohya-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type childLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *childLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *childLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type childExit struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func watchChild(cmd *exec.Cmd) *childExit {
	x := &childExit{cmd: cmd, done: make(chan struct{})}
	go func() {
		x.err = cmd.Wait()
		close(x.done)
	}()
	return x
}

func (x *childExit) exited() bool {
	select {
	case <-x.done:
		return true
	default:
		return false
	}
}

func (x *childExit) stop(t *testing.T, log *childLog, timeout time.Duration) {
	t.Helper()
	if x.exited() {
		return
	}
	_ = x.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-x.done:
		if x.err != nil {
			t.Errorf("%s exited with %v; stderr:\n%s", strings.Join(x.cmd.Args, " "), x.err, log.String())
		}
	case <-time.After(timeout):
		_ = x.cmd.Process.Kill()
		<-x.done
		t.Errorf("%s did not stop within %s; stderr:\n%s", strings.Join(x.cmd.Args, " "), timeout, log.String())
	}
}

func (x *childExit) kill() {
	if x.exited() {
		return
	}
	_ = x.cmd.Process.Kill()
	<-x.done
}

func (x *childExit) status() string {
	if !x.exited() {
		return "running"
	}
	if x.err == nil {
		return "exit 0"
	}
	return x.err.Error()
}

func stopChild(t *testing.T, cmd *exec.Cmd, stderr *childLog, timeout time.Duration) {
	t.Helper()
	if cmd.Process == nil || cmd.ProcessState != nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("child exited with %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("child did not stop within %s; stderr:\n%s", timeout, stderr.String())
	}
}

func hubCounts(t *testing.T, dbPath string) (events, sessions, annotations int) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []struct {
		sql  string
		dest *int
	}{
		{"SELECT count(*) FROM events", &events},
		{"SELECT count(*) FROM sessions", &sessions},
		{"SELECT count(*) FROM event_annotations", &annotations},
	} {
		if err := db.QueryRow(q.sql).Scan(q.dest); err != nil {
			t.Fatalf("query %q: %v", q.sql, err)
		}
	}
	return events, sessions, annotations
}

func readDeviceID(t *testing.T, stateDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "device.json"))
	if err != nil {
		t.Fatal(err)
	}
	var id struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal(data, &id); err != nil {
		t.Fatal(err)
	}
	return id.DeviceID
}

func e2eCall(t *testing.T, ctx context.Context, session *mcp.ClientSession, tool string, args map[string]any, out any) {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", tool, err)
	}
	if res.IsError {
		t.Fatalf("tool %s errored: %+v", tool, res)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode %s result %s: %v", tool, raw, err)
	}
}

var serveReadyTimeout = 120 * time.Second

const serveReadyLine = "serving devices on the tailcat transport"

func waitServeReady(t *testing.T, ready <-chan string, serveLog *childLog) string {
	t.Helper()
	timer := time.NewTimer(serveReadyTimeout)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-ready:
			if !ok {
				t.Fatalf("serve exited before it was ready; stderr:\n%s", serveLog.String())
			}
			t.Logf("serve: %s", line)
			return line
		case <-timer.C:
			t.Fatalf("serve never became ready; stderr:\n%s", serveLog.String())
		}
	}
}

func drainServeOutput(out io.Reader, log *childLog, ready chan<- string) {
	sc := bufio.NewScanner(out)
	signalled := false
	for sc.Scan() {
		line := sc.Text()
		fmt.Fprintf(log, "%s\n", line)
		if !signalled && strings.Contains(line, serveReadyLine) {
			ready <- line
			signalled = true
		}
	}
	close(ready)
}

func startLocalDERP(t *testing.T) *tailcfg.DERPRegion {
	t.Helper()
	srv := derpserver.New(key.NewNode(), logger.Discard)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the DERP relay: %v", err)
	}
	httpsrv := httptest.NewUnstartedServer(derpserver.Handler(srv))
	httpsrv.Listener.Close()
	httpsrv.Listener = ln
	httpsrv.Config.TLSNextProto = make(map[string]func(*http.Server, *tls.Conn, http.Handler))
	httpsrv.StartTLS()
	t.Cleanup(func() {
		httpsrv.CloseClientConnections()
		httpsrv.Close()
		srv.Close()
	})
	port := httpsrv.Listener.Addr().(*net.TCPAddr).Port
	return &tailcfg.DERPRegion{
		RegionID:   1,
		RegionCode: "ohyatest",
		RegionName: "ohya local test relay",
		Nodes: []*tailcfg.DERPNode{{
			Name:             "ohyatest1",
			RegionID:         1,
			HostName:         "127.0.0.1",
			IPv4:             "127.0.0.1",
			IPv6:             "none",
			DERPPort:         port,
			InsecureForTests: true,
		}},
	}
}

func writeDERPRegionFile(t *testing.T, region *tailcfg.DERPRegion) string {
	t.Helper()
	data, err := json.Marshal(region)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "derp-region.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runChildServe(args []string) error {
	fs := flag.NewFlagSet("child-serve", flag.ContinueOnError)
	db := fs.String("db", "", "hub database path")
	state := fs.String("state", "", "state directory")
	observe := fs.String("observe", "on", "publish observability data: on or off")
	if err := fs.Parse(args); err != nil {
		return err
	}
	observeOn, err := parseObserveFlag(*observe)
	if err != nil {
		return err
	}
	path := os.Getenv("OHYA_TEST_DERP_REGION_FILE")
	if path == "" {
		return errors.New("child-serve needs OHYA_TEST_DERP_REGION_FILE")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	region := &tailcfg.DERPRegion{}
	if err := json.Unmarshal(data, region); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runServe(ctx, serveOptions{
		dbPath:   *db,
		stateDir: *state,
		observe:  observeOn,
		stdout:   os.Stdout,
		region:   region,
	})
}

func startServeChild(t *testing.T, hubDB, hubState, regionFile string, args ...string) (*exec.Cmd, *childLog, string) {
	t.Helper()
	log := &childLog{}
	cmd := exec.Command(os.Args[0], append([]string{"child-serve",
		"--db", hubDB, "--state", hubState}, args...)...)
	cmd.Env = append(os.Environ(), "OHYA_TEST_DERP_REGION_FILE="+regionFile)
	cmd.Stderr = log
	serveOut, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			cmd.Wait()
		}
	})
	ready := make(chan string, 1)
	go drainServeOutput(serveOut, log, ready)
	return cmd, log, waitServeReady(t, ready, log)
}

func inviteCode(t *testing.T, hubState string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runDevicesInvite([]string{"--state", hubState}, &out, os.Stderr); err != nil {
		t.Fatal(err)
	}
	code := strings.SplitN(strings.TrimSpace(out.String()), "\n", 2)[0]
	if _, _, err := parseJoinCode(code); err != nil {
		t.Fatalf("invite printed %q: %v", code, err)
	}
	return code
}

func startJoinChild(t *testing.T, devState, claudeRoot, code string) (*exec.Cmd, *childLog) {
	t.Helper()
	args := []string{
		"child-join",
		"--state", devState,
		"--claude-root", claudeRoot, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", "",
		"--interval", "500ms",
	}
	if code != "" {
		args = append(args, code)
	}
	log := &childLog{}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return cmd, log
}

func waitForEvents(t *testing.T, hubDB string, want int, serveLog, joinLog *childLog) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	for {
		events, _, _ := hubCounts(t, hubDB)
		if events >= want {
			return
		}
		select {
		case <-ctx.Done():
			messages := ""
			if serveLog != nil {
				messages += serveLog.String()
			}
			if joinLog != nil {
				messages += joinLog.String()
			}
			t.Fatalf("joined events never reached the hub (have %d of %d); stderr:\n%s", events, want, messages)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func TestServeChildHelper(t *testing.T) {
	dir := t.TempDir()
	hubDB := os.Getenv("OHYA_TEST_SERVE_HUB_DB")
	if hubDB == "" {
		hubDB = filepath.Join(dir, "hub", "hub.db")
	}
	regionFile := os.Getenv("OHYA_TEST_DERP_REGION_FILE")
	switch os.Getenv("OHYA_TEST_SERVE_CHILD_CASE") {
	case "locked":
		serveReadyTimeout = 500 * time.Millisecond
		startServeChild(t, hubDB, filepath.Join(dir, "state"), regionFile)
	case "dies":
		serveReadyTimeout = 2 * time.Second
		startServeChild(t, hubDB, filepath.Join(dir, "state"), regionFile, "--observe", "bogus")
	}
}

func runServeChildHelper(t *testing.T, hubDB, regionFile, testCase string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestServeChildHelper$")
	cmd.Env = append(os.Environ(),
		"OHYA_TEST_SERVE_CHILD_CASE="+testCase,
		"OHYA_TEST_SERVE_HUB_DB="+hubDB,
		"OHYA_TEST_DERP_REGION_FILE="+regionFile)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the helper must fail when serve cannot become ready (%s); output:\n%s", testCase, out)
	}
	return string(out)
}

func pidsWithCommandLine(needle string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), needle) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func TestStartServeChildStopsAHubThatNeverBecomesReady(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds a leaked child through /proc")
	}
	if testing.Short() {
		t.Skip("end-to-end stack test")
	}
	dir := t.TempDir()
	hubDB := filepath.Join(dir, "hub-locked-for-the-ready-probe", "hub.db")
	if err := os.MkdirAll(filepath.Dir(hubDB), 0o700); err != nil {
		t.Fatal(err)
	}
	hub, err := store.Open(context.Background(), hubDB)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()
	release := holdHubDatabase(t, hubDB)
	regionFile := writeDERPRegionFile(t, startLocalDERP(t))

	out := runServeChildHelper(t, hubDB, regionFile, "locked")
	if !strings.Contains(out, "serve never became ready") {
		t.Fatalf("the helper did not report the ready timeout; output:\n%s", out)
	}
	pids := pidsWithCommandLine(hubDB)
	release()
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	if len(pids) > 0 {
		t.Fatalf("the helper left the serve child %v running after it gave up", pids)
	}
}

func TestWaitServeReadyReportsAServeChildThatExitsAtStart(t *testing.T) {
	regionFile := writeDERPRegionFile(t, startLocalDERP(t))

	out := runServeChildHelper(t, "", regionFile, "dies")
	if !strings.Contains(out, "serve exited before it was ready") {
		t.Fatalf("the helper did not report the early exit; output:\n%s", out)
	}
}

func TestDrainServeOutputKeepsEveryLineAndEndsAtEOF(t *testing.T) {
	var in strings.Builder
	fmt.Fprintf(&in, "ohya: %s (relay region 1 test)\n", serveReadyLine)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&in, "line %d\n", i)
	}
	log := &childLog{}
	ready := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		drainServeOutput(strings.NewReader(in.String()), log, ready)
	}()
	if line := <-ready; !strings.Contains(line, serveReadyLine) {
		t.Fatalf("ready line = %q", line)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the drain of the serve output did not end at EOF")
	}
	if got := log.String(); got != in.String() {
		t.Fatalf("the serve output in the log = %q, want %q", got, in.String())
	}
	if _, ok := <-ready; ok {
		t.Fatal("the ready channel must close at EOF")
	}
}

func TestStartServeChildKeepsItsOutputInTheLog(t *testing.T) {
	skipUnlessTransportE2E(t)
	hubState := filepath.Join(transportTestDir(t), "hub")
	regionFile := writeDERPRegionFile(t, startLocalDERP(t))
	serveCmd, serveLog, ready := startServeChild(t, filepath.Join(hubState, "hub.db"), hubState, regionFile)
	if !strings.Contains(serveLog.String(), ready) {
		t.Fatalf("the log of the serve child must hold its ready line %q; log:\n%s", ready, serveLog.String())
	}
	stopChild(t, serveCmd, serveLog, 30*time.Second)
	if !strings.Contains(serveLog.String(), ready) {
		t.Fatalf("the log of the stopped serve child lost its ready line %q; log:\n%s", ready, serveLog.String())
	}
}

func TestServeJoinEndToEnd(t *testing.T) {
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
	serveCmd, serveLog, _ := startServeChild(t, hubDB, hubState, regionFile)
	code := inviteCode(t, hubState)
	joinCmd, joinLog := startJoinChild(t, devState, claudeRoot, code)
	waitForEvents(t, hubDB, wantEvents, serveLog, joinLog)
	t.Log("joined device's fixture sessions reached the hub")

	savedAddr, err := device.LoadHubAddress(devState)
	if err != nil {
		t.Fatalf("paired device saved no hub address: %v", err)
	}
	if !strings.HasPrefix(savedAddr, "tc") {
		t.Fatalf("saved hub address %q is not a tailcat address", savedAddr)
	}

	mcpCmdFor := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "child-mcp", "--remote", "--state", devState)
		cmd.Stderr = serveLog
		return cmd
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e-client", Version: "v0"}, nil)
	mcpCtx, mcpCancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer mcpCancel()
	session, err := client.Connect(mcpCtx, &mcp.CommandTransport{Command: mcpCmdFor()}, nil)
	if err != nil {
		t.Fatalf("remote mcp connect: %v; serve stderr:\n%s\njoin stderr:\n%s",
			err, serveLog.String(), joinLog.String())
	}
	defer session.Close()

	var count struct {
		Rows [][]any `json:"rows"`
	}
	e2eCall(t, mcpCtx, session, "sql",
		map[string]any{"query": "SELECT count(*) AS n FROM events"}, &count)
	if len(count.Rows) != 1 || fmt.Sprint(count.Rows[0][0]) != fmt.Sprint(wantEvents) {
		t.Fatalf("remote count rows = %+v; want %d events", count.Rows, wantEvents)
	}

	var ann struct {
		Applied   int `json:"applied"`
		Unchanged int `json:"unchanged"`
	}
	e2eCall(t, mcpCtx, session, "annotate", map[string]any{
		"operations": []map[string]any{{
			"op": "upsert", "event_id": 1, "namespace": "e2e", "key": "proof",
			"value": map[string]string{"status": "annotated"},
		}},
	}, &ann)
	if ann.Applied != 1 {
		t.Fatalf("remote annotate applied = %d; want 1", ann.Applied)
	}

	events, sessions, annotations := hubCounts(t, hubDB)
	if events != wantEvents || annotations != 1 {
		t.Fatalf("hub holds %d events, %d sessions, %d annotations; want %d, >=1, 1",
			events, sessions, annotations, wantEvents)
	}
	roDB, err := sql.Open("sqlite3", "file:"+hubDB+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	var writer string
	if err := roDB.QueryRow(`SELECT writer_id FROM event_annotations`).Scan(&writer); err != nil {
		t.Fatal(err)
	}
	if want := readDeviceID(t, devState); writer != want {
		t.Fatalf("annotation writer = %q; want the joined device identity %q", writer, want)
	}

	secondSession, err := client.Connect(mcpCtx, &mcp.CommandTransport{Command: mcpCmdFor()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer secondSession.Close()
	assertRemoteCount := func(remote *mcp.ClientSession, want int) {
		t.Helper()
		e2eCall(t, mcpCtx, remote, "sql",
			map[string]any{"query": "SELECT count(*) AS n FROM events"}, &count)
		if len(count.Rows) != 1 || fmt.Sprint(count.Rows[0][0]) != fmt.Sprint(want) {
			t.Fatalf("remote count = %+v; want %d", count.Rows, want)
		}
	}
	assertRemoteCount(secondSession, wantEvents)
	t.Log("two remote MCP processes serve queries next to the uploader")

	var searchOut bytes.Buffer
	if err := runSearchCommand([]string{"--remote", "--state", devState, "prime"}, &searchOut, io.Discard); err != nil {
		t.Fatalf("remote search: %v; serve stderr:\n%s", err, serveLog.String())
	}
	sessionID := ""
	for _, field := range strings.Fields(searchOut.String()) {
		if strings.HasPrefix(field, "claude-code:") {
			sessionID = field
			break
		}
	}
	if sessionID == "" || !strings.Contains(searchOut.String(), "prime") {
		t.Fatalf("remote search output holds no session id or excerpt:\n%s", searchOut.String())
	}
	var showOut bytes.Buffer
	if err := runShowCommand([]string{"--remote", "--state", devState, sessionID}, &showOut, io.Discard); err != nil {
		t.Fatalf("remote show %s: %v; serve stderr:\n%s", sessionID, err, serveLog.String())
	}
	for _, want := range []string{"Find the highest prime below 20.", "The highest prime below 20 is 19."} {
		if !strings.Contains(showOut.String(), want) {
			t.Fatalf("remote show output lacks %q:\n%s", want, showOut.String())
		}
	}
	t.Log("remote search and show recalled the joined history without a local database")

	appendAndWait := func(uuid string, want int, timeout time.Duration) {
		t.Helper()
		appendFile, err := os.OpenFile(filepath.Join(claudeRoot, "session.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		record := fmt.Sprintf(`{"type":"user","uuid":%q,"sessionId":"00000000-0000-4000-8000-0000000000a1","message":{"role":"user","content":"Append while remote MCP queries the hub."},"timestamp":"2026-11-13T10:00:00Z"}`, uuid)
		_, writeErr := appendFile.WriteString(record + "\n")
		closeErr := appendFile.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append: write %v, close %v", writeErr, closeErr)
		}
		deadline := time.Now().Add(timeout)
		for {
			events, _, _ := hubCounts(t, hubDB)
			if events == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("live append while remote MCP runs: have %d events, want %d", events, want)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	appendAndWait("concurrent-append", wantEvents+1, 30*time.Second)
	assertRemoteCount(session, wantEvents+1)
	assertRemoteCount(secondSession, wantEvents+1)
	t.Log("live append reached the hub while two remote MCP clients stayed connected")

	if err := joinCmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := joinCmd.Wait(); err == nil {
		t.Fatal("killed join exited successfully")
	}
	assertRemoteCount(session, wantEvents+1)
	assertRemoteCount(secondSession, wantEvents+1)
	t.Log("remote MCP kept working after the uploader stopped; each process dials on its own")

	restartedJoin, restartedLog := startJoinChild(t, devState, claudeRoot, "")
	appendAndWait("after-uploader-restart", wantEvents+2, 60*time.Second)
	assertRemoteCount(session, wantEvents+2)
	assertRemoteCount(secondSession, wantEvents+2)

	var revokeOutput bytes.Buffer
	if err := runDevicesRevoke([]string{"--state", hubState, readDeviceID(t, devState)}, &revokeOutput, io.Discard); err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(mcpCtx, &mcp.CallToolParams{
		Name: "sql", Arguments: map[string]any{"query": "SELECT count(*) FROM events"},
	})
	if err != nil || !result.IsError {
		t.Fatalf("revoked remote call: result %+v, err %v", result, err)
	}
	t.Log("revocation still denies remote queries")

	stopChild(t, restartedJoin, restartedLog, 30*time.Second)
	stopChild(t, serveCmd, serveLog, 30*time.Second)
}

func TestServeRefusesReservedDeviceIDs(t *testing.T) {
	skipUnlessTransportE2E(t)
	t.Parallel()
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub-state")
	hubDB := filepath.Join(dir, "hub", "hub.db")
	ingestState := filepath.Join(dir, "ingest-state")
	ingestRoot := filepath.Join(dir, "ingest-claude")
	freshState := filepath.Join(dir, "fresh-state")
	claudeRoot := filepath.Join(dir, "claude-projects")
	for _, d := range []string{filepath.Dir(hubDB), hubState, ingestState, ingestRoot, freshState, claudeRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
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
	serveCmd, serveLog, _ := startServeChild(t, hubDB, hubState, regionFile)
	ingest := startHubChild(t, exec.Command(os.Args[0], "child-run", "ingest", "--once", "--allow-empty",
		"--db", hubDB, "--state", ingestState,
		"--claude-root", ingestRoot, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", ""))
	select {
	case <-ingest.done:
	case <-time.After(60 * time.Second):
		t.Fatal("local ingest on the hub did not exit")
	}
	if ingest.err != nil {
		t.Fatalf("local ingest on the hub exited with %v; output:\n%s", ingest.err, ingest.output())
	}
	if !strings.Contains(ingest.output(), "ohya: imported 0 events from 0 sources") {
		t.Fatalf("local ingest on the hub did not report a completed run; output:\n%s", ingest.output())
	}

	hubID := readDeviceID(t, hubState)
	localID := readDeviceID(t, ingestState)
	if hubID == localID {
		t.Fatal("the hub and its local ingest share one device identity, so the two refusals cannot be told apart")
	}
	code := inviteCode(t, hubState)
	for _, tc := range []struct{ name, deviceID string }{
		{"the hub's own identity", hubID},
		{"a local ingest identity", localID},
	} {
		taker := filepath.Join(dir, "taker-"+tc.deviceID)
		if err := os.MkdirAll(taker, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(taker, device.FileName),
			[]byte(fmt.Sprintf(`{"version":1,"device_id":%q}`, tc.deviceID)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runPairOnly(t, taker, code); err == nil || !strings.Contains(err.Error(), "belongs to the hub or local ingest") {
			t.Fatalf("pairing as %s: err = %v; want the reserved identity refusal", tc.name, err)
		}
		if _, err := os.Stat(filepath.Join(taker, device.CredentialFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pairing as %s saved a credential", tc.name)
		}
	}

	if open := countOpenInvitations(t, hubState); open != 1 {
		t.Fatalf("open invitations = %d after the refused pairings; want the refused code still usable", open)
	}
	if devices := listedDevices(t, hubState); len(devices) != 0 {
		t.Fatalf("devices after the refused pairings = %+v; want none", devices)
	}

	joinCmd, joinLog := startJoinChild(t, freshState, claudeRoot, code)
	waitForEvents(t, hubDB, wantEvents, serveLog, joinLog)
	freshID := readDeviceID(t, freshState)
	if devices := listedDevices(t, hubState); len(devices) != 1 || devices[0].ID != freshID || devices[0].State != "active" {
		t.Fatalf("devices = %+v; want only the fresh device %s", devices, freshID)
	}
	invitations := invitationStates(t, hubState)
	if len(invitations) != 1 || invitations[0].State != "used" || invitations[0].UsedBy != freshID {
		t.Fatalf("invitations = %+v; want the refused code used by %s", invitations, freshID)
	}
	roDB, err := sql.Open("sqlite3", "file:"+hubDB+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer roDB.Close()
	var reserved int
	if err := roDB.QueryRow(`SELECT count(*) FROM sessions WHERE device_id IN (?, ?)`, hubID, localID).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != 0 {
		t.Fatalf("%d sessions exist under the reserved identities; want 0", reserved)
	}
	t.Log("the hub refused its own identity and a local ingest identity; the code still paired a fresh device")

	stopChild(t, joinCmd, joinLog, 30*time.Second)
	stopChild(t, serveCmd, serveLog, 30*time.Second)
}

func listedDevices(t *testing.T, hubState string) []deviceJSON {
	t.Helper()
	var out bytes.Buffer
	if err := runDevicesList([]string{"--state", hubState, "--json"}, &out, os.Stderr); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Data struct {
			Devices []deviceJSON `json:"devices"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	return listed.Data.Devices
}

func TestChildExitReportsTheEndOfWait(t *testing.T) {
	if testing.Short() {
		t.Skip("process test")
	}
	quick := exec.Command(os.Args[0], "child-serve", "--observe", "bogus")
	if err := quick.Start(); err != nil {
		t.Fatal(err)
	}
	quickExit := watchChild(quick)
	deadline := time.Now().Add(30 * time.Second)
	for !quickExit.exited() {
		if time.Now().After(deadline) {
			t.Fatal("the exit of a child that exits at once is never reported")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status := quickExit.status(); status != "exit status 1" {
		t.Fatalf("status of the child that failed its flags = %q", status)
	}

	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	long := exec.Command(os.Args[0], "child-run", "ingest",
		"--db", filepath.Join(dir, "hub.db"), "--state", stateDir, "--allow-empty", "--interval", "50ms",
		"--claude-root", filepath.Join(dir, "projects"), "--codex-root", "", "--pi-root", "",
		"--antigravity-root", "", "--opencode-db", "")
	long.Env = append(os.Environ(), "HOME="+dir)
	log := &childLog{}
	long.Stderr = log
	if err := long.Start(); err != nil {
		t.Fatal(err)
	}
	longExit := watchChild(long)
	t.Cleanup(longExit.kill)
	if !waitForFile(t, filepath.Join(stateDir, "device.json"), 30*time.Second) {
		t.Fatalf("the ingest child never started; stderr:\n%s", log.String())
	}
	if longExit.exited() {
		t.Fatalf("a running child reports as exited: %s", longExit.status())
	}
	stack := &freshnessStack{serveExit: quickExit, joinExit: longExit}
	devices := &freshnessStack{extraDevices: []*extraDevice{{exit: longExit}, {exit: quickExit}}}
	assertExits := func(step, wantStack, wantDevices string) {
		t.Helper()
		if got := stack.exitedChildren(); got != wantStack {
			t.Fatalf("%s: exited stack children = %q, want %q", step, got, wantStack)
		}
		if got := devices.exitedChildren(); got != wantDevices {
			t.Fatalf("%s: exited extra devices = %q, want %q", step, got, wantDevices)
		}
	}
	assertExits("while the join child runs", "serve exit status 1", "device 3 exit status 1")
	longExit.stop(t, log, 30*time.Second)
	if status := longExit.status(); status != "exit 0" {
		t.Fatalf("status of the stopped child = %q; stderr:\n%s", status, log.String())
	}
	assertExits("after the stop", "serve exit status 1; join exit 0", "device 2 exit 0; device 3 exit status 1")
}
