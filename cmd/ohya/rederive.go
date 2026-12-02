package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/store"
)

var rederiveSpec = commandSpec{
	name:      "ohya rederive",
	synopsis:  "rebuild normalized rows and events_fts after a parser upgrade",
	usageLine: "ohya rederive [flags]",
	description: "Re-derives stale normalized event rows from the stored raw records — inside the hub, with no access to the original files — in one transaction, recomputing sessions and token totals and rebuilding the search index. " +
		"The pass refuses to start without free space for a write-ahead log of about one database size next to the database and SQLite temporary files of about one database size in the temporary directory. " +
		"During a rebuild, stages and event counts go to stderr. Event IDs and annotations survive, and an up-to-date hub is a no-op.",
	examples: []string{"ohya rederive", "ohya rederive --db ~/.ohya/hub.db", "ohya rederive --temp-dir /mnt/scratch"},
}

func runRederiveCommand(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(rederiveSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path`")
	tempDir := c.fs.String("temp-dir", "",
		"`directory` for SQLite temporary files (default: SQLITE_TMPDIR, TMPDIR, /var/tmp, /usr/tmp, then /tmp)")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text (docs/adr/0005)")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() > 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *tempDir != "" {
		if err := useSQLiteTempDir(*tempDir); err != nil {
			return c.usageErrorf("--temp-dir: %v", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub, err := store.Open(ctx, *db)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, rederiveSpec.name,
			classify(err, "database_open_failed", "check the --db path and its permissions; another ohya process may hold the database"))
	}
	defer hub.Close()
	start := time.Now()
	res, err := hub.ReDeriveWithProgress(ctx, events.Derivers(), rederiveProgress(stderr))
	if errors.Is(err, store.ErrReDeriveSpace) {
		err = classify(err, "insufficient_disk_space", "free space, or rerun with --temp-dir on a filesystem with more room")
	}
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, rederiveSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, rederiveSpec.name, rederiveJSONData{
			Events:     res.Events,
			Sessions:   res.Sessions,
			DurationMS: time.Since(start).Milliseconds(),
		})
	}
	if res.Events == 0 {
		fmt.Fprintln(stdout, "all stored rows carry the current parser output version; nothing re-derived")
		return nil
	}
	fmt.Fprintf(stdout, "re-derived %d events across %d sessions; events_fts rebuilt\n", res.Events, res.Sessions)
	return nil
}

type rederiveJSONData struct {
	Events     int   `json:"events"`
	Sessions   int   `json:"sessions"`
	DurationMS int64 `json:"duration_ms"`
}

func rederiveProgress(stderr io.Writer) func(string, int) {
	const interval = 10 * time.Second
	var lastStage string
	var lastReport time.Time
	return func(stage string, events int) {
		now := time.Now()
		if stage == lastStage && now.Sub(lastReport) < interval {
			return
		}
		lastStage, lastReport = stage, now
		fmt.Fprintf(stderr, "rederive: %s (%d events processed)\n", stage, events)
	}
}

func useSQLiteTempDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", abs)
	}
	return os.Setenv("SQLITE_TMPDIR", abs)
}
