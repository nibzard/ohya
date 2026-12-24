package setup

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Service struct {
	Path       string
	Content    []byte
	Start      [][]string
	Stop       [][]string
	Loaded     []string
	Check      []string
	StderrPath string
}

const StderrLogMaxBytes int64 = 8 << 20
const StderrLogEnv = "OHYA_STDERR_LOG"

func systemdQuote(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	value = strings.ReplaceAll(value, "$", "$$")
	return strconv.Quote(value)
}

type ServiceKind struct {
	Component string
	name      string
	receipt   string
	running   string
	setupHint string

	unit        string
	label       string
	description string
}

var (
	MemoryService = ServiceKind{
		Component:   "service",
		name:        "memory service",
		receipt:     "service.json",
		running:     "History imports in the background; run ohya doctor to check sources.",
		setupHint:   "run ohya setup",
		unit:        "ohya.service",
		label:       "com.nibzard.ohya",
		description: "ohya agent memory",
	}
	HubService = ServiceKind{
		Component:   "hub-service",
		name:        "hub service",
		receipt:     "hub-service.json",
		running:     "The hub serves devices; run ohya devices invite for another code.",
		setupHint:   "run ohya setup --hub",
		unit:        "ohya-serve.service",
		label:       "com.nibzard.ohya.serve",
		description: "ohya memory hub for devices",
	}
	ReplicaService = ServiceKind{
		Component:   "replica-service",
		name:        "replica service",
		receipt:     "replica-service.json",
		running:     "The replica syncs in the background; run ohya replica status to check it.",
		setupHint:   "run ohya setup",
		unit:        "ohya-replica.service",
		label:       "com.nibzard.ohya.replica",
		description: "ohya replica sync for offline recall",
	}
	serviceKinds = []ServiceKind{MemoryService, HubService, ReplicaService}
)

func (k ServiceKind) receiptPath(state string) string {
	return filepath.Join(state, "setup", k.receipt)
}

func (k ServiceKind) HasReceipt(state string) bool {
	_, err := os.Stat(k.receiptPath(state))
	return err == nil
}

func (k ServiceKind) installed(state string, r fileReceipt) (Service, error) {
	platform := "linux"
	if filepath.Ext(r.Path) == ".plist" {
		platform = "darwin"
	}
	service, err := k.Plan(platform, "/", state, "/ohya", nil)
	if err != nil {
		return Service{}, err
	}
	service.Path = r.Path
	if platform == "darwin" {
		service.Start[0][3] = r.Path
	}
	return service, nil
}

func (k ServiceKind) Plan(platform, home, state, binary string, args []string) (Service, error) {
	if !filepath.IsAbs(home) || !filepath.IsAbs(state) || !filepath.IsAbs(binary) {
		return Service{}, fmt.Errorf("service paths must be absolute")
	}
	for _, s := range append([]string{home, state, binary}, args...) {
		if strings.ContainsAny(s, "\n\r\x00") {
			return Service{}, fmt.Errorf("service arguments contain control characters")
		}
	}
	switch platform {
	case "linux":
		words := []string{systemdQuote(binary)}
		for _, arg := range args {
			words = append(words, systemdQuote(arg))
		}
		content := "[Unit]\nDescription=" + k.description + "\nStartLimitIntervalSec=0\n\n[Service]\nType=simple\nExecStart=" + strings.Join(words, " ") + "\nWorkingDirectory=" + strings.ReplaceAll(home, "%", "%%") + "\nRestart=on-failure\nRestartSec=5\nRestartSteps=6\nRestartMaxDelaySec=5min\nUMask=0077\nStandardOutput=journal\nStandardError=journal\nLogRateLimitIntervalSec=60\nLogRateLimitBurst=20\n\n[Install]\nWantedBy=default.target\n"
		return Service{Path: filepath.Join(home, ".config", "systemd", "user", k.unit), Content: []byte(content), Start: [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", k.unit}, {"systemctl", "--user", "restart", k.unit}}, Stop: [][]string{{"systemctl", "--user", "disable", "--now", k.unit}}, Loaded: []string{"systemctl", "--user", "show", "--property=ActiveState", "--value", k.unit}, Check: []string{"systemctl", "--user", "show", "--property=ActiveState,SubState,MainPID", k.unit}}, nil
	case "darwin":
		stderrPath := filepath.Join(state, "logs", k.label+".stderr.log")
		var b strings.Builder
		b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict><key>Label</key><string>" + k.label + "</string><key>ProgramArguments</key><array>")
		for _, arg := range append([]string{binary}, args...) {
			b.WriteString("<string>")
			if err := xml.EscapeText(&b, []byte(arg)); err != nil {
				return Service{}, err
			}
			b.WriteString("</string>")
		}
		b.WriteString("</array><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>ThrottleInterval</key><integer>5</integer><key>Umask</key><integer>63</integer><key>StandardErrorPath</key><string>")
		if err := xml.EscapeText(&b, []byte(stderrPath)); err != nil {
			return Service{}, err
		}
		b.WriteString("</string><key>EnvironmentVariables</key><dict><key>" + StderrLogEnv + "</key><string>")
		if err := xml.EscapeText(&b, []byte(stderrPath)); err != nil {
			return Service{}, err
		}
		b.WriteString("</string></dict></dict></plist>\n")
		path := filepath.Join(home, "Library", "LaunchAgents", k.label+".plist")
		domain := "gui/" + strconv.Itoa(os.Getuid())
		return Service{Path: path, Content: []byte(b.String()), StderrPath: stderrPath, Start: [][]string{{"launchctl", "bootstrap", domain, path}, {"launchctl", "kickstart", "-k", domain + "/" + k.label}}, Stop: [][]string{{"launchctl", "bootout", domain + "/" + k.label}}, Loaded: []string{"launchctl", "print", domain + "/" + k.label}, Check: []string{"launchctl", "print", domain + "/" + k.label}}, nil
	default:
		return Service{}, fmt.Errorf("user services are not supported on %s", platform)
	}
}

func PrepareStderrLog(path string) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create service log directory: %w", err)
	}
	oversize, err := oversizeStderrLog(path)
	if err != nil || oversize == nil {
		return err
	}
	return rotateStderrFile(path)
}

func oversizeStderrLog(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("service log %s is not a regular file", path)
	}
	if info.Size() <= StderrLogMaxBytes {
		return nil, nil
	}
	return info, nil
}

func rotateStderrFile(path string) error {
	rotated := path + ".1"
	if old, err := os.Lstat(rotated); err == nil && old.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("service log rotation target %s is a symlink", rotated)
	}
	if err := os.Remove(rotated); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("drop rotated service log: %w", err)
	}
	if err := os.Rename(path, rotated); err != nil {
		return fmt.Errorf("rotate service log: %w", err)
	}
	return nil
}

func RotateStderrLog(target *os.File, path string) (bool, error) {
	oversize, err := oversizeStderrLog(path)
	if err != nil || oversize == nil {
		return false, err
	}
	opened, err := target.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(opened, oversize) {
		return false, nil
	}
	if err := rotateStderrFile(path); err != nil {
		return false, err
	}
	next, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return false, fmt.Errorf("create service log: %w", err)
	}
	defer next.Close()
	if err := syscall.Dup2(int(next.Fd()), int(target.Fd())); err != nil {
		return false, fmt.Errorf("redirect service log: %w", err)
	}
	return true, nil
}

func serviceOutput(ctx context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("empty service command")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = os.TempDir()
	var output boundedOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w; check your user service manager", strings.Join(args, " "), err)
	}
	return output.String(), nil
}

func launchctlFields(output string) map[string]string {
	values := map[string]string{}
	depth := 0
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasSuffix(trimmed, "{"):
			depth++
		case trimmed == "}":
			depth--
		case depth == 1:
			if key, value, found := strings.Cut(trimmed, "="); found {
				values[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	}
	return values
}

func systemdFields(output string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		if key, value, found := strings.Cut(strings.TrimSpace(line), "="); found {
			values[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return values
}

func serviceRunning(platform, output, name string) error {
	values := systemdFields(output)
	if platform == "darwin" {
		values = launchctlFields(output)
	}
	state, pid := values["ActiveState"], values["MainPID"]
	if platform == "darwin" {
		state, pid = values["state"], values["pid"]
	}
	process, err := strconv.Atoi(pid)
	if err != nil || process <= 0 {
		return errors.New(name + " has no running process")
	}
	if platform == "darwin" {
		if state != "running" {
			return errors.New(name + " LaunchAgent is loaded but not running")
		}
	} else if state != "active" || values["SubState"] != "running" {
		return errors.New(name + " is not running")
	}
	return nil
}

func serviceName(args []string) string {
	for _, k := range serviceKinds {
		for _, arg := range args {
			if arg == k.unit || strings.HasSuffix(arg, "/"+k.label) {
				return k.name
			}
		}
	}
	return "service"
}

func ServiceMainPID(ctx context.Context, unit string) (int, error) {
	output, err := serviceOutput(ctx, []string{"systemctl", "--user", "show", "--property=MainPID", "--value", unit})
	if err != nil {
		return 0, err
	}
	return parseMainPID(output)
}

func parseMainPID(output string) (int, error) {
	line := strings.Split(strings.TrimSpace(output), "\n")[0]
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, fmt.Errorf("parse MainPID output %q: %w", line, err)
	}
	return pid, nil
}

func systemdUnitHeld(activeState string) bool {
	return activeState != "inactive" && activeState != "failed"
}

func RunServiceLoaded(ctx context.Context, args []string) error {
	output, err := serviceOutput(ctx, args)
	if err != nil {
		return err
	}
	if args[0] == "systemctl" && !systemdUnitHeld(strings.TrimSpace(output)) {
		return errors.New(serviceName(args) + " is stopped")
	}
	return nil
}

func RunServiceCommand(ctx context.Context, args []string) error {
	output, err := serviceOutput(ctx, args)
	if err != nil {
		return err
	}
	if args[0] == "launchctl" && len(args) == 3 && args[1] == "bootout" {
		return waitLaunchdRelease(ctx, args[2])
	}
	if args[0] == "launchctl" && len(args) > 1 && args[1] == "print" {
		return serviceRunning("darwin", output, serviceName(args))
	}
	if args[0] == "systemctl" && strings.Contains(strings.Join(args, " "), "--property=ActiveState,SubState,MainPID") {
		return serviceRunning("linux", output, serviceName(args))
	}
	return nil
}

func waitService(ctx context.Context, s Service, run func(context.Context, []string) error) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	successes := 0
	var last error
	for {
		last = run(ctx, s.Check)
		if last == nil {
			successes++
		} else {
			successes = 0
		}
		if successes == 2 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("service did not stay ready: %w", errors.Join(ctx.Err(), last))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

const launchdReleaseTimeout = 30 * time.Second

func waitLaunchdRelease(ctx context.Context, target string) error {
	ctx, cancel := context.WithTimeout(ctx, launchdReleaseTimeout)
	defer cancel()
	for {
		_, err := serviceOutput(ctx, []string{"launchctl", "print", target})
		if err != nil && ctx.Err() == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("launchd still holds %s after bootout: %w", target, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}
