package registry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/nibzard/ohya/internal/hubsync"
)

type Authenticator struct {
	DB           *DB
	PollInterval time.Duration
	Reserved     DeviceReservedFunc
}

var deviceRefusals = []error{
	ErrInvitationUnknown,
	ErrInvitationUsed,
	ErrInvitationExpired,
	ErrDevicePaired,
	ErrDeviceRevoked,
	ErrDeviceReserved,
	ErrDeviceUnknown,
	ErrCredentialUnknown,
}

func authenticatorError(err error) error {
	if err == nil {
		return nil
	}
	for _, refusal := range deviceRefusals {
		if errors.Is(err, refusal) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", hubsync.ErrAuthorizationFailed, err)
}

func (a *Authenticator) Authenticate(ctx context.Context, conn net.Conn) (string, error) {
	hello, pair, err := hubsync.ReadAuthFrame(conn)
	if err != nil {
		return "", err
	}
	if hello != nil {
		deviceID, err := a.DB.Authenticate(ctx, hello.Credential)
		return deviceID, authenticatorError(err)
	}
	credential, err := a.DB.ConsumeReserved(ctx, pair.Invitation, pair.DeviceID, a.Reserved)
	if err != nil {
		return "", authenticatorError(err)
	}
	if err := hubsync.WriteCredentialReply(conn, hubsync.CredentialReply{
		DeviceID:   credential.DeviceID,
		Credential: credential.Secret,
	}); err != nil {
		return "", fmt.Errorf("registry: deliver credential: %w", err)
	}
	return credential.DeviceID, nil
}

func (a *Authenticator) Authorize(ctx context.Context, deviceID string) error {
	return authenticatorError(a.DB.Authorize(ctx, deviceID))
}

func (a *Authenticator) WatchRevocations(ctx context.Context, fn func(deviceID string)) error {
	return a.DB.WatchRevocations(ctx, a.PollInterval, fn)
}
