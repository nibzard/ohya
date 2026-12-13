package hubsync

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

const DefaultRemoteTimeout = 60 * time.Second

const DefaultKeepaliveInterval = 3 * time.Minute

var ErrKeepaliveUnsupported = errors.New("hubsync: hub does not accept keepalive capability frames")

var ErrTransport = errors.New("hubsync: transport failed")

var errNoCapabilityFrames = errors.New("hubsync: hub does not accept capability frames")

const remoteOffer = CapRemoteStatus | CapReadOnlyCode

type RemoteClient struct {
	conn       net.Conn
	br         *bufio.Reader
	bw         *bufio.Writer
	mu         sync.Mutex
	Timeout    time.Duration
	negotiated bool
	caps       Capabilities
}

func NewRemoteClient(conn net.Conn) *RemoteClient {
	return &RemoteClient{
		conn:    conn,
		br:      bufio.NewReaderSize(conn, 64<<10),
		bw:      bufio.NewWriterSize(conn, 64<<10),
		Timeout: DefaultRemoteTimeout,
	}
}

func (c *RemoteClient) Close() error { return c.conn.Close() }

const aliveProbeTimeout = 20 * time.Millisecond

func ConnAlive(conn net.Conn, br *bufio.Reader) bool {
	if br != nil && br.Buffered() > 0 {
		return false
	}
	if sc, ok := conn.(syscall.Conn); ok {
		rc, err := sc.SyscallConn()
		if err == nil {
			alive := false
			cerr := rc.Control(func(fd uintptr) {
				var buf [1]byte
				for {
					n, _, err := syscall.Recvfrom(int(fd), buf[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
					if errors.Is(err, syscall.EINTR) {
						continue
					}
					if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
						alive = true
						return
					}
					_ = n
					return
				}
			})
			if cerr == nil {
				return alive
			}
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(aliveProbeTimeout))
	if br != nil {
		_, err := br.Peek(1)
		_ = conn.SetReadDeadline(time.Time{})
		var ne net.Error
		return errors.As(err, &ne) && ne.Timeout()
	}
	var buf [1]byte
	_, err := conn.Read(buf[:])
	_ = conn.SetReadDeadline(time.Time{})
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (c *RemoteClient) Alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ConnAlive(c.conn, c.br)
}

func (c *RemoteClient) hasUnreadBytes() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.br != nil && c.br.Buffered() > 0
}

func (c *RemoteClient) negotiate(ctx context.Context) error {
	var caps Capabilities
	var perr *Error
	err := c.roundTrip(ctx,
		func(w io.Writer) error { return WriteCapabilities(w, remoteOffer) },
		func(r io.Reader) error {
			var rerr error
			caps, perr, rerr = ReadWelcome(r)
			return rerr
		})
	switch {
	case err != nil:
		return err
	case perr == nil:
		c.caps = caps
	case perr.Code == CodeMalformed, perr.Code == CodeVersion:
		c.caps = 0
		err = errNoCapabilityFrames
	default:
		return perr
	}
	c.negotiated = true
	return err
}

func (c *RemoteClient) Keepalive(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.negotiate(ctx); err != nil {
		if errors.Is(err, errNoCapabilityFrames) {
			return ErrKeepaliveUnsupported
		}
		return fmt.Errorf("hubsync: remote keepalive: %w", err)
	}
	return nil
}

func (c *RemoteClient) Query(ctx context.Context, query string) (memory.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var result memory.Result
	var perr *Error
	err := c.roundTrip(ctx,
		func(w io.Writer) error { return WriteQuery(w, query) },
		func(r io.Reader) error {
			var rerr error
			result, perr, rerr = ReadQueryReply(r)
			return rerr
		})
	if err != nil {
		return memory.Result{}, fmt.Errorf("hubsync: remote query: %w", err)
	}
	if perr != nil {
		return memory.Result{}, hubRefusal(perr)
	}
	return result, nil
}

func (c *RemoteClient) Annotate(ctx context.Context, request []byte) (store.AnnotateResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.negotiated {
		if err := c.negotiate(ctx); err != nil {
			return store.AnnotateResult{}, fmt.Errorf("hubsync: remote annotate negotiate: %w", err)
		}
	}
	var result store.AnnotateResult
	var perr *Error
	err := c.roundTrip(ctx,
		func(w io.Writer) error { return WriteAnnotate(w, request) },
		func(r io.Reader) error {
			var rerr error
			result, perr, rerr = ReadAnnotateReply(r)
			return rerr
		})
	if err != nil {
		return store.AnnotateResult{}, fmt.Errorf("hubsync: remote annotate: %w", err)
	}
	if perr != nil {
		return store.AnnotateResult{}, hubRefusal(perr)
	}
	return result, nil
}

func (c *RemoteClient) Diagnostics(ctx context.Context) (RemoteStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.negotiated {
		if err := c.negotiate(ctx); err != nil {
			if errors.Is(err, errNoCapabilityFrames) {
				return RemoteStatus{}, ErrRemoteStatusUnsupported
			}
			return RemoteStatus{}, fmt.Errorf("hubsync: remote status negotiate: %w", err)
		}
	}
	if c.caps&CapRemoteStatus == 0 {
		return RemoteStatus{}, ErrRemoteStatusUnsupported
	}
	var status RemoteStatus
	var perr *Error
	err := c.roundTrip(ctx,
		func(w io.Writer) error { return WriteDiagnosticsRequest(w, DiagnosticsFormatVersion) },
		func(r io.Reader) error {
			var rerr error
			status, perr, rerr = ReadDiagnosticsReply(r)
			return rerr
		})
	if err != nil {
		return RemoteStatus{}, fmt.Errorf("hubsync: remote status: %w", err)
	}
	if perr != nil {
		if perr.Code == CodeNoRemote {
			return RemoteStatus{}, ErrRemoteStatusUnsupported
		}
		return RemoteStatus{}, perr
	}
	return status, nil
}

func IsUnsupportedDiagnostics(err error) bool {
	return errors.Is(err, ErrRemoteStatusUnsupported)
}

type hubDeadline struct {
	refusal *Error
}

func (d hubDeadline) Error() string { return d.refusal.Error() }

func (d hubDeadline) Unwrap() []error { return []error{memory.ErrDeadline, d.refusal} }

func hubRefusal(refusal *Error) error {
	if refusal.Code == CodeDeadline {
		return hubDeadline{refusal: refusal}
	}
	return refusal
}

func (c *RemoteClient) roundTrip(ctx context.Context, write func(io.Writer) error, read func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultRemoteTimeout
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = c.conn.SetDeadline(deadline)
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = c.conn.SetDeadline(time.Unix(1, 0))
		close(canceled)
	})
	defer func() {
		if !stop() {
			<-canceled
		}
		_ = c.conn.SetDeadline(time.Time{})
	}()

	c.bw.Reset(c.conn)
	if err := write(c.bw); err != nil {
		return unlessEnded(ctx, err)
	}
	if err := c.bw.Flush(); err != nil {
		return unlessEnded(ctx, fmt.Errorf("%w: %w", ErrTransport, err))
	}
	if err := read(c.br); err != nil {
		if errors.Is(err, errReadFrame) {
			err = fmt.Errorf("%w: %w", ErrTransport, err)
		}
		return unlessEnded(ctx, err)
	}
	return nil
}

func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func unlessEnded(ctx context.Context, err error) error {
	if cerr := ended(ctx); cerr != nil {
		return cerr
	}
	return err
}
