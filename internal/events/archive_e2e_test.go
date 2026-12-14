package events

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nibzard/ohya/internal/store"
)

func TestArchiveLifecycleAllFiveAgents(t *testing.T) {
	ctx := context.Background()
	const deviceID = "0123456789abcdef0123456789abcdef"

	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "hub.db")
	archivePath := filepath.Join(tmp, "archive.db")
	backupPath := filepath.Join(tmp, "pre-cutover.db")
	archiveBackupPath := filepath.Join(tmp, "archive-backup.db")
	restoredPath := filepath.Join(tmp, "restored.db")
	rollbackPath := filepath.Join(tmp, "rollback.db")

	srcHub, err := store.Open(ctx, srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer srcHub.Close()

	specs := loadAllAgentFixtureSources(t, filepath.Join(tmp, "opencode-fixture"))
	for _, spec := range specs {
		if err := srcHub.RegisterSource(ctx, spec.id, deviceID, spec.agent, spec.sourcePath); err != nil {
			t.Fatalf("RegisterSource %s: %v", spec.id, err)
		}
		if _, err := srcHub.Ingest(ctx, store.Batch{SourceID: spec.id, DeviceID: deviceID, Events: spec.events}); err != nil {
			t.Fatalf("Ingest %s: %v", spec.id, err)
		}
	}

	if err := srcHub.RegisterSource(ctx, "src-purge-e2e", deviceID, "claude-code", "/cc/purge-e2e.jsonl"); err != nil {
		t.Fatal(err)
	}
	purgeRaw := `{"type":"user","sessionId":"sess-purge-e2e","message":{"role":"user","content":"purge e2e"}}`
	purgeParsed, err := Parse("claude-code", []byte(purgeRaw+"\n"), 0, Options{SourceScope: "src-purge-e2e"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcHub.Ingest(ctx, store.Batch{SourceID: "src-purge-e2e", DeviceID: deviceID, Events: purgeParsed.Events}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srcHub.ApplyPurge(ctx, store.PurgeSelector{Session: "sess-purge-e2e"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srcHub.Annotate(ctx, "e2e", []store.AnnotationOp{{
		Op:        store.AnnotationUpsert,
		EventID:   1,
		Namespace: "tags",
		Key:       "all-agents",
		Value:     `"yes"`,
	}}); err != nil {
		t.Fatal(err)
	}

	rep, err := store.CompactRebuildArchive(ctx, srcPath, archivePath, store.ArchiveRebuildOptions{
		TargetBlockBytes: 4096,
		KeepTailEvents:   1,
		KeepBackupPath:   backupPath,
	})
	if err != nil {
		t.Fatalf("CompactRebuildArchive: %v", err)
	}
	if rep.BlocksCreated == 0 || rep.EventsPacked == 0 || rep.DestinationBytes == 0 {
		t.Fatalf("unexpected rebuild report: %+v", rep)
	}

	archHub, err := store.Open(ctx, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer archHub.Close()
	if !archHub.ArchiveEnabled() {
		t.Fatal("archive hub ArchiveEnabled() = false")
	}
	if _, err := store.VerifyArchiveEquivalence(ctx, srcHub, archHub); err != nil {
		t.Fatalf("initial equivalence: %v", err)
	}

	var ftsHits int
	if err := archHub.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_fts f JOIN events_settled e ON e.id = f.rowid
		 WHERE events_fts MATCH 'resumed' AND snippet(events_fts, 0, '[', ']', '...', 12) <> ''`).
		Scan(&ftsHits); err != nil || ftsHits == 0 {
		t.Fatalf("archive settled FTS hits = (%d, %v)", ftsHits, err)
	}
	var cjkHits int
	if err := archHub.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid
		 WHERE events_cjk_fts MATCH ?`, store.CJKBigrams("日本語")).
		Scan(&cjkHits); err != nil || cjkHits != 1 {
		t.Fatalf("archive settled CJK hits = (%d, %v), want (1, nil)", cjkHits, err)
	}

	ccSpec := specs[0]
	retryRes, err := archHub.Ingest(ctx, store.Batch{SourceID: ccSpec.id, DeviceID: deviceID, Events: ccSpec.events[:1]})
	if err != nil || retryRes.Inserted != 0 {
		t.Fatalf("retry over packed source = (%+v, %v)", retryRes, err)
	}
	bad := ccSpec.events[0]
	bad.RawJSON = mutateLastJSONByte(bad.RawJSON)
	bad.End = bad.Offset + int64(len(bad.RawJSON)) + 1
	if _, err := archHub.Ingest(ctx, store.Batch{SourceID: ccSpec.id, DeviceID: deviceID, Events: []store.Event{bad}}); !errors.Is(err, store.ErrBatchRejected) {
		t.Fatalf("mutated retry over packed source err = %v, want ErrBatchRejected", err)
	}

	var maxBeforeRederive int64
	if err := archHub.Writer().QueryRowContext(ctx, `SELECT max(id) FROM event_records`).Scan(&maxBeforeRederive); err != nil {
		t.Fatal(err)
	}

	var nextDerivers []store.ParserDeriver
	for _, base := range Derivers() {
		nextVersion := base.OutputVersion + 1
		nextDerivers = append(nextDerivers, store.ParserDeriver{
			Agent:         base.Agent,
			OutputVersion: nextVersion,
			Derive: func(in store.DeriveInput) (store.Event, error) {
				ev, err := base.Derive(in)
				if err != nil {
					return store.Event{}, err
				}
				ev.ParserVersion = nextVersion
				return ev, nil
			},
		})
	}
	reRes, err := archHub.ReDerive(ctx, nextDerivers)
	if err != nil {
		t.Fatalf("ReDerive on archive hub: %v", err)
	}
	if reRes.Events == 0 {
		t.Fatal("expected ReDerive to process all events")
	}
	if packRes, err := archHub.PackArchive(ctx, store.ArchivePackOptions{TargetBlockBytes: 4096, KeepTailEvents: 0}); err != nil || packRes.BlocksPublished == 0 {
		t.Fatalf("PackArchive after ReDerive = (%+v, %v)", packRes, err)
	}

	if err := store.Backup(ctx, archivePath, archiveBackupPath, nil); err != nil {
		t.Fatalf("store.Backup on archive hub: %v", err)
	}
	copyDBFile(t, archiveBackupPath, restoredPath)
	restoredHub, err := store.Open(ctx, restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredHub.Close()
	if !restoredHub.ArchiveEnabled() {
		t.Fatal("restored archive backup did not keep archive schema")
	}
	if _, err := store.VerifyArchiveEquivalence(ctx, archHub, restoredHub); err != nil {
		t.Fatalf("restored archive backup equivalence: %v", err)
	}

	if _, err := store.ExportUnpackedArchive(ctx, archivePath, rollbackPath, store.ArchiveRebuildOptions{}); err != nil {
		t.Fatalf("ExportUnpackedArchive: %v", err)
	}
	rollbackHub, err := store.Open(ctx, rollbackPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackHub.Close()
	if rollbackHub.ArchiveEnabled() {
		t.Fatal("rollback export should use plain schema 19")
	}
	if _, err := store.VerifyArchiveEquivalence(ctx, archHub, rollbackHub); err != nil {
		t.Fatalf("rollback export equivalence: %v", err)
	}
	var rollbackMax int64
	if err := rollbackHub.Writer().QueryRowContext(ctx, `SELECT max(id) FROM events`).Scan(&rollbackMax); err != nil || rollbackMax != maxBeforeRederive {
		t.Fatalf("rollback max(id) = (%d, %v), want %d", rollbackMax, err, maxBeforeRederive)
	}
	var rollbackCJK int
	if err := rollbackHub.Writer().QueryRowContext(ctx,
		`SELECT count(*) FROM events_cjk_fts f JOIN events_settled e ON e.id = f.rowid WHERE events_cjk_fts MATCH ?`,
		store.CJKBigrams("日本語")).Scan(&rollbackCJK); err != nil || rollbackCJK != 1 {
		t.Fatalf("rollback CJK hits = (%d, %v)", rollbackCJK, err)
	}
}
