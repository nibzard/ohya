package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/storeanalysis"
)

type benchmarkMix struct {
	SQLCalls, MatchedCalls, MatchedSessions int
	Calls                                   map[string]int
	Sessions                                map[string]float64
}

func queryWorkload(query string) string {
	q := strings.ToLower(query)
	switch {
	case strings.Contains(q, "raw_json"):
		if strings.Contains(q, "json_extract") || strings.Contains(q, "json_each") || strings.Contains(q, "json_type") {
			return "analytics"
		}
		return "record"
	case strings.Contains(q, " match ") || strings.Contains(q, "events_fts"):
		return "search-cli"
	case strings.Contains(q, "annotations"):
		return "marker"
	case strings.Contains(q, "metadata"):
		return "metadata"
	case strings.Contains(q, "events") && strings.Contains(q, "text"):
		return "conversation"
	case strings.Contains(q, "group by session_id") || (strings.Contains(q, "events") && strings.Contains(q, "group by")):
		return "events-by-session"
	case strings.Contains(q, "sessions"):
		return "sessions"
	case strings.Contains(q, "events") && strings.Contains(q, "time_ms"):
		return "timeline"
	}
	return ""
}

func usageMixes(calls []usageCall) map[string]*benchmarkMix {
	type session struct{ agent, device, id string }
	groups := map[string]map[session][]string{}
	mixes := map[string]*benchmarkMix{}
	for _, c := range calls {
		if c.Tool != "sql" {
			continue
		}
		for _, agent := range []string{"all", c.Agent} {
			if mixes[agent] == nil {
				mixes[agent] = &benchmarkMix{Calls: map[string]int{}, Sessions: map[string]float64{}}
				groups[agent] = map[session][]string{}
			}
			m := mixes[agent]
			m.SQLCalls++
			name := queryWorkload(c.QueryText)
			if name == "" || c.SessionID == "" {
				continue
			}
			m.Calls[name]++
			m.MatchedCalls++
			key := session{c.Agent, c.DeviceID, c.SessionID}
			groups[agent][key] = append(groups[agent][key], name)
		}
	}
	for agent, sessions := range groups {
		m := mixes[agent]
		m.MatchedSessions = len(sessions)
		for _, names := range sessions {
			for _, name := range names {
				m.Sessions[name] += 1 / float64(len(names))
			}
		}
	}
	return mixes
}

type benchmarkLatency struct {
	MedianUS, P95US int64
}
type benchmarkSummary struct {
	storeanalysis.BenchmarkReport
	UsageWindow *usageWindow             `json:",omitempty"`
	Usage       map[string]*benchmarkMix `json:",omitempty"`
	Pooled      map[string]map[string]benchmarkLatency
}

func runBenchmarkReport(ctx context.Context, reader *sql.DB, opt storeanalysis.BenchmarkOptions, usage, until string) (benchmarkSummary, error) {
	var s benchmarkSummary
	if usage != "" {
		window, err := parseUsageWindow(usage, until, time.Now().UnixMilli())
		if err != nil {
			return s, err
		}
		calls, partial, err := collectTranscriptCalls(ctx, reader, window, usageLimits{MaxCalls: usageMaxCalls, MaxSessions: usageMaxSessions})
		if err != nil {
			return s, err
		}
		if partial {
			return s, errors.New("usage sample truncated, shorten --usage")
		}
		s.UsageWindow = &window
		s.Usage = usageMixes(calls)
		if s.Usage["all"] == nil || s.Usage["all"].MatchedCalls == 0 {
			return s, errors.New("no matching SQL calls in usage window")
		}
	}
	report, err := storeanalysis.RunBenchmark(ctx, reader, opt)
	if err != nil {
		return s, err
	}
	s.BenchmarkReport = report
	s.Pooled = poolTimings(report.Layouts, s.Usage)
	return s, nil
}

func poolTimings(layouts []storeanalysis.LayoutResult, mixes map[string]*benchmarkMix) map[string]map[string]benchmarkLatency {
	groups := map[string]map[string][]int64{}
	for _, l := range layouts {
		add := func(pass string, qs []storeanalysis.QueryResult) {
			for _, q := range qs {
				key := l.Name + "/" + pass + "/" + q.Cache
				if groups[key] == nil {
					groups[key] = map[string][]int64{}
				}
				groups[key][q.Name] = append(groups[key][q.Name], q.SamplesUS...)
			}
		}
		add("memory", l.Queries)
		if d := l.Disk; d != nil {
			add("cold", d.Cold.Queries)
			add("warm", d.Warm.Queries)
			add("concurrent", d.Concurrent.Queries)
		}
	}
	out := map[string]map[string]benchmarkLatency{}
	for key, work := range groups {
		results := map[string]benchmarkLatency{}
		for name, times := range work {
			n := len(times)
			if n == 0 {
				continue
			}
			slices.Sort(times)
			results[name] = benchmarkLatency{(times[(n-1)/2] + times[n/2]) / 2, times[(95*n+99)/100-1]}
		}
		for agent, m := range mixes {
			if m.MatchedCalls == 0 {
				continue
			}
			results[agent+"/calls"] = weightedLatency(work, func(k string) float64 { return float64(m.Calls[k]) })
			results[agent+"/sessions"] = weightedLatency(work, func(k string) float64 { return m.Sessions[k] })
		}
		out[key] = results
	}
	return out
}

func weightedLatency(work map[string][]int64, weight func(string) float64) benchmarkLatency {
	type point struct {
		us   int64
		mass float64
	}
	var points []point
	var total float64
	for name, times := range work {
		w := weight(name)
		if w <= 0 {
			continue
		}
		total += w
		for _, us := range times {
			points = append(points, point{us, w / float64(len(times))})
		}
	}
	slices.SortFunc(points, func(a, b point) int {
		return cmp.Compare(a.us, b.us)
	})
	quantile := func(p float64) int64 {
		var cumulative float64
		for _, v := range points {
			cumulative += v.mass
			if cumulative >= total*(p-1e-12) {
				return v.us
			}
		}
		return 0
	}
	return benchmarkLatency{quantile(.5), quantile(.95)}
}
