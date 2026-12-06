package hubsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/mcpserver"
)

type helloAuth struct {
	secret string
	device string
}

func (a *helloAuth) Authenticate(_ context.Context, conn net.Conn) (string, error) {
	hello, _, err := ReadAuthFrame(conn)
	if err != nil {
		return "", err
	}
	if hello == nil || hello.Credential != a.secret {
		return "", fmt.Errorf("hubsync test: unknown credential")
	}
	return a.device, nil
}

func TestRemoteSessionReconnectsAfterHubRestart(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := mcpserver.NewEngine(readers, db.Writer(), mcpserver.EngineOptions{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}

	runHub := func() (string, func()) {
		ep, err := NewEndpoint(db, auth, Options{Remote: engine})
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- ep.Serve(ctx, ln) }()
		return ln.Addr().String(), func() {
			cancel()
			ln.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("endpoint did not stop")
			}
		}
	}

	addr1, stop1 := runHub()
	addr := addr1
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		}, "cred-1", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })

	ctx := context.Background()
	res, err := session.Query(ctx, "SELECT count(*) AS n FROM events")
	if err != nil {
		t.Fatalf("first query: %v", err)
	}
	if res.RowCount != 1 || res.Rows[0][0] == nil || fmt.Sprint(res.Rows[0][0]) != "0" {
		t.Fatalf("first query result = %+v; want one row counting zero events", res)
	}

	stop1()
	addr2, stop2 := runHub()
	defer stop2()
	addr = addr2

	res, err = session.Query(ctx, "SELECT count(*) AS n FROM events")
	if err != nil {
		t.Fatalf("query after hub restart: %v", err)
	}
	if res.RowCount != 1 || fmt.Sprint(res.Rows[0][0]) != "0" {
		t.Fatalf("post-restart result = %+v; want one row counting zero events", res)
	}

	_, err = session.AnnotateAs(ctx, "spoofed-writer", []byte(
		`{"operations":[{"op":"upsert","event_id":1,"namespace":"t","key":"k","value":1}]}`))
	if err == nil {
		t.Fatal("annotate against a missing event succeeded")
	}
}

func TestRemoteSessionRefusesWrongCredential(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := mcpserver.NewEngine(readers, db.Writer(), mcpserver.EngineOptions{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	s := startEndpoint(t, db, auth, Options{Remote: engine})

	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "wrong-credential", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })

	_, err = session.Query(context.Background(), "SELECT 1")
	if !errors.Is(err, ErrRemoteUnauthorized) {
		t.Fatalf("query with a wrong credential err = %v; want ErrRemoteUnauthorized", err)
	}
}

func TestRemoteSessionMapsCodeAuthAfterReconnectRetry(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := mcpserver.NewEngine(readers, db.Writer(), mcpserver.EngineOptions{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	s := startEndpoint(t, db, auth, Options{Remote: engine})

	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("initial query: %v", err)
	}

	auth.secret = "rotated"
	s.ep.closeDevice(deviceB)

	_, err = session.Query(context.Background(), "SELECT 1")
	if !errors.Is(err, ErrRemoteUnauthorized) {
		t.Fatalf("post-revocation retry err = %v; want ErrRemoteUnauthorized", err)
	}
}

func TestRemoteClientCancelsDuringRead(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	go func() {
		buf := make([]byte, 4096)
		_, _ = serverConn.Read(buf)
		<-time.After(5 * time.Second)
	}()

	client := NewRemoteClient(clientConn)
	client.Timeout = 10 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := client.Query(ctx, "SELECT 1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query err = %v; want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("canceled query blocked for %s waiting on read", elapsed)
	}
}

func TestRemoteSessionKeepalivePreventsIdleDisconnect(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := mcpserver.NewEngine(readers, db.Writer(), mcpserver.EngineOptions{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	s := startEndpoint(t, db, auth, Options{Remote: engine, IdleTimeout: 120 * time.Millisecond})

	var dials atomic.Int32
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1", RemoteSessionOptions{KeepaliveInterval: 30 * time.Millisecond})
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("initial query: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("query after idle period: %v", err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("session dialed %d times; want 1 warm connection kept alive", got)
	}
}

func TestRemoteSessionDropsClientAfterFailedRetry(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var dials atomic.Int32
	conn2Closed := make(chan error, 1)
	var wg sync.WaitGroup
	defer wg.Wait()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			seq := dials.Add(1)
			wg.Add(1)
			go func(c net.Conn, n int32) {
				defer wg.Done()
				defer c.Close()
				if _, _, err := ReadAuthFrame(c); err != nil {
					return
				}
				frame, err := ReadFrame(c)
				if err != nil || frame.Query == nil {
					return
				}
				switch n {
				case 1:
					return
				case 2:
					buf := make([]byte, 1)
					_, rerr := c.Read(buf)
					select {
					case conn2Closed <- rerr:
					default:
					}
				default:
					_ = WriteQueryResult(c, mcpserver.Result{
						Columns:  []string{"n"},
						RowCount: 1,
						Rows:     [][]any{{int64(1)}},
					})
				}
			}(conn, seq)
		}
	}()

	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		}, "cred-1", RemoteSessionOptions{})
	session.timeout = 40 * time.Millisecond
	t.Cleanup(func() { session.Close() })

	_, err = session.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("first Query unexpectedly succeeded")
	}

	session.mu.Lock()
	clientAfterFail := session.client
	session.mu.Unlock()
	if clientAfterFail != nil {
		t.Fatalf("session.client = %v after failed retry; want nil", clientAfterFail)
	}

	select {
	case <-conn2Closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for failed retry connection to close")
	}

	res, err := session.Query(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("Query after dropped retry: %v", err)
	}
	if res.RowCount != 1 {
		t.Fatalf("RowCount = %d; want 1", res.RowCount)
	}
	if got := dials.Load(); got != 3 {
		t.Fatalf("dials = %d; want 3 (initial, retry, fresh post-drop)", got)
	}
}
