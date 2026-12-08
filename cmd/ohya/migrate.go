package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nibzard/ohya/internal/migrate"
)

var cloudMigrateSpec = commandSpec{
	name:        "ohya cloud migrate",
	synopsis:    "migrate an existing self-hosted hub into Ohya Cloud",
	usageLine:   "ohya cloud migrate [flags]",
	description: "Performs a 6-step seeded migration: preflight, resumable chunked seed snapshot, live catch-up page deltas, final write handoff, and verification.",
	examples:    []string{"ohya cloud migrate --hub <hub-id> --token-env OHYA_CLOUD_TOKEN --endpoint https://cloud.ohya.example"},
}

func runCloudMigrate(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	c := newCommandFlags(cloudMigrateSpec)
	endpoint := c.fs.String("endpoint", "", "Ohya Cloud base `url`")
	hubID := c.fs.String("hub", "", "target managed hub `id`")
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "local hub database `path`")
	state := c.fs.String("state", "", "local hub state `directory` (defaults to database directory)")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the bearer token")
	chunkBytes := c.fs.Int("chunk-bytes", 1<<20, "seed chunk size in `bytes`")
	resume := c.fs.Bool("resume", false, "resume an interrupted seed transfer")
	abortFlag := c.fs.Bool("abort", false, "abort an in-progress migration before cutover")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if *hubID == "" {
		return c.usageErrorf("--hub is required")
	}
	tok := strings.TrimSpace(os.Getenv(*tokenEnv))
	if tok == "" {
		return c.usageErrorf("token env var %s is empty", *tokenEnv)
	}
	ep, err := cloudEndpointFlag(*endpoint)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudMigrateSpec.name, err)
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
		ChunkBytes: *chunkBytes,
		Resume:     *resume,
	}
	if *abortFlag {
		if err := migrate.Abort(context.Background(), opts); err != nil {
			return jsonFailurePrint(*asJSON, stdout, cloudMigrateSpec.name, err)
		}
		if *asJSON {
			return printJSON(stdout, cloudMigrateSpec.name, map[string]string{"status": "aborted"})
		}
		fmt.Fprintln(stdout, "migration aborted; local hub preserved")
		return nil
	}
	res, err := migrate.Run(context.Background(), opts)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudMigrateSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudMigrateSpec.name, res)
	}
	fmt.Fprintf(stdout, "migrated hub=%s generation=%d chunks_uploaded=%d chunks_skipped=%d deltas=%d\n",
		res.HubID, res.Generation, res.ChunksUploaded, res.ChunksSkipped, res.DeltasSent)
	return nil
}
