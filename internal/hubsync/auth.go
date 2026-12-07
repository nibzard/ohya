package hubsync

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/nibzard/ohya/internal/device"
)

type Hello struct {
	Credential string
}

type PairRequest struct {
	Invitation string
	DeviceID   string
}

type CredentialReply struct {
	DeviceID   string
	Credential string
}

func ReadAuthFrame(r io.Reader) (*Hello, *PairRequest, error) {
	fr := &frameReader{r: r}
	marker, err := fr.u8()
	if err != nil {
		return nil, nil, fmt.Errorf("hubsync: read auth frame: %w", err)
	}
	version, err := fr.u8()
	if err != nil {
		return nil, nil, fmt.Errorf("hubsync: read auth frame: %w", err)
	}
	if version != ProtocolVersion {
		return nil, nil, fmt.Errorf("%w: auth frame carries version %d, want %d",
			ErrVersion, version, ProtocolVersion)
	}
	switch marker {
	case markerHello:
		credential, err := fr.str16(maxSecretLen, "credential")
		if err != nil {
			return nil, nil, err
		}
		return &Hello{Credential: credential}, nil, nil
	case markerPair:
		var p PairRequest
		if p.Invitation, err = fr.str16(maxSecretLen, "invitation"); err != nil {
			return nil, nil, err
		}
		if p.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
			return nil, nil, err
		}
		if !device.ValidID(p.DeviceID) {
			return nil, nil, fmt.Errorf(
				"hubsync: read auth frame: pairing request carries a device ID that is not 32 lowercase hex characters")
		}
		return nil, &p, nil
	default:
		return nil, nil, fmt.Errorf("hubsync: bad auth frame marker %q; want a credential hello or a pairing request", marker)
	}
}

func WriteHello(w io.Writer, credential string) error {
	if credential == "" {
		return fmt.Errorf("hubsync: hello has an empty credential")
	}
	if len(credential) > maxSecretLen {
		return fmt.Errorf("%w: credential length %d exceeds %d", ErrTooLarge, len(credential), maxSecretLen)
	}
	head := []byte{markerHello, ProtocolVersion}
	head = appendLen16(head, credential)
	head = append(head, credential...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("%w: hubsync: write hello: %w", ErrTransport, err)
	}
	return nil
}

func WritePairRequest(w io.Writer, invitation, deviceID string) error {
	for _, f := range []struct {
		value string
		max   int
		what  string
	}{
		{invitation, maxSecretLen, "invitation"},
		{deviceID, maxDeviceIDLen, "device ID"},
	} {
		if f.value == "" {
			return fmt.Errorf("hubsync: pairing request has an empty %s", f.what)
		}
		if len(f.value) > f.max {
			return fmt.Errorf("%w: %s length %d exceeds %d", ErrTooLarge, f.what, len(f.value), f.max)
		}
	}
	head := []byte{markerPair, ProtocolVersion}
	head = appendLen16(head, invitation)
	head = append(head, invitation...)
	head = appendLen16(head, deviceID)
	head = append(head, deviceID...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write pairing request: %w", err)
	}
	return nil
}

func WriteCredentialReply(w io.Writer, r CredentialReply) error {
	for _, f := range []struct {
		value string
		max   int
		what  string
	}{
		{r.DeviceID, maxDeviceIDLen, "device ID"},
		{r.Credential, maxSecretLen, "credential"},
	} {
		if f.value == "" {
			return fmt.Errorf("hubsync: credential reply has an empty %s", f.what)
		}
		if len(f.value) > f.max {
			return fmt.Errorf("%w: %s length %d exceeds %d", ErrTooLarge, f.what, len(f.value), f.max)
		}
	}
	head := []byte{markerCredential, ProtocolVersion}
	head = appendLen16(head, r.DeviceID)
	head = append(head, r.DeviceID...)
	head = appendLen16(head, r.Credential)
	head = append(head, r.Credential...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write credential reply: %w", err)
	}
	return nil
}

func ReadCredentialReply(r io.Reader) (CredentialReply, *Error, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return CredentialReply{}, nil, err
	}
	switch marker {
	case markerCredential:
		var reply CredentialReply
		if reply.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
			return CredentialReply{}, nil, err
		}
		if reply.Credential, err = fr.str16(maxSecretLen, "credential"); err != nil {
			return CredentialReply{}, nil, err
		}
		return reply, nil, nil
	case markerError:
		perr, err := readErrorFrame(fr)
		if err != nil {
			return CredentialReply{}, nil, err
		}
		return CredentialReply{}, perr, nil
	default:
		return CredentialReply{}, nil, fmt.Errorf("hubsync: bad pairing reply marker %q", marker)
	}
}

func Pair(ctx context.Context, conn net.Conn, invitation, deviceID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	deadline := time.Now().Add(DefaultRemoteTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Unix(1, 0))
		close(canceled)
	})
	defer func() {
		if !stop() {
			<-canceled
		}
		_ = conn.SetDeadline(time.Time{})
	}()

	if err := WritePairRequest(conn, invitation, deviceID); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	reply, perr, err := ReadCredentialReply(conn)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("hubsync: pair: %w", err)
	}
	if perr != nil {
		return "", perr
	}
	if reply.DeviceID != deviceID {
		return "", fmt.Errorf("hubsync: pair: hub enrolled device %s, not %s", reply.DeviceID, deviceID)
	}
	return reply.Credential, nil
}
