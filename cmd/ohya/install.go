package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nibzard/ohya/internal/buildinfo"
	"github.com/nibzard/ohya/internal/install"
)

func runInstallCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintln(stdout, "Usage: ohya install [--version VERSION] [--bin-dir DIRECTORY] [setup flags]")
		return nil
	}
	home, source, err := setupPaths()
	if err != nil {
		return err
	}
	dir, version, dry, setupArgs, err := parseInstallArgs(args, filepath.Join(home, ".local", "bin"))
	if err != nil {
		return err
	}
	if version != "" {
		current, _, _, _ := buildinfo.Identity()
		if current != version {
			return fmt.Errorf("installer release identity %s differs from requested %s", current, version)
		}
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	target := filepath.Join(dir, "ohya")
	if !dry {
		result, err := install.Binary(context.Background(), source, dir)
		if err != nil {
			return err
		}
		fmt.Fprintf(stderr, "ohya: executable installed at %s\n", result.Path)
		if result.Recovery != "" {
			fmt.Fprintf(stderr, "ohya: previous executable saved at %s\n", result.Recovery)
		}
	}
	setupArgs = append([]string{"setup", "--binary", target}, setupArgs...)
	executable := target
	if dry {
		executable = source
	}
	cmd := exec.Command(executable, setupArgs...)
	cmd.Stdin = nil
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("integrated setup did not complete: %w; the setup output above names the next step", err)
	}
	return nil
}

func parseInstallArgs(args []string, defaultDir string) (dir, version string, dry bool, setupArgs []string, err error) {
	dir = defaultDir
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			setupArgs = append(setupArgs, args[i:]...)
			break
		}
		name, value, hasValue, ok := parseFlagToken(arg)
		if !ok {
			setupArgs = append(setupArgs, arg)
			continue
		}
		switch name {
		case "bin-dir", "version":
			if !hasValue {
				if i+1 >= len(args) {
					return "", "", false, nil, usageError{cmd: "ohya install", msg: arg + " needs a value"}
				}
				i++
				value = args[i]
			}
			if name == "bin-dir" {
				dir = value
			} else {
				version = value
			}
		case "dry-run":
			if !hasValue {
				dry = true
			} else {
				b, parseErr := strconv.ParseBool(value)
				if parseErr != nil {
					return "", "", false, nil, usageError{cmd: "ohya install", msg: fmt.Sprintf("invalid boolean value %q for %s", value, arg)}
				}
				dry = b
			}
			setupArgs = append(setupArgs, arg)
		default:
			setupArgs = append(setupArgs, arg)
		}
	}
	return dir, version, dry, setupArgs, nil
}

func parseFlagToken(arg string) (name, value string, hasValue, ok bool) {
	if len(arg) < 2 || arg[0] != '-' || arg == "--" {
		return "", "", false, false
	}
	trimmed := arg[1:]
	if strings.HasPrefix(trimmed, "-") {
		trimmed = trimmed[1:]
	}
	if trimmed == "" || strings.HasPrefix(trimmed, "-") {
		return "", "", false, false
	}
	if k, v, found := strings.Cut(trimmed, "="); found {
		return k, v, true, true
	}
	return trimmed, "", false, true
}
