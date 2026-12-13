package hubsync

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe/observertest"
)

type helloAuth struct {
	alwaysAuthorized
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
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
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
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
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
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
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
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	const idleTimeout = 600 * time.Millisecond
	const interval = 100 * time.Millisecond
	obs := observertest.New()
	s := startEndpoint(t, db, auth, Options{Remote: engine, IdleTimeout: idleTimeout, Observer: obs})

	var dials atomic.Int32
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1", RemoteSessionOptions{KeepaliveInterval: interval})
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("initial query: %v", err)
	}
	keepalives := int(2*idleTimeout/interval) + 1
	awaitCondition(t, fmt.Sprintf("the hub to authorize %d keepalives, which need two idle timeouts", keepalives), func() bool {
		return obs.Counter("hub_authorization", "ok") >= uint64(1+keepalives)
	})
	s.awaitDeviceSessions(deviceB, 1)
	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("query after two idle timeouts: %v", err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("session dialed %d times; want 1 warm connection kept alive", got)
	}
}

func TestRemoteSessionWithoutKeepaliveReleasesAnIdleConnection(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	s := startEndpoint(t, db, auth, Options{Remote: engine, IdleTimeout: 120 * time.Millisecond})

	var dials atomic.Int32
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "cred-1", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("initial query: %v", err)
	}
	s.awaitDeviceSessions(deviceB, 0)
	if _, err := session.Query(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("query after the hub closed the idle connection: %v", err)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("session dialed %d times; want 2: the hub closes the idle connection and the next query reconnects", got)
	}
}

func TestRemoteSessionDropsClientAfterFailedRetry(t *testing.T) {
	dials := 0
	retryClosed := make(chan error, 1)
	session := NewRemoteSession(func(ctx context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		dials++
		dial := dials
		t.Cleanup(func() { server.Close() })
		go func() {
			defer server.Close()
			if _, _, err := ReadAuthFrame(server); err != nil {
				return
			}
			frame, err := ReadFrame(server)
			if err != nil || frame.Query == nil {
				return
			}
			switch dial {
			case 1:
				return
			case 2:
				_, err := server.Read(make([]byte, 1))
				retryClosed <- err
			default:
				_ = WriteQueryResult(server, memory.Result{
					Columns: []string{"n"}, Rows: [][]any{{int64(1)}}, RowCount: 1,
				})
			}
		}()
		return client, nil
	}, "cred-1", RemoteSessionOptions{})
	session.timeout = time.Second
	t.Cleanup(func() { session.Close() })

	if _, err := session.Query(context.Background(), "SELECT 1"); err == nil {
		t.Fatal("Query unexpectedly succeeded after two transport errors")
	}
	select {
	case err := <-retryClosed:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("retry connection read = %v, want EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session did not close the failed retry connection")
	}
	res, err := session.Query(context.Background(), "SELECT 1")
	if err != nil || res.RowCount != 1 || dials != 3 {
		t.Fatalf("query after failed retry = %+v, %v, dials = %d", res, err, dials)
	}
}

func writeOversizedResultHead(w io.Writer) error {
	head := []byte{markerQueryResult, ProtocolVersion}
	head = binary.BigEndian.AppendUint32(head, uint32(MaxQueryResultBytes+1))
	_, err := w.Write(head)
	return err
}

func TestRemoteSessionDropsADesyncedConnectionAfterAnOversizedResult(t *testing.T) {
	fresh := memory.Result{Columns: []string{"n"}, Rows: [][]any{{int64(1)}}, RowCount: 1}
	stale := memory.Result{Columns: []string{"stale"}, Rows: [][]any{{int64(99)}}, RowCount: 1}
	for _, tc := range []struct {
		name               string
		restAfterNextFrame bool
	}{
		{name: "hub keeps sending the oversized reply"},
		{name: "hub sends the rest of the reply after the next request", restAfterNextFrame: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dials atomic.Int32
			session := NewRemoteSession(func(ctx context.Context) (net.Conn, error) {
				client, server := net.Pipe()
				dial := dials.Add(1)
				t.Cleanup(func() { server.Close() })
				go func() {
					defer server.Close()
					if _, _, err := ReadAuthFrame(server); err != nil {
						return
					}
					headSent := false
					for {
						frame, err := ReadFrame(server)
						if err != nil || frame.Query == nil {
							return
						}
						if dial != 1 {
							if err := WriteQueryResult(server, fresh); err != nil {
								return
							}
							continue
						}
						if headSent {
							_ = WriteQueryResult(server, stale)
							return
						}
						headSent = true
						if err := writeOversizedResultHead(server); err != nil {
							return
						}
						if tc.restAfterNextFrame {
							continue
						}
						chunk := make([]byte, 64<<10)
						for {
							if _, err := server.Write(chunk); err != nil {
								return
							}
						}
					}
				}()
				return client, nil
			}, "cred-1", RemoteSessionOptions{})
			session.timeout = time.Second
			t.Cleanup(func() { session.Close() })

			if _, err := session.Query(context.Background(), "SELECT 1"); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("oversized result err = %v; want ErrTooLarge", err)
			}
			res, err := session.Query(context.Background(), "SELECT 1")
			if err != nil || len(res.Columns) != 1 || res.Columns[0] != "n" || res.RowCount != 1 {
				t.Fatalf("query after the oversized result = %+v, %v; want the fresh result", res, err)
			}
			if got := dials.Load(); got != 2 {
				t.Fatalf("session dialed %d times; want a fresh connection after the oversized result", got)
			}
		})
	}
}

func TestConnAliveDetectsClosedAndUnsolicitedStreams(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	br := bufio.NewReader(client)
	if !ConnAlive(client, br) {
		t.Fatal("open idle TCP connection reads as dead")
	}

	if _, err := server.Write([]byte("X")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for ConnAlive(client, br) {
		if time.Now().After(deadline) {
			t.Fatal("connection with unsolicited byte stays alive")
		}
		time.Sleep(time.Millisecond)
	}

	buffered := bufio.NewReader(strings.NewReader("leftover"))
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	if ConnAlive(c1, buffered) {
		t.Fatal("buffered leftover bytes report alive")
	}
	if !ConnAlive(c1, nil) {
		t.Fatal("open idle pipe reports dead")
	}
	c2.Close()
	if ConnAlive(c1, nil) {
		t.Fatal("closed pipe reports alive")
	}
}

type opRecordingConn struct {
	net.Conn
	mu  sync.Mutex
	ops []string
}

func (c *opRecordingConn) Read(p []byte) (int, error) {
	c.record("read")
	return c.Conn.Read(p)
}

func (c *opRecordingConn) Write(p []byte) (int, error) {
	c.record("write")
	return c.Conn.Write(p)
}

func (c *opRecordingConn) record(op string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, op)
}

func (c *opRecordingConn) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ops := c.ops
	c.ops = nil
	return ops
}

func TestRemoteSessionProbesOnlyAnIdleConnection(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	engine := memory.New(readers, db, memory.Options{WriterID: "hub"})
	auth := &helloAuth{secret: "cred-1", device: deviceB}
	s := startEndpoint(t, db, auth, Options{Remote: engine})

	var conns []*opRecordingConn
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", s.addr)
			if err != nil {
				return nil, err
			}
			rc := &opRecordingConn{Conn: c}
			conns = append(conns, rc)
			return rc, nil
		}, "cred-1", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })

	ctx := context.Background()
	if _, err := session.Query(ctx, "SELECT 1"); err != nil {
		t.Fatalf("first query: %v", err)
	}
	conns[0].take()
	if _, err := session.Query(ctx, "SELECT 1"); err != nil {
		t.Fatalf("warm query: %v", err)
	}
	if ops := conns[0].take(); len(ops) == 0 || ops[0] != "write" {
		t.Fatalf("warm query ops = %v; want the request written before any read", ops)
	}

	session.mu.Lock()
	session.lastUsed = time.Now().Add(-probeAfterIdle)
	session.mu.Unlock()
	if _, err := session.Query(ctx, "SELECT 1"); err != nil {
		t.Fatalf("query after idle: %v", err)
	}
	if ops := conns[0].take(); len(ops) == 0 || ops[0] != "read" {
		t.Fatalf("idle query ops = %v; want an alive probe read before the request", ops)
	}
	if len(conns) != 1 {
		t.Fatalf("session dialed %d times; want 1 for a live connection", len(conns))
	}
}
