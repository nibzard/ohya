package hubsync

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/observe/observertest"
)

const faultTimeout = 150 * time.Millisecond

const unboundedQuery = `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c) SELECT count(*) FROM c`

const annotateProbe = `{"operations":[{"op":"upsert","event_id":1,"namespace":"usage","key":"probe","value":1}]}`

const deadlineRefusal = "execution deadline exceeded (5s per call): context deadline exceeded; narrow the query"

type fakeHub struct {
	addr    string
	replies chan func(net.Conn)
	done    chan struct{}
}

func startFakeHub(t *testing.T) *fakeHub {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub := &fakeHub{addr: ln.Addr().String(), replies: make(chan func(net.Conn), 4), done: make(chan struct{})}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case reply := <-hub.replies:
				go reply(conn)
			default:
				go hub.stall(conn)
			}
		}
	}()
	t.Cleanup(func() {
		close(hub.done)
		_ = ln.Close()
	})
	return hub
}

func (h *fakeHub) stall(conn net.Conn) {
	<-h.done
	_ = conn.Close()
}

func (h *fakeHub) refusal(code ErrorCode, message string) func(net.Conn) {
	return func(conn net.Conn) {
		_ = WriteError(conn, code, message)
		<-h.done
		_ = conn.Close()
	}
}

func (h *fakeHub) raw(reply []byte) func(net.Conn) {
	return func(conn net.Conn) {
		_, _ = conn.Write(reply)
		<-h.done
		_ = conn.Close()
	}
}

func (h *fakeHub) disconnect(conn net.Conn) { _ = conn.Close() }

func tcpDialer(addr string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
}

type unwritableConn struct{ net.Conn }

func (unwritableConn) Write([]byte) (int, error) { return 0, errors.New("send queue full") }

type writableOnceConn struct {
	net.Conn
	writes int
}

func (c *writableOnceConn) Write(p []byte) (int, error) {
	c.writes++
	if c.writes > 1 {
		return 0, errors.New("send queue full")
	}
	return c.Conn.Write(p)
}

type passedDeadline struct{ context.Context }

func (passedDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

type closingConn struct {
	net.Conn
	closes int
}

func (c *closingConn) Close() error {
	c.closes++
	return c.Conn.Close()
}

func faultSession(t *testing.T, dial func(context.Context) (net.Conn, error)) (*remoteUsageSink, *observertest.Recorder, *RemoteSession) {
	t.Helper()
	sink := &remoteUsageSink{}
	observer := observertest.New()
	session := NewRemoteSession(dial, "cred-1", RemoteSessionOptions{DeviceID: deviceB, Usage: sink, Observer: observer})
	session.timeout = faultTimeout
	t.Cleanup(func() { session.Close() })
	return sink, observer, session
}

func soleRecord(t *testing.T, sink *remoteUsageSink, tool, outcome string) observe.UsageRecord {
	t.Helper()
	records := sink.all()
	if len(records) != 1 {
		t.Fatalf("device-side records = %d, want 1", len(records))
	}
	record := records[0]
	if err := record.Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}
	return checkedRecord(t, record, tool, outcome)
}

func lastRecord(t *testing.T, sink *remoteUsageSink, tool, outcome string) observe.UsageRecord {
	t.Helper()
	records := sink.all()
	if len(records) == 0 {
		t.Fatalf("device-side records = 0, want at least 1")
	}
	return checkedRecord(t, records[len(records)-1], tool, outcome)
}

func checkedRecord(t *testing.T, record observe.UsageRecord, tool, outcome string) observe.UsageRecord {
	t.Helper()
	if err := record.Validate(); err != nil {
		t.Fatalf("record invalid: %v", err)
	}
	if record.Tool != tool || record.Outcome != outcome {
		t.Fatalf("tool and outcome = %s/%s, want %s/%s", record.Tool, record.Outcome, tool, outcome)
	}
	return record
}

func TestRemoteSessionTellsATransportStallFromAHubDeadline(t *testing.T) {
	t.Run("a hub that never answers", func(t *testing.T) {
		hub := startFakeHub(t)
		sink, observer, session := faultSession(t, tcpDialer(hub.addr))

		_, err := session.Query(clientContext(), `SELECT 1`)
		if !errors.Is(err, ErrTransport) || !errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, memory.ErrDeadline) {
			t.Fatalf("a stalled hub = %v; want ErrTransport with the expired connection deadline, and not the SQL deadline", err)
		}
		var perr *Error
		if errors.As(err, &perr) {
			t.Fatalf("a stalled hub = %v; want no error frame from the hub", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTransport)
		if got := observer.Counter("sql_requests", "sql", observe.UsageOutcomeTimeout); got != 0 {
			t.Fatalf("sql_requests(sql,timeout) = %d, want 0: a stalled hub is not an SQL deadline", got)
		}
		if got := observer.Counter("sql_requests", "sql", observe.UsageOutcomeTransport); got != 1 {
			t.Fatalf("sql_requests(sql,transport_error) = %d, want 1", got)
		}
	})

	t.Run("an annotate to a hub that never answers", func(t *testing.T) {
		hub := startFakeHub(t)
		sink, _, session := faultSession(t, tcpDialer(hub.addr))

		_, err := session.AnnotateAs(clientContext(), deviceB, []byte(annotateProbe))
		if !errors.Is(err, ErrTransport) || errors.Is(err, memory.ErrDeadline) {
			t.Fatalf("an annotate to a stalled hub = %v; want ErrTransport and not the SQL deadline", err)
		}
		soleRecord(t, sink, observe.UsageToolAnnotate, observe.UsageOutcomeTransport)
	})

	t.Run("a dial that fails", func(t *testing.T) {
		dials := 0
		sink, _, session := faultSession(t, func(context.Context) (net.Conn, error) {
			dials++
			return nil, errors.New("no route to the hub")
		})

		_, err := session.Query(clientContext(), `SELECT 1`)
		if !errors.Is(err, ErrTransport) || errors.Is(err, memory.ErrDeadline) {
			t.Fatalf("a failed dial = %v; want ErrTransport and not the SQL deadline", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTransport)
		if dials != 1 {
			t.Fatalf("dials = %d, want 1: a failed first dial returns at once, without the retry of an open connection", dials)
		}
	})

	t.Run("a hello that cannot be written", func(t *testing.T) {
		hub := startFakeHub(t)
		dials := 0
		tracked := &closingConn{}
		sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
			dials++
			conn, err := tcpDialer(hub.addr)(ctx)
			if err != nil {
				return nil, err
			}
			tracked.Conn = conn
			return unwritableConn{tracked}, nil
		})

		_, err := session.Query(clientContext(), `SELECT 1`)
		if !errors.Is(err, ErrTransport) || errors.Is(err, memory.ErrDeadline) {
			t.Fatalf("a failed hello = %v; want ErrTransport and not the SQL deadline", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTransport)
		if dials != 1 {
			t.Fatalf("dials = %d, want 1: a failed first hello returns at once, without the retry of an open connection", dials)
		}
		if tracked.closes != 1 {
			t.Fatalf("closes of the connection = %d, want 1: the session closes a connection whose hello failed", tracked.closes)
		}
	})

	t.Run("a request that cannot be flushed", func(t *testing.T) {
		hub := startFakeHub(t)
		dials := 0
		sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
			dials++
			conn, err := tcpDialer(hub.addr)(ctx)
			return &writableOnceConn{Conn: conn}, err
		})

		_, err := session.Query(clientContext(), `SELECT 1`)
		if !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a request that cannot be flushed = %v; want ErrTransport after the retry on a new connection", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTransport)
		if dials != 2 {
			t.Fatalf("dials = %d, want 2: the connection of the failed flush and one reconnect", dials)
		}
	})

	t.Run("a caller that stops waiting", func(t *testing.T) {
		hub := startFakeHub(t)
		dials := 0
		sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
			dials++
			return tcpDialer(hub.addr)(ctx)
		})
		ctx, cancel := context.WithTimeout(clientContext(), 50*time.Millisecond)
		defer cancel()

		_, err := session.Query(ctx, `SELECT 1`)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTransport) || errors.Is(err, memory.ErrDeadline) {
			t.Fatalf("a caller deadline = %v; want the caller's context error alone", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTimeout)
		if dials != 1 {
			t.Fatalf("dials = %d, want 1: the session does not reconnect after the caller's deadline", dials)
		}
	})

	t.Run("a deadline the context has not reported", func(t *testing.T) {
		hub := startUsageSessionHub(t, memory.Options{})
		dials := 0
		sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
			dials++
			return tcpDialer(hub.addr)(ctx)
		})
		if result, err := session.Query(clientContext(), `SELECT count(*) FROM events`); err != nil || result.RowCount != 1 {
			t.Fatalf("query before the deadline = %+v, %v; want the five events of the hub", result, err)
		}

		_, err := session.Query(passedDeadline{Context: clientContext()}, `SELECT count(*) FROM events`)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a deadline the context has not reported = %v; want the caller's deadline alone", err)
		}
		records := sink.all()
		if len(records) != 2 || records[0].Outcome != observe.UsageOutcomeOK || records[1].Outcome != observe.UsageOutcomeTimeout {
			var outcomes []string
			for _, record := range records {
				outcomes = append(outcomes, record.Outcome)
			}
			t.Fatalf("device-side outcomes = %s; want ok, then timeout", strings.Join(outcomes, ", "))
		}
		if dials != 1 {
			t.Fatalf("dials = %d, want 1: the session does not reconnect after the caller's deadline", dials)
		}
	})

	t.Run("a caller that already gave up", func(t *testing.T) {
		hub := startFakeHub(t)
		for _, tc := range []struct {
			name string
			dial func(context.Context) (net.Conn, error)
		}{
			{"a dial that fails", func(context.Context) (net.Conn, error) {
				return nil, errors.New("no route to the hub")
			}},
			{"a hello that cannot be written", func(context.Context) (net.Conn, error) {
				conn, err := tcpDialer(hub.addr)(context.Background())
				return unwritableConn{conn}, err
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dials := 0
				sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
					dials++
					return tc.dial(ctx)
				})
				ctx, cancel := context.WithCancel(clientContext())
				cancel()

				_, err := session.Query(ctx, `SELECT 1`)
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTransport) {
					t.Fatalf("%s after the caller gave up = %v; want the caller's context error alone", tc.name, err)
				}
				soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeCancelled)
				if dials != 1 {
					t.Fatalf("dials = %d, want 1", dials)
				}
			})
		}
	})

	t.Run("a caller that stops waiting while the session reconnects", func(t *testing.T) {
		hub := startFakeHub(t)
		hub.replies <- hub.disconnect
		dials := 0
		sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
			dials++
			if dials == 1 {
				return tcpDialer(hub.addr)(ctx)
			}
			<-ctx.Done()
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		})
		ctx, cancel := context.WithTimeout(clientContext(), 50*time.Millisecond)
		defer cancel()

		_, err := session.Query(ctx, `SELECT 1`)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a caller deadline during the reconnect = %v; want the caller's context error alone", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTimeout)
	})

	t.Run("a caller that stops waiting while the retry waits", func(t *testing.T) {
		hub := startFakeHub(t)
		hub.replies <- hub.disconnect
		hub.replies <- hub.stall
		sink, _, session := faultSession(t, tcpDialer(hub.addr))
		ctx, cancel := context.WithTimeout(clientContext(), 50*time.Millisecond)
		defer cancel()

		_, err := session.Query(ctx, `SELECT 1`)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a caller deadline during the retry = %v; want the caller's context error alone", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTimeout)
	})

	t.Run("a caller that cancels while the retry waits", func(t *testing.T) {
		hub := startFakeHub(t)
		hub.replies <- hub.disconnect
		hub.replies <- hub.stall
		sink, _, session := faultSession(t, tcpDialer(hub.addr))
		ctx, cancel := context.WithCancel(clientContext())
		defer cancel()
		time.AfterFunc(50*time.Millisecond, cancel)

		_, err := session.Query(ctx, `SELECT 1`)
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a caller that cancels = %v; want the caller's context error alone", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeCancelled)
	})

	t.Run("a hub that stops the query at its deadline", func(t *testing.T) {
		sink, observer := &remoteUsageSink{}, observertest.New()
		s := startUsageSessionHub(t, memory.Options{Deadline: 80 * time.Millisecond})
		session, dials := sessionWithDialCounter(t, s, sink, observer)

		_, err := session.Query(clientContext(), unboundedQuery)
		if !errors.Is(err, memory.ErrDeadline) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a hub deadline on the device = %v; want memory.ErrDeadline, not ErrTransport, and no retry", err)
		}
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != CodeDeadline {
			t.Fatalf("a hub deadline on the device = %v; want the error frame with code %v", err, CodeDeadline)
		}
		if got := observer.Counter("sql_requests", "sql", observe.UsageOutcomeTransport); got != 0 {
			t.Fatalf("sql_requests(sql,transport_error) = %d, want 0", got)
		}
		if *dials != 1 {
			t.Fatalf("dials = %d, want 1: the deadline of the hub is its answer and does not run the query again", *dials)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTimeout)
		if result, err := session.Query(clientContext(), `SELECT count(*) FROM events`); err != nil || result.RowCount != 1 {
			t.Fatalf("query after the hub deadline = %+v, %v; want the connection to stay open", result, err)
		}
	})

	t.Run("a hub that stops an annotate at its deadline", func(t *testing.T) {
		sink, observer := &remoteUsageSink{}, observertest.New()
		s := startUsageSessionHub(t, memory.Options{Deadline: time.Nanosecond})
		session, dials := sessionWithDialCounter(t, s, sink, observer)

		_, err := session.AnnotateAs(clientContext(), deviceB, []byte(annotateProbe))
		if !errors.Is(err, memory.ErrDeadline) || errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
			t.Fatalf("a hub deadline on the device = %v; want memory.ErrDeadline, not ErrTransport, and no retry", err)
		}
		soleRecord(t, sink, observe.UsageToolAnnotate, observe.UsageOutcomeTimeout)
		if *dials != 1 {
			t.Fatalf("dials = %d, want 1: the deadline of the hub is its answer and does not run the annotate again", *dials)
		}
	})
}

func TestRemoteSessionPutsTheEndOfACallerBeforeAConnectionFailure(t *testing.T) {
	s := startUsageSessionHub(t, memory.Options{})
	_, session, dials := countedSession(t, s)
	if err := session.call(clientContext(), func(*RemoteClient) error { return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(clientContext())
	defer cancel()
	cancel()

	err := session.call(ctx, func(*RemoteClient) error {
		return fmt.Errorf("hubsync: remote query: %w: read tcp: %w", ErrTransport, os.ErrDeadlineExceeded)
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTransport) {
		t.Fatalf("a connection failure after the caller gave up = %v; want the caller's context error alone", err)
	}
	session.mu.Lock()
	open := session.client != nil
	session.mu.Unlock()
	if open || *dials != 1 {
		t.Fatalf("connection open = %t, dials = %d; want the failed connection dropped and no reconnect", open, *dials)
	}
}

func TestRemoteSessionKeepsABrokenReplyOutOfTheTransportClass(t *testing.T) {
	overBound := []byte{markerQueryResult, ProtocolVersion, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(overBound[2:], uint32(MaxQueryResultBytes)+1)

	t.Run("a reply above its bound", func(t *testing.T) {
		hub := startFakeHub(t)
		hub.replies <- hub.raw(overBound)
		sink, _, session := faultSession(t, tcpDialer(hub.addr))

		_, err := session.Query(clientContext(), `SELECT 1`)
		if !errors.Is(err, ErrTooLarge) || errors.Is(err, ErrTransport) {
			t.Fatalf("a reply above its bound = %v; want ErrTooLarge and not a transport failure", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeRejected)
	})

	t.Run("a reply that is not a query result", func(t *testing.T) {
		hub := startFakeHub(t)
		notAQueryReply := hub.raw([]byte{markerAnnotateRes, ProtocolVersion})
		hub.replies <- notAQueryReply
		hub.replies <- notAQueryReply
		sink, _, session := faultSession(t, tcpDialer(hub.addr))

		_, err := session.Query(clientContext(), `SELECT 1`)
		if errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), "bad query reply marker") {
			t.Fatalf("a reply of another kind = %v; want the protocol error and not a transport failure", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeSQLError)
	})

	t.Run("a credential the device refuses", func(t *testing.T) {
		hub := startFakeHub(t)
		sink := &remoteUsageSink{}
		session := NewRemoteSession(tcpDialer(hub.addr), "", RemoteSessionOptions{DeviceID: deviceB, Usage: sink})
		t.Cleanup(func() { session.Close() })

		_, err := session.Query(clientContext(), `SELECT 1`)
		if errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), "hubsync: hello has an empty credential") {
			t.Fatalf("a refused credential = %v; want the refusal of the device and not a transport failure", err)
		}
		soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeSQLError)
	})
}

func TestRemoteSessionNamesTheStalledAttemptBeforeAHubDeadline(t *testing.T) {
	hub := startFakeHub(t)
	hub.replies <- hub.stall
	hub.replies <- hub.refusal(CodeDeadline, deadlineRefusal)
	sink, _, session := faultSession(t, tcpDialer(hub.addr))

	_, err := session.Query(clientContext(), `SELECT 1`)
	if !errors.Is(err, memory.ErrDeadline) || errors.Is(err, ErrTransport) {
		t.Fatalf("a stall before a hub deadline = %v; want memory.ErrDeadline alone: the retry reached the hub", err)
	}
	stalled := regexp.MustCompile(`^hubsync: deadline: ` + regexp.QuoteMeta(deadlineRefusal) +
		`; the first attempt failed after \d+ms with: hubsync: remote query: ` + regexp.QuoteMeta(ErrTransport.Error()))
	if !stalled.MatchString(err.Error()) {
		t.Fatalf("a stall before a hub deadline = %q; want the hub's refusal and the stalled attempt", err)
	}
	soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeTimeout)
}

func TestRemoteSessionReportsTheDeadlineOfAnOlderHubAsARejection(t *testing.T) {
	hub := startFakeHub(t)
	hub.replies <- hub.refusal(CodeRejected, deadlineRefusal)
	sink, _, session := faultSession(t, tcpDialer(hub.addr))

	_, err := session.Query(clientContext(), `SELECT 1`)
	var perr *Error
	if !errors.As(err, &perr) || perr.Code != CodeRejected {
		t.Fatalf("an older hub's deadline = %v; want its error frame with code %v", err, CodeRejected)
	}
	if errors.Is(err, memory.ErrDeadline) || errors.Is(err, ErrTransport) {
		t.Fatalf("an older hub's deadline = %v; want no deadline and no transport class: the device does not read the message", err)
	}
	soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeRejected)
}

func TestRemoteSessionRetriesOnceAfterATransportFailure(t *testing.T) {
	hub := startFakeHub(t)
	hub.replies <- hub.disconnect
	real := startUsageSessionHub(t, memory.Options{})
	var route func(context.Context) (net.Conn, error)
	sink, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) { return route(ctx) })
	dials := 0
	route = func(ctx context.Context) (net.Conn, error) {
		dials++
		if dials == 1 {
			return tcpDialer(hub.addr)(ctx)
		}
		return tcpDialer(real.addr)(ctx)
	}

	result, err := session.Query(clientContext(), `SELECT count(*) FROM events`)
	if err != nil || result.RowCount != 1 || result.Rows[0][0] != float64(5) {
		t.Fatalf("query after a lost connection = %+v, %v; want the five events of the hub", result, err)
	}
	soleRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeOK)
	if dials != 2 {
		t.Fatalf("dials = %d, want 2: the lost connection and one reconnect", dials)
	}
}

func sessionWithDialCounter(t *testing.T, s *server, sink *remoteUsageSink, observer observe.Observer) (*RemoteSession, *int) {
	t.Helper()
	dials := 0
	session := NewRemoteSession(func(ctx context.Context) (net.Conn, error) {
		dials++
		var d net.Dialer
		return d.DialContext(ctx, "tcp", s.addr)
	}, "cred-1", RemoteSessionOptions{DeviceID: deviceB, Usage: sink, Observer: observer})
	t.Cleanup(func() { session.Close() })
	return session, &dials
}

func countedSession(t *testing.T, s *server) (*remoteUsageSink, *RemoteSession, *int) {
	t.Helper()
	sink := &remoteUsageSink{}
	session, dials := sessionWithDialCounter(t, s, sink, observertest.New())
	return sink, session, dials
}

type refusedRequest struct {
	name   string
	tool   string
	want   []error
	refuse func(context.Context, *RemoteSession) error
}

func refusedRequests() []refusedRequest {
	query := func(sql string) func(context.Context, *RemoteSession) error {
		return func(ctx context.Context, s *RemoteSession) error {
			_, err := s.Query(ctx, sql)
			return err
		}
	}
	annotate := func(request string) func(context.Context, *RemoteSession) error {
		return func(ctx context.Context, s *RemoteSession) error {
			_, err := s.AnnotateAs(ctx, deviceB, []byte(request))
			return err
		}
	}
	return []refusedRequest{
		{"an empty query", observe.UsageToolSQL, []error{memory.ErrEmptyQuery}, query("")},
		{"a query of spaces", observe.UsageToolSQL, []error{memory.ErrEmptyQuery}, query("   ")},
		{"a query with a comment only", observe.UsageToolSQL, []error{memory.ErrEmptyQuery}, query("-- nothing to run")},
		{"a query with two statements", observe.UsageToolSQL, []error{memory.ErrMultipleStatements}, query("SELECT 1; SELECT 2")},
		{"a query with a NUL byte", observe.UsageToolSQL, []error{memory.ErrDenied}, query("SELECT 1\x00")},
		{"a query above its bound", observe.UsageToolSQL, []error{ErrTooLarge, memory.ErrQueryTooLarge}, query(strings.Repeat("a", MaxQueryBytes+1))},
		{"an empty annotate request", observe.UsageToolAnnotate, []error{memory.ErrAnnotateRejected}, annotate("")},
		{"an annotate request above its bound", observe.UsageToolAnnotate, []error{ErrTooLarge}, annotate(strings.Repeat("a", MaxAnnotateRequestBytes+1))},
	}
}

func refusedAlone(err error, want []error) bool {
	if errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "the first attempt failed") {
		return false
	}
	for _, sentinel := range want {
		if !errors.Is(err, sentinel) {
			return false
		}
	}
	return true
}

func TestRemoteSessionRefusesARequestBeforeItConnects(t *testing.T) {
	for _, row := range refusedRequests() {
		t.Run(row.name, func(t *testing.T) {
			dials := 0
			sink, _, session := faultSession(t, func(context.Context) (net.Conn, error) {
				dials++
				return nil, errors.New("no route to the hub")
			})

			if err := row.refuse(clientContext(), session); !refusedAlone(err, row.want) {
				t.Fatalf("%s against a hub that cannot be reached = %v; want the refusal alone", row.name, err)
			}
			soleRecord(t, sink, row.tool, observe.UsageOutcomeRejected)
			if dials != 0 {
				t.Fatalf("dials = %d, want 0: the device refuses the request before it connects", dials)
			}
		})
	}
}

func TestRemoteSessionRefusesARequestAndKeepsItsConnection(t *testing.T) {
	for _, row := range refusedRequests() {
		t.Run(row.name, func(t *testing.T) {
			s := startUsageSessionHub(t, memory.Options{})
			sink, session, dials := countedSession(t, s)

			valid := func() {
				t.Helper()
				if result, err := session.Query(clientContext(), `SELECT count(*) FROM events`); err != nil || result.RowCount != 1 || result.Rows[0][0] != float64(5) {
					t.Fatalf("a valid query around %s = %+v, %v; want the five events of the hub", row.name, result, err)
				}
			}
			valid()
			if err := row.refuse(clientContext(), session); !refusedAlone(err, row.want) {
				t.Fatalf("%s on an open connection = %v; want the refusal alone: no transport failure and no retry", row.name, err)
			}
			lastRecord(t, sink, row.tool, observe.UsageOutcomeRejected)
			valid()
			if *dials != 1 {
				t.Fatalf("dials = %d, want 1: a refused request leaves the open connection in use", *dials)
			}
		})
	}
}

func TestRemoteSessionRefusesARequestWithACanceledCaller(t *testing.T) {
	for _, row := range refusedRequests() {
		t.Run(row.name, func(t *testing.T) {
			s := startUsageSessionHub(t, memory.Options{})
			sink, session, dials := countedSession(t, s)
			ctx, cancel := context.WithCancel(clientContext())
			cancel()

			err := row.refuse(ctx, session)
			if !refusedAlone(err, row.want) || errors.Is(err, context.Canceled) {
				t.Fatalf("%s with a canceled caller = %v; want the refusal alone: the device refuses before it reads the context", row.name, err)
			}
			lastRecord(t, sink, row.tool, observe.UsageOutcomeRejected)
			if *dials != 0 {
				t.Fatalf("dials = %d, want 0: the device refuses the request before it connects", *dials)
			}
			if _, err := session.Query(ctx, `SELECT count(*) FROM events`); !errors.Is(err, context.Canceled) {
				t.Fatalf("a valid query with a canceled caller = %v; want the context error", err)
			}
			lastRecord(t, sink, observe.UsageToolSQL, observe.UsageOutcomeCancelled)
		})
	}
}

func TestRemoteSessionDropsTheConnectionAfterAFatalFrame(t *testing.T) {
	asFrame := func(err error, code ErrorCode) bool {
		var perr *Error
		return errors.As(err, &perr) && perr.Code == code
	}
	rows := []struct {
		code ErrorCode
		want func(error, ErrorCode) bool
	}{
		{CodeVersion, asFrame},
		{CodeMalformed, asFrame},
		{CodeTooLarge, asFrame},
		{CodeBusy, asFrame},
		{CodeAuth, func(err error, _ ErrorCode) bool { return errors.Is(err, ErrRemoteUnauthorized) }},
	}
	for _, row := range rows {
		t.Run(row.code.String(), func(t *testing.T) {
			hub := startFakeHub(t)
			hub.replies <- hub.refusal(row.code, "fatal")
			hub.replies <- hub.refusal(row.code, "fatal")
			dials := 0
			_, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
				dials++
				return tcpDialer(hub.addr)(ctx)
			})

			_, err := session.Query(clientContext(), `SELECT 1`)
			if !row.want(err, row.code) {
				t.Fatalf("first query = %v; want the answer to the frame %v", err, row.code)
			}
			_, err = session.Query(clientContext(), `SELECT 1`)
			if !row.want(err, row.code) || strings.Contains(err.Error(), "the first attempt failed") {
				t.Fatalf("second query = %v; want the answer to the frame %v again without a retry: the first frame drops the connection", err, row.code)
			}
			if dials != 2 {
				t.Fatalf("dials = %d, want 2: the session does not reuse a connection after a fatal frame", dials)
			}
		})
	}
}

func TestRemoteSessionDoesNotRetryAHubWithoutRemoteStatus(t *testing.T) {
	hub := startFakeHub(t)
	hub.replies <- func(conn net.Conn) {
		_ = WriteWelcome(conn, CapZstdBatches)
		<-hub.done
		_ = conn.Close()
	}
	dials := 0
	_, _, session := faultSession(t, func(ctx context.Context) (net.Conn, error) {
		dials++
		return tcpDialer(hub.addr)(ctx)
	})

	_, err := session.Diagnostics(clientContext())
	if !errors.Is(err, ErrRemoteStatusUnsupported) || strings.Contains(err.Error(), "the first attempt failed") {
		t.Fatalf("diagnostics = %v; want ErrRemoteStatusUnsupported alone: an unsupported hub is not a failed connection", err)
	}
	session.mu.Lock()
	open := session.client != nil
	session.mu.Unlock()
	if !open {
		t.Fatal("the connection is closed after a hub without remote status; want it open for the next call")
	}
	if _, err := session.Diagnostics(clientContext()); !errors.Is(err, ErrRemoteStatusUnsupported) {
		t.Fatalf("a second diagnostics call = %v; want ErrRemoteStatusUnsupported again", err)
	}
	if dials != 1 {
		t.Fatalf("dials = %d, want 1: a hub without remote status is not a failed connection", dials)
	}
}

func TestRemoteSessionStopsTheKeepaliveOfAHubThatRefusesIt(t *testing.T) {
	for _, code := range []ErrorCode{CodeMalformed, CodeVersion} {
		t.Run(code.String(), func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			keepalives := make(chan struct{}, 4)
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					go func(conn net.Conn) {
						defer conn.Close()
						if _, _, err := ReadAuthFrame(conn); err != nil {
							return
						}
						for {
							frame, err := ReadFrame(conn)
							if err != nil {
								return
							}
							switch {
							case frame.Capabilities != nil:
								keepalives <- struct{}{}
								_ = WriteError(conn, code, "this hub has no keepalive")
							case frame.Query != nil:
								_ = WriteQueryResult(conn, memory.Result{})
							}
						}
					}(conn)
				}
			}()
			t.Cleanup(func() { _ = ln.Close() })

			dials := 0
			session := NewRemoteSession(func(ctx context.Context) (net.Conn, error) {
				dials++
				return tcpDialer(ln.Addr().String())(ctx)
			}, "cred-1", RemoteSessionOptions{DeviceID: deviceB, KeepaliveInterval: time.Minute})
			session.timeout = faultTimeout
			t.Cleanup(func() { session.Close() })

			if _, err := session.Query(clientContext(), `SELECT 1`); err != nil {
				t.Fatalf("query before the keepalive: %v", err)
			}
			session.lastUsed = time.Now().Add(-2 * time.Minute)
			session.stepKeepalive()
			if !session.keepaliveOff || session.client != nil {
				t.Fatalf("after a refused keepalive: keepalive off = %t, connection open = %t; want the keepalive off and the connection dropped", session.keepaliveOff, session.client != nil)
			}

			if _, err := session.Query(clientContext(), `SELECT 1`); err != nil {
				t.Fatalf("query after a refused keepalive: %v; want a new connection", err)
			}
			session.lastUsed = time.Now().Add(-2 * time.Minute)
			session.stepKeepalive()
			if session.client == nil || dials != 2 || len(keepalives) != 1 {
				t.Fatalf("after the next idle period: connection open = %t, dials = %d, keepalives sent = %d; want the connection open, 2 dials, and 1 keepalive", session.client != nil, dials, len(keepalives))
			}
		})
	}
}
