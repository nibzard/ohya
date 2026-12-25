package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/transport/address"
	"github.com/nibzard/ohya/internal/transport/address/addresstest"
)

func TestAReadOnlyHubPairsADeviceAndRefusesItsRegistration(t *testing.T) {
	skipUnlessTransportE2E(t)
	t.Parallel()
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub-state")
	ctx, cancel := context.WithCancel(context.Background())
	out := &serveLog{}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- runServe(ctx, serveOptions{
			dbPath:   filepath.Join(dir, "hub", "hub.db"),
			stateDir: hubState,
			stdout:   out,
			observe:  false,
			readOnly: true,
			region:   addresstest.StartDERP(t),
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-serveErr:
		case <-time.After(30 * time.Second):
			t.Error("serve did not stop after its context ended")
		}
	})

	const ready = "serving devices on the tailcat transport"
	deadline := time.Now().Add(120 * time.Second)
	for !strings.Contains(out.String(), ready) {
		select {
		case err := <-serveErr:
			t.Fatalf("serve returned before it was ready: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve never became ready:\n%s", out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	devState := filepath.Join(dir, "dev-state")
	if err := runPairOnly(t, devState, inviteCode(t, hubState)); err != nil {
		t.Fatalf("pair with a hub that serves read-only: %v", err)
	}
	cred, err := device.LoadCredential(devState)
	if err != nil {
		t.Fatalf("the paired device holds no credential: %v", err)
	}

	hubAddr, err := address.LoadHubAddr(hubState)
	if err != nil {
		t.Fatal(err)
	}
	node := address.NewDevice(address.DeviceOptions{})
	t.Cleanup(func() { _ = node.Close() })
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer dialCancel()
	conn, err := node.Dial(dialCtx, hubAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(60 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := hubsync.WriteHello(conn, cred.Secret); err != nil {
		t.Fatal(err)
	}
	offered := hubsync.CapZstdBatches | hubsync.CapSourceWorkspace | hubsync.CapBatchProbes | hubsync.CapReadOnlyCode
	if err := hubsync.WriteCapabilities(conn, offered); err != nil {
		t.Fatal(err)
	}
	if caps, perr, err := hubsync.ReadWelcome(conn); err != nil || perr != nil || caps != offered {
		t.Fatalf("welcome of the paired device = (%#x, %+v, %v), want %#x", uint16(caps), perr, err, uint16(offered))
	}
	if err := hubsync.WriteRegistration(conn, hubsync.Registration{
		DeviceID: cred.DeviceID,
		SourceID: "fedcba0987654321fedcba0987654321",
		Agent:    "claude-code",
		Path:     "/tmp/sessions.jsonl",
	}); err != nil {
		t.Fatal(err)
	}
	if _, perr, err := hubsync.ReadReply(conn); err != nil || perr == nil || perr.Code != hubsync.CodeReadOnly {
		t.Fatalf("registration of the paired device = (%+v, %v), want CodeReadOnly", perr, err)
	}
}
