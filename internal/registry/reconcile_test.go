package registry

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestReconcileRevocation(t *testing.T) {
	ctx := context.Background()
	reg, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	devExisting := "0123456789abcdef0123456789abcdef"
	devPostBackup := "fedcba9876543210fedcba9876543210"

	inv, err := reg.Issue(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := reg.Consume(ctx, inv.Secret, devExisting)
	if err != nil {
		t.Fatal(err)
	}

	if err := reg.ReconcileRevocation(ctx, devExisting, 5000); err != nil {
		t.Fatalf("ReconcileRevocation(existing): %v", err)
	}
	if err := reg.ReconcileRevocation(ctx, devExisting, 5000); err != nil {
		t.Fatalf("ReconcileRevocation(idempotent): %v", err)
	}
	if _, err := reg.Authenticate(ctx, cred.Secret); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("expected ErrDeviceRevoked, got %v", err)
	}

	if err := reg.ReconcileRevocation(ctx, devPostBackup, 6000); err != nil {
		t.Fatalf("ReconcileRevocation(post-backup): %v", err)
	}
	inv2, err := reg.Issue(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Consume(ctx, inv2.Secret, devPostBackup); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("expected ErrDeviceRevoked on re-pair attempt, got %v", err)
	}
}
