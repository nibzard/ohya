package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nibzard/ohya/internal/migrate"
	"github.com/nibzard/ohya/internal/store"
)

func TestCloudMigrateReportsARepeatedHandoff(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	var deltas atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/migrations") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-9"})
		case strings.Contains(r.URL.Path, "/chunks/") && r.Method == http.MethodPut:
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_index": 0, "status": "ok"})
		case strings.HasSuffix(r.URL.Path, "/deltas") && r.Method == http.MethodPost:
			deltas.Add(1)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{"code": "invalid_state", "message": "migration is completed"},
			})
		case strings.HasSuffix(r.URL.Path, "/handoff") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hub_id": "hub-1", "generation": 7, "join_code": "ohya1.inv.x", "replayed": true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	staging := filepath.Join(dir, "staged")
	flags := []string{"--endpoint", srv.URL, "--hub", "hub-1", "--db", dbPath, "--staging-dir", staging}

	var out, warns bytes.Buffer
	if err := runCloudMigrate(append([]string{"--json"}, flags...), &out, &warns); err != nil {
		t.Fatalf("cloud migrate --json: %v\n%s", err, out.String())
	}
	for _, want := range []string{`"replayed":true`, `"generation":7`, `"join_code":"ohya1.inv.x"`, `"deltas_sent":0`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the JSON output lacks %s: %s", want, out.String())
		}
	}
	if !strings.Contains(warns.String(), "installed this migration before") || strings.Contains(out.String(), "installed this migration before") {
		t.Fatalf("the warning must go to stderr; stdout is %q and stderr is %q", out.String(), warns.String())
	}
	if deltas.Load() != 1 {
		t.Fatalf("the device sent %d deltas; want 1", deltas.Load())
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the migration: %v", err)
	}

	out.Reset()
	warns.Reset()
	if err := runCloudMigrate(append([]string{"--json", "--resume"}, flags...), &out, &warns); !errors.Is(err, migrate.ErrNothingToResume) {
		t.Fatalf("cloud migrate --resume after a completed migration returned %v", err)
	}
	if !strings.Contains(out.String(), `"code":"migration_not_found"`) || !strings.Contains(out.String(), `without --resume to start`) {
		t.Fatalf("unexpected JSON error: %s", out.String())
	}
	out.Reset()
	warns.Reset()
	if err := runCloudMigrate(append([]string{"--resume"}, flags...), &out, &warns); !errors.Is(err, migrate.ErrNothingToResume) {
		t.Fatalf("cloud migrate --resume in text mode returned %v", err)
	}

	out.Reset()
	if err := runCloudMigrate([]string{"--help"}, &out, &warns); !errors.Is(err, errHelp) {
		t.Fatalf("cloud migrate --help returned %v", err)
	}
	for _, want := range []string{"--staging-dir", "--chunk-bytes", "--resume", "--abort"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the usage lacks %s:\n%s", want, out.String())
		}
	}
}

func TestCloudMigrateReportsANewerStoredDelta(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	var handoffs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/migrations") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-9"})
		case strings.Contains(r.URL.Path, "/chunks/") && r.Method == http.MethodPut:
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_index": 0, "status": "ok"})
		case strings.HasSuffix(r.URL.Path, "/deltas") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{
					"code":    "stale_delta",
					"message": "delta 1 of attempt 9 is stored and the request has attempt 1; abort the migration and start it again",
				},
			})
		default:
			handoffs.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	flags := []string{"--endpoint", srv.URL, "--hub", "hub-1", "--db", dbPath, "--staging-dir", filepath.Join(dir, "staged")}

	var out, warns bytes.Buffer
	if err := runCloudMigrate(append([]string{"--json"}, flags...), &out, &warns); !errors.Is(err, migrate.ErrStaleDelta) {
		t.Fatalf("cloud migrate --json returned %v; want ErrStaleDelta", err)
	}
	for _, want := range []string{
		`"code":"migration_stale_delta"`,
		`"hint":"run ohya cloud migrate --abort, then start the migration again without --resume"`,
		"abort the migration and start it again",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the JSON output lacks %s: %s", want, out.String())
		}
	}
	out.Reset()
	if err := runCloudMigrate(flags, &out, &warns); !errors.Is(err, migrate.ErrStaleDelta) ||
		!strings.Contains(err.Error(), "abort the migration and start it again") {
		t.Fatalf("cloud migrate in text mode returned %v", err)
	}
	if handoffs.Load() != 0 {
		t.Fatalf("the device sent %d handoffs after the refused delta; want 0", handoffs.Load())
	}
}

func TestCloudMigrateRefusesASharedStagingDirectory(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(dir, "staged")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "registry.db"), []byte("the device registry"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	flags := []string{"--endpoint", "https://cloud.example.com", "--hub", "hub-1", "--db", dbPath, "--staging-dir", staging}

	var out, warns bytes.Buffer
	err = runCloudMigrate(append([]string{"--json"}, flags...), &out, &warns)
	if !errors.Is(err, migrate.ErrStagingShared) {
		t.Fatalf("cloud migrate --json returned %v; want ErrStagingShared", err)
	}
	for _, want := range []string{
		`"code":"migration_staging_shared"`,
		`"hint":"pass --staging-dir a directory that holds the staged files of the migration only`,
		"registry.db",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the JSON output lacks %s: %s", want, out.String())
		}
	}
	out.Reset()
	if err := runCloudMigrate(flags, &out, &warns); !errors.Is(err, migrate.ErrStagingShared) || !strings.Contains(err.Error(), "registry.db") {
		t.Fatalf("cloud migrate in text mode returned %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(staging, "registry.db")); err != nil || string(raw) != "the device registry" {
		t.Fatalf("the registry of the staging directory changed: %q, %v", raw, err)
	}
}

func TestCloudMigrateRefusesAnEndpointWithoutHTTPS(t *testing.T) {
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	dir := t.TempDir()
	staging := filepath.Join(dir, "staged")
	for _, endpoint := range []string{"http://cloud.example.com", "http://localhost:8080", "ftp://cloud.example.com"} {
		flags := []string{"--endpoint", endpoint, "--hub", "hub-1", "--db", filepath.Join(dir, "hub.db"), "--staging-dir", staging}
		var out, warns bytes.Buffer
		err := runCloudMigrate(append([]string{"--json"}, flags...), &out, &warns)
		if err == nil || !strings.Contains(out.String(), "loopback IP address") {
			t.Fatalf("cloud migrate --json with the endpoint %q returned %v: %s; want the refusal of the scheme", endpoint, err, out.String())
		}
		if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the command created the staging directory before it refused the endpoint %q", endpoint)
		}
		out.Reset()
		err = runCloudMigrate(append([]string{"--json", "--abort"}, flags...), &out, &warns)
		if err == nil || !strings.Contains(out.String(), "loopback IP address") {
			t.Fatalf("cloud migrate --abort --json with the endpoint %q returned %v: %s; want the refusal of the scheme", endpoint, err, out.String())
		}
	}
}

func TestCloudMigrateRemovesTheFilesOfAKilledSnapshot(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/migrations") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"migration_id": "mig-9"})
		case strings.Contains(r.URL.Path, "/chunks/") && r.Method == http.MethodPut:
			_ = json.NewEncoder(w).Encode(map[string]any{"chunk_index": 0, "status": "ok"})
		case strings.HasSuffix(r.URL.Path, "/deltas") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"seq": 1, "status": "ok"})
		case strings.HasSuffix(r.URL.Path, "/handoff") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"hub_id": "hub-1", "generation": 7, "join_code": "ohya1.inv.x"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	staging := filepath.Join(dir, "staged")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seed.db", "seed.db-journal"} {
		if err := os.WriteFile(filepath.Join(staging, name), []byte("left by a killed snapshot"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out, warns bytes.Buffer
	err = runCloudMigrate([]string{"--json", "--endpoint", srv.URL, "--hub", "hub-1", "--db", dbPath, "--staging-dir", staging}, &out, &warns)
	if err != nil || !strings.Contains(out.String(), `"generation":7`) {
		t.Fatalf("cloud migrate --json after a killed snapshot returned %v: %s", err, out.String())
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging directory stays after the migration: %v", err)
	}
}

func TestCloudMigrateReturnsUsageErrors(t *testing.T) {
	t.Setenv("OHYA_CLOUD_TOKEN", "tok-1")
	t.Setenv("OHYA_CLOUD_URL", "")
	dir := t.TempDir()
	staging := filepath.Join(dir, "staged")
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"no endpoint", []string{"--hub", "hub-1", "--db", filepath.Join(dir, "hub.db"), "--staging-dir", staging}, "--endpoint"},
		{"no endpoint in JSON", []string{"--json", "--hub", "hub-1"}, "--endpoint"},
		{"no endpoint with --abort", []string{"--abort", "--hub", "hub-1"}, "--endpoint"},
		{"zero chunk", []string{"--chunk-bytes", "0", "--hub", "hub-1"}, "--chunk-bytes must be between 1 and 67108864"},
		{"negative chunk", []string{"--chunk-bytes", "-1", "--hub", "hub-1"}, "--chunk-bytes must be between 1 and 67108864"},
		{"chunk above the maximum", []string{"--chunk-bytes", "67108865", "--hub", "hub-1"}, "--chunk-bytes must be between 1 and 67108864"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := cliMain(append([]string{"cloud", "migrate"}, tc.args...), &stdout, &stderr)
			if code != 2 || stdout.Len() > 0 {
				t.Fatalf("cloud migrate %v exited with %d and stdout %q; want 2 and no envelope", tc.args, code, stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.wantErr) || !strings.Contains(stderr.String(), "ohya cloud migrate --help") {
				t.Fatalf("cloud migrate %v printed %q; want a usage error that names %q", tc.args, stderr.String(), tc.wantErr)
			}
		})
	}

	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"cloud", "migrate", "--json", "--chunk-bytes", "67108864", "--hub", "hub-1",
		"--db", filepath.Join(dir, "hub.db"), "--staging-dir", staging, "--endpoint", "http://cloud.example.com"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), "loopback IP address") {
		t.Fatalf("cloud migrate with the largest chunk exited with %d and printed %q; want the refusal of the endpoint scheme", code, stdout.String())
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused migration created the staging directory: %v", err)
	}
}
