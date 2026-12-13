package hubsync

import (
	"context"
	"testing"

	"github.com/nibzard/ohya/internal/observe/observertest"
)

type revokingAuth struct {
	staticAuth
	pull chan string
}

func (a *revokingAuth) WatchRevocations(ctx context.Context, fn func(deviceID string)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case deviceID := <-a.pull:
			fn(deviceID)
		}
	}
}

func TestObserverCountsNoReadFailureWhenTheHubCloses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(s *server, auth *revokingAuth)
	}{
		{"stop", func(s *server, _ *revokingAuth) { s.stop() }},
		{"revocation", func(s *server, auth *revokingAuth) {
			auth.pull <- deviceA
			s.awaitDeviceSessions(deviceA, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := observertest.New()
			auth := &revokingAuth{staticAuth: staticAuth{device: deviceA}, pull: make(chan string, 1)}
			s := startEndpoint(t, newTestDB(t), auth, Options{Observer: obs})
			d := dial(t, s.addr)
			mustRegisterVia(t, d, deviceA, "src-1", "/a.jsonl")
			s.awaitDeviceSessions(deviceA, 1)

			tc.close(s, auth)

			d.expectClosed()
			if got := obs.Counter("hub_failures", "read"); got != 0 {
				t.Fatalf("read failures = %d after a %s; want 0, because the device sent no broken frame", got, tc.name)
			}
		})
	}
}
