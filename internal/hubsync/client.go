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

var ErrTransport = errors.New("hubsync: transport failed")

var errNoCapabilityFrames = errors.New("hubsync: hub does not accept capability frames")

const remoteOffer = CapRemoteStatus | CapRemoteInvites | CapReadOnlyCode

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
		if alive, err := socketAlive(sc); err == nil {
			return alive
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(aliveProbeTimeout))
	defer conn.SetReadDeadline(time.Time{})
	var err error
	if br != nil {
		_, err = br.Peek(1)
	} else {
		_, err = conn.Read(make([]byte, 1))
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func socketAlive(conn syscall.Conn) (bool, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false, err
	}
	var peek error
	err = raw.Control(func(fd uintptr) {
		var buf [1]byte
		for {
			_, _, peek = syscall.Recvfrom(int(fd), buf[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
			if !errors.Is(peek, syscall.EINTR) {
				return
			}
		}
	})
	return errors.Is(peek, syscall.EAGAIN) || errors.Is(peek, syscall.EWOULDBLOCK), err
}

func (c *RemoteClient) Alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ConnAlive(c.conn, c.br)
}

func (c *RemoteClient) hasUnreadBytes() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.br.Buffered() > 0
}

func (c *RemoteClient) negotiate(ctx context.Context) error {
	if c.negotiated {
		return nil
	}
	caps, refusal, err := exchange(ctx, c,
		func(w io.Writer) error { return WriteCapabilities(w, remoteOffer) }, ReadWelcome)
	switch {
	case err != nil:
		return err
	case refusal == nil:
		c.caps = caps
	case refusal.Code == CodeMalformed, refusal.Code == CodeVersion:
		c.caps = 0
		err = errNoCapabilityFrames
	default:
		return refusal
	}
	c.negotiated = true
	return err
}

func (c *RemoteClient) require(ctx context.Context, capability Capabilities, unsupported error) error {
	if err := c.negotiate(ctx); err != nil && !errors.Is(err, errNoCapabilityFrames) {
		return fmt.Errorf("hubsync: negotiate: %w", err)
	}
	if c.caps&capability == 0 {
		return unsupported
	}
	return nil
}

func (c *RemoteClient) Query(ctx context.Context, query string) (memory.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result, refusal, err := exchange(ctx, c,
		func(w io.Writer) error { return WriteQuery(w, query) }, ReadQueryReply)
	if err != nil {
		return memory.Result{}, fmt.Errorf("hubsync: remote query: %w", err)
	}
	if refusal != nil {
		return memory.Result{}, hubRefusal(refusal)
	}
	return result, nil
}

func (c *RemoteClient) Annotate(ctx context.Context, request []byte) (store.AnnotateResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.negotiate(ctx); err != nil {
		return store.AnnotateResult{}, fmt.Errorf("hubsync: remote annotate negotiate: %w", err)
	}
	result, refusal, err := exchange(ctx, c,
		func(w io.Writer) error { return WriteAnnotate(w, request) }, ReadAnnotateReply)
	if err != nil {
		return store.AnnotateResult{}, fmt.Errorf("hubsync: remote annotate: %w", err)
	}
	if refusal != nil {
		return store.AnnotateResult{}, hubRefusal(refusal)
	}
	return result, nil
}

func (c *RemoteClient) Diagnostics(ctx context.Context) (RemoteStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.require(ctx, CapRemoteStatus, ErrRemoteStatusUnsupported); err != nil {
		return RemoteStatus{}, err
	}
	status, refusal, err := exchange(ctx, c,
		func(w io.Writer) error { return WriteDiagnosticsRequest(w, DiagnosticsFormatVersion) }, ReadDiagnosticsReply)
	switch {
	case err != nil:
		return RemoteStatus{}, fmt.Errorf("hubsync: remote status: %w", err)
	case refusal == nil:
		return status, nil
	case refusal.Code == CodeNoRemote:
		return RemoteStatus{}, ErrRemoteStatusUnsupported
	default:
		return RemoteStatus{}, refusal
	}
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

func exchange[T any](ctx context.Context, c *RemoteClient, write func(io.Writer) error, read func(io.Reader) (T, *Error, error)) (T, *Error, error) {
	var reply T
	var refusal *Error
	err := c.roundTrip(ctx, write, func(r io.Reader) error {
		var err error
		reply, refusal, err = read(r)
		return err
	})
	return reply, refusal, err
}

func (c *RemoteClient) roundTrip(ctx context.Context, write func(io.Writer) error, read func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer boundExchange(ctx, c.conn, c.Timeout)()

	c.bw.Reset(c.conn)
	if err := write(c.bw); err != nil {
		return unlessEnded(ctx, err)
	}
	if err := c.bw.Flush(); err != nil {
		return unlessEnded(ctx, transportError(err))
	}
	if err := read(c.br); err != nil {
		if errors.Is(err, errReadFrame) {
			err = transportError(err)
		}
		return unlessEnded(ctx, err)
	}
	return nil
}

func boundExchange(ctx context.Context, conn net.Conn, timeout time.Duration) (release func()) {
	if timeout <= 0 {
		timeout = DefaultRemoteTimeout
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Unix(1, 0))
		close(canceled)
	})
	return func() {
		if !stop() {
			<-canceled
		}
		_ = conn.SetDeadline(time.Time{})
	}
}

func transportError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrTransport, err)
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
