package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/transport/address"
	"github.com/nibzard/ohya/internal/transport/address/addresstest"
)

func TestServeContextCancelDuringStartupStopsCleanly(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub", "hub.db")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout bytes.Buffer
	err := runServe(ctx, serveOptions{
		dbPath:   dbPath,
		stateDir: filepath.Join(dir, "state"),
		stdout:   &stdout,
	})
	if err != nil {
		t.Fatalf("a context canceled before the hub listens or opens the database is a clean stop, got error: %v", err)
	}
	if out := stdout.String(); strings.Contains(out, "serving devices") {
		t.Fatalf("a canceled serve announced itself serving: %s", out)
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database %s exists after the clean stop: %v", dbPath, err)
	}
}

func TestServeContextDeadlineDuringStartupFails(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	err := runServe(ctx, serveOptions{
		dbPath:   filepath.Join(dir, "hub", "hub.db"),
		stateDir: filepath.Join(dir, "state"),
		stdout:   &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("an expired startup deadline is a failure, not a clean stop; only SIGINT or SIGTERM stops serve cleanly")
	}
}

func TestServeMaxConnsFlagAcceptsPositiveNumbers(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{name: "default", want: hubsync.DefaultMaxConns},
		{name: "value after a space", args: []string{"--max-conns", "64"}, want: 64},
		{name: "value after an equals sign", args: []string{"--max-conns=1"}, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newServeFlagSet("")
			if err := s.c.parse(tc.args, io.Discard); err != nil {
				t.Fatalf("parse %q: %v", tc.args, err)
			}
			if got := s.maxConns.value; got != tc.want {
				t.Fatalf("--max-conns = %d; want %d", got, tc.want)
			}
			if err := serveArgsProblem(tc.args); err != nil {
				t.Fatalf("serveArgsProblem(%q) = %v; want accepted", tc.args, err)
			}
		})
	}
}

func TestServeMaxConnsFlagRejectsOtherNumbers(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "zero", args: []string{"--max-conns", "0"}, want: "0 is not a positive number"},
		{name: "negative", args: []string{"--max-conns=-3"}, want: "-3 is not a positive number"},
		{name: "not a number", args: []string{"--max-conns", "many"}, want: `invalid value "many" for flag -max-conns`},
		{name: "no value", args: []string{"--max-conns"}, want: "flag needs an argument: -max-conns"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := serveArgsProblem(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("serveArgsProblem(%q) = %v; want %q", tc.args, err, tc.want)
			}
			err = runServeCommand(tc.args, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ohya serve %q = %v; want %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestServeUsageShowsTheConnectionLimit(t *testing.T) {
	var out bytes.Buffer
	if err := runServeCommand([]string{"--help"}, &out, io.Discard); !errors.Is(err, errHelp) {
		t.Fatalf("ohya serve --help = %v; want errHelp", err)
	}
	for _, want := range []string{"--max-conns connections", "(default 128)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("usage lacks %q:\n%s", want, out.String())
		}
	}
}

func TestHubDiagnosticsReportsTheConfiguredConnectionLimit(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	provider := hubDiagnosticsProvider{db: openHub(t, dbPath), dbPath: dbPath, deviceID: "hub-device", maxConns: 64}

	status, err := provider.RemoteStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Limits.MaxConns != 64 {
		t.Fatalf("reported connection limit = %d; want 64", status.Limits.MaxConns)
	}
}

type serveLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *serveLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *serveLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestServeMaxConnsLimitsTheDevicesTheHubServes(t *testing.T) {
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
			maxConns: 1,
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

	reg, err := registry.Open(filepath.Join(hubState, registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	hubAddr, err := address.LoadHubAddr(hubState)
	if err != nil {
		t.Fatal(err)
	}
	credential := func() device.Credential {
		t.Helper()
		deviceID, err := device.LoadOrCreate(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		inv, err := reg.Issue(context.Background(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		paired, err := reg.Consume(context.Background(), inv.Secret, deviceID)
		if err != nil {
			t.Fatal(err)
		}
		return device.Credential{DeviceID: paired.DeviceID, Secret: paired.Secret}
	}
	node := address.NewDevice(address.DeviceOptions{})
	t.Cleanup(func() { _ = node.Close() })
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer dialCancel()
	dial := func() net.Conn {
		t.Helper()
		conn, err := node.Dial(dialCtx, hubAddr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}

	firstCred := credential()
	first := dial()
	if err := hubsync.WriteHello(first, firstCred.Secret); err != nil {
		t.Fatal(err)
	}
	client := hubsync.NewRemoteClient(first)
	client.Timeout = 60 * time.Second
	status, err := client.Diagnostics(dialCtx)
	if err != nil {
		t.Fatalf("diagnostics of the admitted device: %v", err)
	}
	if status.Limits.MaxConns != 1 {
		t.Fatalf("reported connection limit = %d; want 1 from serveOptions.maxConns", status.Limits.MaxConns)
	}

	secondCred := credential()
	second := dial()
	if err := hubsync.WriteHello(second, secondCred.Secret); err != nil {
		t.Fatal(err)
	}
	_ = second.SetReadDeadline(time.Now().Add(60 * time.Second))
	_, perr, err := hubsync.ReadReply(second)
	if err != nil || perr == nil || perr.Code != hubsync.CodeBusy || !strings.Contains(perr.Message, "limit of 1 connections") {
		t.Fatalf("reply to the second device = %v, %v; want CodeBusy for a limit of 1 connection", perr, err)
	}
}

func TestServeAutoPackOverride(t *testing.T) {
	t.Setenv("OHYA_AUTO_PACK", "1")
	s := newServeFlagSet("")
	if !*s.autoPack {
		t.Fatal("missing service default")
	}
	if err := s.c.parse([]string{"--auto-pack=false"}, io.Discard); err != nil || *s.autoPack {
		t.Fatalf("explicit override: %v", err)
	}
}

func TestServeHostedFlagsParseAndValidate(t *testing.T) {
	t.Setenv("OHYA_AUTO_PACK", "")
	s := newServeFlagSet("")
	if *s.autoPack {
		t.Fatal("automatic packing must be opt-in")
	}
	if err := s.c.parse([]string{
		"--max-db-bytes", "1048576",
		"--read-only",
		"--auto-pack",
		"--hub-id", "abcdef0123456789abcdef0123456789",
		"--generation", "3",
		"--derp-region-file", "/tmp/derp.json",
	}, io.Discard); err != nil {
		t.Fatalf("parse hosted flags: %v", err)
	}
	if *s.maxDBBytes != 1048576 || !*s.readOnly || !*s.autoPack || *s.hubID != "abcdef0123456789abcdef0123456789" || *s.generation != 3 || *s.derpRegionFile != "/tmp/derp.json" {
		t.Fatalf("unexpected parsed flags: maxDB=%d ro=%v hubID=%q gen=%d derp=%q",
			*s.maxDBBytes, *s.readOnly, *s.hubID, *s.generation, *s.derpRegionFile)
	}
	err := runServeCommand([]string{"--max-db-bytes", "-1"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "non-negative") {
		t.Fatalf("expected non-negative error for negative --max-db-bytes, got %v", err)
	}
}
