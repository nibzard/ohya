package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

var rebuildSpec = commandSpec{
	name:        "ohya store rebuild",
	synopsis:    "rebuild a hub database into packed archive storage on separate storage",
	usageLine:   "ohya store rebuild --db SRC --out DST [flags]",
	description: "Checks free space, writes an optional single-file pre-cutover backup, packs historical Event payloads per Source and Session into Zstandard blocks with SHA-256 verification, rebuilds search indexes, and verifies full database equivalence before publishing DST.",
	examples:    []string{`ohya store rebuild --db ~/.ohya/hub.db --out ~/.ohya/hub-archive.db --backup ~/.ohya/hub-pre-archive.db`},
}

var verifySpec = commandSpec{
	name:        "ohya store verify",
	synopsis:    "verify logical equivalence and search integrity between two hub databases",
	usageLine:   "ohya store verify --source A --target B",
	description: "Compares row counts, canonical SHA-256 table digests across all tables and views, next event IDs, SQLite integrity_check, foreign keys, and FTS5/CJK index consistency across two hub databases.",
	examples:    []string{`ohya store verify --source ~/.ohya/hub.db --target ~/.ohya/hub-archive.db`},
}

var exportPlainSpec = commandSpec{
	name:        "ohya store export-plain",
	synopsis:    "export an archive hub database back to unpacked schema 19 format",
	usageLine:   "ohya store export-plain --db SRC --out DST",
	description: "Checks destination free space including expanded block sizes, writes an unpacked schema 19 database preserving all retained events, annotations, purges, and Cursors, and verifies equivalence before publishing DST.",
	examples:    []string{`ohya store export-plain --db ~/.ohya/hub-archive.db --out ~/.ohya/hub-plain.db`},
}

var packSpec = commandSpec{
	name:        "ohya store pack",
	synopsis:    "pack eligible live events in an archive-enabled hub database",
	usageLine:   "ohya store pack --db PATH [flags]",
	description: "Builds and byte-verifies archive blocks outside write transactions, commits them in short writer transactions, preserves trailing live events per Source and Session, and reclaims unreferenced archive blocks. Refuses plain schema 19 hubs.",
	examples:    []string{`ohya store pack --db ~/.ohya/hub-archive.db --keep-tail 5`},
}

func defaultHubDBPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".ohya", "hub.db"), nil
}

func storeProgress(stderr io.Writer) func(string) {
	start := time.Now()
	return func(line string) {
		fmt.Fprintf(stderr, "ohya: [%s] %s\n", time.Since(start).Round(time.Second), line)
	}
}

func printStoreJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runStoreRebuild(args []string, out, stderr io.Writer) error {
	defaultDB, err := defaultHubDBPath()
	if err != nil {
		return err
	}
	c := newCommandFlags(rebuildSpec)
	srcPath := c.fs.String("db", defaultDB, "source hub database path")
	outPath := c.fs.String("out", "", "destination archive database path")
	backupPath := c.fs.String("backup", "", "optional single-file pre-cutover backup path")
	blockBytes := c.fs.Int("block-bytes", store.ArchiveDefaultTargetBlockBytes, "target uncompressed block size in bytes")
	keepTail := c.fs.Int("keep-tail", 0, "number of newest live events per Source and Session to leave unpacked")
	if err := c.parse(args, out); err != nil {
		return err
	}
	if c.fs.NArg() != 0 || *outPath == "" || *blockBytes < 1024 || *blockBytes > store.ArchiveMaxBlockBytes || *keepTail < 0 {
		return usageError{rebuildSpec.name, fmt.Sprintf("expected --out, --block-bytes in 1024..%d, --keep-tail >= 0, and no positional arguments", store.ArchiveMaxBlockBytes)}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := store.CompactRebuildArchive(ctx, *srcPath, *outPath, store.ArchiveRebuildOptions{
		TargetBlockBytes: *blockBytes,
		KeepTailEvents:   *keepTail,
		KeepBackupPath:   *backupPath,
		Progress:         storeProgress(stderr),
	})
	if err != nil {
		return err
	}
	return printStoreJSON(out, report)
}

func runStoreVerify(args []string, out io.Writer) error {
	c := newCommandFlags(verifySpec)
	srcPath := c.fs.String("source", "", "source hub database path")
	dstPath := c.fs.String("target", "", "target hub database path")
	if err := c.parse(args, out); err != nil {
		return err
	}
	if c.fs.NArg() != 0 || *srcPath == "" || *dstPath == "" {
		return usageError{verifySpec.name, "expected --source and --target with no positional arguments"}
	}
	src, err := store.OpenReadOnly(*srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := store.OpenReadOnly(*dstPath)
	if err != nil {
		return err
	}
	defer dst.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := store.VerifyArchiveEquivalence(ctx, src, dst)
	if err != nil {
		return err
	}
	return printStoreJSON(out, report)
}

func runStoreExportPlain(args []string, out, stderr io.Writer) error {
	defaultDB, err := defaultHubDBPath()
	if err != nil {
		return err
	}
	c := newCommandFlags(exportPlainSpec)
	srcPath := c.fs.String("db", defaultDB, "source archive database path")
	outPath := c.fs.String("out", "", "destination plain schema 19 database path")
	if err := c.parse(args, out); err != nil {
		return err
	}
	if c.fs.NArg() != 0 || *outPath == "" {
		return usageError{exportPlainSpec.name, "expected --out and no positional arguments"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := store.ExportUnpackedArchive(ctx, *srcPath, *outPath, store.ArchiveRebuildOptions{Progress: storeProgress(stderr)})
	if err != nil {
		return err
	}
	return printStoreJSON(out, report)
}

func runStorePack(args []string, out io.Writer) error {
	defaultDB, err := defaultHubDBPath()
	if err != nil {
		return err
	}
	c := newCommandFlags(packSpec)
	dbPath := c.fs.String("db", defaultDB, "archive-enabled hub database path")
	blockBytes := c.fs.Int("block-bytes", store.ArchiveDefaultTargetBlockBytes, "target uncompressed block size in bytes")
	maxBlocks := c.fs.Int("max-blocks", 64, "maximum number of archive blocks to publish in this run")
	keepTail := c.fs.Int("keep-tail", 0, "number of newest live events per Source and Session to leave unpacked")
	if err := c.parse(args, out); err != nil {
		return err
	}
	if c.fs.NArg() != 0 || *blockBytes < 1024 || *blockBytes > store.ArchiveMaxBlockBytes || *maxBlocks < 1 || *keepTail < 0 {
		return usageError{packSpec.name, fmt.Sprintf("expected --block-bytes in 1024..%d, --max-blocks >= 1, --keep-tail >= 0, and no positional arguments", store.ArchiveMaxBlockBytes)}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hub, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer hub.Close()
	if !hub.ArchiveEnabled() {
		return errors.New("hub database does not use archive storage; run 'ohya store rebuild' first")
	}
	res, err := hub.PackArchive(ctx, store.ArchivePackOptions{
		TargetBlockBytes: *blockBytes,
		MaxBlocks:        *maxBlocks,
		KeepTailEvents:   *keepTail,
	})
	if err != nil {
		return err
	}
	return printStoreJSON(out, res)
}
