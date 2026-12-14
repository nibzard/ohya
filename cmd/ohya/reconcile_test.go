package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
)

const reconcileDeviceID = "0123456789abcdef0123456789abcdef"

type reconcileEnvelope struct {
	Data struct {
		DeviceID    string `json:"device_id"`
		SourceID    string `json:"source_id"`
		CursorBytes int64  `json:"cursor_bytes"`
	} `json:"data"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func decodeReconcileJSON(t *testing.T, out string) reconcileEnvelope {
	t.Helper()
	var env reconcileEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("output is not one JSON envelope: %v\n%s", err, out)
	}
	if env.Error != nil {
		t.Fatalf("the command failed with %s: %s", env.Error.Code, out)
	}
	return env
}

func revokeState(t *testing.T, reg *registry.DB, deviceID string) registry.DeviceInfo {
	t.Helper()
	devices, err := reg.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if d.DeviceID == deviceID {
			return d
		}
	}
	t.Fatalf("the registry holds no device %s after the reconcile; devices = %+v", deviceID, devices)
	return registry.DeviceInfo{}
}

func TestReconcileCLICommands(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	registryPath := filepath.Join(dir, registry.FileName)
	reg, err := registry.Open(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	invitation, err := reg.Issue(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := reg.Consume(ctx, invitation.Secret, reconcileDeviceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runDevicesCommand([]string{
		"reconcile-revocation", "--state", dir, "--revoked-at-ms", "5000", "--json",
		reconcileDeviceID,
	}, &out, &out); err != nil {
		t.Fatalf("devices reconcile-revocation: %v\n%s", err, out.String())
	}
	if env := decodeReconcileJSON(t, out.String()); env.Data.DeviceID != reconcileDeviceID {
		t.Fatalf("unexpected output: %s", out.String())
	}
	reg, err = registry.Open(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if device := revokeState(t, reg, reconcileDeviceID); device.State != "revoked" || device.RevokedAtMS != 5000 {
		t.Fatalf("the registry holds device %+v after the reconcile; want it revoked at 5000 ms", device)
	}
	if _, err := reg.Authenticate(ctx, credential.Secret); !errors.Is(err, registry.ErrDeviceRevoked) {
		t.Fatalf("the credential of the revoked device authenticates with %v; want ErrDeviceRevoked", err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}

	postBackup := "fedcba9876543210fedcba9876543210"
	out.Reset()
	if err := runDevicesCommand([]string{
		"reconcile-revocation", "--state", dir, "--revoked-at-ms", "6000", "--json", postBackup,
	}, &out, &out); err != nil {
		t.Fatalf("devices reconcile-revocation of a device paired after the backup: %v\n%s", err, out.String())
	}
	if env := decodeReconcileJSON(t, out.String()); env.Data.DeviceID != postBackup {
		t.Fatalf("unexpected output: %s", out.String())
	}
	reg, err = registry.Open(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if device := revokeState(t, reg, postBackup); device.State != "revoked" || device.RevokedAtMS != 6000 {
		t.Fatalf("the registry holds device %+v after the reconcile; want a revoked tombstone at 6000 ms", device)
	}
	invitation, err = reg.Issue(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Consume(ctx, invitation.Secret, postBackup); !errors.Is(err, registry.ErrDeviceRevoked) {
		t.Fatalf("a device paired after the backup pairs again with %v; want ErrDeviceRevoked", err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.RegisterSource(ctx, "src-live", reconcileDeviceID, "claude-code", "/tmp/live.jsonl"); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"user","sessionId":"s-live","message":{"role":"user","content":"reconcile purge target"}}`
	res, err := hub.Ingest(ctx, store.Batch{
		SourceID: "src-live",
		DeviceID: reconcileDeviceID,
		Events: []store.Event{{
			Offset:        0,
			End:           int64(len(raw)) + 1,
			NativeID:      "s-live",
			Kind:          "message",
			Role:          "user",
			Text:          "reconcile purge target",
			RawJSON:       raw,
			ParserVersion: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	liveCursor := res.Cursor
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if liveCursor <= 10 {
		t.Fatalf("the stored cursor is %d; the test needs a source above 10 bytes", liveCursor)
	}

	for _, tc := range []struct {
		name   string
		cursor string
	}{
		{"stored cursor above the record", "10"},
		{"record below the tombstone", "1"},
	} {
		out.Reset()
		args := []string{
			"reconcile-purge", "--db", dbPath, "--device-id", reconcileDeviceID,
			"--agent", "claude-code", "--cursor", tc.cursor, "--json", "src-live",
		}
		if err := runSourcesCommand(args, &out, &out); err != nil {
			t.Fatalf("sources reconcile-purge (%s): %v\n%s", tc.name, err, out.String())
		}
		env := decodeReconcileJSON(t, out.String())
		if env.Data.SourceID != "src-live" || env.Data.CursorBytes != liveCursor {
			t.Fatalf("sources reconcile-purge (%s) printed %s; want the cursor %d that the hub keeps, not the flag %s",
				tc.name, out.String(), liveCursor, tc.cursor)
		}
		hub, err = store.Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		purged, err := hub.ListPurgedSources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(purged) != 1 || purged[0].SourceID != "src-live" || purged[0].Cursor != liveCursor ||
			purged[0].DeviceID != reconcileDeviceID || purged[0].Agent != "claude-code" {
			t.Fatalf("the hub holds %+v after the reconcile (%s); want one tombstone for src-live at cursor %d",
				purged, tc.name, liveCursor)
		}
		var events, sources int
		if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE source_id = 'src-live'`).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if err := hub.Writer().QueryRowContext(ctx, `SELECT count(*) FROM sources WHERE id = 'src-live'`).Scan(&sources); err != nil {
			t.Fatal(err)
		}
		if events != 0 || sources != 0 {
			t.Fatalf("after the reconcile (%s) the hub keeps %d events and %d source rows of src-live; want none", tc.name, events, sources)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
	}

	out.Reset()
	err = runSourcesCommand([]string{
		"reconcile-purge", "--db", filepath.Join(dir, "unused.db"), "--device-id", reconcileDeviceID,
		"--agent", "claude-code", "--cursor", "-1", "src-live",
	}, &out, &out)
	var usage usageError
	if !errors.As(err, &usage) {
		t.Fatalf("sources reconcile-purge with --cursor -1: %v\n%s", err, out.String())
	}
	if !strings.Contains(usage.msg, "--cursor") {
		t.Fatalf("usage error %q does not name the flag --cursor", usage.msg)
	}
	if out.Len() > 0 {
		t.Fatalf("a usage error printed %q on stdout; want nothing", out.String())
	}
}
