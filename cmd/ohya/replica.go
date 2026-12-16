package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/replica"
)

var replicaSpec = commandSpec{
	name:      "ohya replica",
	synopsis:  "enroll, sync, and inspect an optional local read-only hub replica",
	usageLine: "ohya replica <enroll|sync|status> [flags]",
	description: "Manages a local read-only SQLite replica of an Ohya Cloud hub. " +
		"Queries stay fast and offline-capable against the local replica while writes continue routing to the hosted primary.",
	examples: []string{
		"ohya replica enroll --endpoint https://cloud.ohya.sh --hub-id hub_123 --token ohya_rep_...",
		"ohya replica sync --json",
		"ohya replica status --json",
	},
}

func defaultReplicaDir(home, state string) string {
	if state != "" {
		return state
	}
	return filepath.Join(home, ".ohya", "replica")
}

func runReplicaCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		writeUsage(stdout, replicaSpec, nil)
		return nil
	}
	switch args[0] {
	case "enroll":
		return runReplicaEnroll(args[1:], stdout)
	case "sync":
		return runReplicaSync(args[1:], stdout, stderr)
	case "status":
		return runReplicaStatus(args[1:], stdout)
	default:
		return usageError{cmd: replicaSpec.name, msg: fmt.Sprintf("unknown subcommand %q", args[0])}
	}
}

func runReplicaEnroll(args []string, stdout io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	spec := commandSpec{
		name:        "ohya replica enroll",
		synopsis:    "save replica credentials and hub endpoint",
		usageLine:   "ohya replica enroll --endpoint URL --hub-id ID --token TOKEN [flags]",
		description: "Saves an Ohya Cloud replica endpoint URL, hub ID, and scoped read-only replica token with 0600 permissions.",
	}
	c := newCommandFlags(spec)
	state := c.fs.String("state", "", "replica state `directory` (defaults to ~/.ohya/replica)")
	endpoint := c.fs.String("endpoint", "", "Ohya Cloud replica API base `URL`")
	hubID := c.fs.String("hub-id", "", "target `hub-id`")
	token := c.fs.String("token", "", "scoped read-only replica `token`")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *endpoint == "" || *hubID == "" || *token == "" {
		return c.usageErrorf("--endpoint, --hub-id, and --token are required")
	}
	dir := defaultReplicaDir(home, *state)
	if err := replica.Enroll(dir, *endpoint, *hubID, *token); err != nil {
		return jsonFailurePrint(*asJSON, stdout, spec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, spec.name, map[string]any{
			"hub_id":      *hubID,
			"endpoint":    *endpoint,
			"replica_dir": dir,
			"enrolled":    true,
		})
	}
	fmt.Fprintf(stdout, "enrolled replica for hub %s in %s\n", *hubID, dir)
	return nil
}

func runReplicaSync(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	spec := commandSpec{
		name:        "ohya replica sync",
		synopsis:    "pull seed or incremental page deltas into the local replica",
		usageLine:   "ohya replica sync [flags]",
		description: "Pulls committed snapshots or page deltas from Ohya Cloud and applies them atomically onto replica.db.",
	}
	c := newCommandFlags(spec)
	state := c.fs.String("state", "", "replica state `directory` (defaults to ~/.ohya/replica)")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir := defaultReplicaDir(home, *state)
	return syncReplica(ctx, dir, spec.name, *asJSON, stdout, stderr)
}

func syncReplica(ctx context.Context, dir, name string, asJSON bool, stdout, stderr io.Writer) error {
	res, err := replica.Sync(ctx, replica.SyncOptions{
		Dir: dir,
		OnSeedWait: func(wait time.Duration) {
			fmt.Fprintf(stderr, "the server prepares the seed; the next request is in %s\n", wait.Round(time.Second))
		},
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = classify(err, "replica_not_ready", "run ohya replica enroll, then run ohya replica sync")
		}
		err = interruptFailure(err, stderr, "run the sync again; it continues from the last published state")
		return jsonFailurePrint(asJSON, stdout, name, err)
	}
	if asJSON {
		return printJSON(stdout, name, res)
	}
	reason := ""
	if res.Reason != "" {
		reason = " reason=" + res.Reason
	}
	fmt.Fprintf(stdout, "action=%s hub=%s generation=%d position=%d deltas=%d age=%ds%s\n",
		res.Action, res.State.HubID, res.State.Generation, res.State.AppliedPosition,
		res.DeltasApplied, replica.AgeSeconds(res.State, time.Now()), reason)
	return nil
}

func runReplicaStatus(args []string, stdout io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	spec := commandSpec{
		name:        "ohya replica status",
		synopsis:    "show local replica sync state and freshness",
		usageLine:   "ohya replica status [flags]",
		description: "Reports local replica generation, applied position, schema version, and the ages of the last successful sync and the published change.",
	}
	c := newCommandFlags(spec)
	state := c.fs.String("state", "", "replica state `directory` (defaults to ~/.ohya/replica)")
	asJSON := c.fs.Bool("json", false, "print one JSON object instead of text")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	dir := defaultReplicaDir(home, *state)
	st, err := replica.LoadState(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return jsonFailurePrint(*asJSON, stdout, spec.name,
				classify(fmt.Errorf("no local replica state in %s; run ohya replica enroll and ohya replica sync", dir),
					"replica_not_ready", "run ohya replica enroll and ohya replica sync"))
		}
		return jsonFailurePrint(*asJSON, stdout, spec.name, err)
	}
	_, dbErr := os.Stat(replica.DBPath(dir))
	ready := dbErr == nil
	now := time.Now()
	age := replica.AgeSeconds(st, now)
	var lastSyncAge *int64
	syncAgeText := "unknown"
	appliedAt := ""
	if st.AppliedAtMS > 0 {
		ageSeconds := max(int64(0), now.UnixMilli()-st.AppliedAtMS) / 1000
		lastSyncAge = &ageSeconds
		syncAgeText = fmt.Sprintf("%ds", ageSeconds)
		appliedAt = time.UnixMilli(st.AppliedAtMS).UTC().Format(time.RFC3339)
	}
	committedAt := ""
	if st.CommittedAtMS > 0 {
		committedAt = time.UnixMilli(st.CommittedAtMS).UTC().Format(time.RFC3339)
	}
	if *asJSON {
		return printJSON(stdout, spec.name, map[string]any{
			"hub_id":                st.HubID,
			"endpoint_url":          st.EndpointURL,
			"generation":            st.Generation,
			"format_version":        st.FormatVersion,
			"schema_version":        st.SchemaVersion,
			"applied_position":      st.AppliedPosition,
			"applied_at":            appliedAt,
			"applied_at_ms":         st.AppliedAtMS,
			"committed_at":          committedAt,
			"committed_at_ms":       st.CommittedAtMS,
			"age_seconds":           age,
			"last_sync_age_seconds": lastSyncAge,
			"db_path":               replica.DBPath(dir),
			"ready":                 ready,
		})
	}
	fmt.Fprintf(stdout, "hub=%s generation=%d position=%d schema=%d ready=%v applied=%s committed=%s age=%ds last_sync_age=%s db=%s\n",
		st.HubID, st.Generation, st.AppliedPosition, st.SchemaVersion, ready,
		appliedAt, committedAt, age, syncAgeText, replica.DBPath(dir))
	return nil
}
