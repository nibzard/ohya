package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/nibzard/ohya/internal/observe"
)

func collectServerUsage(stateDir string, window usageWindow) (*usageServer, error) {
	observeDir := filepath.Join(stateDir, "observe")
	matches, err := filepath.Glob(filepath.Join(observeDir, "*", "usage.jsonl*"))
	if err != nil {
		return nil, err
	}
	server := &usageServer{Found: len(matches) > 0}
	tally := usageServerTally{
		weeks:     map[usageServerWeek]int64{},
		outcomes:  map[usageToolCount]int64{},
		reads:     map[string]int64{},
		functions: map[string]int64{},
		latencies: map[string][]float64{},
	}
	instances := map[string]bool{}
	var readErrs []error
	for _, path := range matches {
		instances[filepath.Dir(path)] = true
		if err := readUsageFile(path, window, server, tally); err != nil {
			readErrs = append(readErrs, fmt.Errorf("%s: %w", path, err))
		}
	}
	server.Instances = int64(len(instances))
	for row, n := range tally.weeks {
		row.Calls = n
		server.ByToolClientWeek = append(server.ByToolClientWeek, row)
	}
	slices.SortFunc(server.ByToolClientWeek, func(a, b usageServerWeek) int {
		return cmp.Or(cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.Client, b.Client), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Week, b.Week))
	})
	server.Outcomes = sortedToolCounts(tally.outcomes)
	server.Reads = sortedKeyCounts(tally.reads)
	server.Functions = sortedKeyCounts(tally.functions)
	server.LatencyMS = latencyStats(tally.latencies)
	return server, errors.Join(readErrs...)
}

type usageServerTally struct {
	weeks     map[usageServerWeek]int64
	outcomes  map[usageToolCount]int64
	reads     map[string]int64
	functions map[string]int64
	latencies map[string][]float64
}

func readUsageFile(path string, window usageWindow, server *usageServer, tally usageServerTally) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, 64<<20))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var record observe.UsageRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			server.MalformedRecords++
			continue
		}
		if record.TimeMS < window.SinceMS || record.TimeMS > window.UntilMS {
			continue
		}
		server.Records++
		server.Rows += record.Rows
		server.ResultBytesMax = max(server.ResultBytesMax, record.ResultBytes)
		if record.FTS {
			server.FTSCalls++
		}
		tally.weeks[usageServerWeek{
			Tool:   record.Tool,
			Client: record.Client,
			Path:   record.Path,
			Week:   isoWeek(record.TimeMS),
		}]++
		tally.outcomes[usageToolCount{Tool: record.Tool, Key: record.Outcome}]++
		tally.latencies[record.Tool] = append(tally.latencies[record.Tool], record.PhaseMS.TotalMS)
		for _, read := range record.Reads {
			tally.reads[read]++
			if read == "events.raw_json" || read == "events_settled.raw_json" {
				server.RawJSONCalls++
			}
		}
		for _, function := range record.Functions {
			tally.functions[function]++
		}
		if record.AnnotateOps != nil {
			if server.AnnotateOps == nil {
				server.AnnotateOps = &usageAnnotateOps{}
			}
			server.AnnotateOps.Upsert += record.AnnotateOps.Upsert
			server.AnnotateOps.Delete += record.AnnotateOps.Delete
		}
	}
	return scanner.Err()
}
