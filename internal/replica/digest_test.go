package replica

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateDigestVector(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pages")
	b := make([]byte, 1024)
	copy(b, sqliteMagic)
	b[16], b[1023] = 2, 17
	b[24], b[95], b[99] = 3, 4, 5
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	file, state, err := stagedDigests(context.Background(), p)
	want, readErr := FileSHA256(p)
	if err != nil || readErr != nil || file != want || state != "138a4b3c868bed934bb2ebdb530e381f3549811e7d27c55049855307eecf625e" {
		t.Fatal(file, state, err, readErr)
	}
	if err := os.Truncate(p, 1023); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stagedDigests(context.Background(), p); !errors.Is(err, errDigestMismatch) {
		t.Fatal(err)
	}
}

func TestStateDigestBeforePublish(t *testing.T) {
	ctx := context.Background()
	db, path := createTestPrimaryDB(t, t.TempDir())
	srv, ts := newFakeReplicaServer(t, "hub-state", "tok", 8)
	dir := enrolledDir(t, ts, "hub-state", "tok")
	if err := srv.publish(ctx, path, false, 1000); err != nil {
		t.Fatal(err)
	}
	mustSync(t, ctx, SyncOptions{Dir: dir}, "seeded")
	addEvent(t, db, "e2", "second")
	if err := srv.publish(ctx, path, false, 2000); err != nil {
		t.Fatal(err)
	}
	ref := enrolledDir(t, ts, "hub-state", "tok")
	mustSync(t, ctx, SyncOptions{Dir: ref}, "seeded")
	_, good, err := stagedDigests(ctx, DBPath(ref))
	if err != nil {
		t.Fatal(err)
	}
	srv.withLock(func() {
		srv.deltasLast = true
		srv.deltas[0].DBSHA256 = ""
		srv.deltas[0].StateSHA256 = strings.Repeat("a", 64)
		srv.stateSHA = strings.Repeat("b", 64)
	})
	if _, err := Sync(ctx, SyncOptions{Dir: dir}); !errors.Is(err, errDigestMismatch) {
		t.Fatal(err)
	}
	old, err := LoadState(dir)
	if err != nil || old.AppliedPosition != 1 {
		t.Fatal(err, old.AppliedPosition)
	}
	sum, err := FileSHA256(DBPath(dir))
	if err != nil || old.DBSHA256 != sum {
		t.Fatal("replica changed")
	}
	srv.withLock(func() { srv.deltas[0].StateSHA256 = good; srv.stateSHA = good })
	mustSync(t, ctx, SyncOptions{Dir: dir}, "updated")
	mustSync(t, ctx, SyncOptions{Dir: enrolledDir(t, ts, "hub-state", "tok")}, "seeded")
}

func BenchmarkStagedDigests(b *testing.B) {
	const size = 256 << 20
	p := filepath.Join(b.TempDir(), "pages")
	f, err := os.Create(p)
	if err != nil {
		b.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	copy(chunk, sqliteMagic)
	chunk[16] = 16
	for i := 0; i < size; i += len(chunk) {
		if _, err := f.Write(chunk); err != nil {
			b.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := stagedDigests(b.Context(), p); err != nil {
			b.Fatal(err)
		}
	}
}
