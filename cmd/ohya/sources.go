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

	"github.com/nibzard/ohya/internal/store"
)

var sourcesSpec = commandSpec{
	name:      "ohya sources",
	synopsis:  "manage stored sources on the hub",
	usageLine: "ohya sources <command> [flags]",
	description: "The hub operator's surface for source lifecycle actions that live in the transcript database. " +
		"A purged source is tombstoned and refused at the write path until the owner re-admits it here.",
	argsTitle: "Commands",
	args: `reallow <source-id>          remove a purge tombstone so its device syncs again
reconcile-purge <source-id>  reconcile a source purge onto a restored hub`,
	examples: []string{"ohya sources reallow <source-id>"},
}

func runSourcesCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		writeUsage(stdout, sourcesSpec, nil)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "reallow":
		return runSourcesReallow(rest, stdout, stderr)
	case "reconcile-purge":
		return runSourcesReconcilePurge(rest, stdout, stderr)
	default:
		return usageError{cmd: "ohya sources", msg: fmt.Sprintf("unknown sources subcommand %q", cmd)}
	}
}

var sourcesReallowSpec = commandSpec{
	name:      "ohya sources reallow",
	synopsis:  "re-admit a purged source",
	usageLine: "ohya sources reallow <source-id> [flags]",
	description: "Removes one purge tombstone and restores the source row at its purged cursor, so history resumes from the purge point when the source is checked again. " +
		"The purged bytes themselves never return: a replay below the restored cursor is rejected. " +
		"Re-admission does not reauthorize anything else; a revoked device stays revoked.",
	args:     "<source-id>  the purged source ID printed by ohya purge and named in the device's refusal",
	examples: []string{"ohya sources reallow <source-id>"},
}

func runSourcesReallow(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(sourcesReallowSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path`")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text (docs/adr/0005)")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 1 {
		return c.usageErrorf("reallow needs exactly one source ID; the purge report and the device's refusal name it")
	}
	sourceID := c.fs.Arg(0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub, err := store.Open(ctx, *db)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, sourcesReallowSpec.name,
			classify(err, "database_open_failed", "check the --db path and its permissions; another ohya process may hold the database"))
	}
	defer hub.Close()

	info, err := hub.ReallowSource(ctx, sourceID)
	if err != nil {
		if errors.Is(err, store.ErrNotPurged) {
			return jsonFailurePrint(*asJSON, stdout, sourcesReallowSpec.name,
				classify(err, "source_not_purged", "run ohya purge with the selectors of the purge; its report prints the purged source IDs"))
		}
		return jsonFailurePrint(*asJSON, stdout, sourcesReallowSpec.name,
			classify(err, "reallow_failed", "check the hub database state and retry"))
	}
	if *asJSON {
		return printJSON(stdout, sourcesReallowSpec.name, reallowJSONData{
			SourceID: sourceID, CursorBytes: info.Cursor,
		})
	}
	fmt.Fprintf(stdout, "%s re-admitted at cursor %d; capture resumes from the purge point when the source is checked again\n",
		sourceID, info.Cursor)
	return nil
}

type reallowJSONData struct {
	SourceID    string `json:"source_id"`
	CursorBytes int64  `json:"cursor_bytes"`
}

var sourcesReconcilePurgeSpec = commandSpec{
	name:      "ohya sources reconcile-purge",
	synopsis:  "reconcile a source purge onto a restored hub",
	usageLine: "ohya sources reconcile-purge <source-id> [flags]",
	description: "Replays one purge decision onto this hub. It deletes the events of the source and of every other source that holds the same session, " +
		"because a purge removes a session as a unit, and it tombstones each evicted source. The flags give the tombstone of the named source.",
	args:     "<source-id>  source ID to keep purged",
	examples: []string{"ohya sources reconcile-purge --db /srv/tenant/hub.db --device-id <dev> --agent claude-code --cursor 1024 <source-id>"},
}

func runSourcesReconcilePurge(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(sourcesReconcilePurgeSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "hub database `path`")
	deviceID := c.fs.String("device-id", "", "owning device `id`")
	agent := c.fs.String("agent", "", "agent `name`")
	path := c.fs.String("path", "", "source file `path`")
	cursor := c.fs.Int64("cursor", 0, "purged cursor `bytes`")
	purgedAtMS := c.fs.Int64("purged-at-ms", 0, "purge timestamp in unix milliseconds")
	scope := c.fs.String("scope", "reconciled", "purge scope label")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text (docs/adr/0005)")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 1 {
		return c.usageErrorf("reconcile-purge needs exactly one source ID")
	}
	sourceID := c.fs.Arg(0)
	if *cursor < 0 {
		return c.usageErrorf("--cursor must be 0 or more; it is the cursor of the purged source in bytes")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hub, err := store.Open(ctx, *db)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, sourcesReconcilePurgeSpec.name,
			classify(err, "database_open_failed", "check the --db path and its permissions"))
	}
	defer hub.Close()
	info := store.PurgedSourceInfo{
		SourceID:   sourceID,
		DeviceID:   *deviceID,
		Agent:      *agent,
		Path:       *path,
		Cursor:     *cursor,
		Scope:      *scope,
		PurgedAtMS: *purgedAtMS,
	}
	if err := hub.ReconcilePurgedSource(ctx, info); err != nil {
		return jsonFailurePrint(*asJSON, stdout, sourcesReconcilePurgeSpec.name,
			classify(err, "reconcile_purge_failed", "verify --device-id and --agent"))
	}
	tombstone, err := reconciledTombstone(ctx, hub, sourceID)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, sourcesReconcilePurgeSpec.name,
			classify(err, "reconcile_purge_failed", "check the hub database state, then run the command again; a second run deletes nothing more"))
	}
	if *asJSON {
		return printJSON(stdout, sourcesReconcilePurgeSpec.name, reallowJSONData{
			SourceID: sourceID, CursorBytes: tombstone.Cursor,
		})
	}
	fmt.Fprintf(stdout, "%s purge reconciled\n", sourceID)
	return nil
}

func reconciledTombstone(ctx context.Context, hub *store.DB, sourceID string) (store.PurgedSourceInfo, error) {
	purged, err := hub.ListPurgedSources(ctx)
	if err != nil {
		return store.PurgedSourceInfo{}, err
	}
	for _, p := range purged {
		if p.SourceID == sourceID {
			return p, nil
		}
	}
	return store.PurgedSourceInfo{}, fmt.Errorf("store: reconcile purged source %s: the hub holds no tombstone after the commit", sourceID)
}
