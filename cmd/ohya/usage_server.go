package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/nibzard/ohya/internal/observe"
)

func collectServerUsage(stateDir string, window usageWindow) (*usageServer, error) {
	observeDir := filepath.Join(stateDir, "observe")
	matches, err := filepath.Glob(filepath.Join(observeDir, "*", "usage.jsonl*"))
	if err != nil {
		return nil, err
	}
	server := &usageServer{}
	instances := map[string]bool{}
	weekCalls := map[usageServerWeek]int64{}
	outcomeCalls := map[usageToolCount]int64{}
	readCalls := map[string]int64{}
	functionCalls := map[string]int64{}
	latencies := map[string][]float64{}
	var readErrs []error
	for _, path := range matches {
		instance := filepath.Base(filepath.Dir(path))
		if !instances[instance] {
			instances[instance] = true
			server.Instances++
		}
		if err := readUsageFile(path, window, server, weekCalls, outcomeCalls, readCalls, functionCalls, latencies); err != nil {
			readErrs = append(readErrs, fmt.Errorf("%s: %w", path, err))
		}
	}
	server.Found = len(matches) > 0
	for row, n := range weekCalls {
		row.Calls = n
		server.ByToolClientWeek = append(server.ByToolClientWeek, row)
	}
	sort.Slice(server.ByToolClientWeek, func(i, j int) bool {
		a, b := server.ByToolClientWeek[i], server.ByToolClientWeek[j]
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		if a.Client != b.Client {
			return a.Client < b.Client
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Week < b.Week
	})
	for key, n := range outcomeCalls {
		server.Outcomes = append(server.Outcomes, usageToolCount{Tool: key.Tool, Key: key.Key, Calls: n})
	}
	sort.Slice(server.Outcomes, func(i, j int) bool {
		a, b := server.Outcomes[i], server.Outcomes[j]
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		return a.Key < b.Key
	})
	server.Reads = sortedKeyCounts(readCalls)
	server.Functions = sortedKeyCounts(functionCalls)
	for tool, values := range latencies {
		server.LatencyMS = append(server.LatencyMS, latencyStat(tool, values))
	}
	sort.Slice(server.LatencyMS, func(i, j int) bool { return server.LatencyMS[i].Tool < server.LatencyMS[j].Tool })
	return server, errors.Join(readErrs...)
}

func readUsageFile(
	path string,
	window usageWindow,
	server *usageServer,
	weekCalls map[usageServerWeek]int64,
	outcomeCalls map[usageToolCount]int64,
	readCalls map[string]int64,
	functionCalls map[string]int64,
	latencies map[string][]float64,
) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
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
		if record.ResultBytes > server.ResultBytesMax {
			server.ResultBytesMax = record.ResultBytes
		}
		if record.FTS {
			server.FTSCalls++
		}
		weekCalls[usageServerWeek{
			Tool:   record.Tool,
			Client: record.Client,
			Path:   record.Path,
			Week:   isoWeek(record.TimeMS),
		}]++
		outcomeCalls[usageToolCount{Tool: record.Tool, Key: record.Outcome}]++
		latencies[record.Tool] = append(latencies[record.Tool], record.PhaseMS.TotalMS)
		for _, read := range record.Reads {
			readCalls[read]++
			if read == "events.raw_json" || read == "events_settled.raw_json" {
				server.RawJSONCalls++
			}
		}
		for _, function := range record.Functions {
			functionCalls[function]++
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
