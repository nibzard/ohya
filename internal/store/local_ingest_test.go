package store

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func wantKnown(t *testing.T, hub *DB, deviceID string, want bool) {
	t.Helper()
	got, err := hub.DeviceIDKnown(context.Background(), deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("DeviceIDKnown(%q) = %v; want %v", deviceID, got, want)
	}
}

func TestDeviceIDKnownFindsEachIdentityStore(t *testing.T) {
	hub := ingestHub(t)
	ctx := context.Background()
	ingestOnly := "0123456789abcdef0123456789abc001"
	sourceOnly := "0123456789abcdef0123456789abc002"
	sessionOnly := "0123456789abcdef0123456789abc003"
	writerOnly := "0123456789abcdef0123456789abc004"
	eventOwner := "0123456789abcdef0123456789abc005"
	ids := []string{ingestOnly, sourceOnly, sessionOnly, writerOnly, eventOwner}

	for _, id := range ids {
		wantKnown(t, hub, id, false)
	}
	wantKnown(t, hub, "", false)

	if err := hub.RecordLocalIngestDevice(ctx, ingestOnly); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, ingestOnly, true)

	if err := hub.RegisterSource(ctx, "src-source-only", sourceOnly, "claude-code", "/source-only.jsonl"); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, sourceOnly, true)

	if _, err := hub.Writer().ExecContext(ctx,
		`INSERT INTO sessions (id, agent, device_id, native_id) VALUES (?, 'claude-code', ?, 'native')`,
		SessionID(sessionOnly, "claude-code", "native"), sessionOnly); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, sessionOnly, true)

	if err := hub.RegisterSource(ctx, "src-events", eventOwner, "claude-code", "/events.jsonl"); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, eventOwner, true)
	mustIngestAs(t, hub, eventOwner, Batch{SourceID: "src-events", Events: []Event{mkEvent(0, rawUser("annotated by its reader"))}})
	if _, err := hub.Annotate(ctx, writerOnly, []AnnotationOp{{
		Op: AnnotationUpsert, EventID: 1, Namespace: "tags", Key: "review", Value: `{"status":"open"}`,
	}}); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, writerOnly, true)

	if known, err := hub.DeviceIDKnown(ctx, ingestOnly); err != nil || !known {
		t.Fatalf("the recorded local ingest device reads as %v, %v; want known", known, err)
	}
	for _, near := range []string{
		"0123456789abcdef0123456789abc000",
		"0123456789abcdef0123456789ABC001",
		ingestOnly + ":ohya-synthetic",
		ingestOnly[:31],
		"ffffffffffffffffffffffffffffffff",
	} {
		wantKnown(t, hub, near, false)
	}
}

func TestDeviceIDKnownFindsADeviceWithOnlyATombstone(t *testing.T) {
	hub := ingestHub(t)
	ctx := context.Background()
	purged := "0123456789abcdef0123456789abc006"
	if err := hub.RegisterSource(ctx, "src-purged", purged, "claude-code", "/purged.jsonl"); err != nil {
		t.Fatal(err)
	}
	mustIngestAs(t, hub, purged, Batch{SourceID: "src-purged", Events: []Event{mkEvent(0, rawUser("purged later"))}})
	if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Agent: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	wantKnown(t, hub, purged, true)
}

func TestDeviceIDKnownReportsAFailedLookup(t *testing.T) {
	hub := ingestHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hub.DeviceIDKnown(ctx, "0123456789abcdef0123456789abcdef"); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeviceIDKnown with an ended context err = %v; want context.Canceled", err)
	}
}

func TestLocalIngestDevicesLimitsItsList(t *testing.T) {
	hub := ingestHub(t)
	ctx := context.Background()
	devices := []string{
		"0123456789abcdef0123456789abc001",
		"0123456789abcdef0123456789abc002",
		"0123456789abcdef0123456789abc003",
	}
	for _, id := range devices {
		if err := hub.RecordLocalIngestDevice(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := hub.LocalIngestDevices(ctx, len(devices)); err != nil || !slices.Equal(got, devices) {
		t.Fatalf("LocalIngestDevices(%d) = %v, %v; want %v", len(devices), got, err, devices)
	}
	if got, err := hub.LocalIngestDevices(ctx, 2); err != nil || !slices.Equal(got, devices[:2]) {
		t.Fatalf("LocalIngestDevices(2) = %v, %v; want %v", got, err, devices[:2])
	}
	for _, limit := range []int{0, -1} {
		got, err := hub.LocalIngestDevices(ctx, limit)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("LocalIngestDevices(%d) = %v, %v; want an empty list", limit, got, err)
		}
	}
}
