package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nibzard/ohya/internal/store"
)

func engineOptions(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	return Options{NoModifyPath: true, Clients: ClientOptions{Home: dir, State: filepath.Join(dir, "state"), Binary: "/bin/ohya", Args: []string{"mcp"}, Agents: "claude", Getenv: func(string) string { return "" }, LookPath: func(string) (string, error) { return "/bin/claude", nil }}, ServiceArgs: []string{"ingest"}, Platform: "linux", NoService: true, Verify: func(context.Context, Command) error { return nil }}
}

func TestSetupDryRunDoesNotCreateState(t *testing.T) {
	o := engineOptions(t)
	o.DryRun = true
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() || !report.DryRun {
		t.Fatalf("dry run = %+v %v", report, err)
	}
	if _, err := os.Stat(o.Clients.State); !os.IsNotExist(err) {
		t.Fatalf("created state: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.Clients.Home, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("changed config: %v", err)
	}
}

func TestSetupRepairsAndRemovesIntegration(t *testing.T) {
	o := engineOptions(t)
	for i := 0; i < 2; i++ {
		report, err := Run(context.Background(), o)
		if err != nil || !report.Complete() {
			t.Fatalf("setup = %+v %v", report, err)
		}
		last := report.Results[len(report.Results)-1]
		if last.Status != "configured" || last.Changed != (i == 0) {
			t.Fatal(last)
		}
	}
	report, err := Remove(context.Background(), o.Clients.State, nil)
	if err != nil || !report.Complete() {
		t.Fatalf("remove = %+v %v", report, err)
	}
	root, _, _, err := readEntry(JSONEntry{Path: filepath.Join(o.Clients.Home, ".claude.json"), Parent: "mcpServers"})
	if err != nil || root["mcpServers"] == nil {
		t.Fatalf("remaining config = %+v %v", root, err)
	}
}

func TestSetupReportsVerificationAndServiceFailures(t *testing.T) {
	o := engineOptions(t)
	o.NoService = false
	o.RunService = func(context.Context, []string) error { return errors.New("user manager unavailable") }
	o.Verify = func(context.Context, Command) error { return errors.New("MCP unavailable") }
	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("partial = %+v %v", report, err)
	}
	if len(report.Results) != 1 || report.Results[0].Status != "failed" {
		t.Fatal(report)
	}
}

func TestSetupPreservesUnownedLoadedService(t *testing.T) {
	o := engineOptions(t)
	o.NoService = false
	calls := 0
	o.RunService = func(context.Context, []string) error { calls++; return nil }
	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("unowned = %+v %v", report, err)
	}
	if calls != 1 {
		t.Fatalf("modified unowned service: %d calls", calls)
	}
}

func TestSetupCreatesAMissingDatabaseBeforeTheVerification(t *testing.T) {
	o := engineOptions(t)
	o.NoAgents = true
	o.Database = filepath.Join(o.Clients.State, "hub.db")
	o.Verify = func(context.Context, Command) error {
		if _, err := os.Stat(o.Database); err != nil {
			return fmt.Errorf("the memory database does not exist when setup verifies the memory tools: %w", err)
		}
		return nil
	}
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if current, err := store.SchemaCurrent(context.Background(), o.Database); err != nil || !current {
		t.Fatalf("the created database is not at the current schema (current=%v, err=%v)", current, err)
	}
}

func TestSetupRecoveryPrecedesMemoryOpen(t *testing.T) {
	o := engineOptions(t)
	o.NoAgents = true
	o.Database = filepath.Join(o.Clients.State, "hub.db")
	if err := os.MkdirAll(o.Clients.State, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.Database, []byte("not a SQLite database"), 0600); err != nil {
		t.Fatal(err)
	}
	verified := false
	o.Verify = func(context.Context, Command) error { verified = true; return nil }
	_, err := Run(context.Background(), o)
	if err == nil || verified {
		t.Fatalf("unsafe open: verified=%v error=%v", verified, err)
	}
	after, err := os.ReadFile(o.Database)
	if err != nil || string(after) != "not a SQLite database" {
		t.Fatal("changed original database")
	}
}

func recoveryOptions(t *testing.T) Options {
	t.Helper()
	o := engineOptions(t)
	o.NoAgents = true
	o.Database = filepath.Join(o.Clients.State, "hub.db")
	if err := os.MkdirAll(o.Clients.State, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), o.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec(`CREATE TABLE recovery_size_probe (padding TEXT); INSERT INTO recovery_size_probe VALUES (hex(zeroblob(655360)))`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return o
}

func staleSchema(t *testing.T, o Options) {
	t.Helper()
	db, err := store.Open(context.Background(), o.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec(`DELETE FROM schema_migrations WHERE version = (SELECT max(version) FROM schema_migrations)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func recoveryPoints(t *testing.T, state string) []string {
	t.Helper()
	points, err := filepath.Glob(filepath.Join(state, "setup", "backups", "recovery-*"))
	if err != nil {
		t.Fatal(err)
	}
	return points
}

func backupResult(t *testing.T, report Report) Result {
	t.Helper()
	for _, r := range report.Results {
		if r.Component == "backup" {
			return r
		}
	}
	t.Fatalf("no backup result in %+v", report)
	return Result{}
}

func TestSetupSkipsRecoveryPointForCurrentSchema(t *testing.T) {
	o := recoveryOptions(t)
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if r := backupResult(t, report); r.Status != "not needed" || r.Changed {
		t.Fatalf("backup = %+v", r)
	}
	if points := recoveryPoints(t, o.Clients.State); len(points) != 0 {
		t.Fatalf("recovery points = %v", points)
	}
}

func TestSetupSavesRecoveryPointBeforeMigration(t *testing.T) {
	o := recoveryOptions(t)
	staleSchema(t, o)
	var progress []string
	o.Progress = func(line string) { progress = append(progress, line) }
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if r := backupResult(t, report); r.Status != "saved" || !r.Changed {
		t.Fatalf("backup = %+v", r)
	}
	points := recoveryPoints(t, o.Clients.State)
	if len(points) != 1 {
		t.Fatalf("recovery points = %v", points)
	}
	wantRecoveryPointHoldsDatabase(t, points[0])
	if len(progress) < 3 || !strings.HasPrefix(progress[0], "saving recovery point (about ") || !strings.Contains(progress[0], ") to ") {
		t.Fatalf("size progress = %q", progress)
	}
	phases := []struct{ start, step string }{
		{"", "recovery point "},
		{"compressing recovery point…", "compressing recovery point "},
		{"verifying recovery point…", "verifying recovery point "},
	}
	phase := 0
	for _, line := range progress[1:] {
		if phase+1 < len(phases) && line == phases[phase+1].start {
			phase++
			continue
		}
		if !strings.HasPrefix(line, phases[phase].step) || !strings.Contains(line, "% (") {
			t.Fatalf("line %q does not report the %q phase: %q", line, phases[phase].step, progress)
		}
	}
	if phase != len(phases)-1 {
		t.Fatalf("progress stops before verification: %q", progress)
	}
}

func TestCompressionReportsDecileProgress(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "hub.db")
	page := make([]byte, 4096)
	var data []byte
	for i := range 2048 {
		page[0], page[1] = byte(i), byte(i>>8)
		data = append(data, page...)
	}
	if err := os.WriteFile(plain, data, 0600); err != nil {
		t.Fatal(err)
	}
	var lines []string
	o := Options{Progress: func(line string) { lines = append(lines, line) }}
	if err := compressRecoveryCopy(context.Background(), o, plain, filepath.Join(dir, recoveryFile)); err != nil {
		t.Fatal(err)
	}
	var compressing int
	for _, line := range lines {
		if strings.HasPrefix(line, "compressing recovery point ") && strings.Contains(line, "% (") {
			compressing++
		}
	}
	if compressing == 0 {
		t.Fatalf("compression of %d bytes reported no decile: %q", len(data), lines)
	}
}

func wantRecoveryPointHoldsDatabase(t *testing.T, point string) {
	t.Helper()
	entries, err := os.ReadDir(point)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != recoveryFile {
		t.Fatalf("recovery point holds %v, want only %s", entries, recoveryFile)
	}
	db, err := sql.Open("sqlite3", "file:"+restoreRecoveryPoint(t, filepath.Join(point, recoveryFile))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var probes int
	if err := db.QueryRow(`SELECT count(*) FROM recovery_size_probe`).Scan(&probes); err != nil || probes != 1 {
		t.Fatalf("restored probes = %d, err %v", probes, err)
	}
}

func restoreRecoveryPoint(t *testing.T, compressed string) string {
	t.Helper()
	in, err := os.Open(compressed)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	decoder, err := zstd.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	restored := filepath.Join(t.TempDir(), "hub.db")
	out, err := os.OpenFile(restored, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, decoder); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return restored
}

func TestVerifyCompressedRefusesSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(plain, bytes.Repeat([]byte("page"), 4096), 0600); err != nil {
		t.Fatal(err)
	}
	compressed := filepath.Join(dir, recoveryFile)
	size, err := writeCompressed(context.Background(), plain, compressed, nil)
	if err != nil || size != 4*4096 {
		t.Fatalf("compressed %d bytes, err %v", size, err)
	}
	if err := verifyCompressed(context.Background(), compressed, size, nil); err != nil {
		t.Fatalf("verify = %v", err)
	}
	if err := verifyCompressed(context.Background(), compressed, size+1, nil); err == nil || !strings.Contains(err.Error(), "want") {
		t.Fatalf("size mismatch = %v", err)
	}
	if err := os.WriteFile(compressed, []byte("not zstd"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyCompressed(context.Background(), compressed, size, nil); err == nil {
		t.Fatal("verify accepted a damaged recovery point")
	}
}

func TestSetupKeepsNewestRecoveryPoints(t *testing.T) {
	o := recoveryOptions(t)
	dir := filepath.Join(o.Clients.State, "setup", "backups")
	old := time.Now().Add(-time.Hour)
	for i, name := range []string{"recovery-a", "recovery-b", "recovery-c"} {
		point := filepath.Join(dir, name)
		if err := os.MkdirAll(point, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(point, "hub.db"), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(point, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "unrelated"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	staleSchema(t, o)
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	saved := filepath.Dir(backupResult(t, report).Detail)
	points := recoveryPoints(t, o.Clients.State)
	if len(points) != 2 || !slices.Contains(points, saved) || !slices.Contains(points, filepath.Join(dir, "recovery-c")) {
		t.Fatalf("recovery points = %v, saved %s", points, saved)
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated")); err != nil {
		t.Fatalf("removed unrelated file: %v", err)
	}
}

func TestSetupRefusesRecoveryPointWithoutFreeSpace(t *testing.T) {
	o := recoveryOptions(t)
	staleSchema(t, o)
	if err := os.Truncate(o.Database, 5<<40); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), o)
	if err == nil || !errors.Is(err, ErrInsufficientSpace) {
		t.Fatalf("refusal = %v", err)
	}
	r := backupResult(t, report)
	if r.Status != "failed" || r.Changed || !strings.Contains(r.Detail, "free") {
		t.Fatalf("backup = %+v", r)
	}
	if points := recoveryPoints(t, o.Clients.State); len(points) != 0 {
		t.Fatalf("recovery points = %v", points)
	}
	if _, err := os.Stat(filepath.Join(o.Clients.State, "setup", "backups")); !os.IsNotExist(err) {
		t.Fatalf("created the backups directory: %v", err)
	}
	if info, err := os.Stat(o.Database); err != nil || info.Size() != 5<<40 {
		t.Fatalf("database changed: %v %v", info, err)
	}
}

func TestMeasureCopySpace(t *testing.T) {
	o := recoveryOptions(t)
	holder, err := store.Open(context.Background(), o.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Writer().Exec(`INSERT INTO recovery_size_probe VALUES ('wal')`); err != nil {
		t.Fatal(err)
	}
	database, err := os.Stat(o.Database)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := os.Stat(o.Database + "-wal")
	if err != nil || wal.Size() == 0 {
		t.Fatalf("no WAL: %v", err)
	}
	want := uint64(database.Size() + wal.Size())
	space, err := MeasureCopySpace(o.Database, o.Clients.State)
	if err != nil {
		t.Fatal(err)
	}
	if space.Size != want || space.Required != want+want/10+recoverySpaceMarginBytes || space.Free == 0 {
		t.Fatalf("space = %+v; want size %d, required %d, and a free count", space, want, want+want/10+recoverySpaceMarginBytes)
	}
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(o.Database, 5<<40); err != nil {
		t.Fatal(err)
	}
	sparse, err := MeasureCopySpace(o.Database, o.Clients.State)
	if err != nil || sparse.Size != 5<<40 || sparse.Free >= sparse.Required {
		t.Fatalf("sparse database: space = %+v, err %v; want more required than free", sparse, err)
	}
	if _, err := MeasureCopySpace(filepath.Join(o.Clients.State, "absent.db"), o.Clients.State); !os.IsNotExist(err) {
		t.Fatalf("absent database: err = %v", err)
	}
}

func TestSetupInterruptedRecoveryCopyLeavesNoPartialPoint(t *testing.T) {
	o := recoveryOptions(t)
	staleSchema(t, o)
	dir := filepath.Join(o.Clients.State, "setup", "backups")
	kept := filepath.Join(dir, "recovery-kept")
	if err := os.MkdirAll(kept, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "hub.db"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.Progress = func(line string) {
		if strings.HasPrefix(line, "recovery point ") {
			cancel()
		}
	}
	report, err := Run(ctx, o)
	if err == nil || !errors.Is(err, context.Canceled) || report.Complete() {
		t.Fatalf("interrupted copy = %+v %v", report, err)
	}
	if points := recoveryPoints(t, o.Clients.State); len(points) != 1 || points[0] != kept {
		t.Fatalf("recovery points = %v", points)
	}
	staging, err := filepath.Glob(filepath.Join(dir, ".recovery-*"))
	if err != nil || len(staging) != 0 {
		t.Fatalf("staging left behind: %v %v", staging, err)
	}
}

func TestSetupRemovesAbandonedRecoveryStaging(t *testing.T) {
	o := recoveryOptions(t)
	staleSchema(t, o)
	dir := filepath.Join(o.Clients.State, "setup", "backups")
	abandoned := filepath.Join(dir, ".recovery-abandoned")
	if err := os.MkdirAll(abandoned, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abandoned, "hub.db"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("abandoned staging kept: %v", err)
	}
	if points := recoveryPoints(t, o.Clients.State); len(points) != 1 {
		t.Fatalf("recovery points = %v", points)
	}
}

func createSchema9Database(t *testing.T, database string) {
	t.Helper()
	files, err := filepath.Glob("../store/migrations/00[1-9]_*.sql")
	if err != nil || len(files) != 9 {
		t.Fatalf("find schema 9 migrations: %v, %v", files, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(database + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3", database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL,
		applied_at_ms INTEGER NOT NULL
	) STRICT`); err != nil {
		t.Fatal(err)
	}
	for i, file := range files {
		version := i + 1
		prefix := fmt.Sprintf("%03d_", version)
		name, ok := strings.CutPrefix(filepath.Base(file), prefix)
		if !ok {
			t.Fatalf("want migration %d, found %s", version, file)
		}
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(string(script)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations VALUES (?, ?, ?, 0)`,
			version, strings.TrimSuffix(name, ".sql"), fmt.Sprintf("%x", sha256.Sum256(script))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func components(report Report) []string {
	out := make([]string, 0, len(report.Results))
	for _, r := range report.Results {
		out = append(out, r.Component)
	}
	return out
}

func serviceOptionsWithDatabase(t *testing.T) Options {
	t.Helper()
	o := engineOptions(t)
	o.NoService = false
	o.NoAgents = true
	o.Database = filepath.Join(o.Clients.State, "hub.db")
	o.LoadedService = func(context.Context, []string) error { return errors.New("not loaded") }
	if err := os.MkdirAll(o.Clients.State, 0700); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestSetupMigratesTheDatabaseBeforeItStartsTheService(t *testing.T) {
	o := serviceOptionsWithDatabase(t)
	createSchema9Database(t, o.Database)
	want, err := store.SchemaVersion()
	if err != nil || want < 10 {
		t.Fatalf("schema of this build = %d, %v; want 10 or later", want, err)
	}
	var schemaWhenCommandRan []bool
	o.RunService = func(ctx context.Context, _ []string) error {
		current, err := store.SchemaCurrent(ctx, o.Database)
		if err != nil {
			t.Errorf("a service command ran against a database that cannot be read: %v", err)
		}
		schemaWhenCommandRan = append(schemaWhenCommandRan, current)
		return nil
	}
	var progress []string
	o.Progress = func(line string) { progress = append(progress, line) }

	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if got := components(report); !slices.Equal(got, []string{"backup", "schema", "service", "memory"}) {
		t.Fatalf("results of the first run = %s; want backup, schema, service, memory", strings.Join(got, ", "))
	}
	if r := report.Results[0]; r.Status != "saved" || !r.Changed {
		t.Fatalf("backup = %+v", r)
	}
	if r := report.Results[1]; r.Status != "updated" || !r.Changed || r.Detail != fmt.Sprintf("database schema 9 is now %d", want) {
		t.Fatalf("schema = %+v", r)
	}
	if !slices.ContainsFunc(progress, func(line string) bool {
		return strings.HasPrefix(line, "migrating the database from schema 9 to ")
	}) {
		t.Fatalf("progress = %q", progress)
	}
	point, err := sql.Open("sqlite3", restoreRecoveryPoint(t, report.Results[0].Detail))
	if err != nil {
		t.Fatal(err)
	}
	var held int
	if err := point.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&held); err != nil || held != 9 {
		t.Fatalf("the recovery point holds schema %d, %v; want the schema before the migration", held, err)
	}
	if err := point.Close(); err != nil {
		t.Fatal(err)
	}

	report, err = Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("second setup = %+v %v", report, err)
	}
	if got := components(report); !slices.Equal(got, []string{"backup", "service", "memory"}) {
		t.Fatalf("results of the second run = %s; want backup, service, memory", strings.Join(got, ", "))
	}
	if r := report.Results[0]; r.Status != "not needed" || r.Changed {
		t.Fatalf("backup of the second run = %+v", r)
	}
	if len(schemaWhenCommandRan) == 0 {
		t.Fatal("no service command ran")
	}
	for i, current := range schemaWhenCommandRan {
		if !current {
			t.Fatalf("service command %d ran before the database had the schema of this build", i)
		}
	}
}

func TestSetupStopsBeforeTheServiceWhenTheMigrationFails(t *testing.T) {
	o := serviceOptionsWithDatabase(t)
	createSchema9Database(t, o.Database)
	blocker, err := sql.Open("sqlite3", o.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec(`CREATE TABLE local_ingest_devices (x)`); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	service, err := MemoryService.Plan("linux", o.Clients.Home, o.Clients.State, o.Clients.Binary, o.ServiceArgs)
	if err != nil {
		t.Fatal(err)
	}
	commands := 0
	o.RunService = func(context.Context, []string) error { commands++; return nil }

	report, err := Run(context.Background(), o)
	if err != nil || report.Complete() {
		t.Fatalf("a failed migration did not stop setup: %+v %v", report, err)
	}
	got := components(report)
	if len(got) != 3 || got[0] != "backup" || report.Results[0].Status != "saved" ||
		got[1] != "schema" || report.Results[1].Status != "failed" ||
		!strings.Contains(report.Results[1].Detail, "database migration failed: ") {
		t.Fatalf("results = %+v", report.Results)
	}
	if commands != 0 {
		t.Fatalf("%d service commands ran after a failed migration", commands)
	}
	if _, err := os.Stat(service.Path); !os.IsNotExist(err) {
		t.Fatalf("the service file changed after a failed migration: %v", err)
	}
	current, err := store.SchemaCurrent(context.Background(), o.Database)
	if err != nil || current {
		t.Fatalf("database schema current = %v, %v after a failed migration", current, err)
	}
	if points := recoveryPoints(t, o.Clients.State); len(points) != 1 {
		t.Fatalf("recovery points = %v; want the point that was saved before the attempt", points)
	}
}

func TestSetupLeavesADatabaseWithoutASchemaToTheService(t *testing.T) {
	o := serviceOptionsWithDatabase(t)
	foreign, err := sql.Open("sqlite3", o.Database)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA journal_mode = WAL`, `CREATE TABLE other (x)`} {
		if _, err := foreign.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := foreign.Close(); err != nil {
		t.Fatal(err)
	}
	o.RunService = func(context.Context, []string) error { return nil }
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if got := components(report); !slices.Equal(got, []string{"backup", "service", "memory"}) {
		t.Fatalf("results = %s; want backup, service, memory", strings.Join(got, ", "))
	}
	after, err := sql.Open("sqlite3", o.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	for table, want := range map[string]int{"other": 1, "schema_migrations": 0} {
		var found int
		if err := after.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = ?`, table).Scan(&found); err != nil || found != want {
			t.Fatalf("table %s in the database after setup = %d, %v; want %d", table, found, err, want)
		}
	}
}

func TestSetupMigratesEmptySchemaMigrationsTable(t *testing.T) {
	o := serviceOptionsWithDatabase(t)
	empty, err := sql.Open("sqlite3", o.Database)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA journal_mode = WAL`,
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at_ms INTEGER NOT NULL) STRICT`,
	} {
		if _, err := empty.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
	want, err := store.SchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	o.RunService = func(ctx context.Context, _ []string) error {
		current, err := store.SchemaCurrent(ctx, o.Database)
		if err != nil || !current {
			t.Errorf("service command ran before empty schema_migrations migrated: current=%v err=%v", current, err)
		}
		return nil
	}
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if got := components(report); !slices.Equal(got, []string{"backup", "schema", "service", "memory"}) {
		t.Fatalf("results = %s; want backup, schema, service, memory", strings.Join(got, ", "))
	}
	if r := report.Results[1]; r.Status != "updated" || !r.Changed || r.Detail != fmt.Sprintf("database schema 0 is now %d", want) {
		t.Fatalf("schema = %+v", r)
	}
}

func TestSetupReportsResultsAsTheyFinish(t *testing.T) {
	o := engineOptions(t)
	var seen []Result
	o.Notify = func(r Result) { seen = append(seen, r) }
	report, err := Run(context.Background(), o)
	if err != nil || !report.Complete() {
		t.Fatalf("setup = %+v %v", report, err)
	}
	if !slices.Equal(seen, report.Results) {
		t.Fatalf("notified %+v, reported %+v", seen, report.Results)
	}
}

func TestFailedRecoveryRestartsThePreviousExecutable(t *testing.T) {
	ctx := context.Background()
	o := serviceOptionsWithDatabase(t)
	o.RunService = func(context.Context, []string) error { return nil }
	if report, err := Run(ctx, o); err != nil || !report.Complete() {
		t.Fatalf("first setup: %+v %v", report, err)
	}
	createSchema9Database(t, o.Database)
	if err := os.WriteFile(filepath.Join(o.Clients.State, "setup", "backups"), nil, 0600); err != nil {
		t.Fatal(err)
	}

	published, restarted := false, false
	o.InstallBinary = func(context.Context) error { published = true; return nil }
	o.LoadedService = func(context.Context, []string) error { return nil }
	o.RunService = func(ctx context.Context, args []string) error {
		if slices.Contains(args, "restart") {
			restarted = true
			if published {
				hub, err := store.Open(ctx, o.Database)
				if err != nil {
					return err
				}
				return hub.Close()
			}
		}
		return nil
	}
	if report, err := Run(ctx, o); err != nil || report.Complete() || published || !restarted {
		t.Fatalf("failed recovery: report=%+v err=%v published=%v restarted=%v", report, err, published, restarted)
	}
	if schema, err := appliedSchemaVersion(ctx, o.Database); schema != 9 || err != nil {
		t.Fatalf("schema after rollback = %d, %v; want 9", schema, err)
	}
}

func TestInstallPublishesAfterRecoveryAndBeforeMigration(t *testing.T) {
	ctx := context.Background()
	o := serviceOptionsWithDatabase(t)
	createSchema9Database(t, o.Database)
	published := false
	o.InstallBinary = func(ctx context.Context) error {
		if points := recoveryPoints(t, o.Clients.State); len(points) != 1 {
			t.Fatalf("recovery points at publication = %v", points)
		}
		if schema, err := appliedSchemaVersion(ctx, o.Database); schema != 9 || err != nil {
			t.Fatalf("schema at publication = %d, %v; want 9", schema, err)
		}
		published = true
		return nil
	}
	o.RunService = func(context.Context, []string) error {
		if !published {
			t.Fatal("service started before publication")
		}
		return nil
	}
	if report, err := Run(ctx, o); err != nil || !report.Complete() || !published {
		t.Fatalf("setup: %+v %v, published=%v", report, err, published)
	}
}

func TestSetupNoMigrateChecksBeforeServiceCommands(t *testing.T) {
	for _, tc := range []struct {
		name string
		dry  bool
	}{
		{name: "apply"},
		{name: "dry run", dry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := recoveryOptions(t)
			staleSchema(t, o)
			o.NoMigrate = true
			o.DryRun = tc.dry
			o.RunService = func(context.Context, []string) error {
				t.Fatal("setup called a service command before migration approval")
				return nil
			}
			o.InstallBinary = func(context.Context) error {
				t.Fatal("setup replaced the executable before migration approval")
				return nil
			}
			report, err := Run(context.Background(), o)
			if err != nil || report.Complete() || len(report.Results) != 1 || report.Results[0].Status != "migration-required" {
				t.Fatalf("migration preflight = %+v, %v", report, err)
			}
			current, err := store.SchemaCurrent(context.Background(), o.Database)
			if err != nil || current {
				t.Fatalf("schema current = %v, %v", current, err)
			}
			if points := recoveryPoints(t, o.Clients.State); len(points) != 0 {
				t.Fatalf("recovery points = %v", points)
			}
		})
	}
}
