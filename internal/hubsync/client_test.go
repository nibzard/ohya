package hubsync

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

type deadlineTrackingConn struct {
	net.Conn
	mu        sync.Mutex
	deadlines []time.Time
}

func (c *deadlineTrackingConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadlines = append(c.deadlines, t)
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *deadlineTrackingConn) recordedDeadlines() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Time, len(c.deadlines))
	copy(out, c.deadlines)
	return out
}

func TestRemoteClientRoundTripClearsDeadline(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		rawClient, serverConn := net.Pipe()
		defer rawClient.Close()
		defer serverConn.Close()

		tracked := &deadlineTrackingConn{Conn: rawClient}
		client := NewRemoteClient(tracked)
		client.Timeout = time.Second

		go func() {
			frame, err := ReadFrame(serverConn)
			if err != nil || frame.Query == nil {
				return
			}
			_ = WriteQueryResult(serverConn, memory.Result{})
		}()

		_, err := client.Query(context.Background(), "SELECT 1")
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		deadlines := tracked.recordedDeadlines()
		if len(deadlines) < 2 {
			t.Fatalf("recorded deadlines = %v; want set and clear", deadlines)
		}
		if !deadlines[len(deadlines)-1].IsZero() {
			t.Fatalf("last SetDeadline = %v; want zero time", deadlines[len(deadlines)-1])
		}
	})

	t.Run("canceled", func(t *testing.T) {
		rawClient, serverConn := net.Pipe()
		defer rawClient.Close()
		defer serverConn.Close()

		tracked := &deadlineTrackingConn{Conn: rawClient}
		client := NewRemoteClient(tracked)
		client.Timeout = 5 * time.Second

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			_, _ = ReadFrame(serverConn)
			cancel()
		}()

		_, err := client.Query(ctx, "SELECT 1")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Query err = %v; want context.Canceled", err)
		}
		deadlines := tracked.recordedDeadlines()
		if len(deadlines) < 2 {
			t.Fatalf("recorded deadlines = %v; want set and clear", deadlines)
		}
		if !deadlines[len(deadlines)-1].IsZero() {
			t.Fatalf("last SetDeadline = %v; want zero time", deadlines[len(deadlines)-1])
		}
	})
}

type announcingConn struct {
	net.Conn
	writing chan struct{}
	once    sync.Once
}

func (c *announcingConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.writing) })
	return c.Conn.Write(p)
}

func TestRemoteClientReturnsTheEndOfACallerThatStopsARequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"a request above the buffer", strings.Repeat("x", MaxQueryBytes)},
		{"a request inside the buffer", "SELECT 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawClient, serverConn := net.Pipe()
			defer rawClient.Close()
			defer serverConn.Close()

			blocked := &announcingConn{Conn: rawClient, writing: make(chan struct{})}
			client := NewRemoteClient(blocked)
			client.Timeout = 5 * time.Second

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := client.Query(ctx, tc.query)
				done <- err
			}()
			<-blocked.writing
			cancel()

			if err := awaitPairEnd(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("Query err = %v; want context.Canceled: the request stopped because the caller did", err)
			}
		})
	}
}

type capsHub struct {
	addr      string
	refusal   ErrorCode
	mu        sync.Mutex
	offers    []Capabilities
	dials     atomic.Int32
	annotates atomic.Int32
	untold    atomic.Int32
}

func startCapsHub(t *testing.T, refusal ErrorCode) *capsHub {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub := &capsHub{addr: ln.Addr().String(), refusal: refusal}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			hub.dials.Add(1)
			go hub.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return hub
}

func (h *capsHub) offered() []Capabilities {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Capabilities(nil), h.offers...)
}

func (h *capsHub) serve(conn net.Conn) {
	defer conn.Close()
	if _, _, err := ReadAuthFrame(conn); err != nil {
		return
	}
	told := false
	for {
		frame, err := ReadFrame(conn)
		if err != nil {
			return
		}
		switch {
		case frame.Capabilities != nil:
			h.mu.Lock()
			h.offers = append(h.offers, *frame.Capabilities)
			h.mu.Unlock()
			if h.refusal != 0 {
				_ = WriteError(conn, h.refusal, "this hub has no capability frames")
				return
			}
			told = true
			_ = WriteWelcome(conn, *frame.Capabilities)
		case frame.Annotate != nil:
			if h.refusal == 0 && !told {
				h.untold.Add(1)
				return
			}
			h.annotates.Add(1)
			_ = WriteAnnotateResult(conn, store.AnnotateResult{})
		case frame.Query != nil:
			_ = WriteQueryResult(conn, memory.Result{})
		case frame.Diagnostics != nil:
			_ = WriteDiagnosticsReply(conn, RemoteStatus{FormatVersion: DiagnosticsFormatVersion})
		default:
			return
		}
	}
}

func capsSession(t *testing.T, hub *capsHub, opts RemoteSessionOptions) (*remoteUsageSink, *RemoteSession) {
	t.Helper()
	sink := &remoteUsageSink{}
	opts.DeviceID, opts.Usage = deviceB, sink
	session := NewRemoteSession(tcpDialer(hub.addr), "cred-1", opts)
	session.timeout = faultTimeout
	t.Cleanup(func() { session.Close() })
	return sink, session
}

func TestRemoteSessionNegotiatesBeforeItsFirstAnnotateOnAConnection(t *testing.T) {
	hub := startCapsHub(t, 0)
	_, session := capsSession(t, hub, RemoteSessionOptions{KeepaliveInterval: time.Minute})

	if _, err := session.Query(clientContext(), `SELECT 1`); err != nil {
		t.Fatalf("query before the negotiation: %v", err)
	}
	if got := hub.offered(); len(got) != 0 {
		t.Fatalf("capability frames before the first annotate = %d, want 0: a query does not negotiate", len(got))
	}

	for range 2 {
		if _, err := session.AnnotateAs(clientContext(), deviceB, []byte(annotateProbe)); err != nil {
			t.Fatalf("annotate: %v", err)
		}
	}
	if _, err := session.Diagnostics(clientContext()); err != nil {
		t.Fatalf("diagnostics after the negotiation: %v", err)
	}
	session.mu.Lock()
	session.lastUsed = time.Now().Add(-2 * time.Minute)
	session.mu.Unlock()
	session.stepKeepalive()

	offers := hub.offered()
	want := CapRemoteStatus | CapReadOnlyCode
	if len(offers) != 2 {
		t.Fatalf("capability frames = %d, want 2: the negotiation of the first annotate and one keepalive", len(offers))
	}
	for i, offered := range offers {
		if offered != want {
			t.Fatalf("capability frame %d offers %#x, want %#x: the negotiation and the keepalive offer the same capabilities",
				i, uint16(offered), uint16(want))
		}
	}
	if got := hub.annotates.Load(); got != 2 {
		t.Fatalf("annotate frames = %d, want 2", got)
	}
	if got := hub.untold.Load(); got != 0 {
		t.Fatalf("annotate frames before a capability frame = %d, want 0", got)
	}
	if got := hub.dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1", got)
	}
}

func TestRemoteSessionAnnotatesOnAHubWithoutCapabilityFrames(t *testing.T) {
	for _, refusal := range []ErrorCode{CodeMalformed, CodeVersion} {
		t.Run(refusal.String(), func(t *testing.T) {
			hub := startCapsHub(t, refusal)
			sink, session := capsSession(t, hub, RemoteSessionOptions{})

			if _, err := session.AnnotateAs(clientContext(), deviceB, []byte(annotateProbe)); err != nil {
				t.Fatalf("annotate = %v; want the annotate on a new connection without a capability frame", err)
			}
			if got := hub.annotates.Load(); got != 1 {
				t.Fatalf("annotate frames = %d, want 1", got)
			}
			if got := hub.dials.Load(); got != 2 {
				t.Fatalf("dials = %d, want 2: the refused capability frame ends the first connection", got)
			}

			if _, err := session.AnnotateAs(clientContext(), deviceB, []byte(annotateProbe)); err != nil {
				t.Fatalf("second annotate: %v", err)
			}
			if _, err := session.Query(clientContext(), `SELECT 1`); err != nil {
				t.Fatalf("query on the connection without a capability frame: %v", err)
			}
			if _, err := session.Diagnostics(clientContext()); !errors.Is(err, ErrRemoteStatusUnsupported) {
				t.Fatalf("diagnostics on a hub without capability frames = %v; want ErrRemoteStatusUnsupported", err)
			}
			if got := hub.offered(); len(got) != 1 {
				t.Fatalf("capability frames = %d, want 1: the session offers once and then sends plain frames", len(got))
			}
			if got := hub.dials.Load(); got != 2 {
				t.Fatalf("dials after the later calls = %d, want 2", got)
			}
			records := sink.all()
			if len(records) != 3 {
				t.Fatalf("device-side records = %d, want 3: two annotates and one query", len(records))
			}
			for _, record := range records {
				if record.Outcome != observe.UsageOutcomeOK {
					t.Fatalf("record = %+v; want the outcome ok: the refused capability frame is not a failed call", record)
				}
			}
		})
	}
}
