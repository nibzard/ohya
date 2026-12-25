package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/transport/address"
	"github.com/nibzard/ohya/internal/transport/address/addresstest"
)

type pairTestDevice struct{ conn net.Conn }

func (d pairTestDevice) Dial(context.Context, string) (net.Conn, error) { return d.conn, nil }

const pairTestID = "0123456789abcdef0123456789abcdef"

func TestPairRejectsWrongDevice(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		_, _, err := hubsync.ReadAuthFrame(server)
		if err == nil {
			err = hubsync.WriteCredentialReply(server, hubsync.CredentialReply{
				DeviceID: "ffffffffffffffffffffffffffffffff", Credential: "secret"})
		}
		done <- err
	}()
	_, err := pair(context.Background(), pairTestDevice{client}, "hub", "invitation", pairTestID)
	if err == nil || !strings.Contains(err.Error(), "not "+pairTestID) {
		t.Fatalf("pair error = %v; want the other device named", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func stalledPipeHub(t *testing.T) (net.Conn, <-chan struct{}) {
	t.Helper()
	client, hub := net.Pipe()
	release := make(chan struct{})
	requested := make(chan struct{})
	t.Cleanup(func() {
		client.Close()
		hub.Close()
		close(release)
	})
	go func() {
		_, _, err := hubsync.ReadAuthFrame(hub)
		close(requested)
		if err == nil {
			<-release
		}
	}()
	return client, requested
}

func awaitPairRequest(t *testing.T, requested <-chan struct{}) {
	t.Helper()
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub never received the pairing request")
	}
}

func awaitEnd(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("pairing is still blocked on the stalled hub")
		return nil
	}
}

func TestPairStopsWhenTheHubStalls(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(context.Context) (context.Context, context.CancelFunc)
		cancel  bool
		want    error
	}{
		{"canceled", context.WithCancel, true, context.Canceled},
		{"deadline passed", func(parent context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(parent, 50*time.Millisecond)
		}, false, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requested := stalledPipeHub(t)
			ctx, cancel := tc.arrange(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := pair(ctx, pairTestDevice{client}, "hub", "invitation", pairTestID)
				done <- err
			}()
			awaitPairRequest(t, requested)
			if tc.cancel {
				cancel()
			}

			err := awaitEnd(t, done)
			var ne net.Error
			timedOut := errors.As(err, &ne) && ne.Timeout()
			if !errors.Is(err, tc.want) && !(tc.want == context.DeadlineExceeded && timedOut) {
				t.Fatalf("pair error = %v; want %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), "join: pair with hub") {
				t.Fatalf("pair error = %v; want it to name the join step", err)
			}
		})
	}
}

func TestJoinStopsPairingWhenTheHubStalls(t *testing.T) {
	skipUnlessTransportE2E(t)
	t.Parallel()
	hub, err := address.NewHub(address.HubOptions{StateDir: t.TempDir(), Region: addresstest.StartDERP(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	ln, err := hub.Listen(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	requested := make(chan struct{})
	unblock := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			close(requested)
			return
		}
		defer conn.Close()
		if _, _, err := hubsync.ReadAuthFrame(conn); err == nil {
			close(requested)
			<-unblock
		} else {
			close(requested)
		}
	}()
	defer close(unblock)
	defer ln.Close()

	stateDir := t.TempDir()
	code := formatJoinCode("0123456789abcdef0123456789abcdef", hub.Addr())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runJoin(ctx, joinOptions{pairOnly: true, stateDir: stateDir, code: code, stderr: os.Stderr})
	}()
	select {
	case <-requested:
	case err := <-done:
		t.Fatalf("join returned %v before the hub saw its pairing request", err)
	case <-time.After(60 * time.Second):
		t.Fatal("the hub never received the pairing request")
	}
	stopped := time.Now()
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a stopped join exited with %v; want a clean stop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("join is still pairing with the stalled hub after its context ended")
	}
	if waited := time.Since(stopped); waited > 2*time.Second {
		t.Fatalf("join returned %s after its context ended; want it at once", waited)
	}
	if _, err := os.Stat(filepath.Join(stateDir, device.CredentialFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a credential was saved by a stopped pairing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, device.HubAddressFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a hub address was saved by a stopped pairing: %v", err)
	}
}

func TestPairAuthHintOmitsReservedAndRevoked(t *testing.T) {
	const inviteHint = "ask the hub for a fresh code from ohya devices invite"
	const pairedHint = "this device identity is paired on the hub, but this state directory holds no credential"
	cases := []struct {
		name     string
		reason   string
		wantHint string
	}{
		{"reserved device", registry.ErrDeviceReserved.Error() + " (device " + pairTestID + ")", ""},
		{"revoked device", registry.ErrDeviceRevoked.Error(), ""},
		{"expired invitation", registry.ErrInvitationExpired.Error(), inviteHint},
		{"used invitation", registry.ErrInvitationUsed.Error(), inviteHint},
		{"paired device", registry.ErrDevicePaired.Error(), pairedHint},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer server.Close()
			defer client.Close()
			done := make(chan error, 1)
			go func() {
				_, _, err := hubsync.ReadAuthFrame(server)
				if err == nil {
					err = hubsync.WriteError(server, hubsync.CodeAuth, tc.reason)
				}
				done <- err
			}()
			_, err := pair(context.Background(), pairTestDevice{client}, "hub", "invitation", pairTestID)
			if err == nil {
				t.Fatal("pair succeeded on a CodeAuth rejection")
			}
			for _, hint := range []string{inviteHint, pairedHint} {
				if got := strings.Contains(err.Error(), hint); got != (hint == tc.wantHint) {
					t.Fatalf("error = %q; has hint %q = %t, want %t", err.Error(), hint, got, hint == tc.wantHint)
				}
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
