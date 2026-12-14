package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/storeanalysis"
)

var analyzeSpec = commandSpec{
	name:        "ohya store analyze",
	synopsis:    "compare storage strategies on a read-only sample",
	usageLine:   "ohya store analyze --deep [flags]",
	description: "Print aggregate JSON byte counts. The default tests up to 100,000 Events. Scratch indexes use memory. No transcript paths or commands are executed.",
	examples:    []string{"ohya store analyze --deep", "ohya store analyze --deep --ranges 10 --repo ."},
}

func runStoreCommand(args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		args = []string{"analyze", "--help"}
	}
	if args[0] != "analyze" {
		return usageError{"ohya store", "expected analyze"}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	c := newCommandFlags(analyzeSpec)
	path := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "hub database path")
	deep := c.fs.Bool("deep", false, "run the compression and index experiments")
	repo := c.fs.String("repo", "", "optional local Git checkout for blob matching")
	ranges := c.fs.Int("ranges", 200, "number of ranges of up to 500 Event IDs (1 to 400)")
	if err = c.parse(args[1:], out); err != nil {
		return err
	}
	if !*deep || c.fs.NArg() != 0 || *ranges < 1 || *ranges > 400 {
		return usageError{analyzeSpec.name, "expected --deep and 1 to 400 ranges"}
	}
	hub, err := store.OpenReadOnly(*path)
	if err != nil {
		return err
	}
	defer hub.Close()
	reader, err := hub.Reader()
	if err != nil {
		return err
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	report, err := storeanalysis.Analyze(ctx, reader, *repo, *ranges)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}
