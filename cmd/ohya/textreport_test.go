package main

import (
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/observe"
)

func TestNeutralizeControlKeepsLineBreakAndTab(t *testing.T) {
	in := "a\x00b\x1b[2Jc\x7fd\te\nf\u009bg"
	want := "a b [2Jc d\te\nf g"
	if got := neutralizeControl(in); got != want {
		t.Fatalf("neutralizeControl(%q) = %q; want %q", in, got, want)
	}
	if got := excerptText("line one\nline two\x1b[0m"); got != "line one line two [0m" {
		t.Fatalf("excerptText keeps an excerpt on one line without control bytes, got %q", got)
	}
}

func TestLogsEntryTextNeutralizesControlBytes(t *testing.T) {
	entry := observe.LogEntry{
		TimeMS:    1763000000000,
		Level:     observe.LevelWarn,
		Component: "ingest\x1b[2J",
		EventCode: "poll\x1b]0;pwn\x07",
		Outcome:   "ok\x1b[3J",
		Counts:    map[string]int64{"rows\x1b[2J": 3},
	}
	out := entryTextStyled(cliStyle{}, entry)
	assertNoControlBytes(t, out)
	for _, want := range []string{"ingest [2J", "poll ]0;pwn", "ok [3J", "rows [2J=3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log line lacks %q; the stored bytes must stay readable:\n%q", want, out)
		}
	}
}
