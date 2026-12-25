package hubsync

import (
	"context"
	"fmt"
	"io"
	"net"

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
	marker, err := fr.head("auth frame")
	if err != nil {
		return nil, nil, err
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
	if err := checkFields("hello", []boundedField{{credential, maxSecretLen, "credential"}}); err != nil {
		return err
	}
	head := []byte{markerHello, ProtocolVersion}
	head = appendStr16(head, credential)
	return transportError(writeFrame(w, "hello", head))
}

func WritePairRequest(w io.Writer, invitation, deviceID string) error {
	if err := checkFields("pairing request", []boundedField{
		{invitation, maxSecretLen, "invitation"},
		{deviceID, maxDeviceIDLen, "device ID"},
	}); err != nil {
		return err
	}
	head := []byte{markerPair, ProtocolVersion}
	head = appendStr16(head, invitation)
	head = appendStr16(head, deviceID)
	return writeFrame(w, "pairing request", head)
}

func WriteCredentialReply(w io.Writer, r CredentialReply) error {
	if err := checkFields("credential reply", []boundedField{
		{r.DeviceID, maxDeviceIDLen, "device ID"},
		{r.Credential, maxSecretLen, "credential"},
	}); err != nil {
		return err
	}
	head := []byte{markerCredential, ProtocolVersion}
	head = appendStr16(head, r.DeviceID)
	head = appendStr16(head, r.Credential)
	return writeFrame(w, "credential reply", head)
}

func ReadCredentialReply(r io.Reader) (CredentialReply, *Error, error) {
	return readReply(r, markerCredential, "pairing reply", readCredential)
}

func readCredential(fr *frameReader) (CredentialReply, error) {
	var reply CredentialReply
	var err error
	if reply.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return CredentialReply{}, err
	}
	if reply.Credential, err = fr.str16(maxSecretLen, "credential"); err != nil {
		return CredentialReply{}, err
	}
	return reply, nil
}

func Pair(ctx context.Context, conn net.Conn, invitation, deviceID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	defer boundExchange(ctx, conn, DefaultRemoteTimeout)()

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
