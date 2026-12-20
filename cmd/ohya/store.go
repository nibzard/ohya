package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/store"
	"github.com/nibzard/ohya/internal/storeanalysis"
)

var analyzeSpec = commandSpec{
	name:        "ohya store analyze",
	synopsis:    "compare storage strategies on a read-only sample",
	usageLine:   "ohya store analyze --deep [flags]",
	description: "Print aggregate JSON byte counts. The default tests up to 100,000 Events. Scratch indexes use memory. No transcript paths or commands are executed.",
	examples:    []string{"ohya store analyze --deep", "ohya store analyze --deep --ranges 10 --repo .", "ohya store benchmark"},
}

var benchmarkSpec = commandSpec{
	name:        "ohya store benchmark",
	synopsis:    "measure storage and retrieval on a read-only sample",
	usageLine:   "ohya store benchmark [flags]",
	description: "Compare 22 scratch layouts on the same read-only Event sample. By default all data stays in memory. --disk DIR temporarily writes private transcript copies and tests concurrent synthetic writes.",
	examples:    []string{"ohya store benchmark", "ohya store benchmark --ranges 2", `ohya store benchmark --disk "$HOME" --rounds 5 --usage 30d`},
}

func runStoreCommand(args []string, out, stderr io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		args = []string{"analyze", "--help"}
	}
	switch args[0] {
	case "rebuild":
		return runStoreRebuild(args[1:], out, stderr)
	case "verify":
		return runStoreVerify(args[1:], out)
	case "export-plain":
		return runStoreExportPlain(args[1:], out, stderr)
	case "pack":
		return runStorePack(args[1:], out)
	case "analyze", "benchmark":
	default:
		return usageError{"ohya store", "expected analyze, benchmark, rebuild, verify, export-plain, or pack"}
	}
	benchmark := args[0] == "benchmark"
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	spec := analyzeSpec
	if benchmark {
		spec = benchmarkSpec
	}
	c := newCommandFlags(spec)
	path := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "hub database path")
	var deep bool
	var repo, disk string
	var ranges int
	var opt storeanalysis.BenchmarkOptions
	var names, usage, until string
	if benchmark {
		c.fs.IntVar(&opt.Rounds, "rounds", 1, "repeat each layout on the same sample (1 to 10)")
		c.fs.Uint64Var(&opt.Seed, "seed", 1, "seed for layout order")
		c.fs.StringVar(&names, "layouts", "", "comma-separated layouts (always includes current)")
		c.fs.StringVar(&usage, "usage", "", "weight by observed SQL calls over a window such as 30d")
		c.fs.StringVar(&until, "until", "", "end of usage window in RFC3339")
		c.fs.StringVar(&disk, "disk", "", "scratch parent for disk tests (needs 2 GiB free)")
		c.fs.IntVar(&ranges, "ranges", 8, "number of ranges of up to 500 Event IDs (1 to 40)")
	} else {
		c.fs.BoolVar(&deep, "deep", false, "run the compression and index experiments")
		c.fs.StringVar(&repo, "repo", "", "optional local Git checkout for blob matching")
		c.fs.IntVar(&ranges, "ranges", 200, "number of ranges of up to 500 Event IDs (1 to 400)")
	}
	if err = c.parse(args[1:], out); err != nil {
		return err
	}
	if benchmark && (c.fs.NArg() != 0 || ranges < 1 || ranges > 40) {
		return usageError{spec.name, "expected 1 to 40 ranges"}
	}
	if benchmark && (opt.Rounds < 1 || opt.Rounds > 10 || until != "" && usage == "") {
		return usageError{spec.name, "expected 1 to 10 rounds and --usage with --until"}
	}
	if !benchmark && (!deep || c.fs.NArg() != 0 || ranges < 1 || ranges > 400) {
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
	var report any
	if benchmark {
		interrupted, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		opt.Ranges, opt.Disk = ranges, disk
		if names != "" {
			opt.Layouts = strings.Split(names, ",")
		}
		report, err = runBenchmarkReport(interrupted, reader, opt, usage, until)
	} else {
		report, err = storeanalysis.Analyze(ctx, reader, repo, ranges)
	}
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}
