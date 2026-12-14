package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nibzard/ohya/internal/device"
	"github.com/nibzard/ohya/internal/observe"
)

func readUsageRecords(stateDir string) ([]observe.UsageRecord, error) {
	matches, err := filepath.Glob(filepath.Join(stateDir, "observe", "*", "usage.jsonl"))
	if err != nil {
		return nil, err
	}
	var records []observe.UsageRecord
	for _, path := range matches {
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", path, err)
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			var record observe.UsageRecord
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				file.Close()
				return nil, fmt.Errorf("decode %s: %w", path, err)
			}
			records = append(records, record)
		}
		scanErr, closeErr := scanner.Err(), file.Close()
		if scanErr != nil {
			return nil, fmt.Errorf("read %s: %w", path, scanErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close %s: %w", path, closeErr)
		}
	}
	return records, nil
}

func TestReadUsageRecordsFailsOnAnUnreadableRecord(t *testing.T) {
	stateDir := t.TempDir()
	instanceDir := filepath.Join(stateDir, "observe", "0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(instanceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := usageServerLine(t, 1794786000000, "sql", "ok", 1, 1, nil, nil, false, nil)
	oversized := usageServerLine(t, 1794786100000, "sql", "ok", 1, 1, []string{strings.Repeat("x", 2<<20)}, nil, false, nil)
	if err := os.WriteFile(filepath.Join(instanceDir, "usage.jsonl"), []byte(valid+"\n"+oversized+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readUsageRecords(stateDir); err == nil || !strings.Contains(err.Error(), "usage.jsonl") {
		t.Fatalf("readUsageRecords = %v; want an error that names the file with the line above the bound, or a lost record looks like a record that was never written", err)
	}
	if err := os.Remove(filepath.Join(instanceDir, "usage.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "usage.jsonl"), []byte(valid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	records, err := readUsageRecords(stateDir)
	if err != nil || len(records) != 1 || records[0].Outcome != "ok" {
		t.Fatalf("readUsageRecords = %d records, %v; want the one readable record", len(records), err)
	}
}

func waitUsageRecords(t *testing.T, stateDir string, want int) []observe.UsageRecord {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		records, err := readUsageRecords(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) >= want {
			return records[:want]
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage records = %d after wait, want %d", len(records), want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestMCPStdioWritesUsageRecords(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	session := startMcpProcess(t, dbPath, stateDir)

	result := callSql(t, session, `SELECT id FROM events`)
	if result.IsError {
		t.Fatalf("query failed: %+v", result)
	}
	if result := callSql(t, session, `DELETE FROM events`); !result.IsError {
		t.Fatal("adversarial call accepted")
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close client session: %v", err)
	}

	records := waitUsageRecords(t, stateDir, 2)
	deviceID, err := device.LoadOrCreate(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	first := records[0]
	if first.Tool != observe.UsageToolSQL || first.Outcome != observe.UsageOutcomeOK {
		t.Fatalf("first record tool/outcome = %s/%s", first.Tool, first.Outcome)
	}
	if first.Path != observe.UsagePathLocal || first.DeviceID != deviceID {
		t.Fatalf("first record path/device = %s/%s, want local and %s", first.Path, first.DeviceID, deviceID)
	}
	if first.Client != observe.UsageClientOther {
		t.Fatalf("first record client = %s, want other for the stdio test client", first.Client)
	}
	if len(first.Reads) != 1 || first.Reads[0] != "events.id" {
		t.Fatalf("first record reads = %v, want events.id", first.Reads)
	}
	if err := first.Validate(); err != nil {
		t.Fatalf("first record invalid: %v", err)
	}

	second := records[1]
	if second.Outcome != observe.UsageOutcomeRejected {
		t.Fatalf("second record outcome = %s, want rejected for the denied write", second.Outcome)
	}
	if second.SQLiteCode != 23 {
		t.Fatalf("second record sqlite_code = %d, want SQLITE_AUTH (23)", second.SQLiteCode)
	}
	if err := second.Validate(); err != nil {
		t.Fatalf("second record invalid: %v", err)
	}
}

func TestMCPStdioServesWithoutUsageRecords(t *testing.T) {
	dbPath, stateDir := seedMcpDatabase(t)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "observe"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := startMcpProcess(t, dbPath, stateDir)
	result := callSql(t, session, `SELECT id FROM events`)
	if result.IsError {
		t.Fatalf("query failed with the usage writer disabled: %+v", result)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close client session: %v", err)
	}
	records, err := readUsageRecords(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Fatalf("usage records = %d, want none with the writer disabled", len(records))
	}
}
