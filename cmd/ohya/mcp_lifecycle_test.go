package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

const mcpInitializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"lifecycle-test","version":"0"}}}`

func startMcpChild(t *testing.T, args ...string) (*exec.Cmd, *bytes.Buffer, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"child-run", "mcp", "--observe", "off"}, args...)...)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if _, err := fmt.Fprintln(stdin, mcpInitializeRequest); err != nil {
		t.Fatal(err)
	}
	return cmd, stderr, bufio.NewReader(stdout)
}

func TestMCPSignalIsACleanStop(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	replicaDir := t.TempDir()
	seed, err := store.Open(t.Context(), filepath.Join(replicaDir, "replica.db"))
	if err != nil {
		t.Fatal(err)
	}
	seed.Close()
	joined := pairedState(t, "0123456789abcdef0123456789abcdef", "device-secret", unpairedHubAddress(t))
	cases := []struct {
		name   string
		args   []string
		signal syscall.Signal
	}{
		{"SIGINT on a local database", []string{"--db", dbPath, "--state", stateDir}, syscall.SIGINT},
		{"SIGTERM on a local database", []string{"--db", dbPath, "--state", stateDir}, syscall.SIGTERM},
		{"SIGTERM on a joined hub", []string{"--remote", "--state", joined}, syscall.SIGTERM},
		{"SIGINT on a replica", []string{"--replica", "--state", replicaDir}, syscall.SIGINT},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd, stderr, replies := startMcpChild(t, c.args...)
			firstReply := make(chan string, 1)
			go func() {
				line, _ := replies.ReadString('\n')
				firstReply <- line
			}()
			select {
			case line := <-firstReply:
				var reply struct {
					Result struct {
						ServerInfo struct {
							Name string `json:"name"`
						} `json:"serverInfo"`
					} `json:"result"`
				}
				if err := json.Unmarshal([]byte(line), &reply); err != nil || reply.Result.ServerInfo.Name != "ohya" {
					t.Fatalf("reply to initialize = %s (%v), want the ohya server; stderr:\n%s", line, err, stderr.String())
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("ohya mcp did not answer initialize; stderr:\n%s", stderr.String())
			}

			if err := cmd.Process.Signal(c.signal); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case err := <-exited:
				if err != nil {
					t.Fatalf("ohya mcp stopped by %s exited with %v; stderr:\n%s", c.signal, err, stderr.String())
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("ohya mcp did not stop within 60 s of %s; stderr:\n%s", c.signal, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("ohya mcp stopped by %s printed %q on stderr, want nothing", c.signal, stderr.String())
			}
		})
	}
}

func runMcpChild(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"child-run", "mcp", "--observe", "off"}, args...)...)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Fatal(err)
		}
		return exited.ExitCode(), stderr.String()
	}
	return 0, stderr.String()
}

func TestMCPRefusesAMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing", "dir", "hub.db")
	cases := []struct {
		name string
		args []string
	}{
		{"with the default state directory", []string{"--db", missing}},
		{"with an explicit state directory", []string{"--db", missing, "--state", filepath.Join(dir, "state")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			exit, stderr := runMcpChild(t, c.args...)
			if exit != 1 || !strings.Contains(stderr, "hub database "+missing+" does not exist; run ohya setup") {
				t.Fatalf("ohya mcp exited %d with stderr %q; want exit 1 and the hint for a missing database", exit, stderr)
			}
			for _, path := range []string{filepath.Join(dir, "missing"), filepath.Join(dir, "state")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("ohya mcp created %s for a missing database (stat err = %v)", path, err)
				}
			}
		})
	}
}
