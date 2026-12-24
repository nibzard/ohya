package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/install"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/setup"
)

var setupSpec = commandSpec{
	name: "ohya setup", synopsis: "configure local memory and installed agents", usageLine: "ohya setup [flags]",
	description: "Configures a user service for local ingestion and registers ohya with installed agents. Preserves unrelated settings and reports each result. Rerun to repair owned configuration. Use --dry-run to inspect changes without writing files. Pi 0.84.2 uses an owned compatibility extension when native MCP is unavailable. Remote setup accepts --join-code-env and saves the hub settings for reruns.\nUse --hub to also run this machine as the hub for other devices: it adds an owned ohya serve user service, creates the Tailcat identity, checks that a relay answers, and prints a one-time join code with the device command. Without --hub, setup still restarts an owned hub service, so the hub runs the installed executable.",
	examples:    []string{"ohya setup", "ohya setup --hub", "ohya setup --dry-run --json"},
}

var uninstallSpec = commandSpec{
	name: "ohya uninstall", synopsis: "remove owned services and agent integrations", usageLine: "ohya uninstall [flags]",
	description: "Stops owned services and removes owned agent entries. Preserves databases, credentials, sessions, and entries edited after setup. An unchanged executable owned by the standalone installer is removed unless --keep-binary is set. Package manager and manual executables are preserved.",
	examples:    []string{"ohya uninstall --json"},
}

var errSetupIncomplete = errors.New("setup is incomplete; review the component results and rerun ohya setup")

func setupPaths() (string, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	binary, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	binary = stableBinaryPath(binary, os.Args[0])
	return home, binary, nil
}

func stableBinaryPath(actual, invoked string) string {
	candidate, err := exec.LookPath(invoked)
	if err != nil {
		return actual
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return actual
	}
	current, err := os.Stat(actual)
	if err != nil {
		return actual
	}
	target, err := os.Stat(candidate)
	if err == nil && os.SameFile(current, target) {
		return candidate
	}
	return actual
}

type setupRuntime struct {
	home          string
	getenv        func(string) string
	unsetenv      func(string) error
	runners       func() (func(context.Context, []string) error, func(context.Context, []string) error)
	buildRevision string
	buildDirty    bool
	installBinary func(context.Context) error
}

type setupFlags struct {
	binaryPath   *string
	state        *string
	agents       *string
	remote       *bool
	local        *bool
	codeEnv      *string
	hubMode      *bool
	ttl          *time.Duration
	noAgents     *bool
	noModifyPath *bool
	noService    *bool
	noMigrate    *bool
	dry          *bool
	asJSON       *bool
	roots        agentRootFlags
	excludes     *excludeGlobs
}

func newSetupFlags(home, binary string) (*commandFlagSet, setupFlags) {
	c := newCommandFlags(setupSpec)
	return c, setupFlags{
		binaryPath:   c.fs.String("binary", binary, "absolute executable `path` registered with services and agents"),
		state:        c.fs.String("state", filepath.Join(home, ".ohya"), "memory state `directory`"),
		agents:       c.fs.String("agents", "auto", "agents to configure: auto or comma-separated claude,codex,pi,agy"),
		remote:       c.fs.Bool("remote", false, "configure this device to use an existing hub"),
		local:        c.fs.Bool("local", false, "configure local memory instead of a saved remote connection"),
		codeEnv:      c.fs.String("join-code-env", "", "environment variable holding the one-time join code"),
		hubMode:      c.fs.Bool("hub", false, "also run this machine as the hub: an owned ohya serve service, a relay check, and a one-time join code with the device command"),
		ttl:          c.fs.Duration("ttl", registry.DefaultInvitationTTL, "how long the join code printed by --hub stays consumable"),
		noAgents:     c.fs.Bool("no-agents", false, "skip agent configuration"),
		noModifyPath: c.fs.Bool("no-modify-path", false, "leave shell profiles unchanged"),
		noService:    c.fs.Bool("no-service", false, "skip the background service"),
		noMigrate:    c.fs.Bool("no-migrate", false, "refuse to change an existing local database schema"),
		dry:          c.fs.Bool("dry-run", false, "report planned changes without writing files"),
		asJSON:       c.fs.Bool("json", false, "print one versioned JSON result"),
		roots:        newAgentRootFlags(c.fs, home),
		excludes:     newExcludeFlag(c.fs),
	}
}

func runSetupCommand(args []string, stdout, stderr io.Writer) error {
	return runSetupCommandWith(args, stdout, stderr, setupRuntime{})
}

func runSetupCommandWith(args []string, stdout, stderr io.Writer, rt setupRuntime) error {
	home, binary, err := setupPaths()
	if err != nil {
		return err
	}
	if rt.home != "" {
		home = rt.home
	}
	getenv := rt.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	unsetenv := rt.unsetenv
	if unsetenv == nil {
		unsetenv = os.Unsetenv
	}
	runners := rt.runners
	if runners == nil {
		runners = serviceRunners
	}
	c, flags := newSetupFlags(home, binary)
	if config := getenv("CLAUDE_CONFIG_DIR"); config != "" {
		*flags.roots.claude = filepath.Join(config, "projects")
	}
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *flags.ttl < time.Millisecond {
		return c.usageErrorf("--ttl must be at least 1ms")
	}
	if *flags.hubMode && (*flags.remote || *flags.codeEnv != "") {
		return c.usageErrorf("--hub cannot be combined with remote setup; the hub machine runs local memory")
	}
	if *flags.hubMode && *flags.noService {
		return c.usageErrorf("--hub installs the ohya serve service; omit --no-service")
	}
	absState, err := filepath.Abs(*flags.state)
	if err != nil {
		return err
	}
	preferences, err := setupPreferences(c.fs, absState)
	if err != nil {
		return err
	}
	connection, err := setup.LoadConnection(absState)
	if err != nil {
		return err
	}
	if *flags.hubMode && connection.Mode == "remote" {
		return c.usageErrorf("this setup state is bound to a remote hub; a hub machine needs its own state directory with local memory")
	}
	if *flags.local && (*flags.remote || *flags.codeEnv != "") {
		return c.usageErrorf("--local cannot be combined with remote setup")
	}
	if *flags.local {
		connection = setup.Connection{Mode: "local"}
	}
	if (*flags.remote || *flags.codeEnv != "") && connection.Mode != "remote" {
		connection = setup.Connection{Mode: "remote"}
	}
	if err := connection.Validate(); err != nil {
		return c.usageErrorf("%s", err)
	}
	code := ""
	if *flags.codeEnv != "" {
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(*flags.codeEnv) {
			return c.usageErrorf("invalid join code environment variable name")
		}
		if !*flags.dry {
			code = getenv(*flags.codeEnv)
			if code == "" {
				return c.usageErrorf("join code environment variable is empty")
			}
			if _, _, err := parseJoinCode(code); err != nil {
				return c.usageErrorf("join code environment variable does not hold one: %v", err)
			}
			if err := unsetenv(*flags.codeEnv); err != nil {
				return err
			}
		}
	}
	dataState := absState
	db := filepath.Join(absState, "hub.db")
	clientArgs := []string{"mcp", "--db", db, "--state", dataState}
	serviceArgs := []string{"ingest", "--allow-empty", "--db", db, "--state", dataState}
	if connection.Mode == "remote" {
		dataState = filepath.Join(absState, "join")
		db = ""
		clientArgs = []string{"mcp", "--remote", "--state", dataState}
		serviceArgs = []string{"join", "--allow-empty", "--state", dataState}
	}
	for _, root := range []struct {
		name string
		dir  *string
	}{{"claude-root", flags.roots.claude}, {"codex-root", flags.roots.codex}, {"pi-root", flags.roots.pi}, {"antigravity-root", flags.roots.antigravity}, {"opencode-db", flags.roots.opencode}} {
		dir := *root.dir
		if dir != "" {
			dir, err = filepath.Abs(dir)
			if err != nil {
				return err
			}
		}
		preferences.Flags[root.name] = dir
		serviceArgs = append(serviceArgs, "--"+root.name, dir)
	}
	archived := *flags.roots.codexArchived
	if archived != "" {
		if archived, err = filepath.Abs(archived); err != nil {
			return err
		}
	}
	preferences.Flags[codexArchivedFlag] = archived
	serviceDefaultArchived := filepath.Join(home, ".codex", "archived_sessions")
	if archived != serviceDefaultArchived {
		serviceArgs = append(serviceArgs, "--"+codexArchivedFlag, archived)
	}
	for _, glob := range *flags.excludes {
		serviceArgs = append(serviceArgs, "--exclude", glob)
	}
	if err := preferences.Validate(); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	binary, err = filepath.Abs(*flags.binaryPath)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	options := setup.Options{WorkingDirectory: cwd, NoModifyPath: *flags.noModifyPath, Shell: getenv("SHELL"), Database: db, Clients: setup.ClientOptions{Home: home, State: absState, Binary: binary, Args: clientArgs, Agents: *flags.agents, Getenv: func(name string) string { return preferences.Homes[name] }}, ServiceArgs: serviceArgs, NoService: *flags.noService, NoAgents: *flags.noAgents, DryRun: *flags.dry, NoMigrate: *flags.noMigrate}
	if run, loaded := runners(); run != nil {
		options.RunService, options.LoadedService = run, loaded
	}
	if *flags.hubMode || (connection.Mode != "remote" && setup.HasServiceReceipt(absState, true)) {
		options.HubServiceArgs = hubServiceArgs(absState, filepath.Join(absState, "hub.db"))
		options.CheckHub = func(ctx context.Context) error {
			return checkHubSetup(ctx, absState)
		}
	}
	if args, ok := replicaServiceArgs(absState); ok {
		options.ReplicaServiceArgs = args
	}
	options.InstallBinary = rt.installBinary
	options.Prepare = func(ctx context.Context) error {
		if err := setup.SavePreferences(absState, preferences); err != nil {
			return err
		}
		if connection.Mode == "remote" {
			if err := setup.CheckRemoteBinding(dataState, connection); err != nil {
				return err
			}
			pairCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			if err := runJoin(pairCtx, joinOptions{pairOnly: true, stateDir: dataState, code: code, stderr: stderr}); err != nil {
				return err
			}
			if err := pairCtx.Err(); err != nil {
				return fmt.Errorf("pair with the hub: %w", err)
			}
			if err := setup.BindRemote(dataState, connection); err != nil {
				return err
			}
		}
		return setup.SaveConnection(absState, connection)
	}
	options.Progress = func(line string) { fmt.Fprintf(stderr, "ohya: %s\n", line) }
	printed := 0
	if !*flags.asJSON {
		options.Notify = func(r setup.Result) {
			printSetupResult(stdout, r)
			printed++
		}
	}
	revision, dirty := buildIdentity(rt.buildRevision, rt.buildDirty)
	mcpBuilds := setupMCPBuilds(filepath.Join(dataState, "observe"), revision, dirty)
	report, err := setup.Run(ctx, options)
	if conflict := setupPathConflict(binary); conflict != nil {
		report.Results = append(report.Results, *conflict)
	}
	if mcpBuilds != nil {
		report.Results = append(report.Results, *mcpBuilds)
	}
	if err == nil && report.Complete() && *flags.hubMode && !*flags.dry {
		invite, hubErr := finishHubSetup(absState, *flags.ttl)
		if hubErr != nil {
			return printSetupReport(stdout, setupSpec.name, *flags.asJSON, report, printed, hubErr)
		}
		report.Hub = invite
	}
	return printSetupReport(stdout, setupSpec.name, *flags.asJSON, report, printed, err)
}

var serviceRunnersHook func() (run func(context.Context, []string) error, loaded func(context.Context, []string) error)

func serviceRunners() (func(context.Context, []string) error, func(context.Context, []string) error) {
	if serviceRunnersHook != nil {
		return serviceRunnersHook()
	}
	return nil, nil
}

func runUninstallCommand(args []string, stdout, stderr io.Writer) error {
	home, binary, err := setupPaths()
	if err != nil {
		return err
	}
	c := newCommandFlags(uninstallSpec)
	state := c.fs.String("state", filepath.Join(home, ".ohya"), "memory state `directory`")
	keepBinary := c.fs.Bool("keep-binary", false, "preserve an executable owned by the standalone installer")
	asJSON := c.fs.Bool("json", false, "print one versioned JSON result")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	absState, err := filepath.Abs(*state)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	report, err := setup.Remove(ctx, absState, nil)
	if err == nil && report.Complete() && !*keepBinary {
		changed, removeErr := install.Remove(ctx, filepath.Dir(binary))
		result := setup.Result{Component: "binary", Status: "unmanaged", Changed: changed}
		if changed {
			result.Status = "removed"
		}
		if removeErr != nil {
			result.Status = "failed"
			result.Detail = removeErr.Error()
		}
		report.Results = append(report.Results, result)
	}
	return printSetupReport(stdout, uninstallSpec.name, *asJSON, report, 0, err)
}

const (
	setupComponentWidth = 14
	setupStatusWidth    = 11
)

func printSetupResult(stdout io.Writer, r setup.Result) {
	s := styleFor(stdout)
	mark := s.dim("·")
	var status string
	switch r.Status {
	case "configured", "created", "started", "restarted", "removed", "updated", "running", "ready", "saved":
		mark, status = s.boldGreen("✓"), s.green(r.Status)
	case "unchanged", "skipped", "unmanaged", "not needed", "absent":
		status = s.dim(r.Status)
	case "failed":
		mark, status = s.boldRed("✗"), s.boldRed(r.Status)
	case "planned":
		mark, status = s.cyan("○"), s.cyan(r.Status)
	default:
		mark, status = s.boldYellow("▲"), s.yellow(r.Status)
	}
	prefix := fmt.Sprintf("  %s %s %s", mark, padRight(s.bold(r.Component), setupComponentWidth), padRight(status, setupStatusWidth))
	if r.Detail == "" {
		fmt.Fprintln(stdout, strings.TrimRight(prefix, " "))
		return
	}
	fmt.Fprintln(stdout, s.besideOrBelow(prefix, strings.ReplaceAll(r.Detail, "\n", " "), 6))
}

func printSetupReport(stdout io.Writer, command string, asJSON bool, report setup.Report, printed int, err error) error {
	if err != nil {
		return jsonFailurePrint(asJSON, stdout, command, err)
	}
	if asJSON {
		if err := printJSON(stdout, command, report); err != nil {
			return err
		}
	} else {
		for _, r := range report.Results[printed:] {
			printSetupResult(stdout, r)
		}
		if report.Hub != nil {
			printHubJoin(stdout, *report.Hub)
		}
	}
	if !report.Complete() {
		return errSetupIncomplete
	}
	return nil
}
