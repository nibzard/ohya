package hubsync

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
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
