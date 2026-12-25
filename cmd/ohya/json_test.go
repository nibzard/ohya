package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/pi"
	"github.com/nibzard/ohya/internal/record"
	"github.com/nibzard/ohya/internal/registry"
	"github.com/nibzard/ohya/internal/store"
)

func runCLI(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := cliMain(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func scrubJSONKeys(t *testing.T, got string, keys ...string) string {
	t.Helper()
	for _, key := range keys {
		re, err := regexp.Compile(`("` + regexp.QuoteMeta(key) + `":")([^"\\]|\\.)*"`)
		if err != nil {
			t.Fatal(err)
		}
		got = re.ReplaceAllString(got, `${1}<`+key+`>"`)
	}
	return got
}

func scrubJSONNumbers(t *testing.T, got string, keys ...string) string {
	t.Helper()
	for _, key := range keys {
		re, err := regexp.Compile(`("` + regexp.QuoteMeta(key) + `":)\d+`)
		if err != nil {
			t.Fatal(err)
		}
		got = re.ReplaceAllString(got, `${1}<`+key+`>`)
	}
	return got
}

func goldenCompare(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func dataNull(data []byte) bool {
	return len(data) == 0 || string(data) == "null"
}

func decodeEnvelope(t *testing.T, out string) jsonEnvelope {
	t.Helper()
	var env jsonEnvelope
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&env); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if dec.More() {
		t.Fatalf("output %q holds more than one JSON value", out)
	}
	return env
}

func pairDevice(t *testing.T, stateDir, deviceID string) {
	t.Helper()
	writeHubIdentity(t, stateDir)
	out, err := runDevices(t, stateDir, "invite")
	if err != nil {
		t.Fatal(err)
	}
	code := strings.SplitN(strings.TrimSpace(out), "\n", 2)[0]
	invitation, _, err := parseJoinCode(code)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(stateDir, registry.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if _, err := reg.Consume(context.Background(), invitation, deviceID); err != nil {
		t.Fatal(err)
	}
}

func jsonFixtureLine(content string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"role":"user","content":%q}}`+"\n",
		fixtureNativeID, content)
}

func TestVersionJSONGolden(t *testing.T) {
	schema, err := store.SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"schema_version":1,"command":"ohya version","data":{"version":"<version>","revision":"<revision>","dirty":"<dirty>","go":"<go>","schema":%d,"parser.claude":%d,"parser.codex":%d,"parser.pi":%d,"parser.antigravity":%d,"parser.opencode":%d},"error":null}`+"\n",
		schema, claudecode.OutputVersion, codex.OutputVersion, pi.OutputVersion, antigravity.OutputVersion, opencode.OutputVersion)
	for _, args := range [][]string{{"version", "--json"}, {"--version", "--json"}} {
		code, out, stderr := runCLI(args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: code %d, stderr %q", args, code, stderr)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "version", "revision", "dirty", "go"), want)
	}
}

func TestVersionJSONUsageErrorStaysText(t *testing.T) {
	code, out, stderr := runCLI("version", "--json", "extra")
	if code != 2 || out != "" {
		t.Fatalf("code %d, stdout %q; want 2 and empty stdout", code, out)
	}
	if !strings.Contains(stderr, "unexpected argument") || !strings.Contains(stderr, "ohya version --help") {
		t.Fatalf("stderr %q; want the usage-error line", stderr)
	}
}

func TestRederiveJSONGolden(t *testing.T) {
	t.Run("success no-op", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "hub.db")
		ingestFixtureOnce(t, dbPath)
		code, out, stderr := runCLI("rederive", "--json", "--db", dbPath)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, scrubJSONNumbers(t, out, "duration_ms"),
			`{"schema_version":1,"command":"ohya rederive","data":{"events":0,"sessions":0,"chunks":0,"expansions":0,"stale_sources":0,"duration_ms":<duration_ms>},"error":null}`+"\n")
	})

	t.Run("success rebuilds stale rows", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "hub.db")
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pi", "main-session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		hub, err := store.Open(context.Background(), dbPath)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		deviceID := "0123456789abcdef0123456789abcdef"
		if err := hub.RegisterSource(ctx, "src-pi", deviceID, "pi", "/main-session.jsonl"); err != nil {
			t.Fatal(err)
		}
		parsed, err := events.Parse(pi.AgentName, data, 0, events.Options{SourceScope: "src-pi"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Ingest(ctx, store.Batch{
			SourceID: "src-pi", DeviceID: deviceID, Events: parsed.Events,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Writer().Exec(`UPDATE events SET parser_version = 1`); err != nil {
			t.Fatal(err)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := runCLI("rederive", "--json", "--db", dbPath)
		if code != 0 {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		remaining := stderr
		for _, stage := range []string{
			"re-deriving pi events (0 of 8 events processed)",
		} {
			var ok bool
			_, remaining, ok = strings.Cut(remaining, stage)
			if !ok {
				t.Fatalf("missing or out-of-order stage %q in %s", stage, stderr)
			}
		}
		env := decodeEnvelope(t, out)
		var report rederiveJSONData
		if err := json.Unmarshal(env.Data, &report); err != nil {
			t.Fatal(err)
		}
		if report.Events != 8 || report.Sessions != 1 || report.Chunks != 1 || report.Expansions != 0 || report.StaleSources != 0 {
			t.Fatalf("re-derived %+v; want 8 events across 1 session in 1 chunk without an expansion or a stale leftover", report)
		}
	})

	t.Run("failure after committed chunks", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "hub.db")
		ingestStaleSources(t, dbPath, 130)
		hub, err := store.Open(context.Background(), dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Writer().Exec(`UPDATE events SET raw_json = '{' WHERE source_id = 'src-129'`); err != nil {
			t.Fatal(err)
		}
		if err := hub.Close(); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runCLI("rederive", "--json", "--db", dbPath)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "message"),
			`{"schema_version":1,"command":"ohya rederive","data":null,"error":{"code":"rederive_stopped","message":"<message>","hint":"the committed chunks stay; rerun ohya rederive to continue"}}`+"\n")
		if message := decodeEnvelope(t, out).Error.Message; !strings.Contains(message, "(2 chunks, 128 events, 128 sessions)") {
			t.Fatalf("message %q does not report the two committed chunks", message)
		}
	})

	t.Run("failure", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runCLI("rederive", "--json", "--db", filepath.Join(blocker, "hub.db"))
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "message"),
			`{"schema_version":1,"command":"ohya rederive","data":null,"error":{"code":"database_open_failed","message":"<message>","hint":"check the --db path and its permissions"}}`+"\n")
	})
}

func TestDevicesListJSONGolden(t *testing.T) {
	t.Run("success empty", func(t *testing.T) {
		state := t.TempDir()
		code, out, stderr := runCLI("devices", "list", "--json", "--state", state)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, out,
			`{"schema_version":1,"command":"ohya devices list","data":{"devices":[],"invitations":[]},"error":null}`+"\n")
		if _, err := os.Stat(filepath.Join(state, registry.FileName)); !os.IsNotExist(err) {
			t.Fatalf("devices list created the registry in an empty state directory: %v", err)
		}
	})

	t.Run("success populated", func(t *testing.T) {
		state := t.TempDir()
		const deviceID = "0123456789abcdef0123456789abcdef"
		pairDevice(t, state, deviceID)
		code, out, stderr := runCLI("devices", "list", "--json", "--state", state)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		got := scrubJSONKeys(t, out, "id", "paired_at", "created_at", "expires_at")
		goldenCompare(t, got, `{"schema_version":1,"command":"ohya devices list","data":{"devices":[{"id":"<id>","state":"active","paired_at":"<paired_at>","last_path":null,"last_sync_at":null,"can_invite":false}],"invitations":[{"id":"<id>","state":"used","used_by":"`+deviceID+`","created_at":"<created_at>","expires_at":"<expires_at>","expired":false}]},"error":null}`+"\n")
		env := decodeEnvelope(t, out)
		var data listJSONData
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatal(err)
		}
		if len(data.Devices) != 1 || data.Devices[0].ID != deviceID {
			t.Fatalf("devices = %+v; want the paired device %s", data.Devices, deviceID)
		}
	})

	t.Run("success revoked device carries revoked_at", func(t *testing.T) {
		state := t.TempDir()
		const deviceID = "0123456789abcdef0123456789abcdef"
		pairDevice(t, state, deviceID)
		if code, _, _ := runCLI("devices", "revoke", "--json", "--state", state, deviceID); code != 0 {
			t.Fatal("revoke failed")
		}
		code, out, stderr := runCLI("devices", "list", "--json", "--state", state)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "id", "paired_at", "created_at", "expires_at", "revoked_at"),
			`{"schema_version":1,"command":"ohya devices list","data":{"devices":[{"id":"<id>","state":"revoked","paired_at":"<paired_at>","revoked_at":"<revoked_at>","last_path":null,"last_sync_at":null,"can_invite":false}],"invitations":[{"id":"<id>","state":"used","used_by":"`+deviceID+`","created_at":"<created_at>","expires_at":"<expires_at>","expired":false}]},"error":null}`+"\n")
	})

	t.Run("failure", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runCLI("devices", "list", "--json", "--state", blocker)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "message"),
			`{"schema_version":1,"command":"ohya devices list","data":null,"error":{"code":"registry_open_failed","message":"<message>","hint":"check that the --state directory exists and is writable"}}`+"\n")
	})
}

func TestDevicesInviteJSONGolden(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		state := t.TempDir()
		writeHubIdentity(t, state)
		code, out, stderr := runCLI("devices", "invite", "--json", "--state", state)
		if code != 0 {
			t.Fatalf("exit code %d (stderr %q)", code, stderr)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "code", "expires_at"),
			`{"schema_version":1,"command":"ohya devices invite","data":{"code":"<code>","expires_at":"<expires_at>"},"error":null}`+"\n")
		env := decodeEnvelope(t, out)
		var data inviteJSONData
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatal(err)
		}
		invitation, hubAddr, err := parseJoinCode(data.Code)
		if err != nil || len(invitation) < 16 || !strings.HasPrefix(hubAddr, "tc") {
			t.Fatalf("join code %q does not carry an invitation and a tailcat address (%v)", data.Code, err)
		}
		if strings.Contains(stderr, data.Code) {
			t.Fatalf("stderr %q leaks the join code", stderr)
		}
		if !strings.Contains(stderr, "expires") {
			t.Fatalf("stderr %q misses the expiry diagnostic", stderr)
		}
	})

	t.Run("failure", func(t *testing.T) {
		state := t.TempDir()
		code, out, _ := runCLI("devices", "invite", "--json", "--state", state)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		got := strings.ReplaceAll(out, state, "<state>")
		goldenCompare(t, got, `{"schema_version":1,"command":"ohya devices invite","data":null,"error":{"code":"hub_identity_absent","message":"address: no saved hub identity at <state>/tailcat-hub/identity.json; run ohya serve once to create it","hint":"run ohya serve once to create the hub identity, then retry"}}`+"\n")
	})
}

func TestDevicesRevokeJSONGolden(t *testing.T) {
	const deviceID = "0123456789abcdef0123456789abcdef"
	state := t.TempDir()
	pairDevice(t, state, deviceID)

	t.Run("success", func(t *testing.T) {
		code, out, stderr := runCLI("devices", "revoke", "--json", "--state", state, deviceID)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, out,
			`{"schema_version":1,"command":"ohya devices revoke","data":{"device_id":"`+deviceID+`"},"error":null}`+"\n")
	})

	t.Run("failure already revoked", func(t *testing.T) {
		code, out, _ := runCLI("devices", "revoke", "--json", "--state", state, deviceID)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, out, `{"schema_version":1,"command":"ohya devices revoke","data":null,"error":{"code":"device_already_revoked","message":"registry: revoke: registry: device is already revoked (device `+deviceID+`)","hint":"revocation is final for the identity; re-admission needs a new device identity"}}`+"\n")
	})

	t.Run("failure unknown device", func(t *testing.T) {
		code, out, _ := runCLI("devices", "revoke", "--json", "--state", state, "ffffffffffffffffffffffffffffffff")
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		env := decodeEnvelope(t, out)
		if env.Error == nil || env.Error.Code != "device_unknown" {
			t.Fatalf("error = %+v; want device_unknown", env.Error)
		}
	})
}

func TestIngestOnceJSONGolden(t *testing.T) {
	run := func(t *testing.T, root string) (int, string, string) {
		t.Helper()
		dir := t.TempDir()
		return runCLI("ingest", "--once", "--json",
			"--db", filepath.Join(dir, "hub.db"),
			"--state", filepath.Join(dir, "state"),
			"--claude-root", root, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", "")
	}

	t.Run("success", func(t *testing.T) {
		e := newSliceEnv(t)
		copyFixture(t, e.session("main-session.jsonl"), "main-session.jsonl")
		code, out, stderr := run(t, e.root)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, out,
			`{"schema_version":1,"command":"ohya ingest","data":{"events":16,"sources":1,"excluded":{},"failed":0,"stopped":0,"stops":[]},"error":null}`+"\n")
	})

	t.Run("degraded pass reports through data and exits 3", func(t *testing.T) {
		e := newSliceEnv(t)
		before := jsonFixtureLine("before")
		oversized := jsonFixtureLine(strings.Repeat("x", record.DefaultMaxBytes+512))
		writeFile(t, e.session("oversized.jsonl"), before+oversized+jsonFixtureLine("after"))
		code, out, stderr := run(t, e.root)
		if code != 3 {
			t.Fatalf("exit code %d; want 3 (stderr %q)", code, stderr)
		}
		if !strings.Contains(stderr, "--max-record-bytes") {
			t.Fatalf("stderr %q misses the stop diagnostic", stderr)
		}
		got := scrubJSONKeys(t, out, "source_id", "path")
		goldenCompare(t, got, `{"schema_version":1,"command":"ohya ingest","data":{"events":1,"sources":1,"excluded":{},"failed":0,"stopped":1,"stops":[{"source_id":"<source_id>","path":"<path>","offset":`+strconv.Itoa(len(before))+`,"remedy":"increase_max_record_bytes"}]},"error":null}`+"\n")
	})

	t.Run("failure missing root", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent")
		code, out, _ := run(t, absent)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		got := strings.ReplaceAll(out, filepath.Dir(absent), "<dir>")
		goldenCompare(t, got, `{"schema_version":1,"command":"ohya ingest","data":null,"error":{"code":"missing_agent_root","message":"claude-code session directory <dir>/absent does not exist; pass --claude-root","hint":"pass the named --<agent>-root flag, or create the directory"}}`+"\n")
	})

	t.Run("--json without --once is a usage error", func(t *testing.T) {
		dir := t.TempDir()
		code, out, stderr := runCLI("ingest", "--json",
			"--db", filepath.Join(dir, "hub.db"), "--claude-root", dir)
		if code != 2 || out != "" {
			t.Fatalf("code %d, stdout %q; want 2 and empty stdout", code, out)
		}
		if !strings.Contains(stderr, "--json needs --once") {
			t.Fatalf("stderr %q; want the --once requirement", stderr)
		}
	})
}

func TestWriterCommandsNameAHubThatCannotBeOpened(t *testing.T) {
	dir := t.TempDir()
	broken := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(broken, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "claude")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing", "hub.db")
	const hint = "check the --db path and its permissions; another ohya process may hold the database"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"ingest --once", []string{"ingest", "--once", "--db", broken, "--state", dir, "--claude-root", root, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", "", "--json"}},
		{"sources reallow on a missing directory", []string{"sources", "reallow", "--db", missing, "--json", "src-x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runCLI(tc.args...)
			if code != 1 {
				t.Fatalf("exit = %d (stdout %q); want 1", code, out)
			}
			env := decodeEnvelope(t, out)
			if env.Error == nil || env.Error.Code != "database_open_failed" || env.Error.Hint != hint {
				t.Fatalf("error = %+v; want database_open_failed with the hint of the open failure", env.Error)
			}
		})
	}
	t.Run("purge on a missing directory", func(t *testing.T) {
		code, out, _ := runCLI("purge", "--db", missing, "--session", "nope", "--json")
		if code != 1 {
			t.Fatalf("exit = %d (stdout %q); want 1", code, out)
		}
		env := decodeEnvelope(t, out)
		if env.Error == nil || env.Error.Code != "database_open_failed" || env.Error.Hint != "run ohya setup to start capturing sessions on this machine" {
			t.Fatalf("error = %+v; want database_open_failed with the hint of a missing file", env.Error)
		}
	})
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Fatalf("a command created the directory of the missing hub: stat = %v", err)
	}
}

func TestAnnotateJSONGolden(t *testing.T) {
	dbPath := seedRecallDatabase(t)

	t.Run("success", func(t *testing.T) {
		code, out, stderr := runCLI("annotate", "--json", "--db", dbPath,
			`{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"golden","value":true},{"op":"delete","event_id":1,"namespace":"tags","key":"absent"}]}`)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, out,
			`{"schema_version":1,"command":"ohya annotate","data":{"applied":1,"unchanged":1},"error":null}`+"\n")
	})

	t.Run("failure rejected", func(t *testing.T) {
		code, out, _ := runCLI("annotate", "--json", "--db", dbPath,
			`{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"bad","value":1,"writer_id":"spoof"}]}`)
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "message"),
			`{"schema_version":1,"command":"ohya annotate","data":null,"error":{"code":"annotate_rejected","message":"<message>","hint":""}}`+"\n")
	})
}

func TestJSONSharedEnvelopeDecoder(t *testing.T) {
	const deviceID = "0123456789abcdef0123456789abcdef"

	rederiveDB := filepath.Join(t.TempDir(), "hub.db")
	ingestFixtureOnce(t, rederiveDB)
	freshState := t.TempDir()
	pairedState := t.TempDir()
	pairDevice(t, pairedState, deviceID)
	otherPaired := t.TempDir()
	pairDevice(t, otherPaired, "0123456789abcdef0123456789abcdea")
	e := newSliceEnv(t)
	copyFixture(t, e.session("main-session.jsonl"), "main-session.jsonl")
	ingestDir := t.TempDir()
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	samples := []struct {
		name            string
		args            []string
		command         string
		wantError       bool
		staleUnitInHome bool
	}{
		{"version", []string{"version", "--json"}, "ohya version", false, false},
		{"rederive", []string{"rederive", "--json", "--db", rederiveDB}, "ohya rederive", false, false},
		{"devices list", []string{"devices", "list", "--json", "--state", freshState}, "ohya devices list", false, false},
		{"devices invite", []string{"devices", "invite", "--json", "--state", pairedState}, "ohya devices invite", false, false},
		{"devices revoke", []string{"devices", "revoke", "--json", "--state", otherPaired, "0123456789abcdef0123456789abcdea"}, "ohya devices revoke", false, false},
		{"ingest --once", []string{"ingest", "--once", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "--state", filepath.Join(ingestDir, "state"), "--claude-root", e.root, "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", ""}, "ohya ingest", false, false},
		{name: "doctor", args: []string{"doctor", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "--state", filepath.Join(ingestDir, "state")}, command: "ohya doctor", staleUnitInHome: true},
		{"sql", []string{"sql", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "SELECT count(*) FROM events"}, "ohya sql", false, false},
		{"sql denied", []string{"sql", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "DELETE FROM events"}, "ohya sql", true, false},
		{"annotate", []string{"annotate", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "--state", filepath.Join(ingestDir, "state"), `{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"envelope","value":true}]}`}, "ohya annotate", false, false},
		{"annotate rejected", []string{"annotate", "--json", "--db", filepath.Join(ingestDir, "hub.db"), "--state", filepath.Join(ingestDir, "state"), `{"operations":[{"op":"upsert","event_id":1,"namespace":"tags","key":"bad","value":1,"writer_id":"spoof"}]}`}, "ohya annotate", true, false},
		{"rederive failure", []string{"rederive", "--json", "--db", filepath.Join(blocker, "hub.db")}, "ohya rederive", true, false},
		{"devices list failure", []string{"devices", "list", "--json", "--state", blocker}, "ohya devices list", true, false},
		{"devices invite failure", []string{"devices", "invite", "--json", "--state", t.TempDir()}, "ohya devices invite", true, false},
		{"devices revoke failure", []string{"devices", "revoke", "--json", "--state", freshState, "ffffffffffffffffffffffffffffffff"}, "ohya devices revoke", true, false},
		{"ingest failure", []string{"ingest", "--once", "--json", "--db", filepath.Join(ingestDir, "hub2.db"), "--state", filepath.Join(ingestDir, "state2"), "--claude-root", filepath.Join(ingestDir, "absent"), "--codex-root", "", "--pi-root", "", "--antigravity-root", "", "--opencode-db", ""}, "ohya ingest", true, false},
	}
	codeRe := regexp.MustCompile(`^[a-z0-9_]+$`)
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			run := func(args []string) (int, string, string) { return runCLI(args...) }
			if s.staleUnitInHome {
				home := t.TempDir()
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				writeHubUnitFile(t, home, "ohya-stale.service", self, "serve", "--removed-flag")
				t.Setenv("HOME", home)
				stubHubUnitMainPID(t, 0)
				run = func(args []string) (int, string, string) { return doctorCLI(t, args[1:]...) }
			}
			code, out, _ := run(s.args)
			if want := map[bool]int{false: 0, true: 1}[s.wantError]; code != want {
				t.Fatalf("exit code %d; want %d (stdout %q)", code, want, out)
			}
			env := decodeEnvelope(t, out)
			if env.SchemaVersion != jsonSchemaVersion {
				t.Fatalf("schema_version = %d; want %d", env.SchemaVersion, jsonSchemaVersion)
			}
			if env.Command != s.command {
				t.Fatalf("command = %q; want %q", env.Command, s.command)
			}
			if s.wantError {
				if env.Error == nil || !codeRe.MatchString(env.Error.Code) || env.Error.Message == "" {
					t.Fatalf("error = %+v; want a stable code and a message", env.Error)
				}
				if dataNull(env.Data) {
					return
				}
				t.Fatalf("data = %s; want null on failure", env.Data)
			}
			if env.Error != nil {
				t.Fatalf("error = %+v; want null on success", env.Error)
			}
			if dataNull(env.Data) {
				t.Fatalf("data = %s; want the command's report", env.Data)
			}
		})
	}
}

func TestReplicaSyncJSONGolden(t *testing.T) {
	fake, srv := setupCLIFakeReplica(t, "hub-golden", "ohya_rep_cli")
	repDir := t.TempDir()
	if code, out, stderr := runCLI("replica", "enroll", "--endpoint", srv.URL, "--hub-id", "hub-golden", "--token", "ohya_rep_cli", "--state", repDir); code != 0 || stderr != "" || !strings.HasPrefix(out, "enrolled replica for hub hub-golden ") {
		t.Fatalf("enroll: code %d, stdout %q, stderr %q", code, out, stderr)
	}
	scrub := func(t *testing.T, out string) string {
		t.Helper()
		return scrubJSONNumbers(t, scrubJSONKeys(t, out, "endpoint_url", "db_sha256"),
			"applied_at_ms", "db_bytes", "db_mtime_ns")
	}
	const seeded = `{"schema_version":1,"command":"ohya replica sync","data":{"state":{"hub_id":"hub-golden","endpoint_url":"<endpoint_url>","generation":1,"format_version":1,"schema_version":1,"applied_position":1,"applied_at_ms":<applied_at_ms>,"committed_at_ms":2000,"db_sha256":"<db_sha256>","db_bytes":<db_bytes>,"db_mtime_ns":<db_mtime_ns>},"action":"seeded","deltas_applied":0},"error":null}`
	t.Run("seeded", func(t *testing.T) {
		code, out, stderr := runCLI("replica", "sync", "--json", "--state", repDir)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, scrub(t, out), seeded+"\n")
	})
	t.Run("up to date has no reason", func(t *testing.T) {
		code, out, stderr := runCLI("replica", "sync", "--json", "--state", repDir)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, scrub(t, out), strings.Replace(seeded, `"action":"seeded"`, `"action":"up_to_date"`, 1)+"\n")
	})
	t.Run("a reseed has a reason", func(t *testing.T) {
		fake.setDeltas(http.StatusGone, "delta_history_expired")
		defer fake.setDeltas(0, "")
		code, out, stderr := runCLI("replica", "sync", "--json", "--state", repDir)
		if code != 0 || stderr != "" {
			t.Fatalf("code %d, stderr %q", code, stderr)
		}
		goldenCompare(t, scrub(t, out), strings.Replace(seeded, `"action":"seeded","deltas_applied":0}`,
			`"action":"reseeded","deltas_applied":0,"reason":"delta_history_expired"}`, 1)+"\n")
	})
	t.Run("failure without enrollment", func(t *testing.T) {
		code, out, _ := runCLI("replica", "sync", "--json", "--state", t.TempDir())
		if code != 1 {
			t.Fatalf("exit code %d; want 1", code)
		}
		goldenCompare(t, scrubJSONKeys(t, out, "message"),
			`{"schema_version":1,"command":"ohya replica sync","data":null,"error":{"code":"replica_not_ready","message":"<message>","hint":"run ohya replica enroll, then run ohya replica sync"}}`+"\n")
	})
}

func TestInterruptFailure(t *testing.T) {
	var stderr bytes.Buffer
	err := interruptFailure(context.Canceled, &stderr, "run the command again")
	if code, hint := jsonClassOf(err); code != "interrupted" || hint != "run the command again" {
		t.Fatalf("code %q with hint %q; want interrupted with the hint", code, hint)
	}
	if !errors.Is(err, context.Canceled) || stderr.String() != "interrupted; run the command again\n" {
		t.Fatalf("err = %v, stderr = %q", err, stderr.String())
	}
	stderr.Reset()
	other := errors.New("a failure of another kind")
	if got := interruptFailure(other, &stderr, "hint"); got != other || stderr.Len() != 0 {
		t.Fatalf("a failure of another kind became %v with stderr %q", got, stderr.String())
	}
}
