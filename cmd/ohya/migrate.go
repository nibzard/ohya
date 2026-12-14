package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nibzard/ohya/internal/migrate"
)

var cloudMigrateSpec = commandSpec{
	name:        "ohya cloud migrate",
	synopsis:    "migrate an existing self-hosted hub into Ohya Cloud",
	usageLine:   "ohya cloud migrate [flags]",
	description: "Performs a 6-step seeded migration: preflight, resumable chunked seed snapshot, live catch-up page deltas, final delta and handoff, and verification. The staged files need about twice the size of the database.",
	examples:    []string{"ohya cloud migrate --hub <hub-id> --token-env OHYA_CLOUD_TOKEN --endpoint https://cloud.ohya.example"},
}

func runCloudMigrate(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := newCommandFlags(cloudMigrateSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	hubID := c.fs.String("hub", "", "target managed hub `id`")
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "local hub database `path`")
	state := c.fs.String("state", "", "local hub state `directory` (defaults to database directory)")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the bearer token")
	chunkBytes := c.fs.Int("chunk-bytes", migrate.DefaultChunkBytes, fmt.Sprintf("seed chunk size in `bytes` (1 to %d)", int64(migrate.MaxChunkBytes)))
	stagingDir := c.fs.String("staging-dir", "", "directory for the staged `files` of the migration (defaults to migration-staging in the state directory)")
	resume := c.fs.Bool("resume", false, "resume the interrupted migration of this hub")
	abortFlag := c.fs.Bool("abort", false, "abort an in-progress migration before cutover")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *hubID == "" {
		return c.usageErrorf("--hub is required")
	}
	if *chunkBytes <= 0 || *chunkBytes > migrate.MaxChunkBytes {
		return c.usageErrorf("--chunk-bytes must be between 1 and %d", int64(migrate.MaxChunkBytes))
	}
	tok := strings.TrimSpace(os.Getenv(*tokenEnv))
	if tok == "" {
		return c.usageErrorf("token env var %s is empty", *tokenEnv)
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	stateDir := *state
	if stateDir == "" {
		stateDir = filepath.Dir(*db)
	}
	opts := migrate.Options{
		Endpoint:   ep,
		HubID:      *hubID,
		Token:      tok,
		DBPath:     *db,
		StateDir:   stateDir,
		StagingDir: *stagingDir,
		ChunkBytes: *chunkBytes,
		Resume:     *resume,
	}
	if *abortFlag {
		if err := migrate.Abort(ctx, opts); err != nil {
			err = interruptFailure(err, stderr, "run ohya cloud migrate --abort again")
			return jsonFailurePrint(*asJSON, stdout, cloudMigrateSpec.name, err)
		}
		if *asJSON {
			return printJSON(stdout, cloudMigrateSpec.name, map[string]string{"status": "aborted"})
		}
		fmt.Fprintln(stdout, "migration aborted; local hub preserved")
		return nil
	}
	res, err := migrate.Run(ctx, opts)
	if err != nil {
		err = interruptFailure(err, stderr, "run ohya cloud migrate --resume to continue the migration")
		return jsonFailurePrint(*asJSON, stdout, cloudMigrateSpec.name, err)
	}
	if res.Replayed {
		fmt.Fprintln(stderr, "the server installed this migration before; this answer repeats it with a new join code")
	}
	if res.StagedDir != "" {
		fmt.Fprintf(stderr, "the hub is migrated, but its staged files stay in %s; remove them by hand\n", res.StagedDir)
	}
	if *asJSON {
		return printJSON(stdout, cloudMigrateSpec.name, res)
	}
	fmt.Fprintf(stdout, "migrated hub=%s generation=%d chunks_uploaded=%d chunks_skipped=%d deltas=%d\n",
		res.HubID, res.Generation, res.ChunksUploaded, res.ChunksSkipped, res.DeltasSent)
	return nil
}
