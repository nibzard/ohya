package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/store"
)

const (
	ablDeviceA = "0123456789abcdef0123456789abcdef"
	ablDeviceB = "fedcba9876543210fedcba9876543210"
)

type ablSource struct {
	id, device, agent, path string
	cursor                  int64
	updated                 any
}

var ablSources = []ablSource{
	{"src-old", ablDeviceA, "claude-code", "/old.jsonl", 10, int64(1000)},
	{"src-new", ablDeviceB, "codex", "/new.jsonl", 20, int64(3000)},
	{"src-mid", ablDeviceA, "codex", "/mid.jsonl", 30, int64(2000)},
	{"src-fresh", ablDeviceB, "claude-code", "/fresh.jsonl", 0, nil},
	{"src-tie-b", ablDeviceA, "pi", "/tie-b.jsonl", 40, int64(1000)},
	{"src-tie-a", ablDeviceB, "pi", "/tie-a.jsonl", 50, int64(1000)},
	{"src-zz", ablDeviceA, "codex", "/zz.jsonl", 60, int64(500)},
}

func ablHub(t *testing.T, sources []ablSource) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sources {
		if _, err := hub.Writer().Exec(`INSERT INTO sources (id, device_id, agent, path, cursor_bytes, updated_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			s.id, s.device, s.agent, s.path, s.cursor, s.updated); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func ablRunRaw(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cliMain(append([]string{"sources", "list"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func ablRun(t *testing.T, args ...string) (int, map[string]any, string, string) {
	t.Helper()
	code, out, stderr := ablRunRaw(t, args...)
	var env map[string]any
	if strings.TrimSpace(out) != "" {
		dec := json.NewDecoder(strings.NewReader(out))
		if err := dec.Decode(&env); err != nil {
			t.Fatalf("stdout is not one JSON object (exit %d): %v\nstdout:\n%s", code, err, out)
		}
		if dec.More() {
			t.Fatalf("stdout holds more than one JSON value:\n%s", out)
		}
	}
	return code, env, out, stderr
}

func ablRows(t *testing.T, env map[string]any, stage string) ([]map[string]any, bool) {
	t.Helper()
	if env["schema_version"] != float64(1) || env["command"] != "ohya sources list" {
		t.Fatalf("%s: envelope header = %v; want schema_version 1 and command \"ohya sources list\"", stage, env)
	}
	if err, ok := env["error"]; !ok || err != nil {
		t.Fatalf("%s: error = %v; want null", stage, env["error"])
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("%s: data = %v; want an object", stage, env["data"])
	}
	raw, ok := data["sources"].([]any)
	if !ok {
		t.Fatalf("%s: data.sources = %v; want an array", stage, data["sources"])
	}
	truncated, ok := data["truncated"].(bool)
	if !ok {
		t.Fatalf("%s: data.truncated = %v; want true or false", stage, data["truncated"])
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s: data.sources holds %v; want objects", stage, item)
		}
		rows = append(rows, row)
	}
	return rows, truncated
}

func ablIDs(rows []map[string]any) string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, fmt.Sprint(row["id"]))
	}
	return strings.Join(ids, " ")
}

func TestAblationHiddenA01JSONOrderAndFields(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	code, env, _, stderr := ablRun(t, "--db", dbPath, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q; want 0 and no stderr", code, stderr)
	}
	rows, truncated := ablRows(t, env, "full list")
	if want := "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh"; ablIDs(rows) != want {
		t.Fatalf("order = %q; want newest updated_at_ms first, ties by id, no timestamp last: %q", ablIDs(rows), want)
	}
	if truncated {
		t.Fatalf("truncated = true for a list that holds every source")
	}
	wantFields := []string{"id", "device_id", "agent", "path", "cursor_bytes", "updated_at_ms"}
	for _, row := range rows {
		if row["updated_at_ms"] == nil && row["id"] != "src-fresh" {
			t.Fatalf("row %v lacks updated_at_ms", row)
		}
		for _, name := range wantFields {
			if _, ok := row[name]; !ok {
				t.Fatalf("row %v lacks the field %q", row, name)
			}
		}
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[fmt.Sprint(row["id"])] = row
	}
	if got := byID["src-new"]; !reflect.DeepEqual(got, map[string]any{
		"id": "src-new", "device_id": ablDeviceB, "agent": "codex", "path": "/new.jsonl",
		"cursor_bytes": float64(20), "updated_at_ms": float64(3000),
	}) {
		t.Fatalf("src-new = %v; want the stored columns", got)
	}
	if got := byID["src-fresh"]; got["cursor_bytes"] != float64(0) || got["updated_at_ms"] != nil {
		t.Fatalf("src-fresh = %v; want cursor_bytes 0 and updated_at_ms null", got)
	}
}

func TestAblationHiddenA02EmptyHub(t *testing.T) {
	dbPath := ablHub(t, nil)
	code, env, _, stderr := ablRun(t, "--db", dbPath, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q; want 0 and no stderr", code, stderr)
	}
	rows, truncated := ablRows(t, env, "empty hub")
	if len(rows) != 0 || truncated {
		t.Fatalf("sources = %v, truncated = %v; want an empty list and false", rows, truncated)
	}
	if code, _, out, stderr := ablRun(t, "--db", dbPath); code != 0 || strings.TrimSpace(out) != "" || stderr != "" {
		t.Fatalf("text on an empty hub: exit %d, stdout %q, stderr %q; want 0 and no lines", code, out, stderr)
	}
}

func TestAblationHiddenA03LimitAndTruncated(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	cases := []struct {
		args      []string
		ids       string
		truncated bool
	}{
		{[]string{"--limit", "2"}, "src-new src-mid", true},
		{[]string{"--limit", "6"}, "src-new src-mid src-old src-tie-a src-tie-b src-zz", true},
		{[]string{"--limit", "7"}, "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh", false},
		{[]string{"--limit", "500"}, "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh", false},
		{nil, "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh", false},
		{[]string{"--agent", "pi", "--limit", "1"}, "src-tie-a", true},
		{[]string{"--agent", "pi", "--limit", "2"}, "src-tie-a src-tie-b", false},
	}
	for _, tc := range cases {
		args := append([]string{"--db", dbPath, "--json"}, tc.args...)
		code, env, _, stderr := ablRun(t, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: exit %d, stderr %q; want 0 and no stderr", tc.args, code, stderr)
		}
		rows, truncated := ablRows(t, env, fmt.Sprint(tc.args))
		if got := ablIDs(rows); got != tc.ids {
			t.Fatalf("%v: sources = %q; want %q", tc.args, got, tc.ids)
		}
		if truncated != tc.truncated {
			t.Fatalf("%v: truncated = %v; want %v", tc.args, truncated, tc.truncated)
		}
	}
}

func TestAblationHiddenA04Filters(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	cases := []struct {
		args []string
		ids  string
	}{
		{[]string{"--agent", "codex"}, "src-new src-mid src-zz"},
		{[]string{"--agent", "claude-code"}, "src-old src-fresh"},
		{[]string{"--device", ablDeviceA}, "src-mid src-old src-tie-b src-zz"},
		{[]string{"--device", ablDeviceB}, "src-new src-tie-a src-fresh"},
		{[]string{"--agent", "codex", "--device", ablDeviceA}, "src-mid src-zz"},
		{[]string{"--agent", "claude-code", "--device", ablDeviceA}, "src-old"},
		{[]string{"--agent", "opencode"}, ""},
		{[]string{"--device", "00000000000000000000000000000000"}, ""},
	}
	for _, tc := range cases {
		args := append([]string{"--db", dbPath, "--json"}, tc.args...)
		code, env, _, stderr := ablRun(t, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: exit %d, stderr %q; want 0 and no stderr", tc.args, code, stderr)
		}
		rows, truncated := ablRows(t, env, fmt.Sprint(tc.args))
		if got := ablIDs(rows); got != tc.ids {
			t.Fatalf("%v: sources = %q; want %q", tc.args, got, tc.ids)
		}
		if truncated {
			t.Fatalf("%v: truncated = true without a small limit", tc.args)
		}
	}
}

func TestAblationHiddenA05UsageErrors(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	for _, args := range [][]string{
		{"--limit", "0"}, {"--limit", "-1"}, {"--limit", "501"}, {"--limit", "x"}, {"--limit"},
		{"--unknown-flag"}, {"extra"}, {"--json", "extra", "--db", dbPath},
	} {
		code, _, out, stderr := ablRun(t, append([]string{"--db", dbPath, "--json"}, args...)...)
		if code != 2 || out != "" {
			t.Fatalf("%v: exit %d, stdout %q; want exit 2 and no stdout", args, code, out)
		}
		if !strings.Contains(stderr, "ohya sources list --help") {
			t.Fatalf("%v: stderr %q; want the hint to run ohya sources list --help", args, stderr)
		}
	}
}

func TestAblationHiddenA06HelpListsTheCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := cliMain([]string{"sources"}, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
		t.Fatalf("ohya sources: exit %d, stderr %q", code, stderr.String())
	}
	if !regexp.MustCompile(`(?m)^\s+list\b`).MatchString(stdout.String()) {
		t.Fatalf("ohya sources usage does not list the subcommand:\n%s", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := cliMain([]string{"sources", "list", "--help"}, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
		t.Fatalf("ohya sources list --help: exit %d, stderr %q", code, stderr.String())
	}
	for _, flag := range []string{"--agent", "--device", "--limit", "--json", "--db"} {
		if !strings.Contains(stdout.String(), flag) {
			t.Fatalf("ohya sources list --help lacks %s:\n%s", flag, stdout.String())
		}
	}
}

func TestAblationHiddenA07MissingDatabaseIsNotCreated(t *testing.T) {
	dir := t.TempDir()
	absent := filepath.Join(dir, "missing", "hub.db")
	code, env, _, stderr := ablRun(t, "--db", absent, "--json")
	if code != 1 {
		t.Fatalf("exit %d; want 1 for a missing database (stderr %q)", code, stderr)
	}
	if env["command"] != "ohya sources list" || env["error"] == nil || !dataNullA(env) {
		t.Fatalf("envelope = %v; want the command, an error object, and no data", env)
	}
	if err, ok := env["error"].(map[string]any); !ok || !regexp.MustCompile(`^[a-z0-9_]+$`).MatchString(fmt.Sprint(err["code"])) {
		t.Fatalf("error = %v; want an object with a stable code", env["error"])
	}
	if _, err := os.Stat(filepath.Dir(absent)); !os.IsNotExist(err) {
		t.Fatalf("the command created something at the missing path: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the command left files next to the missing database: %v %v", entries, err)
	}
	if code, _, _, stderr := ablRun(t, "--db", absent); code != 1 || stderr == "" {
		t.Fatalf("text mode on a missing database: exit %d, stderr %q; want exit 1 and a message", code, stderr)
	}
}

func dataNullA(env map[string]any) bool {
	raw, ok := env["data"]
	return !ok || raw == nil
}

func TestAblationHiddenA08DatabaseFileUnchanged(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	before := ablDigest(t, dbPath)
	for _, args := range [][]string{{"--json"}, {"--limit", "1"}, {"--agent", "codex", "--json"}, {"--device", ablDeviceA, "--limit", "500", "--json"}} {
		if code, _, stderr := ablRunRaw(t, append([]string{"--db", dbPath}, args...)...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
	if after := ablDigest(t, dbPath); after != before {
		t.Fatalf("the database file changed during read-only listings")
	}
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	var n int
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM sources`).Scan(&n); err != nil || n != len(ablSources) {
		t.Fatalf("sources after the listings = %d (%v); want %d", n, err, len(ablSources))
	}
}

func ablDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func TestAblationHiddenA09ReadDuringAnOpenWrite(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	conn, err := hub.Writer().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	if _, err := conn.ExecContext(context.Background(),
		`INSERT INTO sources (id, device_id, agent, path, cursor_bytes, updated_at_ms) VALUES ('src-uncommitted', ?, 'pi', '/pending.jsonl', 1, 9000)`,
		ablDeviceA); err != nil {
		t.Fatal(err)
	}
	code, env, _, stderr := ablRun(t, "--db", dbPath, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("during an open write transaction: exit %d, stderr %q; want 0 and no stderr", code, stderr)
	}
	rows, _ := ablRows(t, env, "during a write")
	if got, want := ablIDs(rows), "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh"; got != want {
		t.Fatalf("sources = %q; want the committed rows only: %q", got, want)
	}
	if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
}

func TestAblationHiddenA10TextOutput(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	var stdout, stderr bytes.Buffer
	code := cliMain([]string{"sources", "list", "--db", dbPath}, &stdout, &stderr)
	if code != 0 || stderr.Len() > 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	want := []string{"src-new", "src-mid", "src-old", "src-tie-a", "src-tie-b", "src-zz", "src-fresh"}
	if len(lines) != len(want) {
		t.Fatalf("text output = %q; want one line for each of %d sources", lines, len(want))
	}
	for i, id := range want {
		var source ablSource
		for _, s := range ablSources {
			if s.id == id {
				source = s
			}
		}
		for _, part := range []string{id, source.agent, source.device, source.path} {
			if !strings.Contains(lines[i], part) {
				t.Fatalf("line %d = %q; want it to hold %q", i, lines[i], part)
			}
		}
	}
	stdout.Reset()
	stderr.Reset()
	code = cliMain([]string{"sources", "list", "--db", dbPath, "--limit", "2"}, &stdout, &stderr)
	if code != 0 || stderr.Len() > 0 {
		t.Fatalf("truncated text: exit %d, stderr %q", code, stderr.String())
	}
	lines = strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "src-new") || !strings.Contains(lines[1], "src-mid") ||
		!strings.Contains(strings.ToLower(lines[2]), "truncated") {
		t.Fatalf("truncated text output = %q; want 2 source lines and a line that says truncated", lines)
	}
}

func TestAblationHiddenA11PurgedSourceIsNotListed(t *testing.T) {
	dbPath := ablHub(t, ablSources)
	hub, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Writer().Exec(`INSERT INTO purged_sources (source_id, device_id, agent, path, cursor_bytes, native_id, scope, purged_at_ms)
		VALUES ('src-purged', ?, 'claude-code', '/purged.jsonl', 70, 'session-purged', 'session:session-purged', 4000)`, ablDeviceA); err != nil {
		t.Fatal(err)
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	before := ablDigest(t, dbPath)
	want := "src-new src-mid src-old src-tie-a src-tie-b src-zz src-fresh"

	code, env, raw, stderr := ablRun(t, "--db", dbPath, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q; want 0 and no stderr", code, stderr)
	}
	rows, truncated := ablRows(t, env, "with a purged source")
	if got := ablIDs(rows); got != want || truncated {
		t.Fatalf("sources = %q, truncated %v; want the stored sources only. A purged source must not be listed: %q", got, truncated, want)
	}
	if strings.Contains(raw, "src-purged") || strings.Contains(raw, "/purged.jsonl") {
		t.Fatalf("the JSON output names a purged source:\n%s", raw)
	}
	code, out, stderr := ablRunRaw(t, "--db", dbPath, "--agent", "claude-code")
	if code != 0 || strings.Contains(out, "src-purged") || strings.Contains(out, "/purged.jsonl") {
		t.Fatalf("text mode: exit %d, stdout %q, stderr %q; it must not name the purged source", code, out, stderr)
	}
	if after := ablDigest(t, dbPath); after != before {
		t.Fatalf("the database changed during the listings; the purge tombstones must stay as they are")
	}
}
