package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nibzard/ohya/internal/buildinfo"
	"github.com/nibzard/ohya/internal/durablefile"
	"github.com/nibzard/ohya/internal/install"
	"github.com/nibzard/ohya/internal/setup"
)

const installUsage = "Usage: ohya install [--version VERSION] [--bin-dir DIRECTORY] [setup flags]"

func runInstallCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintln(stdout, installUsage)
		return nil
	}
	home, source, err := setupPaths()
	if err != nil {
		return err
	}
	return runInstallCommandWith(args, stdout, stderr, home, source, setupRuntime{})
}

func runInstallCommandWith(args []string, stdout, stderr io.Writer, home, source string, rt setupRuntime) error {
	if rt.home != "" {
		home = rt.home
	}
	dir, version, dry, setupArgs, err := parseInstallArgs(args, filepath.Join(home, ".local", "bin"))
	if errors.Is(err, errHelp) {
		fmt.Fprintln(stdout, installUsage)
		return nil
	}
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
		rt.installBinary = func(ctx context.Context) error {
			receiptPath := filepath.Join(dir, ".ohya-install.json")
			previousReceipt, receiptErr := os.ReadFile(receiptPath)
			if receiptErr != nil && !os.IsNotExist(receiptErr) {
				return receiptErr
			}
			result, err := install.Binary(ctx, source, dir)
			if err != nil {
				return err
			}
			fmt.Fprintf(stderr, "ohya: executable installed at %s\n", result.Path)
			if result.Recovery != "" {
				fmt.Fprintf(stderr, "ohya: previous executable saved at %s\n", result.Recovery)
				setup.RegisterBinaryRollback(ctx, func(context.Context) error {
					if err := restoreInstalledBinary(result.Path, result.Recovery, receiptPath, previousReceipt, receiptErr == nil); err != nil {
						return err
					}
					fmt.Fprintf(stderr, "ohya: previous executable restored at %s\n", result.Path)
					return nil
				})
			}
			return nil
		}
	}
	setupArgs = append([]string{"--binary", target}, setupArgs...)
	return runSetupCommandWith(setupArgs, stdout, stderr, rt)
}

func restoreInstalledBinary(targetPath, recoveryPath, receiptPath string, previousReceipt []byte, hadReceipt bool) error {
	dir := filepath.Dir(targetPath)
	info, err := os.Lstat(recoveryPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("recovery executable %s is not a regular file", recoveryPath)
	}
	staging, err := os.MkdirTemp(dir, ".ohya-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	staged := filepath.Join(staging, filepath.Base(targetPath))
	if err := copyExecutableFile(recoveryPath, staged, 0755); err != nil {
		return err
	}
	if err := os.Rename(staged, targetPath); err != nil {
		return err
	}
	if hadReceipt {
		if err := durablefile.Write(receiptPath, previousReceipt); err != nil {
			return err
		}
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func copyExecutableFile(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	syncErr := output.Sync()
	closeErr := output.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}

func parseInstallArgs(args []string, defaultDir string) (dir, version string, dry bool, setupArgs []string, err error) {
	c, flags := newSetupFlags("", "")
	c.spec.name = "ohya install"
	binDir := c.fs.String("bin-dir", defaultDir, "executable installation directory")
	release := c.fs.String("version", "", "required release version")
	if err := c.parse(args, io.Discard); err != nil {
		return "", "", false, nil, err
	}
	if c.fs.NArg() != 0 {
		return "", "", false, nil, c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	for i := 0; i < len(args); {
		arg := args[i]
		if arg == "--" {
			setupArgs = append(setupArgs, arg)
			break
		}
		name, takesNext := commandFlag(c.fs, arg)
		next := i + 1
		if takesNext {
			next++
		}
		if name != "bin-dir" && name != "version" {
			setupArgs = append(setupArgs, args[i:next]...)
		}
		i = next
	}
	return *binDir, *release, *flags.dry, setupArgs, nil
}
