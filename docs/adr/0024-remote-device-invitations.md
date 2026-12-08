# 0024: Delegate invitation issuance to a paired device

Status: accepted, 2026-12-08.

## Context

The hub may run on a different machine from the macOS app. The user needs
to add a device from the app. A normal pairing credential allows sync and
recall. Admitting other devices requires a separate grant.

## Decision

The hub operator grants and withdraws the invite permission with
`ohya devices grant-invite` and `ohya devices revoke-invite`. The hub
takes the issuer from the authenticated connection. The request names only
a nonce or invitation ID. The grant applies to a single paired device. A join code admits a
device with the default permissions. Device revocation clears the grant.
Withdrawal stops issuance and status access. An invitation already issued
follows the same single-use and expiry rules as an invite issued on the hub.

Registry schema 3 adds `devices.can_invite` with a false default and
`invitations.issued_by` with a null default. Existing devices can sync and
recall after upgrade. Existing invitations retain their state. The migration
is automatic when the hub or a local device command opens the registry.
Older hub binaries cannot open the migrated registry.

Remote commands negotiate the invitation capability over the existing
authenticated transport. Older hubs can continue to serve sync and
recall. The remote CLI reports an upgrade hint for invitation commands.
The protocol keeps its version and uses request marker `J` and reply
marker `j`. Payloads are length-prefixed and bounded. A status reply omits
the code and contains only the requested invitation owned by the issuer.
The status read checks permission in the same statement.

Remote issuance uses a random 128-bit request nonce. The hub uses
HMAC-SHA256 with the stored credential digest as its key and the
invitation-specific label and nonce as its input. It stores a digest of
the resulting invitation secret. The grant check and insertion share an
immediate transaction. Repeating the request returns the original ID,
secret, and expiry. If the client fails
after the hub commits and never receives the reply, the unused invitation
expires after 15 minutes. A fresh command starts a new request.

The app keeps the join code in memory and uses its existing concealed
clipboard copy. It checks status for the current invitation while the
Devices panel is visible. The device to be added still uses the existing
interactive installer.

## Alternatives

SSH requires a separate route and shell access to the hub. An inbound
pairing request from an unpaired device requires a discovery and approval
protocol. The existing authenticated Ohya connection can carry an invite
request and leave admission with the hub.

## Verification

[`Invitations.tla`](../../tla/Invitations.tla) models grant changes,
issuance, replay, consumption, expiry, and issuer-only status disclosure.
[`Auth.tla`](../../tla/Auth.tla) models the pairing and device-revocation
rules shared by local and remote invitations.
