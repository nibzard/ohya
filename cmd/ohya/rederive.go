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
	synopsis:  "rebuild stale rows and search index entries after a parser upgrade",
	usageLine: "ohya rederive [flags]",
	description: "Re-derives stale normalized event rows from the stored raw records — inside the hub, with no access to the original files — chunk by chunk, recomputing sessions and token totals and keeping events_fts and the CJK index in step with each changed text. " +
		"Each chunk is one transaction of about two seconds of writes that rewrites whole sessions, commits, and truncates the write-ahead log, so other writers get the database between chunks and a stopped pass keeps its committed chunks; rerun to continue. " +
		"The pass refuses a chunk without free space for about four times the source bytes of the chunk next to the database. " +
		"During a pass, stages and event counts go to stderr. Event IDs and annotations survive, and an up-to-date hub is a no-op.",
	examples: []string{"ohya rederive", "ohya rederive --db ~/.ohya/hub.db"},
}

func runRederiveCommand(args []string, stdout, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runRederive(ctx, args, stdout, stderr)
}

func runRederive(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(rederiveSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path` to re-derive; the command never creates it")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text (docs/adr/0005)")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() > 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if err := requireHubDatabase(*db); err != nil {
		return jsonFailurePrint(*asJSON, stdout, rederiveSpec.name, err)
	}
	hub, err := store.Open(ctx, *db, store.WaitForLock(reportLockWait(stderr)))
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, rederiveSpec.name, rederiveOpenFailure(err))
	}
	defer hub.Close()
	start := time.Now()
	res, err := hub.ReDeriveWithProgress(ctx, events.Derivers(), rederiveProgress(stderr))
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, rederiveSpec.name, rederiveFailure(err))
	}
	if *asJSON {
		return printJSON(stdout, rederiveSpec.name, rederiveJSONData{
			Events:       res.Events,
			Sessions:     res.Sessions,
			Chunks:       res.Chunks,
			Expansions:   res.Expansions,
			StaleSources: res.StaleSources,
			DurationMS:   time.Since(start).Milliseconds(),
		})
	}
	if res.Events == 0 {
		fmt.Fprintln(stdout, "all stored rows carry the current parser output version; nothing re-derived")
		return nil
	}
	fmt.Fprintf(stdout, "re-derived %d events across %d sessions in %d chunks\n", res.Events, res.Sessions, res.Chunks)
	if res.StaleSources > 0 {
		fmt.Fprintf(stdout, "%d sources received rows from a device on an older parser version during the pass; rerun ohya rederive\n",
			res.StaleSources)
	}
	return nil
}

func rederiveFailure(err error) error {
	switch {
	case errors.Is(err, store.ErrReDeriveSpace):
		return classify(err, "insufficient_disk_space", "free space next to the database, then rerun; the pass keeps its committed chunks")
	case errors.Is(err, store.ErrReDeriveWALBlocked):
		return classify(err, "write_ahead_log_blocked",
			"wait until long readers such as doctor --deep, a recovery copy, or a long sql query finish, then rerun; the committed chunks stay")
	case errors.Is(err, store.ErrReDeriveStopped):
		return classify(err, "rederive_stopped", "the committed chunks stay; rerun ohya rederive to continue")
	case errors.Is(err, context.Canceled):
		return classify(err, "rederive_stopped", "no chunk was committed; rerun ohya rederive")
	}
	return err
}

func rederiveOpenFailure(err error) error {
	if errors.Is(err, context.Canceled) {
		return rederiveFailure(err)
	}
	return classify(err, "database_open_failed", "check the --db path and its permissions")
}

type rederiveJSONData struct {
	Events       int   `json:"events"`
	Sessions     int   `json:"sessions"`
	Chunks       int   `json:"chunks"`
	Expansions   int   `json:"expansions"`
	StaleSources int   `json:"stale_sources"`
	DurationMS   int64 `json:"duration_ms"`
}

func rederiveProgress(stderr io.Writer) func(stage string, done, total int) {
	const interval = 10 * time.Second
	var lastStage string
	var lastReport time.Time
	return func(stage string, done, total int) {
		now := time.Now()
		if stage == lastStage && now.Sub(lastReport) < interval {
			return
		}
		lastStage, lastReport = stage, now
		fmt.Fprintf(stderr, "rederive: %s (%d of %d events processed)\n", stage, done, total)
	}
}
