package hubsync

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/nibzard/ohya/internal/memory"
)

var errRegistryUnreadable = errors.New("registry: database is closed")

type failingRegistry struct {
	staticAuth
	failHandshake bool
	allowed       atomic.Int64
	calls         int64
}

func (a *failingRegistry) Authenticate(_ context.Context, conn net.Conn) (string, error) {
	if _, _, err := ReadAuthFrame(conn); err != nil {
		return "", err
	}
	if a.failHandshake {
		return "", errors.Join(ErrAuthorizationFailed, errRegistryUnreadable)
	}
	return a.device, nil
}

func (a *failingRegistry) Authorize(context.Context, string) error {
	a.calls++
	if a.calls <= a.allowed.Load() {
		return nil
	}
	return errors.Join(ErrAuthorizationFailed, errRegistryUnreadable)
}

type refusingRegistry struct {
	staticAuth
}

func (refusingRegistry) Authorize(context.Context, string) error {
	return errors.New("registry: authorize: registry: device is revoked; re-admission needs a new device identity (device " + deviceA + ")")
}

func TestEndpointAnswersBusyWhenTheHubCannotAuthorize(t *testing.T) {
	registration := func(t *testing.T, d *deviceConn) {
		t.Helper()
		d.register(Registration{DeviceID: deviceA, SourceID: "src-1", Agent: "claude-code", Path: "/a.jsonl"})
	}
	nothing := func(*testing.T, *deviceConn) {}
	for _, tc := range []struct {
		name    string
		auth    Authenticator
		allowed int64
		code    ErrorCode
		before  func(*testing.T, *deviceConn)
	}{
		{"handshake", &failingRegistry{staticAuth: staticAuth{device: deviceA}, failHandshake: true}, 0, CodeBusy, nothing},
		{"first authorization", &failingRegistry{staticAuth: staticAuth{device: deviceA}}, 0, CodeBusy, nothing},
		{"authorization before a frame", &failingRegistry{staticAuth: staticAuth{device: deviceA}}, 1, CodeBusy, registration},
		{"the verdict of the registry", refusingRegistry{staticAuth{device: deviceA}}, 0, CodeAuth, nothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if failing, ok := tc.auth.(*failingRegistry); ok {
				failing.allowed.Store(tc.allowed)
			}
			s := startEndpoint(t, newTestDB(t), tc.auth, Options{})
			d := dial(t, s.addr)
			d.deadline()
			if err := WriteHello(d.conn, "credential"); err != nil {
				t.Fatal(err)
			}
			tc.before(t, d)
			d.wantError(tc.code, "authorize")
			d.expectClosed()
		})
	}
}

func TestRemoteSessionKeepsWorkingAfterAFailedAuthorization(t *testing.T) {
	db := newTestDB(t)
	readers, err := db.Reader()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readers.Close() })
	auth := &failingRegistry{staticAuth: staticAuth{device: deviceA}}
	auth.allowed.Store(1)
	s := startEndpoint(t, db, auth, Options{Remote: memory.New(readers, db, memory.Options{WriterID: "hub"})})
	session := NewRemoteSession(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", s.addr)
		}, "credential", RemoteSessionOptions{})
	t.Cleanup(func() { session.Close() })
	ctx := context.Background()

	_, err = session.Query(ctx, "SELECT 1")
	var perr *Error
	if !errors.As(err, &perr) || perr.Code != CodeBusy || errors.Is(err, ErrRemoteUnauthorized) {
		t.Fatalf("query while the hub cannot authorize = %v; want CodeBusy and no ErrRemoteUnauthorized", err)
	}
	auth.allowed.Store(1 << 30)
	if res, err := session.Query(ctx, "SELECT 1"); err != nil || res.RowCount != 1 {
		t.Fatalf("query after the hub can authorize again = %+v, %v; want one row", res, err)
	}
}
