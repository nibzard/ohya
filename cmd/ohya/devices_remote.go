package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/registry"
)

type hubInvitations struct {
	reg     *registry.DB
	hubAddr string
}

func (h hubInvitations) handle(ctx context.Context, deviceID string, req hubsync.InvitationRequest) (hubsync.InvitationReply, error) {
	if req.ID == "" {
		inv, err := h.reg.IssueAs(ctx, deviceID, req.Nonce)
		if errors.Is(err, registry.ErrInvitePermission) {
			return hubsync.InvitationReply{}, &hubsync.Error{Code: hubsync.CodeInvitePermission, Message: deviceID}
		}
		if err != nil {
			return hubsync.InvitationReply{}, err
		}
		return hubsync.InvitationReply{ID: inv.ID, Code: formatJoinCode(inv.Secret, h.hubAddr), ExpiresAtMS: inv.ExpiresAtMS}, nil
	}

	inv, err := h.reg.InvitationStatusAs(ctx, deviceID, req.ID)
	if errors.Is(err, registry.ErrInviteNotFound) {
		return hubsync.InvitationReply{}, &hubsync.Error{Code: hubsync.CodeInviteNotFound, Message: "invitation is unavailable"}
	}
	if err != nil {
		return hubsync.InvitationReply{}, err
	}
	state := inv.State
	if inv.Expired {
		state = "expired"
	}
	return hubsync.InvitationReply{ID: inv.ID, ExpiresAtMS: inv.ExpiresAtMS, State: state, UsedBy: inv.UsedBy}, nil
}

func runSetInvitePermission(args []string, allowed bool, stdout io.Writer) error {
	command := "ohya devices revoke-invite"
	action := "withdraw permission to invite devices"
	if allowed {
		command = "ohya devices grant-invite"
		action = "grant permission to invite devices"
	}
	spec := commandSpec{
		name: command, usageLine: command + " <device-id> [flags]", synopsis: action,
		args: "<device-id>  the paired device ID shown by ohya devices list",
	}
	flags, err := newRegistryFlags(spec)
	if err != nil {
		return err
	}
	if err := flags.c.parse(args, stdout); err != nil {
		return err
	}
	if flags.c.fs.NArg() != 1 {
		return flags.c.usageErrorf("expected one paired device ID")
	}
	deviceID := flags.c.fs.Arg(0)
	reg, err := flags.openRegistry()
	if err != nil {
		return jsonFailurePrint(*flags.json, stdout, command, err)
	}
	defer reg.Close()
	if err := reg.SetInvitePermission(context.Background(), deviceID, allowed); err != nil {
		return jsonFailurePrint(*flags.json, stdout, command, err)
	}
	if *flags.json {
		data := struct {
			DeviceID  string `json:"device_id"`
			CanInvite bool   `json:"can_invite"`
		}{DeviceID: deviceID, CanInvite: allowed}
		return printJSON(stdout, command, data)
	}
	if allowed {
		fmt.Fprintln(stdout, deviceID, "can invite devices")
	} else {
		fmt.Fprintln(stdout, deviceID, "can no longer invite devices")
	}
	return nil
}

func remoteInvitation(flags *registryFlags, id string) (hubsync.InvitationReply, error) {
	state := *flags.state
	var explicitState bool
	flags.c.fs.Visit(func(f *flag.Flag) {
		if f.Name == "state" {
			explicitState = true
		}
	})
	if !explicitState {
		state = filepath.Join(state, "join")
	}
	session, closeSession, err := openJoinedSession(state, nil, hubsync.RemoteSessionOptions{})
	if err != nil {
		return hubsync.InvitationReply{}, err
	}
	defer closeSession()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var reply hubsync.InvitationReply
	if id == "" {
		reply, err = session.IssueInvitation(ctx)
	} else {
		reply, err = session.InvitationStatus(ctx, id)
	}
	return reply, classifyRemoteInvitationError(err)
}

func classifyRemoteInvitationError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hubsync.ErrRemoteInviteUnsupported):
		return classify(errors.New("this hub does not support remote invitations"), "remote_invites_unsupported", "upgrade ohya on the hub")
	case errors.Is(err, hubsync.ErrRemoteUnauthorized):
		return classify(err, "unauthorized", "check this device's pairing on the hub")
	case errors.Is(err, hubsync.ErrTransport), errors.Is(err, context.DeadlineExceeded):
		return classify(err, "hub_unreachable", "check the hub connection and try again")
	}
	var refusal *hubsync.Error
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case hubsync.CodeInvitePermission:
			hint := "on the hub, run ohya devices grant-invite with this device's ID"
			if deviceID := refusal.Message; device.ValidID(deviceID) {
				hint = "on the hub, run ohya devices grant-invite " + deviceID
			}
			return classify(errors.New("this device needs permission to invite devices"), "invite_permission_required", hint)
		case hubsync.CodeInviteNotFound:
			return classify(err, "invite_unavailable", "check the invitation ID and this device's invite permission on the hub")
		case hubsync.CodeBusy:
			return classify(err, "server_busy", "wait briefly and retry")
		}
	}
	return err
}

var devicesInviteStatusSpec = commandSpec{
	name: "ohya devices invite-status", usageLine: "ohya devices invite-status <id> [flags]",
	synopsis: "check an invitation you issued on the joined hub",
	args:     "<id>  the invitation ID shown by ohya devices invite --remote",
}

type inviteStatusJSON struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	UsedBy    string `json:"used_by,omitempty"`
	ExpiresAt string `json:"expires_at"`
}

func runInviteStatus(args []string, stdout io.Writer) error {
	flags, err := newRegistryFlags(devicesInviteStatusSpec)
	if err != nil {
		return err
	}
	if err := flags.c.parse(args, stdout); err != nil {
		return err
	}
	if flags.c.fs.NArg() != 1 || !hubsync.ValidInvitationID(flags.c.fs.Arg(0)) {
		return flags.c.usageErrorf("expected one invitation ID from ohya devices invite --remote")
	}
	reply, err := remoteInvitation(flags, flags.c.fs.Arg(0))
	if err != nil {
		return jsonFailurePrint(*flags.json, stdout, devicesInviteStatusSpec.name, err)
	}
	data := inviteStatusJSON{ID: reply.ID, State: reply.State, UsedBy: reply.UsedBy, ExpiresAt: msTime(reply.ExpiresAtMS)}
	if *flags.json {
		return printJSON(stdout, devicesInviteStatusSpec.name, data)
	}
	if data.UsedBy != "" {
		fmt.Fprintf(stdout, "%s %s by %s\n", data.ID, data.State, data.UsedBy)
	} else {
		fmt.Fprintf(stdout, "%s %s (expires %s)\n", data.ID, data.State, data.ExpiresAt)
	}
	return nil
}
