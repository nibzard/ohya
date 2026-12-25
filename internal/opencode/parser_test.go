package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/record"
)

func exportedMirror(t *testing.T) []byte {
	t.Helper()
	f := newFixtureDB(t)
	f.session("ses_a", "/repo/app", 900)
	f.message("ses_a", 0, "user", userData)
	f.message("ses_a", 1, "assistant", completedData)
	f.message("ses_a", 2, "idle", idleData)
	x := newExporter(f)
	if _, err := x.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	return mirrorBytes(t, x, "ses_a")
}

func TestParseNormalizesMirror(t *testing.T) {
	data := exportedMirror(t)
	res, err := Parse(data, 0, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Cursor != int64(len(data)) || len(res.Records) != 4 {
		t.Fatalf("cursor = %d of %d, records = %d; want 4 records and a full cursor", res.Cursor, len(data), len(res.Records))
	}
	want := []struct{ kind, role, text string }{
		{"session", "", ""},
		{"user", "user", "fix the parser <now>"},
		{"assistant", "assistant", "done, parser fixed"},
		{"idle", "", ""},
	}
	prev := int64(0)
	for i, r := range res.Records {
		if r.Kind != want[i].kind || r.Role != want[i].role || r.Text != want[i].text {
			t.Errorf("record %d = %s/%s/%q, want %s/%s/%q", i, r.Kind, r.Role, r.Text, want[i].kind, want[i].role, want[i].text)
		}
		if r.Native != "ses_a" || r.Offset != prev || r.End != prev+int64(len(r.Raw))+1 {
			t.Errorf("record %d identity or offsets wrong: %+v", i, r)
		}
		if !r.HasOrdinal || r.Ordinal != int64(i) {
			t.Errorf("record %d ordinal = (%t, %d), want (true, %d)", i, r.HasOrdinal, r.Ordinal, i)
		}
		prev = r.End
	}
	if res.Records[0].Cwd != "/repo/app" {
		t.Errorf("session cwd = %q", res.Records[0].Cwd)
	}
	a := res.Records[2]
	if a.Model != "m1" || a.MessageID != "msg_ses_a_1" || !a.HasTime || a.TimeMS != 1001 {
		t.Errorf("assistant fields = %+v", a)
	}
	var md map[string]any
	if err := json.Unmarshal([]byte(a.Metadata), &md); err != nil || md["finish"] != "stop" {
		t.Errorf("assistant metadata = %s, %v", a.Metadata, err)
	}
	if !strings.Contains(string(a.Usage), `"input":34`) {
		t.Errorf("assistant usage = %s", a.Usage)
	}
	if res.Records[1].Prompt != "fix the parser <now>" {
		t.Errorf("user prompt = %q", res.Records[1].Prompt)
	}
}

func TestParseAssignsDeterministicOrdinals(t *testing.T) {
	lines := strings.Join([]string{
		`{"type":"session","sessionID":"s1","directory":"/work"}`,
		`{"type":"user","sessionID":"s1","seq":0,"data":{"text":"first"}}`,
		`{"type":"assistant","sessionID":"s1","seq":5,"data":{"content":[{"type":"text","text":"fifth"}]}}`,
		`{"type":"user","sessionID":"s1","data":{"text":"no seq"}}`,
		`{"type":"user","sessionID":"s1","seq":-1,"data":{"text":"negative seq"}}`,
	}, "\n") + "\n"
	res, err := Parse([]byte(lines), 0, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		has bool
		ord int64
	}{
		{true, 0},
		{true, 1},
		{true, 6},
		{false, 0},
		{false, 0},
	}
	if len(res.Records) != len(want) {
		t.Fatalf("records = %d, want %d", len(res.Records), len(want))
	}
	for i, tc := range want {
		r := res.Records[i]
		if r.HasOrdinal != tc.has || r.Ordinal != tc.ord {
			t.Errorf("record %d ordinal = (%t, %d), want (%t, %d)", i, r.HasOrdinal, r.Ordinal, tc.has, tc.ord)
		}
	}
}

func TestParseResumesAtOffsetAndWaitsForNewline(t *testing.T) {
	data := exportedMirror(t)
	full, err := Parse(data, 0, Options{})
	if err != nil {
		t.Fatal(err)
	}
	split := full.Records[1].End
	tail, err := Parse(data[split:len(data)-3], split, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Records) != 1 || tail.Records[0].Offset != split || tail.Cursor != full.Records[2].End {
		t.Fatalf("tail = %+v, want one record at %d ending at %d", tail, split, full.Records[2].End)
	}
}

func TestParseRejectsMalformedRecords(t *testing.T) {
	cases := map[string]string{
		"not json":         "nope\n",
		"array":            "[1]\n",
		"no session":       `{"type":"user"}` + "\n",
		"trailing content": `{"type":"user","sessionID":"s"} {}` + "\n",
		"invalid utf-8":    "{\"type\":\"user\",\"sessionID\":\"s\",\"x\":\"\xff\"}\n",
	}
	for name, in := range cases {
		if _, err := Parse([]byte(in), 0, Options{}); err == nil {
			t.Errorf("%s: parse accepted %q", name, in)
		}
	}
}

func TestParseKeepsUnknownTypesAndStopsOnOversizedRecords(t *testing.T) {
	res, err := Parse([]byte(`{"type":"mystery","sessionID":"s"}`+"\n"), 0, Options{})
	if err != nil || res.Records[0].Kind != "unknown" || !strings.Contains(res.Records[0].Metadata, "mystery") {
		t.Fatalf("unknown type = %+v, %v", res, err)
	}
	_, err = Parse([]byte(`{"type":"user","sessionID":"s"}`+"\n"), 0, Options{MaxRecordBytes: 5})
	perr, ok := err.(*record.ParseError)
	if !ok || !perr.RecordTooLarge {
		t.Fatalf("oversized record error = %v, want RecordTooLarge", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"type":"user","sessionID":"s","seq":1,"timeCreated":5,"data":{"text":"x"}}` + "\n"))
	f.Add([]byte(`{"type":"assistant","sessionID":"s","data":{"content":[{"type":"text","text":"y"}],"tokens":{"input":1}}}` + "\n"))
	f.Add([]byte(`{"type":"idle","sessionID":"s","data":{"outcome":"x"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		res, err := Parse(data, 7, Options{})
		prev := int64(7)
		for _, r := range res.Records {
			if r.Offset != prev || r.End != r.Offset+int64(len(r.Raw))+1 || r.Native == "" {
				t.Fatalf("record breaks offset or identity invariants: %+v", r)
			}
			prev = r.End
		}
		if res.Cursor != prev {
			t.Fatalf("cursor %d, want %d", res.Cursor, prev)
		}
		if again, err2 := Parse(data, 7, Options{}); (err == nil) != (err2 == nil) || len(again.Records) != len(res.Records) {
			t.Fatal("parse is not deterministic")
		}
	})
}
