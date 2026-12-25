package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/transport/address/addresstest"
)

func TestRemoteInvitationEndToEnd(t *testing.T) {
	skipUnlessTransportE2E(t)
	t.Parallel()
	dir := transportTestDir(t)
	hubState := filepath.Join(dir, "hub")
	macState := filepath.Join(dir, "mac")
	vmState := filepath.Join(dir, "vm")
	region := writeDERPRegionFile(t, addresstest.StartDERP(t))
	serve, log, _ := startServeChild(t, filepath.Join(hubState, "hub.db"), hubState, region)
	if err := runPairOnly(t, macState, inviteCode(t, hubState)); err != nil {
		t.Fatal(err)
	}
	macID := readDeviceID(t, macState)
	request := []string{"devices", "invite", "--remote", "--state", macState, "--json"}

	var out bytes.Buffer
	runCommand := func(args ...string) error {
		out.Reset()
		return run(args, &out, io.Discard)
	}
	wantError := func(code string, args ...string) jsonError {
		t.Helper()
		if err := runCommand(args...); err == nil {
			t.Fatalf("%v succeeded, want %s", args, code)
		}
		var env jsonEnvelope
		if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Error == nil || env.Error.Code != code || string(env.Data) != "null" {
			t.Fatalf("want error %s with null data: %v, %#v", code, err, env.Error)
		}
		return *env.Error
	}
	verdict := wantError("invite_permission_required", request...)
	if !strings.Contains(verdict.Hint, "ohya devices grant-invite "+macID) {
		t.Fatal("permission denial omitted the grant command for this device")
	}
	if err := runCommand("devices", "grant-invite", macID, "--state", hubState); err != nil {
		t.Fatal(err)
	}
	devices := listedDevices(t, hubState)
	if len(devices) != 1 || devices[0].ID != macID || !devices[0].CanInvite {
		t.Fatalf("device list does not show the granted permission: %+v", devices)
	}
	if err := runCommand(request...); err != nil {
		t.Fatal(err)
	}
	invite := decodeInviteCommand[inviteJSONData](t, &out)
	if invite.ID == "" || invite.Code == "" || invite.ExpiresAt == "" {
		t.Fatal("remote invite omitted its ID, code, or expiry")
	}
	status := []string{"devices", "invite-status", invite.ID, "--state", macState, "--json"}
	if err := runCommand(status...); err != nil {
		t.Fatal(err)
	}
	if got := decodeInviteCommand[inviteStatusJSON](t, &out); got.State != "open" || got.UsedBy != "" {
		t.Fatalf("unused invitation status = %+v", got)
	}
	if err := runPairOnly(t, vmState, invite.Code); err != nil {
		t.Fatal(err)
	}
	vmID := readDeviceID(t, vmState)
	if err := runCommand(status...); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte(invite.Code)) {
		t.Fatal("invitation status disclosed the join code")
	}
	if got := decodeInviteCommand[inviteStatusJSON](t, &out); got.State != "used" || got.UsedBy != vmID {
		t.Fatalf("used invitation status = %+v; want device %s", got, vmID)
	}
	if err := runPairOnly(t, filepath.Join(dir, "second-vm"), invite.Code); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("second use gave %v; want used invitation refusal", err)
	}
	if err := runCommand("devices", "grant-invite", vmID, "--state", hubState); err != nil {
		t.Fatal(err)
	}
	wantError("invite_unavailable", "devices", "invite-status", invite.ID, "--state", vmState, "--json")
	if err := runCommand("devices", "revoke-invite", macID, "--state", hubState); err != nil {
		t.Fatal(err)
	}
	wantError("invite_permission_required", request...)
	wantError("invite_unavailable", status...)
	if err := runCommand("devices", "grant-invite", macID, "--state", hubState); err != nil {
		t.Fatal(err)
	}
	if err := runCommand(status...); err != nil {
		t.Fatalf("permission withdrawal affected pairing after regrant: %v", err)
	}
	stopChild(t, serve, log, 30*time.Second)
}

func decodeInviteCommand[T any](t *testing.T, out *bytes.Buffer) T {
	t.Helper()
	var env struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal("invalid invitation JSON envelope")
	}
	return env.Data
}
