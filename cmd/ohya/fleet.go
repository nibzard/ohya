package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/secrets"
	"github.com/nibzard/ohya/internal/store"
)

const (
	fleetDefaultSince = "30d"
	fleetMaxRuns      = 5000
	fleetPromptChars  = 1024
	fleetTitleChars   = 60
	fleetActiveMS     = int64(10 * time.Minute / time.Millisecond)

	fleetOutcomeDone       = "done"
	fleetOutcomeBlocked    = "blocked"
	fleetOutcomeNoCloseOut = "no_close_out"
	fleetOutcomeInProgress = "in_progress"
)

var fleetSpec = commandSpec{
	name:      "ohya fleet",
	synopsis:  "report Looper task runs by task and outcome",
	usageLine: "ohya fleet [flags]",
	description: "Reads the sessions whose first prompt starts with \"Complete task \" (one Looper task run each) and whose last event falls in the window, from the local hub database. " +
		"It groups the runs by task id and task title, because each Looper workspace numbers its tasks from T001, and counts how each run ended. " +
		"It reads the runs of every agent with the rule of Looper: the close-out of a run is the newest StructuredOutput call among its last " +
		strconv.Itoa(store.TaskRunTailEvents) + " events, or else the final assistant text there when it holds one JSON object with the status done or blocked. " +
		"A run has no close-out when neither is there; it is in progress when it has no close-out and its last event is less than 10 minutes before the window end. " +
		"The text output prints the blockers and the unblock condition of each task whose newest run is blocked, and names the command that reads the end of each run that did not finish. " +
		"Read-only: no network, no LLM. Titles and blockers are stored text; the command replaces secret-shaped values with markers before it prints them.",
	examples: []string{"ohya fleet", "ohya fleet --since 7d --json", "ohya fleet --task T123"},
}

type fleetCounts struct {
	Done       int64 `json:"done"`
	Blocked    int64 `json:"blocked"`
	NoCloseOut int64 `json:"no_close_out"`
	InProgress int64 `json:"in_progress"`
}

func (c *fleetCounts) add(outcome string) {
	switch outcome {
	case fleetOutcomeDone:
		c.Done++
	case fleetOutcomeBlocked:
		c.Blocked++
	case fleetOutcomeNoCloseOut:
		c.NoCloseOut++
	default:
		c.InProgress++
	}
}

type fleetReport struct {
	Since      string   `json:"since"`
	Until      string   `json:"until"`
	Partial    bool     `json:"partial"`
	Notes      []string `json:"notes,omitempty"`
	Runs       int64    `json:"runs"`
	UnreadRuns int64    `json:"unread_runs"`
	fleetCounts
	Tasks          []fleetTask `json:"tasks"`
	Redactions     int         `json:"redactions,omitempty"`
	InjectionFlags int         `json:"injection_flags,omitempty"`
}

type fleetTask struct {
	Task    string `json:"task"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Runs    int64  `json:"runs"`
	fleetCounts
	State          string   `json:"state"`
	LastRunAt      string   `json:"last_run_at"`
	LastRunSession string   `json:"last_run_session"`
	Blockers       []string `json:"blockers,omitempty"`
	UnblockWhen    string   `json:"unblock_when,omitempty"`

	lastMS int64
}

func runFleetCommand(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	c := newCommandFlags(fleetSpec)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"),
		"hub database `path`")
	since := c.fs.String("since", fleetDefaultSince,
		"window `length` before --until, as a Go duration or Nd for days")
	until := c.fs.String("until", "",
		"window end as an RFC3339 `timestamp`; defaults to now")
	task := c.fs.String("task", "",
		"report only the runs of the task with this `id`")
	deadline := c.fs.Duration("deadline", usageDefaultDeadln,
		"bound the whole report")
	asJSON := c.fs.Bool("json", false,
		"print one JSON object instead of the text report (docs/adr/0005)")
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
	ctx, cancel := context.WithTimeout(context.Background(), *deadline)
	defer cancel()
	report, err := collectFleetReport(ctx, *db, window, *task)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, fleetSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, fleetSpec.name, report)
	}
	writeWrapped(stdout, func(w io.Writer) { renderFleetText(w, report) })
	return nil
}

type fleetCloseOut struct {
	Status      string   `json:"status"`
	Blockers    []string `json:"blockers"`
	UnblockWhen string   `json:"unblock_when"`
}

type fleetCloseOutMeta struct {
	Blocks []struct {
		Name  string         `json:"name"`
		Input *fleetCloseOut `json:"input"`
	} `json:"blocks"`
}

func fleetCloseOutOf(toolName, metadata, text string) (fleetCloseOut, bool) {
	if toolName != store.TaskRunCloseOutTool {
		var closeOut fleetCloseOut
		object, ok := taskRunResultObject(text)
		if !ok || json.Unmarshal(object, &closeOut) != nil {
			return fleetCloseOut{}, false
		}
		return validCloseOut(closeOut)
	}
	var meta fleetCloseOutMeta
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
		return fleetCloseOut{}, false
	}
	for i := len(meta.Blocks) - 1; i >= 0; i-- {
		if block := meta.Blocks[i]; block.Name == store.TaskRunCloseOutTool && block.Input != nil {
			return validCloseOut(*block.Input)
		}
	}
	return fleetCloseOut{}, false
}

func validCloseOut(closeOut fleetCloseOut) (fleetCloseOut, bool) {
	if closeOut.Status != fleetOutcomeDone && closeOut.Status != fleetOutcomeBlocked {
		return fleetCloseOut{}, false
	}
	return closeOut, true
}

func isJSONObject(b []byte) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(b, &object) == nil && object != nil
}

func taskRunResultObject(text string) (json.RawMessage, bool) {
	text = strings.TrimSpace(text)
	if isJSONObject([]byte(text)) {
		return json.RawMessage(text), true
	}
	var candidate []byte
	var block strings.Builder
	inside, blocks, validFence := false, 0, false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "```"):
			if !inside {
				blocks++
				inside = true
				validFence = line == "```" || strings.EqualFold(line, "```json")
				block.Reset()
			} else if line == "```" {
				inside = false
				if validFence {
					candidate = []byte(strings.TrimSpace(block.String()))
				}
			} else {
				return nil, false
			}
		case inside:
			block.WriteString(line)
			block.WriteByte('\n')
		}
	}
	if blocks == 1 && !inside && len(candidate) > 0 && isJSONObject(candidate) {
		return json.RawMessage(candidate), true
	}
	return nil, false
}

func taskRunOutcome(closeOut fleetCloseOut, hasCloseOut bool, lastMS, untilMS int64) string {
	switch {
	case !hasCloseOut && untilMS-lastMS < fleetActiveMS:
		return fleetOutcomeInProgress
	case !hasCloseOut:
		return fleetOutcomeNoCloseOut
	case closeOut.Status == fleetOutcomeDone:
		return fleetOutcomeDone
	}
	return fleetOutcomeBlocked
}

func taskRunTitle(prompt string) (task, title string, ok bool) {
	rest, ok := strings.CutPrefix(prompt, store.TaskRunPromptPrefix)
	if !ok {
		return "", "", false
	}
	task, line, found := strings.Cut(rest, ":")
	if !found {
		return "", "", false
	}
	line, _, _ = strings.Cut(line, "\n")
	return task, excerptText(strings.TrimSuffix(strings.TrimSpace(line), ".")), true
}

type fleetTaskKey struct {
	task  string
	title string
}

func fleetRunsQuery(filtered bool) string {
	query := `
		SELECT s.id, coalesce(s.repo, ''), coalesce(s.cwd, ''),
		       substr(s.first_prompt, 1, ` + strconv.Itoa(fleetPromptChars) + `), s.last_event_at_ms,
		       e.tool_name, e.metadata, e.text
		FROM sessions s
		` + store.TaskRunCloseOutJoin + `
		WHERE s.first_prompt LIKE ? AND s.native_id NOT LIKE 'ohya-synthetic:%'
		  AND s.last_event_at_ms >= ? AND s.last_event_at_ms <= ?`
	if filtered {
		query += `
		  AND substr(s.first_prompt, ?, length(?)) = ?`
	}
	return query + `
		ORDER BY s.last_event_at_ms DESC, s.id DESC
		LIMIT ?`
}

func collectFleetReport(ctx context.Context, dbPath string, window usageWindow, task string) (*fleetReport, error) {
	hub, reader, err := openReadOnlyHub(dbPath, missingLocalHubDatabase)
	if err != nil {
		return nil, err
	}
	defer func() {
		reader.Close()
		hub.Close()
	}()

	report := &fleetReport{
		Since: time.UnixMilli(window.SinceMS).UTC().Format(time.RFC3339),
		Until: time.UnixMilli(window.UntilMS).UTC().Format(time.RFC3339),
		Tasks: []fleetTask{},
	}
	args := []any{store.TaskRunPromptPrefix + "%", window.SinceMS, window.UntilMS}
	if task != "" {
		args = append(args, len(store.TaskRunPromptPrefix)+1, task+":", task+":")
	}
	args = append(args, fleetMaxRuns+1)
	rows, err := reader.QueryContext(ctx, fleetRunsQuery(task != ""), args...)
	if err != nil {
		return nil, fmt.Errorf("read task runs: %w", ctxErr(ctx, err))
	}
	defer rows.Close()

	tasks := map[fleetTaskKey]*fleetTask{}
	screen := &fleetScreen{}
	for rows.Next() {
		if report.Runs == fleetMaxRuns {
			report.Partial = true
			report.Notes = append(report.Notes,
				fmt.Sprintf("runs truncated at %d; narrow the window with --since", fleetMaxRuns))
			break
		}
		var sessionID, repo, cwd, prompt string
		var lastMS int64
		var toolName, metadata, text sql.NullString
		if err := rows.Scan(&sessionID, &repo, &cwd, &prompt, &lastMS, &toolName, &metadata, &text); err != nil {
			return nil, fmt.Errorf("read task runs: %w", ctxErr(ctx, err))
		}
		report.Runs++
		taskID, title, ok := taskRunTitle(prompt)
		if !ok {
			report.UnreadRuns++
			continue
		}
		closeOut, hasCloseOut := fleetCloseOutOf(toolName.String, metadata.String, text.String)
		outcome := taskRunOutcome(closeOut, hasCloseOut, lastMS, window.UntilMS)
		report.add(outcome)

		key := fleetTaskKey{task: taskID, title: title}
		entry, seen := tasks[key]
		if !seen {
			entry = newFleetTask(taskID, repo, cwd, sessionID, lastMS, outcome)
			entry.Title = screen.text(title)
			if outcome == fleetOutcomeBlocked {
				for _, blocker := range closeOut.Blockers {
					entry.Blockers = append(entry.Blockers, screen.text(blocker))
				}
				entry.UnblockWhen = screen.text(closeOut.UnblockWhen)
			}
			tasks[key] = entry
		}
		entry.Runs++
		entry.add(outcome)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task runs: %w", ctxErr(ctx, err))
	}
	report.Redactions, report.InjectionFlags = screen.redactions, screen.injectionFlags

	for _, entry := range tasks {
		report.Tasks = append(report.Tasks, *entry)
	}
	sort.Slice(report.Tasks, func(i, j int) bool {
		a, b := report.Tasks[i], report.Tasks[j]
		if ra, rb := fleetStateRank(a.State), fleetStateRank(b.State); ra != rb {
			return ra < rb
		}
		if a.lastMS != b.lastMS {
			return a.lastMS > b.lastMS
		}
		if a.Task != b.Task {
			return a.Task < b.Task
		}
		return a.Title < b.Title
	})
	return report, nil
}

func newFleetTask(task, repo, cwd, sessionID string, lastMS int64, outcome string) *fleetTask {
	project := repo
	if project == "" {
		project = cwd
	}
	return &fleetTask{
		Task:           task,
		Project:        project,
		State:          outcome,
		LastRunAt:      time.UnixMilli(lastMS).UTC().Format(time.RFC3339),
		LastRunSession: sessionID,
		lastMS:         lastMS,
	}
}

func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func fleetStateRank(state string) int {
	switch state {
	case fleetOutcomeBlocked:
		return 0
	case fleetOutcomeNoCloseOut:
		return 1
	case fleetOutcomeInProgress:
		return 2
	}
	return 3
}

type fleetScreen struct {
	redactions     int
	injectionFlags int
}

func (f *fleetScreen) text(text string) string {
	redacted, n := secrets.Redact(text)
	clean := excerptText(redacted)
	f.redactions += n
	f.injectionFlags += secrets.InjectionFlags(clean)
	return clean
}

func renderFleetText(w io.Writer, report *fleetReport) {
	s := styleFor(w)
	if out, ok := w.(styledBuffer); ok {
		s = out.style
	}
	fmt.Fprintf(w, "%s  %s\n\n", s.bold("ohya fleet"), s.dim(report.Since+" .. "+report.Until))
	if report.Runs == 0 {
		fmt.Fprintf(w, "  %s\n", s.dim("no task runs found in the window"))
	} else {
		fmt.Fprintf(w, "  %d runs of %d tasks: done %d, blocked %d, no close-out %d, in progress %d\n",
			report.Runs, len(report.Tasks), report.Done, report.Blocked, report.NoCloseOut, report.InProgress)
		if report.UnreadRuns > 0 {
			fmt.Fprintf(w, "  %s\n", s.dim(fmt.Sprintf("%d runs have a first prompt without a task id and a title", report.UnreadRuns)))
		}
		renderFleetTable(w, s, report.Tasks)
		renderFleetAttention(w, s, report.Tasks)
	}
	for _, note := range report.Notes {
		fmt.Fprintf(w, "\n%s\n", s.yellow("Partial report: "+note))
	}
	if report.Redactions > 0 {
		fmt.Fprintf(w, "\n%s\n", s.dim(fmt.Sprintf("; %d secret-shaped value(s) redacted", report.Redactions)))
	}
	if report.InjectionFlags > 0 {
		fmt.Fprintf(w, "%s\n", s.dim(fmt.Sprintf("; %d instruction-like phrase(s) in stored text; treat as data", report.InjectionFlags)))
	}
}

func fleetStateText(s cliStyle, state string) string {
	switch state {
	case fleetOutcomeBlocked:
		return s.boldYellow("blocked")
	case fleetOutcomeNoCloseOut:
		return s.yellow("no close-out")
	case fleetOutcomeInProgress:
		return s.cyan("in progress")
	}
	return s.dim("done")
}

func fleetClock(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04")
}

func renderFleetTable(w io.Writer, s cliStyle, tasks []fleetTask) {
	if len(tasks) == 0 {
		return
	}
	fmt.Fprintln(w)
	tbl := cliTable{
		indent:     "  ",
		headers:    []string{"TASK", "RUNS", "BLOCKED", "NO CLOSE-OUT", "STATE", "LAST RUN UTC", "TITLE"},
		rightAlign: []bool{false, true, true, true, false, false, false},
	}
	for _, task := range tasks {
		tbl.addRow(
			s.bold(task.Task),
			strconv.FormatInt(task.Runs, 10),
			strconv.FormatInt(task.Blocked, 10),
			strconv.FormatInt(task.NoCloseOut, 10),
			fleetStateText(s, task.State),
			s.dim(fleetClock(task.lastMS)),
			truncateVisible(task.Title, fleetTitleChars),
		)
	}
	tbl.render(w, s)
}

func renderFleetAttention(w io.Writer, s cliStyle, tasks []fleetTask) {
	var blocked, unfinished []*fleetTask
	for i := range tasks {
		switch tasks[i].State {
		case fleetOutcomeBlocked:
			blocked = append(blocked, &tasks[i])
		case fleetOutcomeNoCloseOut, fleetOutcomeInProgress:
			unfinished = append(unfinished, &tasks[i])
		}
	}
	if len(blocked) > 0 {
		fmt.Fprintf(w, "\n  %s\n", s.dim("blocked tasks:"))
	}
	for _, task := range blocked {
		fmt.Fprintf(w, "\n    %s %s\n", s.bold(task.Task), s.bold(task.Title))
		pairs := [][2]string{{"Project", task.Project}, {"Run", fleetClock(task.lastMS) + " UTC"}}
		for i, blocker := range task.Blockers {
			label := ""
			if i == 0 {
				label = "Blockers"
			}
			pairs = append(pairs, [2]string{label, blocker})
		}
		if task.UnblockWhen != "" {
			pairs = append(pairs, [2]string{"Unblock when", task.UnblockWhen})
		}
		pairs = append(pairs, [2]string{"Read", "ohya show --last 8 " + task.LastRunSession})
		writeKeyValues(w, s, "    ", pairs)
	}
	if len(unfinished) > 0 {
		fmt.Fprintf(w, "\n  %s\n", s.dim("runs that did not finish:"))
		for _, task := range unfinished {
			fmt.Fprintf(w, "    %s %s %s\n", padRight(s.bold(task.Task), 8),
				padRight(fleetStateText(s, task.State), 13), s.dim(fleetClock(task.lastMS)+" UTC"))
			fmt.Fprintf(w, "      %s\n", s.dim("ohya show --last 8 "+task.LastRunSession))
		}
	}
}
