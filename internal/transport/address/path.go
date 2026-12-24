package address

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

const (
	PathDirect  = "direct"
	PathRelay   = "relay"
	PathUnknown = "unknown"
)

const pathPingAttempts = 3

var ErrInvalidAddress = errors.New("address: not a valid hub address")

func ValidHubAddr(addr string) bool {
	_, err := tailcat.ParseAddr(tailcat.Addr(addr))
	return err == nil
}

type PathReport struct {
	Path        string
	RegionCode  string
	RegionID    int64
	RegionName  string
	RoundTripMS float64
}

func (d *Device) PathInfo(ctx context.Context, addr string) (PathReport, error) {
	slot, err := d.acquireSlot(addr)
	if err != nil {
		return PathReport{}, err
	}
	ctx, done := d.operationContext(ctx)
	defer done()
	report := PathReport{Path: PathUnknown}
	for range pathPingAttempts {
		var res *ipnstate.PingResult
		res, err = slot.client.DiscoPing(ctx)
		if err != nil {
			break
		}
		report = reportFromDisco(res)
		if report.Path == PathDirect {
			break
		}
	}
	closed := d.finishDial(slot, func() {
		if err == nil && d.slot == slot {
			d.started = true
		}
	})
	if closed {
		return PathReport{Path: PathUnknown}, net.ErrClosed
	}
	if err != nil {
		return PathReport{Path: PathUnknown}, fmt.Errorf("address: measure the path to the hub: %w", err)
	}
	return report, nil
}

func reportFromDisco(res *ipnstate.PingResult) PathReport {
	report := PathReport{Path: PathUnknown, RoundTripMS: res.LatencySeconds * 1000}
	switch {
	case res.Endpoint != "":
		report.Path = PathDirect
	case res.DERPRegionID != 0:
		report.Path = PathRelay
		report.RegionID = int64(res.DERPRegionID)
		report.RegionCode = res.DERPRegionCode
	}
	return report
}

func (h *Hub) PeerPath(remote net.Addr) PathReport {
	if remote == nil {
		return PathReport{Path: PathUnknown}
	}
	h.mu.Lock()
	ready := h.started && !h.closed
	h.mu.Unlock()
	if !ready {
		return PathReport{Path: PathUnknown}
	}
	host, _, err := net.SplitHostPort(remote.String())
	if err != nil {
		return PathReport{Path: PathUnknown}
	}
	ip, ipErr := netip.ParseAddr(host)
	if ipErr != nil || !ip.Is6() || !strings.HasPrefix(ip.String(), tailcatULAPrefix) {
		return PathReport{Path: PathUnknown}
	}
	ip16 := ip.As16()
	for peerKey, peer := range h.srv.Status().Peer {
		if peerTunnelAddr(peerKey) != ip16 {
			continue
		}
		if peer.CurAddr != "" {
			return PathReport{Path: PathDirect}
		}
		if peer.Relay != "" {
			return PathReport{Path: PathRelay, RegionCode: peer.Relay}
		}
		return PathReport{Path: PathUnknown}
	}
	return PathReport{Path: PathUnknown}
}

const tailcatULAPrefix = "fd7a:115c:a1e0:"

func peerTunnelAddr(k key.NodePublic) [16]byte {
	var a [16]byte
	a[0] = 0xfd
	a[1] = 0x7a
	a[2] = 0x11
	a[3] = 0x5c
	a[4] = 0xa1
	a[5] = 0xe0
	copy(a[6:], k.AppendTo(nil))
	return a
}
