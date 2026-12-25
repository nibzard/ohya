package addresstest

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"tailscale.com/derp/derpserver"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func StartDERP(t *testing.T) *tailcfg.DERPRegion {
	t.Helper()
	region, _ := StartStoppableDERP(t)
	return region
}

func StartStoppableDERP(t *testing.T) (*tailcfg.DERPRegion, func()) {
	t.Helper()
	srv := derpserver.New(key.NewNode(), logger.Discard)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the DERP relay: %v", err)
	}
	httpsrv := httptest.NewUnstartedServer(derpserver.Handler(srv))
	httpsrv.Listener.Close()
	httpsrv.Listener = ln
	httpsrv.Config.TLSNextProto = make(map[string]func(*http.Server, *tls.Conn, http.Handler))
	httpsrv.StartTLS()
	port := httpsrv.Listener.Addr().(*net.TCPAddr).Port
	region := &tailcfg.DERPRegion{
		RegionID:   1,
		RegionCode: "ohyatest",
		RegionName: "ohya local test relay",
		Nodes: []*tailcfg.DERPNode{{
			Name:             "ohyatest1",
			RegionID:         1,
			HostName:         "127.0.0.1",
			IPv4:             "127.0.0.1",
			IPv6:             "none",
			DERPPort:         port,
			InsecureForTests: true,
		}},
	}
	stop := func() {
		httpsrv.CloseClientConnections()
		httpsrv.Close()
		srv.Close()
	}
	t.Cleanup(stop)
	return region, stop
}
