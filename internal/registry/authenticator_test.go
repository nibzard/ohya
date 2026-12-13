package registry

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/hubsync"
)

func authenticateHello(t *testing.T, auth *Authenticator, credential string) error {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() { done <- hubsync.WriteHello(client, credential) }()
	_, err := auth.Authenticate(context.Background(), server)
	if writeErr := <-done; writeErr != nil {
		t.Fatalf("write hello: %v", writeErr)
	}
	return err
}

func TestAuthenticatorSeparatesRefusalsFromFailures(t *testing.T) {
	ctx := context.Background()
	reg := openTestRegistry(t)
	auth := &Authenticator{DB: reg}
	const deviceID = "0123456789abcdef0123456789abcdef"
	cred := pairTestDevice(t, reg, deviceID)

	if err := auth.Authorize(ctx, "abababababababababababababababab"); !errors.Is(err, ErrDeviceUnknown) || errors.Is(err, hubsync.ErrAuthorizationFailed) {
		t.Fatalf("authorize of an unpaired device = %v; want the refusal alone", err)
	}
	if err := authenticateHello(t, auth, "no-such-credential"); !errors.Is(err, ErrCredentialUnknown) || errors.Is(err, hubsync.ErrAuthorizationFailed) {
		t.Fatalf("hello with an unknown credential = %v; want the refusal alone", err)
	}
	if err := reg.Revoke(ctx, deviceID); err != nil {
		t.Fatal(err)
	}
	if err := auth.Authorize(ctx, deviceID); !errors.Is(err, ErrDeviceRevoked) || errors.Is(err, hubsync.ErrAuthorizationFailed) {
		t.Fatalf("authorize of a revoked device = %v; want the refusal alone", err)
	}

	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	err := auth.Authorize(ctx, deviceID)
	if !errors.Is(err, hubsync.ErrAuthorizationFailed) || !strings.Contains(err.Error(), "database is closed") {
		t.Fatalf("authorize on a closed registry = %v; want a failure of the hub", err)
	}
	if errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("a closed registry gave a verdict on the device: %v", err)
	}
	if err := authenticateHello(t, auth, cred.Secret); !errors.Is(err, hubsync.ErrAuthorizationFailed) {
		t.Fatalf("hello on a closed registry = %v; want a failure of the hub", err)
	}
}
