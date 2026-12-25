package address

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/transport/address/addresstest"
	"tailscale.com/tailcfg"
)

func startProbedHub(t *testing.T, stateDir string, region *tailcfg.DERPRegion) *Hub {
	t.Helper()
	hub, err := NewHub(HubOptions{StateDir: stateDir, Region: region})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close() })
	return hub
}

func TestProbeHubAnswersThroughRelay(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	region, _ := addresstest.StartStoppableDERP(t)
	hub := startProbedHub(t, stateDir, region)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ln, err := hub.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer probeCancel()
	info, err := ProbeHub(probeCtx, stateDir)
	if err != nil {
		t.Fatalf("probe = %v (info %+v)", err, info)
	}
	if info.NodeKey == "" || info.RegionCode != region.RegionCode {
		t.Fatalf("info = %+v", info)
	}
	if info, err := LoadHubInfo(stateDir); err != nil || info.NodeKey == "" {
		t.Fatalf("LoadHubInfo = %+v %v", info, err)
	}
}

func TestProbeHubNamesUnreachableRelay(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	region, stop := addresstest.StartStoppableDERP(t)
	hub := startProbedHub(t, stateDir, region)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ln, err := hub.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	stop()

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer probeCancel()
	_, err = ProbeHub(probeCtx, stateDir)
	if !errors.Is(err, ErrRelayUnreachable) {
		t.Fatalf("err = %v; want ErrRelayUnreachable", err)
	}
}

func TestProbeHubNamesSilentHub(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	region, _ := addresstest.StartStoppableDERP(t)
	hub := startProbedHub(t, stateDir, region)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ln, err := hub.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer probeCancel()
	_, err = ProbeHub(probeCtx, stateDir)
	if !errors.Is(err, ErrHubUnreachable) {
		t.Fatalf("err = %v; want ErrHubUnreachable", err)
	}
}

func relayEndpoint(region *tailcfg.DERPRegion) (hostPort, error) {
	relays, err := relayEndpoints(region)
	if err != nil {
		return hostPort{}, err
	}
	return relays[0], nil
}

func TestRelayEndpointDefaultsToHTTPS(t *testing.T) {
	relay, err := relayEndpoint(&tailcfg.DERPRegion{Nodes: []*tailcfg.DERPNode{{HostName: "relay.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	if relay.host != "relay.example" || relay.port != 443 {
		t.Fatalf("relay = %+v", relay)
	}
	stunOnly := &tailcfg.DERPRegion{Nodes: []*tailcfg.DERPNode{{HostName: "stun.example", STUNOnly: true}}}
	if _, err := relayEndpoint(stunOnly); err == nil {
		t.Fatal("accepted a region without relay nodes")
	}
}
