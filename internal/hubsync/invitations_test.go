package hubsync

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestRemoteInvitationReconnectReplaysNonce(t *testing.T) {
	type delivery struct {
		nonce string
		err   error
	}
	deliveries := make(chan delivery, 2)
	dials := 0
	session := NewRemoteSession(func(ctx context.Context) (net.Conn, error) {
		dials++
		sendReply := dials == 2
		client, hub := net.Pipe()
		go func() {
			defer hub.Close()
			_ = hub.SetDeadline(time.Now().Add(2 * time.Second))
			nonce, err := invitationTestExchange(hub, sendReply)
			deliveries <- delivery{nonce: nonce, err: err}
		}()
		return client, nil
	}, "paired-credential", RemoteSessionOptions{})
	defer session.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := session.IssueInvitation(ctx)
	if err != nil || reply.ID != "0123456789abcdef0123456789abcdef" || dials != 2 {
		t.Fatalf("issuance after a lost reply failed, dials = %d, err = %v", dials, err)
	}
	first, second := <-deliveries, <-deliveries
	if first.err != nil || second.err != nil || !ValidInvitationID(first.nonce) || first.nonce != second.nonce {
		t.Fatalf("retry changed the request nonce or lost a request: %v, %v", first.err, second.err)
	}
}

func invitationTestExchange(hub net.Conn, sendReply bool) (string, error) {
	if hello, _, err := ReadAuthFrame(hub); err != nil || hello == nil {
		return "", fmt.Errorf("read hello: %v", err)
	}
	if frame, err := ReadFrame(hub); err != nil || frame.Capabilities == nil || *frame.Capabilities&CapRemoteInvites == 0 {
		return "", fmt.Errorf("read invite capability: %v", err)
	}
	if err := WriteWelcome(hub, CapRemoteInvites); err != nil {
		return "", err
	}
	frame, err := ReadFrame(hub)
	if err != nil || frame.Invitation == nil {
		return "", fmt.Errorf("read invitation: %v", err)
	}
	if sendReply {
		err = writeInvitationPayload(hub, markerInvitationReply, maxInvitationReply,
			InvitationReply{ID: "0123456789abcdef0123456789abcdef", Code: "join-code", ExpiresAtMS: 12345})
	}
	return frame.Invitation.Nonce, err
}

func TestRemoteInvitationNegotiatesWithOlderHub(t *testing.T) {
	t.Run("hub without invite capability", func(t *testing.T) {
		testInviteUnsupported(t, func(hub net.Conn) error { return WriteWelcome(hub, 0) })
	})
	t.Run("hub without capability negotiation", func(t *testing.T) {
		testInviteUnsupported(t, func(hub net.Conn) error { return WriteError(hub, CodeMalformed, "unknown frame") })
	})
}

func testInviteUnsupported(t *testing.T, reply func(net.Conn) error) {
	t.Helper()
	client, hub := net.Pipe()
	defer hub.Close()
	result := make(chan error, 1)
	go func() {
		_ = hub.SetDeadline(time.Now().Add(time.Second))
		frame, err := ReadFrame(hub)
		if err != nil || frame.Capabilities == nil {
			result <- fmt.Errorf("expected capability negotiation: %v", err)
			return
		}
		result <- reply(hub)
	}()
	c := NewRemoteClient(client)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.invitation(ctx, InvitationRequest{Nonce: "0123456789abcdef0123456789abcdef"}); err != ErrRemoteInviteUnsupported {
		t.Fatalf("old hub = %v; want unsupported", err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
