package registry

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

var (
	ErrInvitePermission = errors.New("registry: device does not have permission to invite")
	ErrInviteNotFound   = errors.New("registry: invitation not found")
)

func (d *DB) SetInvitePermission(ctx context.Context, deviceID string, allowed bool) error {
	res, err := d.writer.ExecContext(ctx,
		`UPDATE devices SET can_invite = ? WHERE device_id = ? AND state = 'active'`, allowed, deviceID)
	if err != nil {
		return fmt.Errorf("registry: set invite permission: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("registry: set invite permission: %w", err)
	}
	if n == 0 {
		var state string
		err := d.writer.QueryRowContext(ctx,
			`SELECT state FROM devices WHERE device_id = ?`, deviceID).Scan(&state)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("registry: set invite permission: %w (device %s)", ErrDeviceUnknown, deviceID)
		case err != nil:
			return fmt.Errorf("registry: set invite permission: %w", err)
		case state == "revoked":
			return fmt.Errorf("registry: set invite permission: %w (device %s)", ErrDeviceRevoked, deviceID)
		default:
			return fmt.Errorf("registry: set invite permission: %s: device state is %q", deviceID, state)
		}
	}
	return nil
}

func (d *DB) IssueAs(ctx context.Context, deviceID, nonce string) (Invitation, error) {
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return Invitation{}, fmt.Errorf("registry: begin remote invitation: %w", err)
	}
	defer tx.Rollback()

	var credentialDigest string
	err = tx.QueryRowContext(ctx,
		`SELECT credential_digest FROM devices WHERE device_id = ? AND state = 'active' AND can_invite = 1`,
		deviceID).Scan(&credentialDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, ErrInvitePermission
	}
	if err != nil {
		return Invitation{}, fmt.Errorf("registry: check invite permission: %w", err)
	}

	mac := hmac.New(sha256.New, []byte(credentialDigest))
	mac.Write([]byte("ohya remote invitation v1:"))
	mac.Write([]byte(nonce))
	secret := hex.EncodeToString(mac.Sum(nil))
	inv := Invitation{Secret: secret}
	err = tx.QueryRowContext(ctx,
		`SELECT id, created_at_ms, expires_at_ms FROM invitations WHERE secret_digest = ? AND issued_by = ?`,
		digest(secret), deviceID).Scan(&inv.ID, &inv.CreatedAtMS, &inv.ExpiresAtMS)
	switch {
	case err == nil:
		return inv, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Invitation{}, fmt.Errorf("registry: read remote invitation: %w", err)
	}
	inv, err = newInvitation(secret, DefaultInvitationTTL)
	if err != nil {
		return Invitation{}, err
	}
	if err := insertInvitation(ctx, tx, inv, &deviceID); err != nil {
		return Invitation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Invitation{}, fmt.Errorf("registry: commit remote invitation: %w", err)
	}
	return inv, nil
}

func (d *DB) InvitationStatusAs(ctx context.Context, deviceID, id string) (InvitationInfo, error) {
	var inv InvitationInfo
	var usedBy sql.NullString
	err := d.writer.QueryRowContext(ctx,
		`SELECT i.id, i.state, i.used_by, i.expires_at_ms
		 FROM invitations i JOIN devices d ON d.device_id = i.issued_by
		 WHERE i.id = ? AND d.device_id = ? AND d.state = 'active' AND d.can_invite = 1`,
		id, deviceID).Scan(&inv.ID, &inv.State, &usedBy, &inv.ExpiresAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return InvitationInfo{}, ErrInviteNotFound
	}
	if err != nil {
		return InvitationInfo{}, fmt.Errorf("registry: read invitation status: %w", err)
	}
	inv.UsedBy = usedBy.String
	inv.Expired = inv.State == "open" && time.Now().UnixMilli() >= inv.ExpiresAtMS
	return inv, nil
}
