package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
)

func seedMigrationSourceHub(t *testing.T, ctx context.Context, srcPath string) (*DB, []Event) {
	t.Helper()
	hub, err := Open(ctx, srcPath)
	if err != nil {
		t.Fatal(err)
	}
	d := testArchiveDeriver(claudecode.OutputVersion)

	if _, err := hub.Writer().ExecContext(ctx,
		`INSERT INTO local_ingest_devices(device_id) VALUES (?)`, deviceHex); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().ExecContext(ctx,
		`INSERT INTO workspaces(device_id, path, repo, observed_at_ms) VALUES (?, '/repo/app', 'github.com/example/app', 1000)`,
		deviceHex); err != nil {
		t.Fatal(err)
	}

	mustRegister(t, hub, "src-1", "/tmp/mig-1.jsonl")
	mustRegister(t, hub, "src-2", "/tmp/mig-2.jsonl")
	mustRegister(t, hub, "src-extra", "/tmp/mig-extra.jsonl")
	mustRegister(t, hub, "src-purge", "/tmp/mig-purge.jsonl")

	rep := strings.Repeat("repetitive archive block payload ", 60)
	r1 := rawOrdinal(rep+"first", 1)
	r2 := `{"type":"system","sessionId":"sess-1","ordinal":2,"subtype":"empty"}`
	r3 := rawUser("日本語テスト migration check")

	e1 := mustDeriveTestEvent(t, d, "src-1", 0, r1)
	e1.HasUsage, e1.MessageID, e1.Usage = true, "msg-1", Usage{InputTokens: 120, OutputTokens: 35}
	e2 := mustDeriveTestEvent(t, d, "src-1", e1.End, r2)
	e3 := mustDeriveTestEvent(t, d, "src-1", e2.End, r3)
	s1Events := []Event{e1, e2, e3}
	mustIngest(t, hub, Batch{SourceID: "src-1", Events: s1Events})

	r2Conflict := rawOrdinal(rep+"rollback divergence", 2)
	s2e1 := mustDeriveTestEvent(t, d, "src-2", 0, r1)
	s2e2 := mustDeriveTestEvent(t, d, "src-2", s2e1.End, r2Conflict)
	mustIngest(t, hub, Batch{SourceID: "src-2", Events: []Event{s2e1, s2e2}})

	extraRaw := `{"type":"user","sessionId":"sess-extra","message":{"role":"user","content":"session to keep or purge later"}}`
	mustIngest(t, hub, Batch{SourceID: "src-extra", Events: []Event{mustDeriveTestEvent(t, d, "src-extra", 0, extraRaw)}})

	purgeRaw := `{"type":"user","sessionId":"sess-purge","message":{"role":"user","content":"session purged before migration"}}`
	mustIngest(t, hub, Batch{SourceID: "src-purge", Events: []Event{mustDeriveTestEvent(t, d, "src-purge", 0, purgeRaw)}})
	if _, _, err := hub.ApplyPurge(ctx, PurgeSelector{Session: "sess-purge"}); err != nil {
		t.Fatal(err)
	}

	if _, err := hub.Annotate(ctx, "migrator", []AnnotationOp{{
		Op:        AnnotationUpsert,
		EventID:   1,
		Namespace: "tags",
		Key:       "important",
		Value:     `{"reason":"preserve"}`,
	}}); err != nil {
		t.Fatal(err)
	}
	return hub, s1Events
}

func TestCompactRebuildArchiveAndEquivalence(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "hub.db")
	dstPath := filepath.Join(tmp, "archive.db")
	backupPath := filepath.Join(tmp, "backup.db")

	srcDB, _ := seedMigrationSourceHub(t, ctx, srcPath)
	defer srcDB.Close()

	var progress []string
	report, err := CompactRebuildArchive(ctx, srcPath, dstPath, ArchiveRebuildOptions{
		TargetBlockBytes: 1024,
		KeepTailEvents:   0,
		KeepBackupPath:   backupPath,
		Progress:         func(line string) { progress = append(progress, line) },
	})
	if err != nil {
		t.Fatalf("CompactRebuildArchive: %v", err)
	}
	wantProgress := []string{
		"writing the backup to " + backupPath,
		"copying 6 events",
		"copied 1 of 6 events (15%)",
		"copied 2 of 6 events (30%)",
		"copied 3 of 6 events (50%)",
		"copied 4 of 6 events (65%)",
		"copied 5 of 6 events (80%)",
		"copied 6 of 6 events (100%)",
		"rebuilding the search indexes",
		"verifying the copy against the source",
		"publishing " + dstPath,
	}
	if strings.Join(progress, "\n") != strings.Join(wantProgress, "\n") {
		t.Fatalf("progress:\n%s\nwant:\n%s", strings.Join(progress, "\n"), strings.Join(wantProgress, "\n"))
	}
	if report.BlocksCreated == 0 || report.EventsCopied != 6 || report.EventsPacked != 6 {
		t.Fatalf("unexpected report counts: %+v", report)
	}
	if report.DestinationBytes == 0 || report.PeakDestinationBytes < report.DestinationBytes || report.BackupBytes == 0 || report.CompressionRatio <= 0 {
		t.Fatalf("unexpected report sizes: %+v", report)
	}
	if _, err := os.Stat(dstPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("staging file remained: %v", err)
	}

	ro, err := OpenReadOnly(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if !ro.ArchiveEnabled() {
		t.Fatal("rebuilt DB OpenReadOnly did not detect archive schema")
	}
	eq, err := VerifyArchiveEquivalence(ctx, srcDB, ro)
	if err != nil {
		t.Fatalf("VerifyArchiveEquivalence(ro): %v", err)
	}
	if eq.Events != 6 || eq.Annotations != 1 || eq.PurgedSources != 1 || eq.TokenUsage != 1 || eq.Workspaces != 1 || eq.LocalDevices != 1 {
		t.Fatalf("unexpected equivalence report: %+v", eq)
	}

	rw, err := Open(ctx, dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if !rw.ArchiveEnabled() {
		t.Fatal("rebuilt DB Open did not detect archive schema")
	}
	if _, err := VerifyArchiveEquivalence(ctx, srcDB, rw); err != nil {
		t.Fatalf("VerifyArchiveEquivalence(rw): %v", err)
	}
}

func TestCompactRebuildRefusesInsufficientSpace(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "hub.db")
	dstPath := filepath.Join(tmp, "archive.db")

	srcDB, _ := seedMigrationSourceHub(t, ctx, srcPath)
	srcDB.Close()

	_, err := CompactRebuildArchive(ctx, srcPath, dstPath, ArchiveRebuildOptions{
		FreeBytesFn: func(string) (uint64, error) { return 1024, nil },
	})
	if !errors.Is(err, ErrArchiveSpace) {
		t.Fatalf("CompactRebuildArchive low space err = %v, want ErrArchiveSpace", err)
	}
	for _, p := range []string{dstPath, dstPath + ".tmp"} {
		if _, serr := os.Stat(p); !os.IsNotExist(serr) {
			t.Fatalf("low-space failure left %s behind", p)
		}
	}

	exportPath := filepath.Join(tmp, "export.db")
	_, err = ExportUnpackedArchive(ctx, srcPath, exportPath, ArchiveRebuildOptions{
		FreeBytesFn: func(string) (uint64, error) { return 1024, nil },
	})
	if !errors.Is(err, ErrArchiveSpace) {
		t.Fatalf("ExportUnpackedArchive low space err = %v, want ErrArchiveSpace", err)
	}
	for _, p := range []string{exportPath, exportPath + ".tmp"} {
		if _, serr := os.Stat(p); !os.IsNotExist(serr) {
			t.Fatalf("low-space export left %s behind", p)
		}
	}
}

func TestArchiveCopyRefusesLessSpaceThanItsPeak(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	plainPath := filepath.Join(tmp, "hub.db")
	archivePath := filepath.Join(tmp, "archive.db")
	const deviceID = "0123456789abcdef0123456789abc005"
	hub, err := Open(ctx, plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.RegisterSource(ctx, "src-space", deviceID, "claude-code", "/space.jsonl"); err != nil {
		t.Fatal(err)
	}
	offset := int64(0)
	for batch := range 20 {
		var events []Event
		for record := range 50 {
			e := mkEvent(offset, rawUser(strings.Repeat(fmt.Sprintf("word%d of%d ", batch*record, record), 200)))
			offset += int64(len(e.RawJSON)) + 1
			events = append(events, e)
		}
		mustIngestAs(t, hub, deviceID, Batch{SourceID: "src-space", Events: events})
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := CompactRebuildArchive(ctx, plainPath, archivePath, ArchiveRebuildOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		copy func(context.Context, string, string, ArchiveRebuildOptions) (ArchiveSpaceReport, error)
	}{
		{"rebuild", CompactRebuildArchive},
		{"export", ExportUnpackedArchive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := tc.copy(ctx, archivePath, filepath.Join(tmp, tc.name+".db"), ArchiveRebuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = tc.copy(ctx, archivePath, filepath.Join(tmp, tc.name+"-low.db"), ArchiveRebuildOptions{
				SpaceMarginBytes: 1,
				FreeBytesFn:      func(string) (uint64, error) { return uint64(report.PeakDestinationBytes) - 1, nil },
			})
			if !errors.Is(err, ErrArchiveSpace) {
				t.Fatalf("a disk one byte below the peak of %d bytes gave %v, want ErrArchiveSpace", report.PeakDestinationBytes, err)
			}
		})
	}
}

func TestCompactRebuildAndRollbackExportAfterNewCommits(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "hub.db")
	archivePath := filepath.Join(tmp, "archive.db")
	backupPath := filepath.Join(tmp, "pre-cutover.db")
	rollbackPath := filepath.Join(tmp, "rollback.db")

	srcDB, s1Events := seedMigrationSourceHub(t, ctx, srcPath)
	srcDB.Close()

	if _, err := CompactRebuildArchive(ctx, srcPath, archivePath, ArchiveRebuildOptions{
		TargetBlockBytes: 1024,
		KeepTailEvents:   1,
		KeepBackupPath:   backupPath,
	}); err != nil {
		t.Fatalf("CompactRebuildArchive: %v", err)
	}

	archDB, err := Open(ctx, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	d := testArchiveDeriver(claudecode.OutputVersion)
	tailEnd := s1Events[len(s1Events)-1].End
	newRaw := rawUser("post cutover durable commit")
	newEv := mustDeriveTestEvent(t, d, "src-1", tailEnd, newRaw)
	if _, err := archDB.Ingest(ctx, Batch{SourceID: "src-1", DeviceID: deviceHex, Events: []Event{newEv}}); err != nil {
		t.Fatalf("post-cutover Ingest: %v", err)
	}
	if _, err := archDB.Annotate(ctx, "post-cutover", []AnnotationOp{{
		Op:        AnnotationUpsert,
		EventID:   newEv.Offset + 1,
		Namespace: "tags",
		Key:       "post",
		Value:     `"yes"`,
	}}); err != nil {
		var maxID int64
		if qerr := archDB.Writer().QueryRowContext(ctx, `SELECT max(id) FROM event_records`).Scan(&maxID); qerr != nil {
			t.Fatal(qerr)
		}
		if _, aerr := archDB.Annotate(ctx, "post-cutover", []AnnotationOp{{
			Op:        AnnotationUpsert,
			EventID:   maxID,
			Namespace: "tags",
			Key:       "post",
			Value:     `"yes"`,
		}}); aerr != nil {
			t.Fatal(aerr)
		}
	}
	if _, _, err := archDB.ApplyPurge(ctx, PurgeSelector{Session: "sess-extra"}); err != nil {
		t.Fatal(err)
	}
	if _, err := archDB.PackArchive(ctx, ArchivePackOptions{KeepTailEvents: 0}); err != nil {
		t.Fatal(err)
	}

	expReport, err := ExportUnpackedArchive(ctx, archivePath, rollbackPath, ArchiveRebuildOptions{})
	if err != nil {
		t.Fatalf("ExportUnpackedArchive: %v", err)
	}
	if expReport.EventsCopied != 6 || expReport.DestinationBytes == 0 {
		t.Fatalf("unexpected export report: %+v", expReport)
	}

	rollbackDB, err := Open(ctx, rollbackPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackDB.Close()
	if rollbackDB.ArchiveEnabled() {
		t.Fatal("exported rollback DB should use plain schema 19")
	}
	if _, err := VerifyArchiveEquivalence(ctx, archDB, rollbackDB); err != nil {
		t.Fatalf("VerifyArchiveEquivalence(archive, rollback): %v", err)
	}
	archDB.Close()
}

func TestVerifyArchiveEquivalenceDetectsMismatch(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "src.db")
	dstPath := filepath.Join(tmp, "dst.db")

	srcDB, _ := seedMigrationSourceHub(t, ctx, srcPath)
	defer srcDB.Close()

	if _, err := CompactRebuildArchive(ctx, srcPath, dstPath, ArchiveRebuildOptions{}); err != nil {
		t.Fatal(err)
	}

	checkMutated := func(name, mutateSQL string, args ...any) {
		copyPath := filepath.Join(tmp, fmt.Sprintf("mut-%s.db", name))
		if err := Backup(ctx, dstPath, copyPath, nil); err != nil {
			t.Fatal(err)
		}
		mutDB, err := Open(ctx, copyPath)
		if err != nil {
			t.Fatal(err)
		}
		defer mutDB.Close()
		if _, err := mutDB.Writer().ExecContext(ctx, mutateSQL, args...); err != nil {
			t.Fatal(err)
		}
		_, err = VerifyArchiveEquivalence(ctx, srcDB, mutDB)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("VerifyArchiveEquivalence(%s) = %v, want error naming %s", name, err, name)
		}
	}

	checkMutated("event_annotations", `DELETE FROM event_annotations`)
	checkMutated("sources", `UPDATE sources SET cursor_bytes = cursor_bytes + 1 WHERE id = 'src-1'`)
	checkMutated("event_ids", `UPDATE event_ids SET next_id = next_id + 1`)
}

func TestArchiveMigrationPrivateOutputs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src, archive, plain := filepath.Join(dir, "src"), filepath.Join(dir, "archive"), filepath.Join(dir, "plain")
	hub, _ := seedMigrationSourceHub(t, ctx, src)
	defer hub.Close()
	if _, err := CompactRebuildArchive(ctx, src, archive, ArchiveRebuildOptions{KeepBackupPath: archive}); err == nil {
		t.Fatal("accepted the same backup and destination")
	}
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatalf("destination after refusal: %v", err)
	}
	if _, err := CompactRebuildArchive(ctx, src, archive, ArchiveRebuildOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportUnpackedArchive(ctx, archive, plain, ArchiveRebuildOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{archive, plain} {
		f, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if f.Mode().Perm() != 0600 {
			t.Errorf("%s permissions %o", path, f.Mode().Perm())
		}
	}
	if files, err := filepath.Glob(filepath.Join(dir, ".ohya-migration-*")); err != nil || len(files) != 0 {
		t.Fatalf("staging files %v, %v", files, err)
	}
}

func TestMigrationPreservesLateDestination(t *testing.T) {
	dir := t.TempDir()
	stage, dst := filepath.Join(dir, "stage"), filepath.Join(dir, "dst")
	for _, p := range []string{stage, dst} {
		if err := os.WriteFile(p, []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := finishStagedFile(stage, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != dst {
		t.Fatalf("destination %q, %v", got, err)
	}
}

func TestArchiveRebuildStreamsBlocksAndKeepsNewestEvents(t *testing.T) {
	ctx := context.Background()
	hub := ingestHub(t)
	for _, src := range []string{"a", "b"} {
		mustRegister(t, hub, src, "/tmp/"+src+".jsonl")
		texts := make([]string, 103)
		for i := range texts {
			texts[i] = fmt.Sprintf("%s event %d", src, i)
		}
		mustIngest(t, hub, batchOf(src, deviceHex, "shared", texts...))
	}
	for _, tc := range []struct {
		name                string
		tail, bytes, blocks int
	}{
		{"count", 2, 65536, 22}, {"bytes", 100, 128, 6}, {"all live", 104, 65536, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "archive")
			report, err := CompactRebuildArchive(ctx, hub.path, dst, ArchiveRebuildOptions{MaxRecordsPerBlock: 10, KeepTailEvents: tc.tail, TargetBlockBytes: tc.bytes})
			if err != nil {
				t.Fatal(err)
			}
			if report.BlocksCreated != tc.blocks || report.EventsPacked != 2*max(103-tc.tail, 0) {
				t.Fatalf("unexpected block counts: %+v", report)
			}
			db, err := OpenReadOnly(dst)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var mismatches int
			err = db.readerPool().QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT block_id,row_number() OVER (PARTITION BY source_id,session_id ORDER BY id DESC) AS position FROM event_records
 ) WHERE (block_id IS NULL) <> (position <= ?)`, tc.tail).Scan(&mismatches)
			if err != nil || mismatches != 0 {
				t.Fatalf("misplaced tail events: %d, %v", mismatches, err)
			}
		})
	}
}
