package codex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	mainThread     = "00000000-0000-7000-8000-0000000000c1"
	subagentThread = "00000000-0000-7000-8000-0000000000d1"
	mcpThread      = "00000000-0000-7000-8000-0000000000e1"
	itemThread     = "00000000-0000-7000-8000-0000000000f1"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "codex", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func ms(hour, min, sec, millis int) int64 {
	return time.Date(2026, time.November, 13, hour, min, sec, millis*int(time.Millisecond), time.UTC).UnixMilli()
}

func metadataOf(t *testing.T, r Record) map[string]any {
	t.Helper()
	var md map[string]any
	if err := json.Unmarshal([]byte(r.Metadata), &md); err != nil {
		t.Fatalf("metadata is not a JSON object: %v", err)
	}
	return md
}

func checkInvariants(t *testing.T, data []byte, base int64, res Result) {
	t.Helper()
	if res.Cursor < base || res.Cursor > base+int64(len(data)) {
		t.Fatalf("cursor %d outside [%d, %d]", res.Cursor, base, base+int64(len(data)))
	}
	for i, r := range res.Records {
		if i == 0 && r.Offset != base {
			t.Fatalf("first record starts at %d, want %d", r.Offset, base)
		}
		if i > 0 && r.Offset != res.Records[i-1].End {
			t.Fatalf("record %d starts at %d, want %d", i, r.Offset, res.Records[i-1].End)
		}
		if r.End != r.Offset+int64(len(r.Raw))+1 {
			t.Fatalf("record %d end %d does not follow its raw text", i, r.End)
		}
		rel := int(r.Offset - base)
		if r.Raw != string(data[rel:rel+len(r.Raw)]) {
			t.Fatalf("record %d raw text is not the verbatim source slice", i)
		}
		if r.Kind == "" {
			t.Fatalf("record %d has no kind", i)
		}
		if r.Native == "" || r.Native != res.Native {
			t.Fatalf("record %d native %q, want the source's %q", i, r.Native, res.Native)
		}
		var md map[string]any
		if err := json.Unmarshal([]byte(r.Metadata), &md); err != nil {
			t.Fatalf("record %d metadata: %v", i, err)
		}
		if len(r.Usage) > 0 && !json.Valid(r.Usage) {
			t.Fatalf("record %d usage is not valid JSON", i)
		}
	}
	if len(res.Records) > 0 && res.Records[len(res.Records)-1].End != res.Cursor {
		t.Fatal("cursor does not end at the last record's boundary")
	}
}

type want struct {
	off, end   int64
	kind, role string
	tool, text string
	ordinal    int64
	timeMS     int64
}

func checkTable(t *testing.T, res Result, tests []want) {
	t.Helper()
	if len(res.Records) != len(tests) {
		t.Fatalf("got %d records, want %d", len(res.Records), len(tests))
	}
	for i, w := range tests {
		got := res.Records[i]
		if got.Offset != w.off || got.End != w.end {
			t.Errorf("record %d bytes [%d, %d), want [%d, %d)", i, got.Offset, got.End, w.off, w.end)
		}
		if got.Kind != w.kind || got.Role != w.role || got.ToolName != w.tool {
			t.Errorf("record %d kind/role/tool = %q/%q/%q, want %q/%q/%q",
				i, got.Kind, got.Role, got.ToolName, w.kind, w.role, w.tool)
		}
		if got.Text != w.text {
			t.Errorf("record %d text = %q, want %q", i, got.Text, w.text)
		}
		if w.ordinal < 0 && got.HasOrdinal {
			t.Errorf("record %d has ordinal %d, want none", i, got.Ordinal)
		}
		if w.ordinal >= 0 && (!got.HasOrdinal || got.Ordinal != w.ordinal) {
			t.Errorf("record %d ordinal = (%t, %d), want %d", i, got.HasOrdinal, got.Ordinal, w.ordinal)
		}
		if !got.HasTime || got.TimeMS != w.timeMS {
			t.Errorf("record %d time = (%t, %d), want %d", i, got.HasTime, got.TimeMS, w.timeMS)
		}
	}
}

func TestParseMainSession(t *testing.T) {
	data := fixture(t, "main-session.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-main"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	checkTable(t, res, []want{
		{0, 422, "session_meta", "", "", "", -1, ms(9, 0, 0, 0)},
		{422, 718, "response_item", "developer", "", "<permissions instructions>\nSandbox is read-only. Approval policy is never.\n</permissions instructions>", 1, ms(9, 0, 0, 100)},
		{718, 939, "response_item", "user", "", "Add a Codex section to the README.", 2, ms(9, 0, 1, 0)},
		{939, 1141, "event_msg", "", "", "", 3, ms(9, 0, 1, 100)},
		{1141, 1478, "turn_context", "", "", "", 4, ms(9, 0, 1, 200)},
		{1478, 1678, "response_item", "", "", "", 5, ms(9, 0, 2, 0)},
		{1678, 1947, "response_item", "", "shell", `shell {"command":["sed","-n","1,20p","README.md"]}`, 6, ms(9, 0, 2, 500)},
		{1947, 2190, "response_item", "", "", "# Fixtures\n\nSynthetic session files live under testdata/.", 7, ms(9, 0, 2, 900)},
		{2190, 2542, "event_msg", "", "", "", 8, ms(9, 0, 3, 0)},
		{2542, 2890, "response_item", "assistant", "", "The README has no Codex section yet. I will add one after the Claude Code section.", 9, ms(9, 0, 4, 0)},
		{2890, 3137, "event_msg", "", "", "", 10, ms(9, 0, 4, 100)},
		{3137, 3848, "token_usage_record", "", "", "", 11, ms(9, 0, 5, 0)},
		{3848, 4561, "token_usage_record", "", "", "", 12, ms(9, 0, 6, 0)},
		{4561, 4780, "event_msg", "", "", "", 13, ms(9, 0, 7, 0)},
	})
	if res.Cursor != 4780 || res.Native != mainThread {
		t.Fatalf("cursor/native = %d/%q, want 4780/%q", res.Cursor, res.Native, mainThread)
	}
	for i, r := range res.Records {
		if r.Native != mainThread || r.Synthetic {
			t.Errorf("record %d native = %q (synthetic %t)", i, r.Native, r.Synthetic)
		}
	}

	meta := res.Records[0]
	if meta.Cwd != "/home/dev/example" || meta.GitBranch != "main" {
		t.Errorf("meta cwd/branch = %q/%q", meta.Cwd, meta.GitBranch)
	}
	if meta.Repo != "example.com/dev/example" {
		t.Errorf("meta repo = %q, want example.com/dev/example", meta.Repo)
	}
	md := metadataOf(t, meta)
	if md["threadId"] != mainThread || md["originator"] != "codex-tui" || md["source"] != "cli" || md["embedded"] != nil {
		t.Errorf("meta metadata = %v", md)
	}
	if p := res.Records[3].Prompt; p != "Add a Codex section to the README." {
		t.Errorf("user_message prompt = %q", p)
	}
	for i, r := range res.Records {
		if i != 3 && r.Prompt != "" {
			t.Errorf("record %d carries prompt %q; only the user_message event does", i, r.Prompt)
		}
	}
	if tc := res.Records[4]; tc.Model != "gpt-5-codex" || tc.Cwd != "/home/dev/example" {
		t.Errorf("turn_context model/cwd = %q/%q", tc.Model, tc.Cwd)
	}
	if md := metadataOf(t, res.Records[6]); md["payloadType"] != "function_call" || md["callId"] != "call_fixture_0001" {
		t.Errorf("function_call metadata = %v", md)
	}
	if md := metadataOf(t, res.Records[9]); md["phase"] != "commentary" {
		t.Errorf("assistant metadata = %v", md)
	}
	u1, u2 := res.Records[11], res.Records[12]
	if u1.ResponseID != "resp_fixture_0001" || u2.ResponseID != "resp_fixture_0002" {
		t.Errorf("response ids = %q/%q", u1.ResponseID, u2.ResponseID)
	}
	if got := string(u2.Usage); got != `{"cache_write_input_tokens":0,"cached_input_tokens":1250,"input_tokens":1300,"output_tokens":30,"reasoning_output_tokens":0,"total_tokens":1330}` {
		t.Errorf("second usage = %s", got)
	}
}

func TestParseUserMessageItemSession(t *testing.T) {
	data := fixture(t, "user-message-item.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-item"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	nov30 := func(h, m, s, milli int) int64 {
		return time.Date(2026, time.November, 30, h, m, s, milli*int(time.Millisecond), time.UTC).UnixMilli()
	}
	checkTable(t, res, []want{
		{0, 332, "session_meta", "", "", "", -1, nov30(9, 0, 0, 0)},
		{332, 755, "event_msg", "", "", "", 1, nov30(9, 0, 1, 0)},
		{755, 1062, "response_item", "developer", "", "<permissions instructions>\nSandbox is workspace-write. Approval policy is on-request.\n</permissions instructions>", 2, nov30(9, 0, 1, 100)},
		{1062, 1414, "response_item", "user", "", "# AGENTS.md instructions\n\nFollow the repository rules.\n<environment_context>\n  <cwd>/home/dev/example</cwd>\n</environment_context>", 3, nov30(9, 0, 1, 200)},
		{1414, 1816, "turn_context", "", "", "", 4, nov30(9, 0, 1, 300)},
		{1816, 2237, "event_msg", "", "", "", 5, nov30(9, 0, 1, 400)},
		{2237, 2458, "response_item", "user", "", "Add a Codex section to the README.", 6, nov30(9, 0, 1, 500)},
		{2458, 2925, "event_msg", "", "", "", 7, nov30(9, 0, 1, 501)},
		{2925, 3371, "event_msg", "", "", "", 8, nov30(9, 0, 1, 900)},
		{3371, 3633, "response_item", "assistant", "", "I'll read the README first.", 9, nov30(9, 0, 2, 0)},
		{3633, 4057, "event_msg", "", "", "", 10, nov30(9, 0, 11, 0)},
		{4057, 4273, "response_item", "user", "", "Also mention the Pi section.", 11, nov30(9, 0, 11, 100)},
		{4273, 4703, "event_msg", "", "", "", 12, nov30(9, 0, 11, 101)},
		{4703, 5179, "event_msg", "", "", "", 13, nov30(9, 0, 12, 0)},
		{5179, 5475, "response_item", "assistant", "", "Done. The README now has a Codex section and a Pi section.", 14, nov30(9, 0, 12, 100)},
		{5475, 5866, "event_msg", "", "", "", 15, nov30(9, 0, 12, 200)},
	})
	if res.Cursor != 5866 || res.Native != itemThread {
		t.Fatalf("cursor/native = %d/%q, want 5866/%q", res.Cursor, res.Native, itemThread)
	}
	prompts := map[int]string{7: "Add a Codex section to the README.", 12: "Also mention the Pi section."}
	for i, r := range res.Records {
		if r.Prompt != prompts[i] {
			t.Errorf("record %d carries prompt %q, want %q", i, r.Prompt, prompts[i])
		}
	}
	for _, i := range []int{7, 8, 12, 13} {
		if md := metadataOf(t, res.Records[i]); md["payloadType"] != "item_completed" {
			t.Errorf("record %d metadata = %v, want payloadType item_completed", i, md)
		}
	}
	if md := metadataOf(t, res.Records[0]); md["cli_version"] != "0.172.0" || md["source"] != "vscode" || md["embedded"] != nil {
		t.Errorf("meta metadata = %v", md)
	}
	if tc := res.Records[4]; tc.Model != "gpt-5-codex" || tc.Cwd != "/home/dev/example" {
		t.Errorf("turn_context model/cwd = %q/%q", tc.Model, tc.Cwd)
	}
}

func TestParseMCPToolCallSession(t *testing.T) {
	data := fixture(t, "mcp-tool-call.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-mcp"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	nov16 := func(h, m, s, milli int) int64 {
		return time.Date(2026, time.November, 16, h, m, s, milli*int(time.Millisecond), time.UTC).UnixMilli()
	}
	checkTable(t, res, []want{
		{0, 402, "session_meta", "", "", "", -1, nov16(10, 0, 1, 0)},
		{402, 552, "event_msg", "", "", "", 1, nov16(10, 0, 2, 0)},
		{552, 827, "response_item", "user", "", "Use the ohya sql MCP tool with this exact query: SELECT count(*) AS n FROM sessions. Reply with just the number.", 2, nov16(10, 0, 3, 0)},
		{827, 1135, "turn_context", "", "", "", 3, nov16(10, 0, 4, 0)},
		{1135, 1418, "response_item", "assistant", "", "I'll run the exact query with the ohya sql tool.", 4, nov16(10, 0, 5, 0)},
		{1418, 1707, "response_item", "", "exec", "exec text(await tools.mcp__ohya__sql({query:\"SELECT count(*) AS n FROM sessions\"}));\n", 5, nov16(10, 0, 7, 0)},
		{1707, 2365, "token_usage_record", "", "", "", 6, nov16(10, 0, 8, 0)},
		{2365, 3086, "event_msg", "", "", "", 7, nov16(10, 0, 9, 0)},
		{3086, 3615, "response_item", "", "", "Script completed\nWall time 0.0 seconds\nOutput:\n\n{\"content\":[{\"type\":\"text\",\"text\":\"{\\\"columns\\\":[\\\"n\\\"],\\\"row_count\\\":1,\\\"rows\\\":[[3]],\\\"truncated\\\":false}\"}],\"structuredContent\":{\"columns\":[\"n\"],\"row_count\":1,\"rows\":[[3]],\"truncated\":false}}", 8, nov16(10, 0, 10, 0)},
		{3615, 3853, "response_item", "assistant", "", "3", 9, nov16(10, 0, 12, 0)},
		{3853, 3986, "event_msg", "", "", "", 10, nov16(10, 0, 13, 0)},
	})
	if res.Cursor != 3986 || res.Native != mcpThread {
		t.Fatalf("cursor/native = %d/%q, want 3986/%q", res.Cursor, res.Native, mcpThread)
	}
	call := res.Records[7]
	if md := metadataOf(t, call); md["payloadType"] != "item_completed" {
		t.Errorf("McpToolCall metadata = %v", md)
	}
	if !strings.Contains(call.Raw, `"server":"ohya"`) || !strings.Contains(call.Raw, `"tool":"sql"`) {
		t.Errorf("McpToolCall raw record lost the server or tool name: %s", call.Raw)
	}
	if md := metadataOf(t, res.Records[5]); md["payloadType"] != "custom_tool_call" || md["callId"] != "call_fixture_00e1" {
		t.Errorf("custom_tool_call metadata = %v", md)
	}
	if u := res.Records[6]; u.ResponseID != "resp_fixture_00e1" || len(u.Usage) == 0 {
		t.Errorf("usage record = %q/%s", u.ResponseID, u.Usage)
	}
}

func TestParseSubagentSession(t *testing.T) {
	data := fixture(t, "subagent-session.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-sub"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	checkTable(t, res, []want{
		{0, 565, "session_meta", "", "", "", -1, ms(9, 1, 0, 0)},
		{565, 987, "session_meta", "", "", "", -1, ms(9, 1, 0, 0)},
		{987, 1234, "response_item", "user", "", "Find every fixture README that omits the record byte ranges.", 2, ms(9, 1, 1, 0)},
		{1234, 1555, "response_item", "assistant", "", "One file omits the byte ranges: codex/incomplete-tail.jsonl.", 3, ms(9, 1, 2, 0)},
		{1555, 2362, "token_usage_record", "", "", "", 4, ms(9, 1, 3, 0)},
	})
	if res.Native != subagentThread {
		t.Fatalf("native = %q, want %q", res.Native, subagentThread)
	}
	own, parent := res.Records[0], res.Records[1]
	if md := metadataOf(t, own); md["source"] != "subagent" || md["parent_thread_id"] != mainThread {
		t.Errorf("own meta metadata = %v", md)
	}
	if own.Cwd != "/home/dev/example" || own.GitBranch != "" || own.Repo != "" {
		t.Errorf("own meta cwd/branch/repo = %q/%q/%q", own.Cwd, own.GitBranch, own.Repo)
	}
	if md := metadataOf(t, parent); md["embedded"] != true || md["threadId"] != mainThread {
		t.Errorf("embedded meta metadata = %v", md)
	}
	if parent.Cwd != "" || parent.GitBranch != "" || parent.Repo != "" {
		t.Errorf("embedded meta lends cwd/branch/repo %q/%q/%q", parent.Cwd, parent.GitBranch, parent.Repo)
	}
	if r := res.Records[4]; r.ResponseID != "resp_fixture_0101" || len(r.Usage) == 0 {
		t.Errorf("usage record = %q/%s", r.ResponseID, r.Usage)
	}
}

func TestParseResumedPage(t *testing.T) {
	data := fixture(t, "resumed-page.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-page"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	checkTable(t, res, []want{
		{0, 568, "session_meta", "", "", "", -1, ms(10, 30, 0, 0)},
		{568, 1281, "token_usage_record", "", "", "", 12, ms(9, 0, 6, 0)},
		{1281, 1500, "event_msg", "", "", "", 13, ms(9, 0, 7, 0)},
		{1500, 1726, "response_item", "user", "", "Also mention the resumed-page fixture.", 14, ms(10, 30, 1, 0)},
		{1726, 2048, "response_item", "assistant", "", "Mentioned the resumed-page fixture in the same section.", 15, ms(10, 30, 2, 0)},
	})
	if res.Native != mainThread {
		t.Fatalf("native = %q, want %q", res.Native, mainThread)
	}
	if md := metadataOf(t, res.Records[0]); md["history_mode"] != "paginated" || md["embedded"] != nil {
		t.Errorf("page meta metadata = %v", md)
	}

	main, err := Parse(fixture(t, "main-session.jsonl"), 0, Options{SourceScope: "src-main"})
	if err != nil {
		t.Fatal(err)
	}
	for i, j := range map[int]int{1: 12, 2: 13} {
		if res.Records[i].Raw != main.Records[j].Raw || res.Records[i].Ordinal != main.Records[j].Ordinal {
			t.Errorf("page record %d does not replay main record %d", i, j)
		}
	}
}

func TestParseReenumeratedPage(t *testing.T) {
	data := fixture(t, "reenumerated-page.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-reenum"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	checkTable(t, res, []want{
		{0, 568, "session_meta", "", "", "", -1, ms(10, 40, 0, 0)},
		{568, 771, "event_msg", "", "", "", 12, ms(10, 40, 1, 0)},
		{771, 1484, "token_usage_record", "", "", "", 13, ms(10, 40, 2, 0)},
		{1484, 1819, "response_item", "assistant", "", "Added the Codex section to the README; the first attempt was rolled back.", 14, ms(10, 40, 3, 0)},
		{1819, 2073, "event_msg", "", "", "", 15, ms(10, 40, 4, 0)},
	})
	if res.Native != mainThread {
		t.Fatalf("native = %q, want %q", res.Native, mainThread)
	}
	if md := metadataOf(t, res.Records[0]); md["history_mode"] != "paginated" || md["embedded"] != nil {
		t.Errorf("page meta metadata = %v", md)
	}
	if r := res.Records[2]; r.ResponseID != "resp_fixture_0003" || len(r.Usage) == 0 {
		t.Errorf("re-enumerated usage record = %q/%s", r.ResponseID, r.Usage)
	}

	main, err := Parse(fixture(t, "main-session.jsonl"), 0, Options{SourceScope: "src-main"})
	if err != nil {
		t.Fatal(err)
	}
	byOrdinal := map[int64]Record{}
	for _, r := range main.Records {
		if r.HasOrdinal {
			byOrdinal[r.Ordinal] = r
		}
	}
	for _, r := range res.Records[1:] {
		if o, ok := byOrdinal[r.Ordinal]; ok && r.Raw == o.Raw {
			t.Errorf("page record at ordinal %d byte-replays the original", r.Ordinal)
		}
	}
}

func TestParseIncompleteTail(t *testing.T) {
	data := fixture(t, "incomplete-tail.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-tail"})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, data, 0, res)
	if len(res.Records) != 3 || res.Cursor != 797 {
		t.Fatalf("records/cursor = %d/%d, want 3/797", len(res.Records), res.Cursor)
	}
	completed := append(append([]byte{}, data[797:]...), []byte(`ory/.","phase":"final"}}`+"\n")...)
	res2, err := Parse(completed, res.Cursor, Options{SourceScope: "src-tail", Native: res.Native})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, completed, 797, res2)
	if len(res2.Records) != 1 || res2.Records[0].Kind != "event_msg" || res2.Records[0].Native != res.Native {
		t.Fatalf("completed tail = %+v", res2.Records)
	}
}

func TestParseMalformedLineStopsSource(t *testing.T) {
	data := fixture(t, "malformed-line.jsonl")
	res, err := Parse(data, 0, Options{SourceScope: "src-bad"})
	var perr *ParseError
	if !errors.As(err, &perr) {
		t.Fatalf("error = %v, want a ParseError", err)
	}
	if perr.Offset != 502 || res.Cursor != 502 || len(res.Records) != 2 {
		t.Fatalf("stop %d, cursor %d, records %d; want 502/502/2", perr.Offset, res.Cursor, len(res.Records))
	}
	if strings.Contains(perr.Error(), "quote") || strings.Contains(perr.Error(), "unescaped") {
		t.Fatalf("diagnostic leaks content: %v", perr)
	}
	_, err = Parse(data[502:], 502, Options{SourceScope: "src-bad", Native: res.Native})
	if !errors.As(err, &perr) || perr.Offset != 502 {
		t.Fatalf("retry error = %v, want a stop at 502", err)
	}
}

func TestParseNativeIdentity(t *testing.T) {
	meta := `{"timestamp":"2026-11-13T09:00:00.000Z","type":"session_meta","payload":{"id":"thread-1"}}` + "\n"
	msg := `{"timestamp":"2026-11-13T09:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n"
	tests := []struct {
		name      string
		data      string
		base      int64
		opts      Options
		native    string
		synthetic bool
		err       error
	}{
		{"meta names the thread", meta + msg, 0, Options{SourceScope: "s"}, "thread-1", false, nil},
		{"base 0 ignores a passed native", meta + msg, 0, Options{SourceScope: "s", Native: "other"}, "thread-1", false, nil},
		{"later bytes use the passed native", msg, 500, Options{SourceScope: "s", Native: "thread-1"}, "thread-1", false, nil},
		{"first record without meta is synthetic", msg + meta, 0, Options{SourceScope: "s"}, SyntheticNativeIDPrefix + "s", true, nil},
		{"meta with empty id is synthetic", `{"type":"session_meta","payload":{"id":""}}` + "\n" + msg, 0, Options{SourceScope: "s"}, SyntheticNativeIDPrefix + "s", true, nil},
		{"meta with numeric id is synthetic", `{"type":"session_meta","payload":{"id":7}}` + "\n", 0, Options{SourceScope: "s"}, SyntheticNativeIDPrefix + "s", true, nil},
		{"passed synthetic native stays synthetic", msg, 500, Options{SourceScope: "s", Native: SyntheticNativeIDPrefix + "s"}, SyntheticNativeIDPrefix + "s", true, nil},
		{"later bytes without native fail", msg, 500, Options{SourceScope: "s"}, "", false, ErrNoNative},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Parse([]byte(tc.data), tc.base, tc.opts)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if err != nil {
				return
			}
			checkInvariants(t, []byte(tc.data), tc.base, res)
			for i, r := range res.Records {
				if r.Native != tc.native || r.Synthetic != tc.synthetic {
					t.Errorf("record %d native = %q (synthetic %t), want %q (%t)", i, r.Native, r.Synthetic, tc.native, tc.synthetic)
				}
			}
		})
	}

	_, err := Parse([]byte(msg), 0, Options{})
	var perr *ParseError
	if !errors.As(err, &perr) || perr.Offset != 0 {
		t.Fatalf("error = %v, want a stop at 0", err)
	}
}

func TestParseRecordNormalization(t *testing.T) {
	line := func(typ, payload string) string {
		return `{"timestamp":"2026-11-13T09:00:00.000Z","ordinal":5,"type":"` + typ + `","payload":` + payload + "}"
	}
	tests := []struct {
		name       string
		line       string
		kind, role string
		tool, text string
		prompt     string
		md         map[string]any
	}{
		{"custom tool call", line("response_item", `{"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch"}`),
			"response_item", "", "apply_patch", "apply_patch *** Begin Patch", "", map[string]any{"payloadType": "custom_tool_call"}},
		{"custom tool output", line("response_item", `{"type":"custom_tool_call_output","call_id":"c1","output":"Done"}`),
			"response_item", "", "", "Done", "", map[string]any{"payloadType": "custom_tool_call_output", "callId": "c1"}},
		{"output as content array", line("response_item", `{"type":"function_call_output","output":[{"type":"input_text","text":"a"},{"type":"input_image"},{"type":"input_text","text":"b"}]}`),
			"response_item", "", "", "a\nb", "", map[string]any{"payloadType": "function_call_output"}},
		{"reasoning summary", line("response_item", `{"type":"reasoning","summary":[{"type":"summary_text","text":"plan"}],"content":[{"type":"reasoning_text","text":"think"}],"encrypted_content":"x"}`),
			"response_item", "", "", "plan\nthink", "", map[string]any{"payloadType": "reasoning"}},
		{"web search", line("response_item", `{"type":"web_search_call","action":{"type":"search","query":"sqlite fts5"}}`),
			"response_item", "", "", "sqlite fts5", "", map[string]any{"payloadType": "web_search_call"}},
		{"function call without name", line("response_item", `{"type":"function_call","arguments":"{}"}`),
			"response_item", "", "", "{}", "", map[string]any{"payloadType": "function_call"}},
		{"unknown payload type", line("response_item", `{"type":"brand_new","text":"x"}`),
			"response_item", "", "", "", "", map[string]any{"payloadType": "brand_new"}},
		{"agent message mirror has no text", line("event_msg", `{"type":"agent_message","message":"mirrored"}`),
			"event_msg", "", "", "", "", map[string]any{"payloadType": "agent_message"}},
		{"user message marks the prompt", line("event_msg", `{"type":"user_message","message":"typed prompt"}`),
			"event_msg", "", "", "", "typed prompt", map[string]any{"payloadType": "user_message"}},
		{"user message item marks the prompt", line("event_msg", `{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"typed prompt","text_elements":[]}]}}`),
			"event_msg", "", "", "", "typed prompt", map[string]any{"payloadType": "item_completed"}},
		{"user message item joins its text blocks", line("event_msg", `{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"first"},{"type":"input_image"},{"type":"text","text":"second"}]}}`),
			"event_msg", "", "", "", "first\nsecond", map[string]any{"payloadType": "item_completed"}},
		{"user message item without text", line("event_msg", `{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"input_image"}]}}`),
			"event_msg", "", "", "", "", map[string]any{"payloadType": "item_completed"}},
		{"user message item without content", line("event_msg", `{"type":"item_completed","item":{"type":"UserMessage"}}`),
			"event_msg", "", "", "", "", map[string]any{"payloadType": "item_completed"}},
		{"agent message item has no text", line("event_msg", `{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"text","text":"mirrored"}]}}`),
			"event_msg", "", "", "", "", map[string]any{"payloadType": "item_completed"}},
		{"item that is not an object", line("event_msg", `{"type":"item_completed","item":"UserMessage"}`),
			"event_msg", "", "", "", "", map[string]any{"payloadType": "item_completed"}},
		{"unknown top-level type", line("brand_new_kind", `{"a":1}`),
			"unknown", "", "", "", "", map[string]any{"observedType": "brand_new_kind"}},
		{"missing payload", `{"type":"response_item"}`,
			"response_item", "", "", "", "", map[string]any{}},
		{"non-object payload", `{"type":"turn_context","payload":[1]}`,
			"turn_context", "", "", "", "", map[string]any{}},
		{"world state", line("world_state", `{"instructions":"long"}`),
			"world_state", "", "", "", "", map[string]any{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.line + "\n")
			res, err := Parse(data, 100, Options{Native: "thread-1"})
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, data, 100, res)
			r := res.Records[0]
			if r.Kind != tc.kind || r.Role != tc.role || r.ToolName != tc.tool || r.Text != tc.text || r.Prompt != tc.prompt {
				t.Errorf("kind/role/tool/text/prompt = %q/%q/%q/%q/%q, want %q/%q/%q/%q/%q",
					r.Kind, r.Role, r.ToolName, r.Text, r.Prompt, tc.kind, tc.role, tc.tool, tc.text, tc.prompt)
			}
			if got := metadataOf(t, r); !reflect.DeepEqual(got, tc.md) {
				t.Errorf("metadata = %v, want %v", got, tc.md)
			}
		})
	}
}

func TestParseOrdinalAndTimestampEdges(t *testing.T) {
	tests := []struct {
		line       string
		hasOrdinal bool
		ordinal    int64
		hasTime    bool
	}{
		{`{"type":"event_msg","ordinal":0}`, true, 0, false},
		{`{"type":"event_msg","ordinal":-1}`, false, 0, false},
		{`{"type":"event_msg","ordinal":1.5}`, false, 0, false},
		{`{"type":"event_msg","ordinal":"3"}`, false, 0, false},
		{`{"type":"event_msg","ordinal":99999999999999999999}`, false, 0, false},
		{`{"type":"event_msg"}`, false, 0, false},
		{`{"type":"session_meta","ordinal":4,"payload":{"id":"x"}}`, false, 0, false},
		{`{"type":"event_msg","timestamp":"not a time"}`, false, 0, false},
		{`{"type":"event_msg","timestamp":"2026-11-13T09:00:00+01:00"}`, false, 0, true},
	}
	for _, tc := range tests {
		data := []byte(tc.line + "\n")
		res, err := Parse(data, 10, Options{Native: "thread-1"})
		if err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		r := res.Records[0]
		if r.HasOrdinal != tc.hasOrdinal || r.Ordinal != tc.ordinal || r.HasTime != tc.hasTime {
			t.Errorf("%s: ordinal (%t, %d), time %t; want (%t, %d), %t",
				tc.line, r.HasOrdinal, r.Ordinal, r.HasTime, tc.hasOrdinal, tc.ordinal, tc.hasTime)
		}
	}
}

func TestParseMalformedRecords(t *testing.T) {
	tests := []struct {
		name   string
		data   string
		reason string
	}{
		{"invalid JSON", "{bad\n", "not valid JSON"},
		{"array", "[1]\n", "not a JSON object"},
		{"null", "null\n", "not a JSON object"},
		{"empty line", "\n", "not valid JSON"},
		{"trailing content", `{"a":1}{"b":2}` + "\n", "content after"},
		{"invalid UTF-8", "{\"a\":\"\xff\"}\n", "UTF-8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Parse([]byte(tc.data), 40, Options{Native: "thread-1"})
			var perr *ParseError
			if !errors.As(err, &perr) || perr.Offset != 40 || res.Cursor != 40 {
				t.Fatalf("error = %v, cursor %d; want a stop at 40", err, res.Cursor)
			}
			if !strings.Contains(perr.Reason, tc.reason) {
				t.Fatalf("reason %q, want %q", perr.Reason, tc.reason)
			}
		})
	}
}

func TestParseRecordSizeLimit(t *testing.T) {
	rec := `{"type":"event_msg","payload":{"type":"x"}}`
	limit := int64(len(rec))
	if _, err := Parse([]byte(rec+"\n"), 7, Options{Native: "t", MaxRecordBytes: limit}); err != nil {
		t.Fatalf("record at the limit: %v", err)
	}
	var perr *ParseError
	_, err := Parse([]byte(rec+"\n"), 7, Options{Native: "t", MaxRecordBytes: limit - 1})
	if !errors.As(err, &perr) || perr.Offset != 7 || !perr.RecordTooLarge {
		t.Fatalf("oversized record error = %v", err)
	}
	res, err := Parse([]byte(rec+"\n"+rec), 7, Options{Native: "t", MaxRecordBytes: limit - 1})
	if !errors.As(err, &perr) || perr.Offset != 7 || len(res.Records) != 0 || !perr.RecordTooLarge {
		t.Fatalf("tail error = %v", err)
	}
	res, err = Parse([]byte(rec+"\n"+rec), 7, Options{Native: "t", MaxRecordBytes: limit})
	if err != nil || len(res.Records) != 1 || res.Cursor != 7+limit+1 {
		t.Fatalf("tail at the limit: %v, %d records, cursor %d", err, len(res.Records), res.Cursor)
	}
}

func TestParseEmptyInput(t *testing.T) {
	res, err := Parse(nil, 0, Options{SourceScope: "s"})
	if err != nil || len(res.Records) != 0 || res.Cursor != 0 || res.Native != "" {
		t.Fatalf("empty parse = %+v, %v", res, err)
	}
}

func TestParseSplitAtEveryOffset(t *testing.T) {
	data := fixture(t, "main-session.jsonl")
	full, err := Parse(data, 0, Options{SourceScope: "s"})
	if err != nil {
		t.Fatal(err)
	}
	for cut := 0; cut <= len(data); cut++ {
		first, err := Parse(data[:cut], 0, Options{SourceScope: "s"})
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		records := first.Records
		if first.Cursor > 0 {
			rest, err := Parse(data[first.Cursor:], first.Cursor, Options{SourceScope: "s", Native: first.Native})
			if err != nil {
				t.Fatalf("cut %d rest: %v", cut, err)
			}
			records = append(records, rest.Records...)
		} else {
			rest, err := Parse(data, 0, Options{SourceScope: "s"})
			if err != nil {
				t.Fatalf("cut %d rest: %v", cut, err)
			}
			records = rest.Records
		}
		if !reflect.DeepEqual(records, full.Records) {
			t.Fatalf("cut %d changed the records", cut)
		}
	}
}

func TestParseIsDeterministic(t *testing.T) {
	for _, name := range []string{"main-session.jsonl", "subagent-session.jsonl", "resumed-page.jsonl", "reenumerated-page.jsonl", "mcp-tool-call.jsonl"} {
		data := fixture(t, name)
		a, errA := Parse(data, 0, Options{SourceScope: "s"})
		b, errB := Parse(data, 0, Options{SourceScope: "s"})
		if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(errA, errB) {
			t.Fatalf("%s: parse is not deterministic", name)
		}
	}
}
