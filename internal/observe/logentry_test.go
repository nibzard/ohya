package observe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestEveryEventCodeHasCuratedMessage(t *testing.T) {
	codes := []EventCode{
		EventStartup, EventShutdown, EventConfigSummary,
		EventTransportOnline, EventTransportOffline,
		EventAuthSuccess, EventAuthFailure, EventDeviceRevoked,
		EventSourceStopped, EventSourceMissing, EventSourceReturned, EventSourceRecovered,
		EventCheckpointFailed, EventCommitFailed,
		EventQueryTimeout, EventQueryBusy, EventQueryTruncated,
		EventInstrumentationFailed, EventSummary, EventHeartbeat,
	}
	if len(codes) != len(curatedMessages) {
		t.Fatalf("%d event codes declared but %d curated messages", len(codes), len(curatedMessages))
	}
	for _, code := range codes {
		message, err := code.Curated()
		if err != nil || message == "" {
			t.Errorf("event code %s has no curated message", code)
		}
		if strings.Contains(message, "%") || strings.Contains(message, "'") {
			t.Errorf("curated message for %s must be fixed text, not a template: %s", code, message)
		}
	}
	if _, err := EventCode("something_happened").Curated(); err == nil {
		t.Error("unknown event code must not have a curated message")
	}
}

func TestNewLogEntry(t *testing.T) {
	clock := NewFakeClock(1794840423123)
	entry, err := NewLogEntry(clock, "3f9b2c1d8e4a7f60b5d3c2a19e8f7b6d", "ingest", LevelWarn, EventCheckpointFailed)
	if err != nil {
		t.Fatalf("NewLogEntry: %v", err)
	}
	if entry.FormatVersion != LogFormatVersion {
		t.Errorf("format version = %d", entry.FormatVersion)
	}
	if entry.TimeMS != 1794840423123 {
		t.Errorf("timestamp = %d, want the wall clock value", entry.TimeMS)
	}
	if err := entry.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestNewLogEntryRejectsUnknownCode(t *testing.T) {
	clock := NewFakeClock(1794840423123)
	if _, err := NewLogEntry(clock, "3f9b2c1d8e4a7f60b5d3c2a19e8f7b6d", "ingest", LevelInfo, EventCode("freeform")); err == nil {
		t.Fatal("unknown event code must be refused at construction")
	}
	if _, err := NewLogEntry(nil, "i", "ingest", LevelInfo, EventStartup); err == nil {
		t.Fatal("missing clock must be refused")
	}
}

func TestLogEntryValidateRejectsDegradedShapes(t *testing.T) {
	base := func() LogEntry {
		entry, err := NewLogEntry(NewFakeClock(1794840423123), "3f9b2c1d8e4a7f60b5d3c2a19e8f7b6d", "ingest", LevelWarn, EventQueryTimeout)
		if err != nil {
			t.Fatalf("NewLogEntry: %v", err)
		}
		return entry
	}
	cases := []struct {
		name   string
		mutate func(*LogEntry)
	}{
		{"wrong format version", func(e *LogEntry) { e.FormatVersion = 2 }},
		{"missing timestamp", func(e *LogEntry) { e.TimeMS = 0 }},
		{"missing instance", func(e *LogEntry) { e.InstanceID = "" }},
		{"missing component", func(e *LogEntry) { e.Component = "" }},
		{"oversized component", func(e *LogEntry) { e.Component = strings.Repeat("x", MaxCorrelationID+1) }},
		{"unknown level", func(e *LogEntry) { e.Level = Level("trace") }},
		{"unknown event code", func(e *LogEntry) { e.EventCode = "raw_error_text" }},
		{"oversized correlation id", func(e *LogEntry) { e.CorrelationID = strings.Repeat("c", MaxCorrelationID+1) }},
		{"negative duration", func(e *LogEntry) { d := -1.0; e.DurationMS = &d }},
	}
	for _, tc := range cases {
		entry := base()
		tc.mutate(&entry)
		if err := entry.Validate(); err == nil {
			t.Errorf("%s must fail validation", tc.name)
		}
	}
}

var curatedLogFields = []string{
	"format_version",
	"time_ms",
	"instance_id",
	"component",
	"level",
	"event_code",
	"outcome",
	"duration_ms",
	"counts",
	"correlation_id",
}

func TestLogEntryCarriesNoErrorText(t *testing.T) {
	dir := t.TempDir()
	w, _, _ := testLogWriter(t, dir, nil)
	events := []struct {
		component string
		level     Level
		code      EventCode
		outcome   string
		counts    map[string]int64
	}{
		{"ingest", LevelError, EventCommitFailed, "register", map[string]int64{"attempts": 1}},
		{"uploader", LevelWarn, EventTransportOffline, "connect", nil},
		{"mcp", LevelWarn, EventAuthFailure, "rejected", map[string]int64{"peers": 2}},
		{"hub", LevelError, EventDeviceRevoked, "", nil},
	}
	for _, e := range events {
		if !w.Event(e.component, e.level, e.code, e.outcome, e.counts) {
			t.Fatalf("event %s was dropped", e.code)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(w.Dir(), logsFileName))
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != len(events)+1 {
		t.Fatalf("events.jsonl holds %d lines, want %d events plus the final summary: %q", len(lines), len(events)+1, raw)
	}
	for i, line := range lines {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode line %d %q: %v", i, line, err)
		}
		for name := range fields {
			if !slices.Contains(curatedLogFields, name) {
				t.Errorf("events.jsonl holds the field %q outside the curated fields: %s", name, line)
			}
		}
		var entry LogEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode line %d %q: %v", i, line, err)
		}
		if err := entry.Validate(); err != nil {
			t.Errorf("line %d does not hold curated level and event code: %v", i, err)
		}
		if entry.InstanceID != w.cfg.Instance.InstanceID || entry.TimeMS <= 0 {
			t.Errorf("line %d does not hold the instance and time of the writer: %s", i, line)
		}
		if entry.CorrelationID != "" || entry.DurationMS != nil {
			t.Errorf("line %d holds a field that Event takes no value for: %s", i, line)
		}
		if i == len(events) {
			if entry.EventCode != string(EventSummary) || entry.Outcome != "final" {
				t.Errorf("last line = %s, want the final summary", line)
			}
			continue
		}
		want := events[i]
		if entry.Component != want.component || entry.Level != want.level || entry.EventCode != string(want.code) || entry.Outcome != want.outcome {
			t.Errorf("line %d = %s, want the values that the caller passed: %+v", i, line, want)
		}
		if !reflect.DeepEqual(entry.Counts, want.counts) {
			t.Errorf("line %d counts = %v, want %v", i, entry.Counts, want.counts)
		}
	}
}

func TestSystemClockIsUsable(t *testing.T) {
	clock := NewSystemClock()
	if clock.WallMS() < 1_700_000_000_000 {
		t.Errorf("wall milliseconds %d looks far in the past", clock.WallMS())
	}
	if clock.Monotonic() < 0 {
		t.Error("monotonic time must not be negative")
	}
	time.Sleep(2 * time.Millisecond)
	if clock.Monotonic() <= 0 {
		t.Error("monotonic time must advance")
	}
}

func TestFakeClockAdvancesIndependently(t *testing.T) {
	clock := NewFakeClock(1794837600000)
	if clock.Monotonic() != 0 || clock.WallMS() != 1794837600000 {
		t.Fatalf("fake clock must start at zero monotonic and the given wall time")
	}
	clock.Advance(1500 * time.Millisecond)
	if clock.Monotonic() != 1500*time.Millisecond {
		t.Errorf("monotonic = %v", clock.Monotonic())
	}
	if clock.WallMS() != 1794837601500 {
		t.Errorf("wall = %d", clock.WallMS())
	}
	clock.SetWallMS(1794830000000)
	if clock.Monotonic() != 1500*time.Millisecond {
		t.Errorf("a wall change must not move monotonic time: %v", clock.Monotonic())
	}
}
