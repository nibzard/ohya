package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/setup"
)

const (
	armRaw      = "raw"
	armOhya     = "ohya"
	armOhyaSlim = "ohya-slim"
	armOhyaBash = "ohya-bash"
	armAtuin    = "atuin"
)

var canonicalArms = []string{armRaw, armOhya, armOhyaSlim, armOhyaBash, armAtuin}

func defaultArms() []string {
	return []string{armRaw, armOhya}
}

func parseArms(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return defaultArms(), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			arm := strings.TrimSpace(part)
			if arm == "" {
				continue
			}
			if !slices.Contains(canonicalArms, arm) {
				return nil, fmt.Errorf("unknown arm %q; want one of %s", arm, strings.Join(canonicalArms, ", "))
			}
			if seen[arm] {
				return nil, fmt.Errorf("duplicate arm %q", arm)
			}
			seen[arm] = true
			out = append(out, arm)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("-arms must name at least one arm from %s", strings.Join(canonicalArms, ", "))
	}
	return out, nil
}

func selectedArms(arms []string) []string {
	if len(arms) == 0 {
		return defaultArms()
	}
	return arms
}

func rotateArms(arms []string, rep int) []string {
	if len(arms) <= 1 {
		return slices.Clone(arms)
	}
	shift := (rep - 1) % len(arms)
	if shift < 0 {
		shift += len(arms)
	}
	out := make([]string, 0, len(arms))
	out = append(out, arms[shift:]...)
	out = append(out, arms[:shift]...)
	return out
}

func orderedArms(sets ...[]string) []string {
	present := map[string]bool{}
	for _, set := range sets {
		for _, arm := range set {
			if arm != "" {
				present[arm] = true
			}
		}
	}
	var out []string
	for _, arm := range canonicalArms {
		if present[arm] {
			out = append(out, arm)
			delete(present, arm)
		}
	}
	var extras []string
	for arm := range present {
		extras = append(extras, arm)
	}
	sort.Strings(extras)
	return append(out, extras...)
}

type benchOptions struct {
	out           string
	questions     []string
	ohya          string
	claude        string
	model         string
	arms          []string
	hubDB         string
	state         string
	localDevice   string
	repeats       int
	timeout       time.Duration
	settleWait    time.Duration
	roots         []string
	atuin         string
	skipPreflight bool
}

type runRecord struct {
	Question        string                `json:"question"`
	Arm             string                `json:"arm"`
	Repeat          int                   `json:"repeat"`
	Verdict         string                `json:"verdict"`
	WallSeconds     float64               `json:"wall_seconds"`
	Model           string                `json:"model"`
	RequestedModel  string                `json:"requested_model,omitempty"`
	InputTokens     int64                 `json:"input_tokens"`
	OutputTokens    int64                 `json:"output_tokens"`
	CacheReadTokens int64                 `json:"cache_read_tokens"`
	CacheNewTokens  int64                 `json:"cache_new_tokens"`
	ToolCalls       int                   `json:"tool_calls"`
	ToolKinds       map[string]int        `json:"tool_kinds"`
	EmptyResults    int                   `json:"empty_results"`
	ErrorResults    int                   `json:"error_results"`
	ToolResultBytes int64                 `json:"tool_result_bytes"`
	DurationMS      int64                 `json:"duration_ms"`
	NumTurns        int                   `json:"num_turns"`
	CostUSD         float64               `json:"cost_usd"`
	UsageRecords    int                   `json:"usage_records,omitempty"`
	DeadlinePhases  []observe.UsagePhases `json:"deadline_phases,omitempty"`
	TraceDir        string                `json:"trace_dir"`
	Problems        []string              `json:"problems,omitempty"`
}

func bench(ctx context.Context, opts benchOptions) error {
	if opts.out != "" {
		absOut, err := filepath.Abs(opts.out)
		if err != nil {
			return err
		}
		opts.out = absOut
	}
	ohya, err := resolveExecutable(opts.ohya)
	if err != nil {
		return err
	}
	claude, err := resolveExecutable(opts.claude)
	if err != nil {
		return fmt.Errorf("claude client: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if opts.hubDB == "" {
		opts.hubDB = filepath.Join(home, ".ohya", "hub.db")
	}
	absDB, err := filepath.Abs(opts.hubDB)
	if err != nil {
		return err
	}
	opts.hubDB = absDB
	if _, err := os.Stat(opts.hubDB); err != nil {
		return fmt.Errorf("hub database: %w", err)
	}
	if opts.state == "" {
		opts.state = filepath.Join(opts.out, "resolver-state")
	}
	absState, err := filepath.Abs(opts.state)
	if err != nil {
		return err
	}
	opts.state = absState
	if err := os.MkdirAll(opts.state, 0o700); err != nil {
		return err
	}

	var paths []string
	paths = append(paths, opts.questions...)
	if _, err := os.Stat(canaryQuestionsPath(opts.out)); err == nil {
		paths = append(paths, canaryQuestionsPath(opts.out))
	}
	if len(paths) == 0 {
		return fmt.Errorf("no question files: pass -questions or plant canaries into %s first", opts.out)
	}
	questions, err := loadQuestions(paths)
	if err != nil {
		return err
	}

	resolver, err := openResolver(ctx, ohya, opts.hubDB, opts.state)
	if err != nil {
		return err
	}
	defer resolver.close()
	opts.localDevice = resolveLocalDeviceID(opts.localDevice, opts.out, opts.hubDB)
	resolver.localDeviceID = opts.localDevice

	opts.arms = selectedArms(opts.arms)
	if err := writeManifestFor(ctx, opts, ohya, resolver, questions, paths); err != nil {
		return err
	}

	if !opts.skipPreflight {
		if err := preflightWithSettle(ctx, resolver, questions, opts); err != nil {
			return err
		}
	}

	if err := writeMCPConfigs(opts, ohya); err != nil {
		return err
	}
	skillPath, err := writeBashSkill(opts.out)
	if err != nil {
		return err
	}

	var records []runRecord
	for rep := 1; rep <= opts.repeats; rep++ {
		for _, q := range questions {
			for _, arm := range rotateArms(opts.arms, rep) {
				rec := runArm(ctx, opts, claude, ohya, skillPath, resolver, q, arm, rep)
				records = append(records, rec)
				fmt.Printf("%-4s %-22s %-9s %-22s %6.1fs calls=%d in=%d out=%d\n",
					fmt.Sprintf("r%d", rep), q.Key, arm, rec.Verdict, rec.WallSeconds,
					rec.ToolCalls, rec.InputTokens, rec.OutputTokens)
				if ctx.Err() != nil {
					return fmt.Errorf("interrupted at %s %s repeat %d", q.Key, arm, rep)
				}
			}
		}
	}

	report := buildReport(records, questions, opts)
	reportPath := filepath.Join(opts.out, "report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0o600); err != nil {
		return err
	}
	fmt.Printf("report: %s\n", reportPath)
	return nil
}

func regrade(ctx context.Context, opts benchOptions) error {
	ohya, err := resolveExecutable(opts.ohya)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if opts.hubDB == "" {
		opts.hubDB = filepath.Join(home, ".ohya", "hub.db")
	}
	if opts.state == "" {
		opts.state = filepath.Join(opts.out, "resolver-state")
	}
	questions, err := loadQuestionsForRun(opts.out, opts.questions)
	if err != nil {
		return err
	}
	byKey := map[string]Question{}
	for _, q := range questions {
		byKey[q.Key] = q
	}
	res, err := openResolver(ctx, ohya, opts.hubDB, opts.state)
	if err != nil {
		return err
	}
	defer res.close()
	opts.localDevice = resolveLocalDeviceID(opts.localDevice, opts.out, opts.hubDB)
	res.localDeviceID = opts.localDevice
	if m, ok := readManifest(opts.out); ok {
		if len(opts.arms) == 0 && len(m.Arms) > 0 {
			opts.arms = m.Arms
		}
		if opts.model == "" && m.Model != "" {
			opts.model = m.Model
		}
	}

	traces, unfinished, err := traceDirsOf(opts.out)
	if err != nil {
		return err
	}
	if unfinished > 0 {
		fmt.Printf("skipped %d run directories that have a stream and no meta.json (stopped or still running)\n", unfinished)
	}
	var records []runRecord
	for _, dir := range traces {
		metaPath := filepath.Join(dir, "meta.json")
		var rec runRecord
		data, err := os.ReadFile(metaPath)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			return fmt.Errorf("%s: %w", metaPath, err)
		}
		m := parseClaudeStream(filepath.Join(dir, "stream.jsonl"))
		if m.Model != "" {
			rec.Model = m.Model
		} else if rec.Model == "" && rec.RequestedModel != "" {
			rec.Model = rec.RequestedModel
		}
		rec.InputTokens, rec.OutputTokens = m.InputTokens, m.OutputTokens
		rec.CacheReadTokens, rec.CacheNewTokens = m.CacheReadTokens, m.CacheNewTokens
		rec.ToolCalls = len(m.ToolCalls)
		rec.ToolKinds = map[string]int{}
		for _, c := range m.ToolCalls {
			rec.ToolKinds[c]++
		}
		rec.EmptyResults, rec.ErrorResults = m.EmptyResults, m.ErrorResults
		rec.ToolResultBytes = m.ToolResultBytes
		rec.DurationMS, rec.NumTurns, rec.CostUSD = m.DurationMS, m.NumTurns, m.CostUSD
		if count, deadlines, err := readUsageFile(filepath.Join(dir, "usage.jsonl")); err == nil && count > 0 {
			rec.UsageRecords = count
			rec.DeadlinePhases = deadlines
		}
		switch rec.Verdict {
		case "timeout", "error":
		default:
			q, ok := byKey[rec.Question]
			if !ok {
				return fmt.Errorf("%s: no question named %q", metaPath, rec.Question)
			}
			previous := rec.Verdict
			rec.Verdict = gradeRun(ctx, res, q, rec.Arm, m)
			if previous != rec.Verdict {
				rec.Problems = append(rec.Problems, fmt.Sprintf("regraded: %s -> %s", previous, rec.Verdict))
			}
		}
		if err := writeJSON(metaPath, rec); err != nil {
			return err
		}
		records = append(records, rec)
	}
	report := buildReport(records, questions, opts)
	reportPath := filepath.Join(opts.out, "report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0o600); err != nil {
		return err
	}
	fmt.Printf("regraded %d runs; report: %s\n", len(records), reportPath)
	return nil
}

func writeMCPConfigs(opts benchOptions, ohya string) error {
	empty := map[string]any{"mcpServers": map[string]any{}}
	if err := writeJSON(filepath.Join(opts.out, "mcp-empty.json"), empty); err != nil {
		return err
	}
	ohyaCfg := map[string]any{
		"mcpServers": map[string]any{
			"ohya": map[string]any{
				"command": ohya,
				"args":    []string{"mcp", "--slim-schema=false", "--db", opts.hubDB, "--state", opts.state},
			},
		},
	}
	if err := writeJSON(filepath.Join(opts.out, "mcp-ohya.json"), ohyaCfg); err != nil {
		return err
	}
	slimCfg := map[string]any{
		"mcpServers": map[string]any{
			"ohya": map[string]any{
				"command": ohya,
				"args":    []string{"mcp", "--slim-schema", "--db", opts.hubDB, "--state", opts.state},
			},
		},
	}
	return writeJSON(filepath.Join(opts.out, "mcp-ohya-slim.json"), slimCfg)
}

func writeBashSkill(outDir string) (string, error) {
	path := filepath.Join(outDir, "SKILL.md")
	if err := os.WriteFile(path, setup.SkillContent(), 0o600); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path, nil
	}
	return abs, nil
}

func writeRunMCPConfig(dir, arm, ohya, hubDB string) (cfgPath, stateDir string, err error) {
	if arm != armOhya && arm != armOhyaSlim {
		return "", "", nil
	}
	stateDir = absPath(filepath.Join(dir, "mcp-state"))
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", "", err
	}
	mcpArgs := []string{"mcp"}
	switch arm {
	case armOhya:
		mcpArgs = append(mcpArgs, "--slim-schema=false")
	case armOhyaSlim:
		mcpArgs = append(mcpArgs, "--slim-schema")
	}
	mcpArgs = append(mcpArgs, "--db", hubDB, "--state", stateDir)
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"ohya": map[string]any{
				"command": ohya,
				"args":    mcpArgs,
			},
		},
	}
	cfgPath = absPath(filepath.Join(dir, "mcp-config.json"))
	if err := writeJSON(cfgPath, cfg); err != nil {
		return "", "", err
	}
	return cfgPath, stateDir, nil
}

func collectRunUsage(mcpStateDir, destPath string) (int, []observe.UsagePhases, error) {
	if mcpStateDir == "" {
		return 0, nil, nil
	}
	observeDir := filepath.Join(mcpStateDir, "observe")
	entries, err := os.ReadDir(observeDir)
	if os.IsNotExist(err) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	var records []observe.UsageRecord
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		instDir := filepath.Join(observeDir, entry.Name())
		files, err := filepath.Glob(filepath.Join(instDir, "usage.jsonl*"))
		if err != nil {
			return 0, nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			recs, err := parseUsageJSONL(f)
			if err != nil {
				return 0, nil, err
			}
			records = append(records, recs...)
		}
	}
	if len(records) == 0 {
		return 0, nil, nil
	}
	sort.SliceStable(records, func(i, j int) bool {
		return records[i].TimeMS < records[j].TimeMS
	})
	var buf bytes.Buffer
	var deadlines []observe.UsagePhases
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			return 0, nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
		if rec.Outcome == observe.UsageOutcomeTimeout {
			deadlines = append(deadlines, rec.PhaseMS)
		}
	}
	if err := os.WriteFile(destPath, buf.Bytes(), 0o600); err != nil {
		return 0, nil, err
	}
	return len(records), deadlines, nil
}

func readUsageFile(path string) (int, []observe.UsagePhases, error) {
	records, err := parseUsageJSONL(path)
	if err != nil {
		return 0, nil, err
	}
	var deadlines []observe.UsagePhases
	for _, rec := range records {
		if rec.Outcome == observe.UsageOutcomeTimeout {
			deadlines = append(deadlines, rec.PhaseMS)
		}
	}
	return len(records), deadlines, nil
}

func parseUsageJSONL(path string) ([]observe.UsageRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var records []observe.UsageRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec observe.UsageRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func claudeArmArgs(opts benchOptions, q Question, arm, ohya, skillPath string) ([]string, []string) {
	return claudeArmArgsWithMCP(opts, q, arm, ohya, skillPath, "")
}

func claudeArmArgsWithMCP(opts benchOptions, q Question, arm, ohya, skillPath, mcpConfigOverride string) ([]string, []string) {
	prompt := armPromptFor(q, arm, armPromptConfig{
		roots:     opts.roots,
		ohya:      ohya,
		hubDB:     opts.hubDB,
		skillPath: skillPath,
	})
	args := []string{
		"-p", prompt,
		"--strict-mcp-config",
		"--output-format", "stream-json",
		"--verbose",
	}
	if opts.model != "" {
		args = append(args, "--model", opts.model)
	}
	var mcpFile, allowed string
	var extraEnv []string
	switch arm {
	case armOhya:
		mcpFile = "mcp-ohya.json"
		allowed = "mcp__ohya__sql"
	case armOhyaSlim:
		mcpFile = "mcp-ohya-slim.json"
		allowed = "mcp__ohya__sql,ReadMcpResourceTool,ListMcpResourcesTool"
	case armOhyaBash:
		mcpFile = "mcp-empty.json"
		allowed = "Bash,Read"
		extraEnv = []string{
			"OHYA_BIN=" + ohya,
			"OHYA_DB=" + opts.hubDB,
			"OHYA_SKILL=" + skillPath,
		}
	case armAtuin:
		mcpFile = "mcp-empty.json"
		allowed = "Bash"
		extraEnv = []string{
			"ATUIN_DB_PATH=" + absPath(filepath.Join(opts.out, "atuin", "history.db")),
			"ATUIN_CONFIG_DIR=" + absPath(filepath.Join(opts.out, "atuin", "config")),
			"ATUIN_SESSION=" + atuinSessionID,
		}
	default:
		mcpFile = "mcp-empty.json"
		allowed = "Bash,Grep,Read,Glob,LS"
	}
	mcpPath := mcpConfigOverride
	if mcpPath == "" {
		mcpPath = filepath.Join(opts.out, mcpFile)
	}
	if absMCP, err := filepath.Abs(mcpPath); err == nil {
		mcpPath = absMCP
	}
	args = append(args, "--mcp-config", mcpPath, "--tools", builtinToolsFor(arm), "--allowed-tools", allowed)
	return args, extraEnv
}

const atuinSessionID = "recallbench"

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func builtinToolsFor(arm string) string {
	switch arm {
	case armOhya:
		return ""
	case armOhyaSlim:
		return "ReadMcpResourceTool,ListMcpResourcesTool"
	case armOhyaBash:
		return "Bash,Read"
	case armAtuin:
		return "Bash"
	default:
		return "Bash,Grep,Read,Glob,LS"
	}
}

func runArm(ctx context.Context, opts benchOptions, claude, ohya, skillPath string, res *resolver, q Question, arm string, rep int) runRecord {
	dir := filepath.Join(opts.out, "runs", arm, q.Key, fmt.Sprintf("r%d", rep))
	rec := runRecord{
		Question:       q.Key,
		Arm:            arm,
		Repeat:         rep,
		RequestedModel: opts.model,
		TraceDir:       dir,
		ToolKinds:      map[string]int{},
	}
	for _, sub := range []string{"cwd", filepath.Join("home", ".claude"), "config"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			rec.Verdict = "error"
			rec.Problems = append(rec.Problems, "prepare run dir: "+err.Error())
			return rec
		}
	}
	streamPath := filepath.Join(dir, "stream.jsonl")
	stderrPath := filepath.Join(dir, "stderr.txt")
	stream, err := os.Create(streamPath)
	if err != nil {
		rec.Verdict = "error"
		rec.Problems = append(rec.Problems, err.Error())
		return rec
	}
	stderr, err := os.Create(stderrPath)
	if err != nil {
		stream.Close()
		rec.Verdict = "error"
		rec.Problems = append(rec.Problems, err.Error())
		return rec
	}
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()

	mcpCfgPath, mcpStateDir, err := writeRunMCPConfig(dir, arm, ohya, opts.hubDB)
	if err != nil {
		stream.Close()
		stderr.Close()
		rec.Verdict = "error"
		rec.Problems = append(rec.Problems, "prepare mcp config: "+err.Error())
		return rec
	}

	args, extraEnv := claudeArmArgsWithMCP(opts, q, arm, ohya, skillPath, mcpCfgPath)
	binDir := ""
	if arm == armOhyaBash && ohya != "" {
		binDir = filepath.Dir(ohya)
	}
	if arm == armAtuin && opts.atuin != "" {
		binDir = filepath.Dir(absPath(opts.atuin))
	}

	runCtx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, claude, args...)
	cmd.Dir = filepath.Join(dir, "cwd")
	cmd.Env = claudeRunEnv(filepath.Join(dir, "home"), filepath.Join(dir, "config"), binDir, extraEnv)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, stream, stderr
	cmd.WaitDelay = 15 * time.Second

	start := time.Now()
	runErr := cmd.Run()
	wall := time.Since(start).Seconds()
	stream.Close()
	stderr.Close()

	if mcpStateDir != "" {
		count, deadlines, usageErr := collectRunUsage(mcpStateDir, filepath.Join(dir, "usage.jsonl"))
		if usageErr != nil {
			rec.Problems = append(rec.Problems, "collect mcp usage: "+usageErr.Error())
		} else {
			rec.UsageRecords = count
			rec.DeadlinePhases = deadlines
		}
	}

	m := parseClaudeStream(streamPath)
	rec.WallSeconds = wall
	rec.Model = m.Model
	if rec.Model == "" {
		rec.Model = opts.model
	}
	rec.InputTokens, rec.OutputTokens = m.InputTokens, m.OutputTokens
	rec.CacheReadTokens, rec.CacheNewTokens = m.CacheReadTokens, m.CacheNewTokens
	rec.ToolCalls = len(m.ToolCalls)
	for _, c := range m.ToolCalls {
		rec.ToolKinds[c]++
	}
	rec.EmptyResults, rec.ErrorResults = m.EmptyResults, m.ErrorResults
	rec.ToolResultBytes = m.ToolResultBytes
	rec.DurationMS, rec.NumTurns, rec.CostUSD = m.DurationMS, m.NumTurns, m.CostUSD
	rec.Problems = append(rec.Problems, m.Problems...)
	if runCtx.Err() != nil {
		rec.Verdict = "timeout"
		rec.Problems = append(rec.Problems, "run timed out after "+opts.timeout.String())
	} else if !m.OK {
		rec.Verdict = "error"
		if runErr != nil {
			rec.Problems = append(rec.Problems, "claude exited with error: "+runErr.Error())
		}
	} else {
		rec.Verdict = gradeRun(context.Background(), res, q, arm, m)
	}
	writeJSON(filepath.Join(dir, "meta.json"), rec)
	return rec
}

func claudeRunEnv(home, config, prependPath string, extra []string) []string {
	pathVal := os.Getenv("PATH")
	if prependPath != "" {
		if pathVal != "" {
			pathVal = prependPath + string(os.PathListSeparator) + pathVal
		} else {
			pathVal = prependPath
		}
	}
	env := []string{
		"PATH=" + pathVal,
		"HOME=" + home,
		"TERM=dumb",
		"LANG=C.UTF-8",
		"CLAUDE_CONFIG_DIR=" + config,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
	env = append(env, extra...)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ANTHROPIC_") {
			env = append(env, kv)
		}
	}
	return env
}

type preflightRow struct {
	key                   string
	total, settled, files int
	wantSessions          int
	wantSettled           int
	wantFiles             int
}

func (r preflightRow) waitable() bool {
	return !r.ok() && r.total <= r.wantSessions && r.settled <= r.wantSettled && r.files == r.wantFiles
}

func (r preflightRow) ok() bool {
	return r.total == r.wantSessions && r.settled == r.wantSettled && r.files == r.wantFiles
}

func wantSettledOf(q Question) int {
	if q.ExpectedSettled == 0 {
		return q.ExpectedSessions
	}
	return q.ExpectedSettled
}

func (r preflightRow) describe() string {
	return fmt.Sprintf("%s: hub=%d settled=%d files=%d (want %d/%d/%d)",
		r.key, r.total, r.settled, r.files, r.wantSessions, r.wantSettled, r.wantFiles)
}

func checkPreflight(ctx context.Context, res *resolver, questions []Question, roots []string) ([]preflightRow, error) {
	var rows []preflightRow
	for _, q := range questions {
		if q.EvidenceMarker == "" {
			continue
		}
		total, err := res.countSessionsWithText(ctx, q.EvidenceMarker, false)
		if err != nil {
			return nil, fmt.Errorf("preflight %s: %w", q.Key, err)
		}
		settled, err := res.countSessionsWithText(ctx, q.EvidenceMarker, true)
		if err != nil {
			return nil, fmt.Errorf("preflight %s: %w", q.Key, err)
		}
		files, err := countFilesWithText(q.EvidenceMarker, roots)
		if err != nil {
			return nil, fmt.Errorf("preflight %s: %w", q.Key, err)
		}
		rows = append(rows, preflightRow{
			key: q.Key, total: total, settled: settled, files: files,
			wantSessions: q.ExpectedSessions, wantSettled: wantSettledOf(q), wantFiles: q.ExpectedFiles,
		})
	}
	return rows, nil
}

func preflightWithSettle(ctx context.Context, res *resolver, questions []Question, opts benchOptions) error {
	deadline := time.Now().Add(opts.settleWait)
	for {
		rows, err := checkPreflight(ctx, res, questions, opts.roots)
		if err != nil {
			return err
		}
		var hard, waiting []string
		for _, r := range rows {
			if r.ok() {
				fmt.Printf("preflight %-22s hub=%d settled=%d files=%d\n", r.key, r.total, r.settled, r.files)
				continue
			}
			if r.waitable() {
				waiting = append(waiting, r.describe())
			} else {
				hard = append(hard, r.describe())
			}
		}
		if len(hard) > 0 {
			return fmt.Errorf("preflight failed:\n  %s", strings.Join(hard, "\n  "))
		}
		if len(waiting) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("preflight still short after %s of settle wait:\n  %s",
				opts.settleWait, strings.Join(waiting, "\n  "))
		}
		fmt.Printf("waiting for settle/ingest (%d questions short, %s left): %s\n",
			len(waiting), time.Until(deadline).Round(time.Second), strings.Join(waiting, "; "))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

func countFilesWithText(marker string, roots []string) (int, error) {
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			return 0, fmt.Errorf("transcript root %s: %w; pass -roots with three directories that exist", root, err)
		}
	}
	cmd := exec.Command("grep", append([]string{"-rlF", "--", marker}, roots...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return 0, nil
		}
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return 0, fmt.Errorf("%w: %s", err, detail)
		}
		return 0, err
	}
	return len(strings.Split(strings.TrimSpace(string(out)), "\n")), nil
}

func resolveExecutable(name string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		if _, err := exec.LookPath(abs); err != nil {
			return "", err
		}
		return abs, nil
	}
	return exec.LookPath(name)
}

func resolveLocalDeviceID(explicit, outDir, hubDB string) string {
	if explicit != "" {
		return explicit
	}
	if m, ok := readManifest(outDir); ok && m.LocalDeviceID != "" {
		return m.LocalDeviceID
	}
	if hubDB != "" {
		if id, err := device.Load(filepath.Dir(hubDB)); err == nil {
			return id
		}
	}
	return ""
}

func fileContains(path, marker string) (bool, error) {
	cmd := exec.Command("grep", "-qF", "--", marker, path)
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
