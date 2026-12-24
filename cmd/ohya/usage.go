package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

const (
	usageDefaultSince  = "30d"
	usageMaxDays       = math.MaxInt64 / int64(24*time.Hour)
	usageDefaultDeadln = 120 * time.Second
	usageMaxSessions   = 5000
	usageMaxCalls      = 20000
	usageShownKeys     = 8
	usageClaudeAgent   = "claude-code"
	usageCodexAgent    = "codex"
	usageOhyaserver    = "ohya"
	usageFTSMatch      = `"mcp ohya sql" OR "mcp ohya annotate"`
	usageTimeoutMarker = "execution deadline exceeded"

	usageShortPromptChars = 200
	usageSettledLagMS     = int64(10 * time.Minute / time.Millisecond)
	usageTriggerGapMS     = int64(7 * 24 * time.Hour / time.Millisecond)

	usageClassShortPrompt = "short_prompt"
	usageClassLooperTask  = "looper_task_run"
	usageClassOther       = "other"

	usageTriggerFirst = "first_on_project"
	usageTriggerHit   = "trigger"
	usageTriggerNone  = "no_trigger"
)

var usageSessionClasses = []string{usageClassShortPrompt, usageClassLooperTask, usageClassOther}

var usageTriggerClasses = []string{usageTriggerFirst, usageTriggerHit, usageTriggerNone}

var usageSpec = commandSpec{
	name:      "ohya usage",
	synopsis:  "report how agents use the sql and annotate tools",
	usageLine: "ohya usage [flags]",
	description: "Combines two local evidence sources over a time window: server usage records under the state directory's observe/ tree (phases, outcomes, column reads, sizes) and transcript evidence in the hub database (Claude Code mcp__ohya__ tool_use and tool_result pairs, Codex McpToolCall items), which also covers calls made before instrumentation existed and sessions where the tools were available but unused. " +
		"It also splits the Claude Code sessions that had the tools by the class of their first prompt, and the short-prompt sessions by what came before them on the project. " +
		"Deterministic and read-only: no network, no LLM, no SQL text or transcript excerpts in the default output; --local-detail prints query text from transcripts, which are already local data, for the maintainer's own analysis. " +
		"The whole report runs under a deadline and row bounds; on expiry it prints the partial result, and exits 1 when expiry left nothing to report.",
	examples: []string{"ohya usage", "ohya usage --since 7d --json", "ohya usage --until 2026-11-16T11:22:00Z"},
}

type usageWindow struct {
	SinceMS int64
	UntilMS int64
}

func parseUsageWindow(since, until string, nowMS int64) (usageWindow, error) {
	sinceSpan, err := parseUsageSince(since)
	if err != nil {
		return usageWindow{}, fmt.Errorf("--since: %w", err)
	}
	untilMS := nowMS
	if until != "" {
		t, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return usageWindow{}, fmt.Errorf("--until: %w", err)
		}
		untilMS = t.UnixMilli()
	}
	return usageWindow{SinceMS: untilMS - sinceSpan.Milliseconds(), UntilMS: untilMS}, nil
}

func parseUsageSince(s string) (time.Duration, error) {
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if n := len(s); s[n-1] == 'd' {
		days, err := strconv.Atoi(s[:n-1])
		if err != nil || days <= 0 || int64(days) > usageMaxDays {
			return 0, fmt.Errorf("invalid day count %q; pass 1 to %d days", s, usageMaxDays)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

type usageLimits struct {
	MaxSessions int
	MaxCalls    int
}

type usageCall struct {
	Agent       string
	DeviceID    string
	SessionID   string
	Week        string
	Tool        string
	TimeMS      int64
	Outcome     string
	LatencyMS   float64
	HasLatency  bool
	ResultBytes int64
	HasResult   bool
	QueryText   string
}

type usageReport struct {
	SchemaVersion int             `json:"schema_version"`
	SinceMS       int64           `json:"since_ms"`
	UntilMS       int64           `json:"until_ms"`
	Partial       bool            `json:"partial"`
	Notes         []string        `json:"notes,omitempty"`
	Transcript    usageTranscript `json:"transcript"`
	Server        usageServer     `json:"server"`
}

type usageTranscript struct {
	Calls             int64             `json:"calls"`
	ByAgentTool       []usageAgentTool  `json:"by_agent_tool"`
	ByAgentDeviceWeek []usageAgentWeek  `json:"by_agent_device_week"`
	Outcomes          []usageToolCount  `json:"outcomes"`
	LatencyMS         []usageLatency    `json:"latency_ms"`
	ResultBytes       []usageResultSize `json:"result_bytes"`
	RawJSONCalls      int64             `json:"raw_json_calls"`
	SessionsWithCalls int64             `json:"sessions_with_calls"`
	ToolsAvailable    usageAvailability `json:"tools_available"`
	BySessionClass    []usageClassCount `json:"by_session_class,omitempty"`
	ByTriggerClass    []usageClassCount `json:"by_trigger_class,omitempty"`
	Detail            []usageCallDetail `json:"detail,omitempty"`
}

type usageClassCount struct {
	Class    string `json:"class"`
	Sessions int64  `json:"sessions"`
	Called   int64  `json:"calling_sessions"`
}

type usageAgentTool struct {
	Agent    string `json:"agent"`
	Tool     string `json:"tool"`
	Calls    int64  `json:"calls"`
	Sessions int64  `json:"sessions"`
	Devices  int64  `json:"devices"`
}

type usageAgentWeek struct {
	Agent    string `json:"agent"`
	DeviceID string `json:"device_id"`
	Week     string `json:"week"`
	Tool     string `json:"tool"`
	Calls    int64  `json:"calls"`
}

type usageToolCount struct {
	Tool  string `json:"tool"`
	Key   string `json:"key"`
	Calls int64  `json:"calls"`
}

type usageLatency struct {
	Tool string  `json:"tool"`
	N    int     `json:"n"`
	P50  float64 `json:"p50_ms"`
	P95  float64 `json:"p95_ms"`
	Max  float64 `json:"max_ms"`
}

type usageResultSize struct {
	Tool     string `json:"tool"`
	N        int    `json:"n"`
	MaxBytes int64  `json:"max_bytes"`
}

type usageAvailability struct {
	Agent                   string `json:"agent"`
	AvailableSessions       int64  `json:"available_sessions"`
	AvailableUnusedSessions int64  `json:"available_unused_sessions"`
	Note                    string `json:"note,omitempty"`
}

type usageCallDetail struct {
	Time        string   `json:"time"`
	Agent       string   `json:"agent"`
	DeviceID    string   `json:"device_id"`
	SessionID   string   `json:"session_id"`
	Tool        string   `json:"tool"`
	Outcome     string   `json:"outcome"`
	LatencyMS   *float64 `json:"latency_ms,omitempty"`
	ResultBytes *int64   `json:"result_bytes,omitempty"`
	QueryText   string   `json:"query_text,omitempty"`
}

type usageServer struct {
	Found            bool              `json:"found"`
	Instances        int64             `json:"instances"`
	Records          int64             `json:"records"`
	MalformedRecords int64             `json:"malformed_records"`
	ByToolClientWeek []usageServerWeek `json:"by_tool_client_week"`
	Outcomes         []usageToolCount  `json:"outcomes"`
	LatencyMS        []usageLatency    `json:"latency_ms"`
	Rows             int64             `json:"rows"`
	ResultBytesMax   int64             `json:"result_bytes_max"`
	Reads            []usageKeyCount   `json:"reads"`
	RawJSONCalls     int64             `json:"raw_json_calls"`
	Functions        []usageKeyCount   `json:"functions"`
	FTSCalls         int64             `json:"fts_calls"`
	AnnotateOps      *usageAnnotateOps `json:"annotate_ops,omitempty"`
}

type usageServerWeek struct {
	Tool   string `json:"tool"`
	Client string `json:"client"`
	Path   string `json:"path"`
	Week   string `json:"week"`
	Calls  int64  `json:"calls"`
}

type usageKeyCount struct {
	Key   string `json:"key"`
	Calls int64  `json:"calls"`
}

type usageAnnotateOps struct {
	Upsert int64 `json:"upsert"`
	Delete int64 `json:"delete"`
}

func runUsageCommand(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(usageSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path`")
	state := c.fs.String("state", "",
		"state `directory` whose observe/ tree holds server usage records; defaults to the database directory")
	since := c.fs.String("since", usageDefaultSince,
		"window `length` before --until, as a Go duration or Nd for days")
	until := c.fs.String("until", "",
		"window end as an RFC3339 `timestamp`; defaults to now")
	deadline := c.fs.Duration("deadline", usageDefaultDeadln,
		"bound the whole report; a partial report prints when it expires")
	asJSON := c.fs.Bool("json", false,
		"print one JSON object instead of the text report (docs/adr/0005)")
	localDetail := c.fs.Bool("local-detail", false,
		"also print per-call lines with query text from local transcripts")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() > 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *deadline <= 0 {
		return c.usageErrorf("--deadline must be positive")
	}
	window, err := parseUsageWindow(*since, *until, time.Now().UnixMilli())
	if err != nil {
		return c.usageErrorf("%s", err.Error())
	}
	stateDir, _, err := resolveObserveStateDir(*state, *db)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, usageSpec.name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *deadline)
	defer cancel()
	report, calls, collectErr := collectUsageReport(ctx, *db, stateDir, window, usageLimits{
		MaxSessions: usageMaxSessions,
		MaxCalls:    usageMaxCalls,
	})
	if collectErr != nil {
		return jsonFailurePrint(*asJSON, stdout, usageSpec.name, collectErr)
	}
	if *localDetail {
		report.Transcript.Detail = usageDetail(calls)
	}
	if *asJSON {
		return printJSON(stdout, usageSpec.name, report)
	}
	writeWrapped(stdout, func(w io.Writer) { renderUsageText(w, report, stateDir) })
	return nil
}

func usageDetail(calls []usageCall) []usageCallDetail {
	details := make([]usageCallDetail, 0, len(calls))
	for _, call := range calls {
		d := usageCallDetail{
			Time:      time.UnixMilli(call.TimeMS).UTC().Format(time.RFC3339),
			Agent:     call.Agent,
			DeviceID:  call.DeviceID,
			SessionID: call.SessionID,
			Tool:      call.Tool,
			Outcome:   call.Outcome,
			QueryText: call.QueryText,
		}
		if call.HasLatency {
			latency := call.LatencyMS
			d.LatencyMS = &latency
		}
		if call.HasResult {
			resultBytes := call.ResultBytes
			d.ResultBytes = &resultBytes
		}
		details = append(details, d)
	}
	slices.SortFunc(details, func(a, b usageCallDetail) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.SessionID, b.SessionID))
	})
	return details
}

func missingLocalHubDatabase(path string) error {
	return classify(
		fmt.Errorf("hub database %s does not exist; run ohya setup to start capturing sessions on this machine", path),
		"database_open_failed",
		"run ohya setup to start capturing sessions on this machine",
	)
}

func collectUsageReport(ctx context.Context, dbPath, stateDir string, window usageWindow, limits usageLimits) (*usageReport, []usageCall, error) {
	hub, reader, err := openReadOnlyHub(dbPath, missingLocalHubDatabase)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		reader.Close()
		hub.Close()
	}()

	report := &usageReport{SchemaVersion: 1, SinceMS: window.SinceMS, UntilMS: window.UntilMS}
	calls, transcriptTruncated, transcriptErr := collectTranscriptCalls(ctx, reader, window, limits)
	available, starts, sessionsErr := collectSessionEvidence(ctx, reader, window)

	hardErr := firstHardError(transcriptErr, sessionsErr)
	if hardErr != nil {
		return nil, nil, fmt.Errorf("read transcript evidence: %w", hardErr)
	}
	deadlineHit := errors.Is(transcriptErr, context.DeadlineExceeded) ||
		errors.Is(sessionsErr, context.DeadlineExceeded)
	if deadlineHit {
		report.Partial = true
		report.Notes = append(report.Notes,
			"deadline expired before the transcript scan finished; the counts above are a lower bound")
	}
	if transcriptTruncated {
		report.Partial = true
		report.Notes = append(report.Notes,
			fmt.Sprintf("transcript evidence truncated at %d calls; narrow the window", limits.MaxCalls))
	}
	if deadlineHit && len(calls) == 0 && len(available) == 0 {
		return nil, nil, fmt.Errorf("deadline expired before any evidence was collected")
	}
	report.Transcript = transcriptSection(calls, available, starts, !report.Partial)

	server, serverErr := collectServerUsage(stateDir, window)
	if server != nil {
		report.Server = *server
	}
	if serverErr != nil {
		report.Partial = true
		report.Notes = append(report.Notes, "server usage records unreadable: "+serverErr.Error())
	}
	return report, calls, nil
}

func firstHardError(errs ...error) error {
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return nil
}

func transcriptSection(calls []usageCall, available, starts []usageSession, includeClasses bool) usageTranscript {
	section := usageTranscript{Calls: int64(len(calls))}
	type agentToolKey struct{ agent, tool string }
	agentToolCalls := map[agentToolKey]int64{}
	agentToolSessions := map[agentToolKey]map[string]bool{}
	agentToolDevices := map[agentToolKey]map[string]bool{}
	agentWeekCalls := map[usageAgentWeek]int64{}
	outcomeCalls := map[usageToolCount]int64{}
	sessionsWithCalls := map[string]bool{}
	latencies := map[string][]float64{}
	resultSizes := map[string][]int64{}
	var rawJSONCalls int64
	for _, call := range calls {
		at := agentToolKey{call.Agent, call.Tool}
		agentToolCalls[at]++
		if agentToolSessions[at] == nil {
			agentToolSessions[at] = map[string]bool{}
		}
		agentToolSessions[at][call.SessionID] = true
		if agentToolDevices[at] == nil {
			agentToolDevices[at] = map[string]bool{}
		}
		agentToolDevices[at][call.DeviceID] = true
		agentWeekCalls[usageAgentWeek{
			Agent: call.Agent, DeviceID: call.DeviceID, Week: call.Week, Tool: call.Tool,
		}]++
		outcomeCalls[usageToolCount{Tool: call.Tool, Key: call.Outcome}]++
		sessionsWithCalls[call.SessionID] = true
		if call.HasLatency {
			latencies[call.Tool] = append(latencies[call.Tool], call.LatencyMS)
		}
		if call.HasResult {
			resultSizes[call.Tool] = append(resultSizes[call.Tool], call.ResultBytes)
		}
		if call.Tool == observe.UsageToolSQL && strings.Contains(strings.ToLower(call.QueryText), "raw_json") {
			rawJSONCalls++
		}
	}
	for key, n := range agentToolCalls {
		section.ByAgentTool = append(section.ByAgentTool, usageAgentTool{
			Agent: key.agent, Tool: key.tool, Calls: n,
			Sessions: int64(len(agentToolSessions[key])),
			Devices:  int64(len(agentToolDevices[key])),
		})
	}
	slices.SortFunc(section.ByAgentTool, func(a, b usageAgentTool) int {
		return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Tool, b.Tool))
	})
	for row, n := range agentWeekCalls {
		row.Calls = n
		section.ByAgentDeviceWeek = append(section.ByAgentDeviceWeek, row)
	}
	slices.SortFunc(section.ByAgentDeviceWeek, func(a, b usageAgentWeek) int {
		return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.DeviceID, b.DeviceID), cmp.Compare(a.Week, b.Week), cmp.Compare(a.Tool, b.Tool))
	})
	section.Outcomes = sortedToolCounts(outcomeCalls)
	section.LatencyMS = latencyStats(latencies)
	for _, tool := range slices.Sorted(maps.Keys(resultSizes)) {
		values := resultSizes[tool]
		section.ResultBytes = append(section.ResultBytes, usageResultSize{
			Tool: tool, N: len(values), MaxBytes: slices.Max(values),
		})
	}
	section.RawJSONCalls = rawJSONCalls
	section.SessionsWithCalls = int64(len(sessionsWithCalls))

	claudeCalled := map[string]bool{}
	for sessionID := range sessionsWithCalls {
		if strings.HasPrefix(sessionID, usageClaudeAgent+":") {
			claudeCalled[sessionID] = true
		}
	}
	section.ToolsAvailable = usageAvailability{
		Agent:             usageClaudeAgent,
		AvailableSessions: int64(len(available)),
		Note:              "codex transcripts do not record tool availability; Claude Code prompt snapshots and deferred tool deltas list the tools",
	}
	for _, session := range available {
		if !claudeCalled[session.ID] {
			section.ToolsAvailable.AvailableUnusedSessions++
		}
	}
	if includeClasses {
		section.BySessionClass, section.ByTriggerClass = usageClassCounts(available, starts, claudeCalled)
	}
	return section
}

func sortedToolCounts(counts map[usageToolCount]int64) []usageToolCount {
	var out []usageToolCount
	for row, n := range counts {
		row.Calls = n
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b usageToolCount) int {
		return cmp.Or(cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.Key, b.Key))
	})
	return out
}

func latencyStats(byTool map[string][]float64) []usageLatency {
	var out []usageLatency
	for _, tool := range slices.Sorted(maps.Keys(byTool)) {
		sorted := slices.Sorted(slices.Values(byTool[tool]))
		out = append(out, usageLatency{
			Tool: tool,
			N:    len(sorted),
			P50:  percentile(sorted, 0.50),
			P95:  percentile(sorted, 0.95),
			Max:  sorted[len(sorted)-1],
		})
	}
	return out
}

func percentile(sorted []float64, fraction float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(fraction * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func isoWeek(ms int64) string {
	year, week := time.UnixMilli(ms).UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

func sortedKeyCounts(counts map[string]int64) []usageKeyCount {
	out := make([]usageKeyCount, 0, len(counts))
	for key, n := range counts {
		out = append(out, usageKeyCount{Key: key, Calls: n})
	}
	slices.SortFunc(out, func(a, b usageKeyCount) int {
		return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Key, b.Key))
	})
	return out
}

func renderUsageText(w io.Writer, report *usageReport, stateDir string) {
	s := styleFor(w)
	if out, ok := w.(styledBuffer); ok {
		s = out.style
	}
	since := time.UnixMilli(report.SinceMS).UTC().Format(time.RFC3339)
	until := time.UnixMilli(report.UntilMS).UTC().Format(time.RFC3339)
	fmt.Fprintf(w, "%s  %s\n\n", s.bold("ohya usage"), s.dim(since+" .. "+until))
	fmt.Fprintf(w, "%s %s\n", s.section("Transcript evidence"), s.dim("(hub events)"))
	if len(report.Transcript.ByAgentTool) == 0 {
		fmt.Fprintf(w, "  %s\n", s.dim("no sql or annotate calls found"))
	} else {
		tbl := cliTable{
			indent:     "  ",
			headers:    []string{"AGENT", "TOOL", "CALLS", "SESSIONS", "DEVICES"},
			rightAlign: []bool{false, false, true, true, true},
		}
		for _, row := range report.Transcript.ByAgentTool {
			tbl.addRow(
				s.cyan(neutralizeControl(row.Agent)),
				s.bold(neutralizeControl(row.Tool)),
				fmt.Sprintf("%d", row.Calls),
				fmt.Sprintf("%d", row.Sessions),
				fmt.Sprintf("%d", row.Devices),
			)
		}
		tbl.render(w, s)
	}
	if len(report.Transcript.ByAgentDeviceWeek) > 0 {
		fmt.Fprintf(w, "  %s\n", s.dim("by agent, device, week:"))
		tbl := cliTable{
			indent:     "    ",
			rightAlign: []bool{false, false, false, false, true},
		}
		for _, row := range report.Transcript.ByAgentDeviceWeek {
			tbl.addRow(s.cyan(neutralizeControl(row.Agent)), neutralizeControl(row.DeviceID), s.dim(neutralizeControl(row.Week)), neutralizeControl(row.Tool), fmt.Sprintf("%d", row.Calls))
		}
		tbl.render(w, s)
	}
	if len(report.Transcript.Outcomes) > 0 {
		fmt.Fprintf(w, "  %s", s.dim("outcomes:"))
		byTool := map[string][]string{}
		for _, row := range report.Transcript.Outcomes {
			byTool[row.Tool] = append(byTool[row.Tool], fmt.Sprintf("%s %d", neutralizeControl(row.Key), row.Calls))
		}
		for _, tool := range slices.Sorted(maps.Keys(byTool)) {
			fmt.Fprintf(w, " %s: %s;", neutralizeControl(tool), strings.Join(byTool[tool], ", "))
		}
		fmt.Fprintln(w)
	}
	for _, stat := range report.Transcript.LatencyMS {
		fmt.Fprintf(w, "  latency ms (agent-observed) %s: n %d  p50 %.0f  p95 %.0f  max %.0f\n",
			s.bold(neutralizeControl(stat.Tool)), stat.N, stat.P50, stat.P95, stat.Max)
	}
	for _, stat := range report.Transcript.ResultBytes {
		fmt.Fprintf(w, "  result bytes %s: n %d  max %d\n", s.bold(neutralizeControl(stat.Tool)), stat.N, stat.MaxBytes)
	}
	var sqlCalls int64
	for _, row := range report.Transcript.ByAgentTool {
		if row.Tool == observe.UsageToolSQL {
			sqlCalls += row.Calls
		}
	}
	fmt.Fprintf(w, "  queries naming raw_json: %d of %d sql calls\n",
		report.Transcript.RawJSONCalls, sqlCalls)
	availability := report.Transcript.ToolsAvailable
	fmt.Fprintf(w, "  tools available (%s): %d sessions, %d with no call\n",
		availability.Agent, availability.AvailableSessions, availability.AvailableUnusedSessions)
	if availability.Note != "" {
		fmt.Fprintf(w, "  %s\n", s.dim("note: "+availability.Note))
	}
	if availability.AvailableSessions > 0 && len(report.Transcript.BySessionClass) > 0 {
		fmt.Fprintf(w, "  %s\n", s.dim("sessions with the tools, by class of first prompt:"))
		renderUsageClassTable(w, s, report.Transcript.BySessionClass)
		fmt.Fprintf(w, "  %s\n", s.dim("short-prompt sessions by what came before them on the project:"))
		renderUsageClassTable(w, s, report.Transcript.ByTriggerClass)
	}
	if len(report.Transcript.Detail) > 0 {
		fmt.Fprintf(w, "  %s\n", s.dim("calls (--local-detail):"))
		for _, detail := range report.Transcript.Detail {
			latency := "-"
			if detail.LatencyMS != nil {
				latency = fmt.Sprintf("%.0f ms", *detail.LatencyMS)
			}
			size := "-"
			if detail.ResultBytes != nil {
				size = fmt.Sprintf("%d B", *detail.ResultBytes)
			}
			fmt.Fprintf(w, "    %s %s %s …%s %s %s %s\n",
				s.dim(detail.Time), s.cyan(neutralizeControl(detail.Agent)), neutralizeControl(detail.DeviceID), shortSession(neutralizeControl(detail.SessionID)),
				s.bold(neutralizeControl(detail.Tool)), latency, size)
			if detail.QueryText != "" {
				fmt.Fprintf(w, "      %s\n", s.dim(neutralizeControl(strings.ReplaceAll(detail.QueryText, "\n", " "))))
			}
		}
	}
	fmt.Fprintf(w, "\n%s %s\n", s.section("Server usage records"), s.dim("("+filepath.Join(stateDir, "observe")+")"))
	if !report.Server.Found {
		fmt.Fprintf(w, "  %s\n", s.dim("none found"))
	} else {
		fmt.Fprintf(w, "  records: %d from %d instances", report.Server.Records, report.Server.Instances)
		if report.Server.MalformedRecords > 0 {
			fmt.Fprintf(w, " %s", s.yellow(fmt.Sprintf("(%d malformed lines skipped)", report.Server.MalformedRecords)))
		}
		fmt.Fprintln(w)
		if len(report.Server.ByToolClientWeek) > 0 {
			tbl := cliTable{
				indent:     "  ",
				headers:    []string{"TOOL", "CLIENT", "PATH", "WEEK", "CALLS"},
				rightAlign: []bool{false, false, false, false, true},
			}
			for _, row := range report.Server.ByToolClientWeek {
				tbl.addRow(s.bold(row.Tool), s.cyan(row.Client), row.Path, s.dim(row.Week), fmt.Sprintf("%d", row.Calls))
			}
			tbl.render(w, s)
		}
		if len(report.Server.Outcomes) > 0 {
			fmt.Fprintf(w, "  %s", s.dim("outcomes:"))
			for _, row := range report.Server.Outcomes {
				fmt.Fprintf(w, " %s: %s %d;", row.Tool, row.Key, row.Calls)
			}
			fmt.Fprintln(w)
		}
		for _, stat := range report.Server.LatencyMS {
			fmt.Fprintf(w, "  latency ms (server) %s: n %d  p50 %.0f  p95 %.0f  max %.0f\n",
				s.bold(stat.Tool), stat.N, stat.P50, stat.P95, stat.Max)
		}
		fmt.Fprintf(w, "  rows %d  result max %d B  fts calls %d  raw_json calls %d\n",
			report.Server.Rows, report.Server.ResultBytesMax, report.Server.FTSCalls, report.Server.RawJSONCalls)
		writeKeyCounts(w, "reads", report.Server.Reads)
		writeKeyCounts(w, "functions", report.Server.Functions)
		if report.Server.AnnotateOps != nil {
			fmt.Fprintf(w, "  annotate ops: upsert %d  delete %d\n",
				report.Server.AnnotateOps.Upsert, report.Server.AnnotateOps.Delete)
		}
	}
	if report.Partial {
		fmt.Fprintf(w, "\n%s\n", s.yellow("Partial report:"))
		for _, note := range report.Notes {
			fmt.Fprintf(w, "  %s\n", note)
		}
	}
}

func writeKeyCounts(w io.Writer, label string, counts []usageKeyCount) {
	if len(counts) == 0 {
		return
	}
	var parts []string
	for _, count := range counts[:min(len(counts), usageShownKeys)] {
		parts = append(parts, fmt.Sprintf("%s %d", count.Key, count.Calls))
	}
	if len(counts) > usageShownKeys {
		parts = append(parts, "…")
	}
	fmt.Fprintf(w, "  %s: %s\n", label, strings.Join(parts, ", "))
}

func renderUsageClassTable(w io.Writer, s cliStyle, rows []usageClassCount) {
	tbl := cliTable{
		indent:     "    ",
		headers:    []string{"CLASS", "SESSIONS", "CALLED", "SHARE"},
		rightAlign: []bool{false, true, true, true},
	}
	for _, row := range rows {
		share := "-"
		if row.Sessions > 0 {
			share = fmt.Sprintf("%.1f%%", 100*float64(row.Called)/float64(row.Sessions))
		}
		tbl.addRow(row.Class, fmt.Sprintf("%d", row.Sessions), fmt.Sprintf("%d", row.Called), share)
	}
	tbl.render(w, s)
}

func shortSession(sessionID string) string {
	if i := strings.LastIndexByte(sessionID, ':'); i >= 0 && i+1 < len(sessionID) {
		return sessionID[i+1 : min(i+13, len(sessionID))]
	}
	return sessionID[:min(12, len(sessionID))]
}
