package uploader

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/hubsync"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/watch"
)

func TestUploaderQuotaExceededPreservesCheckpointAndResumes(t *testing.T) {
	ctx := context.Background()
	hubDir := t.TempDir()
	dbPath := filepath.Join(hubDir, "hub.db")
	db := openHubDB(t, dbPath)
	reg, err := registry.Open(filepath.Join(hubDir, registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	devID := "0123456789abcdef0123456789abcdef"
	inv, err := reg.Issue(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := reg.Consume(ctx, inv.Secret, devID)
	if err != nil {
		t.Fatal(err)
	}

	h := serve(t, db, reg, hubsync.Options{
		DBPath:     dbPath,
		MaxDBBytes: 1,
	})

	devDir := t.TempDir()
	srcRoot := t.TempDir()
	srcPath := filepath.Join(srcRoot, "sess.jsonl")
	line := `{"type":"user","sessionId":"s1","message":{"role":"user","content":"quota test"}}` + "\n"
	if err := os.WriteFile(srcPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := watch.New(devDir, "claude-code", watch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	up, err := New(w, device.Credential{DeviceID: cred.DeviceID, Secret: cred.Secret},
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", h.addr)
		},
		Options{
			Agent:                "claude-code",
			QuotaRecheckInterval: 20 * time.Millisecond,
			Log:                  &logBuf,
		})
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()

	stats, err := up.Sync(ctx, []string{srcPath})
	if err != nil {
		t.Fatalf("Sync under quota: %v", err)
	}
	if stats.Inserted != 0 || stats.Acknowledged != 0 {
		t.Fatalf("expected 0 inserted/acked under quota, got %+v", stats)
	}
	if !strings.Contains(logBuf.String(), "protected cursor 0") {
		t.Fatalf("expected protected cursor log, got:\n%s", logBuf.String())
	}

	sources, err := watch.InspectSources(devDir, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sources {
		if s.CursorBytes != 0 {
			t.Fatalf("checkpoint advanced under quota: cursor=%d, want 0", s.CursorBytes)
		}
	}

	h.stop()
	h2 := serve(t, db, reg, hubsync.Options{
		DBPath:     dbPath,
		MaxDBBytes: 64 << 20,
	})
	h = h2
	up.dial = func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", h2.addr)
	}
	up.Close()

	time.Sleep(25 * time.Millisecond)
	stats2, err := up.Sync(ctx, []string{srcPath})
	if err != nil {
		t.Fatalf("Sync after quota raised: %v", err)
	}
	if stats2.Inserted != 1 || stats2.Acknowledged != int64(len(line)) {
		t.Fatalf("expected upload to resume, got %+v", stats2)
	}
	_ = store.ErrQuotaExceeded
}
