package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/store"
)

func TestStoreArchiveCLIUsageAndSafety(t *testing.T) {
	for _, sub := range []string{"rebuild", "verify", "export-plain", "pack"} {
		if code, out, _ := runCLI("store", sub, "--help"); code != 0 || !strings.Contains(out, "Usage:") {
			t.Fatalf("store %s --help failed (%d): %s", sub, code, out)
		}
	}

	if code, _, _ := runCLI("store", "unknown"); code != 2 {
		t.Fatalf("store unknown exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "rebuild"); code != 2 {
		t.Fatalf("store rebuild missing --out exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "rebuild", "--out", "/tmp/a.db", "--block-bytes", "100"); code != 2 {
		t.Fatalf("store rebuild small --block-bytes exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "rebuild", "--out", "/tmp/a.db", "--block-bytes", "67108865"); code != 2 {
		t.Fatalf("store rebuild large --block-bytes exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "verify", "--source", "/tmp/a.db"); code != 2 {
		t.Fatalf("store verify missing --target exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "export-plain"); code != 2 {
		t.Fatalf("store export-plain missing --out exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "pack", "--max-blocks", "0"); code != 2 {
		t.Fatalf("store pack invalid --max-blocks exit = %d, want 2", code)
	}
	if code, _, _ := runCLI("store", "pack", "--block-bytes", "67108865"); code != 2 {
		t.Fatalf("store pack large --block-bytes exit = %d, want 2", code)
	}

	plainPath := filepath.Join(t.TempDir(), "plain.db")
	hub, err := store.Open(t.Context(), plainPath)
	if err != nil {
		t.Fatal(err)
	}
	hub.Close()

	if code, _, stderr := runCLI("store", "pack", "--db", plainPath); code != 1 || !strings.Contains(stderr, "archive storage") {
		t.Fatalf("pack on plain DB = (%d, %q), want exit 1 mentioning archive storage", code, stderr)
	}
	ro, err := store.OpenReadOnly(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if ro.ArchiveEnabled() {
		t.Fatal("failed pack unexpectedly modified plain hub schema")
	}
}

func TestStoreArchiveLifecycleAndCLICompatibility(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "src.db")
	archivePath := filepath.Join(tmp, "archive.db")
	backupPath := filepath.Join(tmp, "backup.db")
	plainPath := filepath.Join(tmp, "plain.db")
	stateDir := filepath.Join(tmp, "state")

	const devID = "0123456789abcdef0123456789abcdef"
	hub, err := store.Open(ctx, srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.RegisterSource(ctx, "src-1", devID, "claude-code", "/tmp/cli-1.jsonl"); err != nil {
		t.Fatal(err)
	}
	if err := hub.RegisterSource(ctx, "src-2", devID, "claude-code", "/tmp/cli-2.jsonl"); err != nil {
		t.Fatal(err)
	}

	const awsSecret = "AKIAIOSFODNN7EXAMPLE"
	records := []struct {
		raw  string
		text string
	}{
		{
			raw:  `{"type":"user","sessionId":"sess-cli","ordinal":1,"timestamp":"2026-11-13T09:00:00.000Z","message":{"role":"user","content":"CLI compatibility token ` + awsSecret + ` resumed phrase"}}`,
			text: "CLI compatibility token " + awsSecret + " resumed phrase",
		},
		{
			raw:  `{"type":"user","sessionId":"sess-cli","ordinal":2,"timestamp":"2026-11-13T09:01:00.000Z","message":{"role":"user","content":"日本語テスト確認"}}`,
			text: "日本語テスト確認",
		},
		{
			raw:  `{"type":"user","sessionId":"sess-cli","ordinal":3,"timestamp":"2026-11-13T09:02:00.000Z","message":{"role":"user","content":"trailing live event"}}`,
			text: "trailing live event",
		},
	}
	var batch1 []store.Event
	offset := int64(0)
	for i, rec := range records {
		batch1 = append(batch1, store.Event{
			Offset:        offset,
			End:           offset + int64(len(rec.raw)) + 1,
			NativeID:      "sess-cli",
			TimeMS:        1763024400000 + int64(i)*60000,
			HasTime:       true,
			Kind:          "user",
			Role:          "user",
			Text:          rec.text,
			RawJSON:       rec.raw,
			Metadata:      `{}`,
			HasOrdinal:    true,
			Ordinal:       int64(i + 1),
			ParserVersion: claudecode.OutputVersion,
		})
		offset += int64(len(rec.raw)) + 1
	}
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "src-1", DeviceID: devID, Events: batch1}); err != nil {
		t.Fatal(err)
	}
	dupEv := batch1[0]
	dupEv.Offset = 0
	dupEv.End = int64(len(dupEv.RawJSON)) + 1
	if _, err := hub.Ingest(ctx, store.Batch{SourceID: "src-2", DeviceID: devID, Events: []store.Event{dupEv}}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Annotate(ctx, "cli-test", []store.AnnotationOp{{
		Op:        store.AnnotationUpsert,
		EventID:   1,
		Namespace: "tags",
		Key:       "cli",
		Value:     `"kept"`,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}

	code, out, stderr := runCLI("store", "rebuild", "--db", srcPath, "--out", archivePath, "--backup", backupPath, "--block-bytes", "2048", "--keep-tail", "1")
	if code != 0 {
		t.Fatalf("store rebuild failed (%d): stderr=%s", code, stderr)
	}
	var rep store.ArchiveSpaceReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode rebuild report: %v\n%s", err, out)
	}
	if rep.BlocksCreated == 0 || rep.EventsPacked == 0 || rep.BackupBytes == 0 {
		t.Fatalf("unexpected rebuild report: %+v", rep)
	}
	if !regexp.MustCompile(`(?m)^ohya: \[\d+s\] copying \d+ events\n(.*\n)*ohya: \[\d+s\] publishing .*archive\.db\n\z`).MatchString(stderr) {
		t.Fatalf("store rebuild progress on stderr:\n%s", stderr)
	}

	code, out, stderr = runCLI("store", "verify", "--source", srcPath, "--target", archivePath)
	if code != 0 {
		t.Fatalf("store verify failed (%d): stderr=%s", code, stderr)
	}
	var eq store.ArchiveEquivalenceReport
	if err := json.Unmarshal([]byte(out), &eq); err != nil {
		t.Fatalf("decode verify report: %v", err)
	}
	if eq.Events != 4 || eq.Annotations != 1 {
		t.Fatalf("unexpected verify report: %+v", eq)
	}

	code, out, stderr = runCLI("store", "pack", "--db", archivePath, "--block-bytes", "2048", "--keep-tail", "0")
	if code != 0 {
		t.Fatalf("store pack failed (%d): stderr=%s", code, stderr)
	}
	var packRes store.ArchivePackResult
	if err := json.Unmarshal([]byte(out), &packRes); err != nil {
		t.Fatalf("decode pack result: %v", err)
	}
	if packRes.EventsPacked < 1 {
		t.Fatalf("expected remaining live tails to pack, got %+v", packRes)
	}

	if code, out, stderr = runCLI("doctor", "--db", archivePath, "--state", stateDir, "--deep"); code != 0 {
		t.Fatalf("doctor --deep on archive failed (%d): out=%s stderr=%s", code, out, stderr)
	}

	if code, out, stderr = runCLI("secrets", "scan", "--db", archivePath); code != 0 || !strings.Contains(out, "aws-access-key-id") {
		t.Fatalf("secrets scan on archive = (%d, %q, %q)", code, out, stderr)
	}

	if code, out, stderr = runCLI("search", "--db", archivePath, "resumed"); code != 0 || !strings.Contains(out, "resumed") {
		t.Fatalf("search on archive = (%d, %q, %q)", code, out, stderr)
	}
	if code, out, stderr = runCLI("sessions", "--db", archivePath); code != 0 || !strings.Contains(out, "sess-cli") {
		t.Fatalf("sessions on archive = (%d, %q, %q)", code, out, stderr)
	}
	if code, out, stderr = runCLI("sql", "--db", archivePath, "--json", "SELECT count(*) AS n FROM events_settled"); code != 0 || !strings.Contains(out, "4") {
		t.Fatalf("sql settled query on archive = (%d, %q, %q)", code, out, stderr)
	}
	if code, _, _ = runCLI("sql", "--db", archivePath, "SELECT * FROM event_blocks"); code == 0 {
		t.Fatal("sql allowed direct SELECT from event_blocks")
	}

	if code, out, stderr = runCLI("store", "export-plain", "--db", archivePath, "--out", plainPath); code != 0 {
		t.Fatalf("store export-plain failed (%d): out=%s stderr=%s", code, out, stderr)
	}
	if code, _, stderr = runCLI("store", "verify", "--source", archivePath, "--target", plainPath); code != 0 {
		t.Fatalf("store verify archive vs plain failed (%d): stderr=%s", code, stderr)
	}
	plainRO, err := store.OpenReadOnly(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	defer plainRO.Close()
	if plainRO.ArchiveEnabled() {
		t.Fatal("exported plain DB should have ArchiveEnabled() == false")
	}
}
