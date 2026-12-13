package registry

import (
	"context"
	"errors"
	"testing"
)

func TestRemoteInvitationPermissionAndReplay(t *testing.T) {
	ctx := context.Background()
	reg := openTestRegistry(t)
	otherConnection, err := Open(reg.path)
	if err != nil {
		t.Fatal(err)
	}
	defer otherConnection.Close()
	const mac = "0123456789abcdef0123456789abcdef"
	const other = "fedcba9876543210fedcba9876543210"
	const nonce = "aaaabbbbccccddddeeeeffff00000000"
	pairTestDevice(t, reg, mac)
	pairTestDevice(t, reg, other)
	if _, err := reg.IssueAs(ctx, mac, nonce); !errors.Is(err, ErrInvitePermission) {
		t.Fatalf("new device invite = %v; want permission denied", err)
	}
	if err := otherConnection.SetInvitePermission(ctx, mac, true); err != nil {
		t.Fatal(err)
	}

	type attempt struct {
		inv Invitation
		err error
	}
	results := make(chan attempt, 2)
	for _, connection := range []*DB{reg, otherConnection} {
		go func() {
			inv, err := connection.IssueAs(ctx, mac, nonce)
			results <- attempt{inv, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.inv != second.inv || first.inv.ID == "" {
		t.Fatalf("concurrent delivery of same request did not return the same invitation: %v, %v", first.err, second.err)
	}
	listed, err := reg.ListInvitations(ctx)
	if err != nil || len(listed) != 3 {
		t.Fatalf("registry holds %d invitations, err = %v; want two used and one open", len(listed), err)
	}

	if err := reg.SetInvitePermission(ctx, other, true); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.InvitationStatusAs(ctx, other, first.inv.ID); !errors.Is(err, ErrInviteNotFound) {
		t.Fatalf("another issuer reads the status: %v", err)
	}
	otherInvite, err := reg.IssueAs(ctx, other, nonce)
	if err != nil || otherInvite.ID == first.inv.ID || otherInvite.Secret == first.inv.Secret {
		t.Fatalf("same request nonce on a different device did not create an independent invitation: %v", err)
	}

	if err := otherConnection.SetInvitePermission(ctx, mac, false); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.IssueAs(ctx, mac, nonce); !errors.Is(err, ErrInvitePermission) {
		t.Fatalf("replay after withdrawing permission = %v; want permission denied", err)
	}
	if _, err := reg.InvitationStatusAs(ctx, mac, first.inv.ID); !errors.Is(err, ErrInviteNotFound) {
		t.Fatalf("status after withdrawing permission = %v; want unavailable", err)
	}
	if err := reg.Authorize(ctx, mac); err != nil {
		t.Fatalf("withdrawing invite permission affected the device's pairing: %v", err)
	}
	const newVM = "abcdef0123456789abcdef0123456789"
	if _, err := reg.Consume(ctx, first.inv.Secret, newVM); err != nil {
		t.Fatalf("previously issued code should remain usable: %v", err)
	}
	if _, err := reg.IssueAs(ctx, newVM, nonce); !errors.Is(err, ErrInvitePermission) {
		t.Fatalf("new device inherited the issuer's permission: %v", err)
	}

	if err := otherConnection.Revoke(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.IssueAs(ctx, other, nonce); !errors.Is(err, ErrInvitePermission) {
		t.Fatalf("replay from a revoked device = %v", err)
	}
	if err := reg.SetInvitePermission(ctx, other, true); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("grant to a revoked device = %v; want ErrDeviceRevoked", err)
	}
}

func TestSetInvitePermissionNamesTheDeviceState(t *testing.T) {
	ctx := context.Background()
	reg := openTestRegistry(t)
	const active = "0123456789abcdef0123456789abcdef"
	const revoked = "ffffffffffffffffffffffffffffffff"
	const unpaired = "abababababababababababababababab"
	pairTestDevice(t, reg, active)
	pairTestDevice(t, reg, revoked)
	if err := reg.Revoke(ctx, revoked); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		deviceID string
		want     error
	}{
		{"revoked", revoked, ErrDeviceRevoked},
		{"not paired", unpaired, ErrDeviceUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, allowed := range []bool{true, false} {
				if err := reg.SetInvitePermission(ctx, tc.deviceID, allowed); !errors.Is(err, tc.want) {
					t.Fatalf("SetInvitePermission(%v) = %v; want %v", allowed, err, tc.want)
				}
			}
		})
	}
	if err := reg.SetInvitePermission(ctx, active, true); err != nil {
		t.Fatalf("grant to an active device: %v", err)
	}
}

func TestRemoteInvitationStatusReportsExpiry(t *testing.T) {
	ctx := context.Background()
	reg := openTestRegistry(t)
	const mac = "0123456789abcdef0123456789abcdef"
	pairTestDevice(t, reg, mac)
	if err := reg.SetInvitePermission(ctx, mac, true); err != nil {
		t.Fatal(err)
	}
	remote, err := reg.IssueAs(ctx, mac, "aaaabbbbccccddddeeeeffff00000000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.writer.ExecContext(ctx, `UPDATE invitations SET expires_at_ms = 1 WHERE id = ?`, remote.ID); err != nil {
		t.Fatal(err)
	}
	status, err := reg.InvitationStatusAs(ctx, mac, remote.ID)
	if err != nil || !status.Expired || status.UsedBy != "" {
		t.Fatalf("expired status = %#v, %v", status, err)
	}
}
