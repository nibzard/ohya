package hubsync

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	invitationTokenBytes = 16
	maxInvitationRequest = 128
	maxInvitationReply   = 9 << 10
)

var ErrRemoteInviteUnsupported = errors.New("hubsync: hub does not support remote invitations")

type InvitationRequest struct {
	Nonce string `json:"nonce,omitempty"`
	ID    string `json:"id,omitempty"`
}

type InvitationReply struct {
	ID          string `json:"id"`
	Code        string `json:"code,omitempty"`
	ExpiresAtMS int64  `json:"expires_at_ms"`
	State       string `json:"state,omitempty"`
	UsedBy      string `json:"used_by,omitempty"`
}

type InvitationHandler func(context.Context, string, InvitationRequest) (InvitationReply, error)

func ValidInvitationID(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == invitationTokenBytes && hex.EncodeToString(b) == s
}

func (r InvitationRequest) valid() bool {
	return r.ID == "" && ValidInvitationID(r.Nonce) || r.Nonce == "" && ValidInvitationID(r.ID)
}

func readInvitationPayload(fr *frameReader, limit int, dst any) error {
	n, err := fr.u32()
	if err != nil {
		return err
	}
	raw, err := fr.bytes(n, limit, "invitation payload")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errors.New("hubsync: invalid invitation payload")
	}
	return nil
}

func writeInvitationPayload(w io.Writer, marker byte, limit int, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return ErrTooLarge
	}
	return writePayload(w, marker, raw)
}

func readInvitationRequest(fr *frameReader) (InvitationRequest, error) {
	var req InvitationRequest
	err := readInvitationPayload(fr, maxInvitationRequest, &req)
	return req, err
}

func readInvitationReply(r io.Reader) (InvitationReply, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return InvitationReply{}, err
	}
	switch marker {
	case markerInvitationReply:
		var reply InvitationReply
		err := readInvitationPayload(fr, maxInvitationReply, &reply)
		return reply, err
	case markerError:
		refusal, err := readErrorFrame(fr)
		if err != nil {
			return InvitationReply{}, err
		}
		return InvitationReply{}, refusal
	default:
		return InvitationReply{}, fmt.Errorf("hubsync: bad invitation reply marker %q", marker)
	}
}

func (e *Endpoint) handleInvitation(ctx context.Context, w io.Writer, deviceID string, req InvitationRequest) bool {
	if e.opts.Invitation == nil {
		return WriteError(w, CodeNoRemote, "remote invitations are disabled") != nil
	}
	if !req.valid() {
		return WriteError(w, CodeRejected, "an invitation request needs one valid nonce or invitation ID") != nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := e.opts.Invitation(ctx, deviceID, req)
	if err != nil {
		var refusal *Error
		if errors.As(err, &refusal) {
			return WriteError(w, refusal.Code, refusal.Message) != nil
		}
		return WriteError(w, CodeInternal, "remote invitation operation failed") != nil
	}
	return writeInvitationPayload(w, markerInvitationReply, maxInvitationReply, reply) != nil
}

func (c *RemoteClient) invitation(ctx context.Context, req InvitationRequest) (InvitationReply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var caps Capabilities
	var refusal *Error
	err := c.roundTrip(ctx,
		func(w io.Writer) error { return WriteCapabilities(w, CapRemoteInvites) },
		func(r io.Reader) error {
			var err error
			caps, refusal, err = ReadWelcome(r)
			return err
		})
	if err != nil {
		return InvitationReply{}, err
	}
	if refusal != nil {
		if refusal.Code == CodeMalformed {
			return InvitationReply{}, ErrRemoteInviteUnsupported
		}
		return InvitationReply{}, refusal
	}
	if caps&CapRemoteInvites == 0 {
		return InvitationReply{}, ErrRemoteInviteUnsupported
	}
	var reply InvitationReply
	err = c.roundTrip(ctx,
		func(w io.Writer) error { return writeInvitationPayload(w, markerInvitation, maxInvitationRequest, req) },
		func(r io.Reader) error {
			var err error
			reply, err = readInvitationReply(r)
			return err
		})
	return reply, err
}

func (s *RemoteSession) IssueInvitation(ctx context.Context) (InvitationReply, error) {
	var nonce [invitationTokenBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return InvitationReply{}, err
	}
	return s.invitation(ctx, InvitationRequest{Nonce: hex.EncodeToString(nonce[:])})
}

func (s *RemoteSession) InvitationStatus(ctx context.Context, id string) (InvitationReply, error) {
	return s.invitation(ctx, InvitationRequest{ID: id})
}

func (s *RemoteSession) invitation(ctx context.Context, req InvitationRequest) (InvitationReply, error) {
	if !req.valid() {
		return InvitationReply{}, errors.New("hubsync: invalid invitation request")
	}
	var reply InvitationReply
	err := s.call(ctx, func(c *RemoteClient) error {
		var err error
		reply, err = c.invitation(ctx, req)
		return err
	})
	return reply, err
}
