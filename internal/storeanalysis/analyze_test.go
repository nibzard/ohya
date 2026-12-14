package storeanalysis

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func TestAnalyze(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE sessions(id,repo,cwd,agent,device_id);
 CREATE TABLE events(id INTEGER PRIMARY KEY,session_id,source_id,source_offset,time_ms,kind,role,tool_name,ordinal,duplicate_of,parser_version,raw_json,text,metadata);
 INSERT INTO sessions VALUES('x','r','','claude-code','one'),('y','r','','codex','two');`)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("secretword ", 160)
	for i, session := range []string{"x", "y"} {
		raw := `{"toolUseResult":{"file":{"filePath":"file","content":"` + body + `"}}}`
		_, err = db.Exec("INSERT INTO events VALUES(?,?, 'src',?,0,'user',NULL,NULL,NULL,NULL,1,?,?,'{}')", i+1, session, i, raw, body)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	s, err := Analyze(t.Context(), db, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Events != 2 || s.Files.WithBase != 1 || s.Files.Deltas != 1 || s.Search.Tokens != 320 || s.Search.RepeatedTokens != 160 || s.Search.OtherDeviceBytes != len(body) || s.Search.OtherAgentBytes != len(body) || s.Search.OtherSessionBytes != len(body) {
		t.Fatalf("%+v", s)
	}
	if s.BestRawPages != 4096 || s.DirectoryBytes <= 0 || s.Search.ReferenceBytes != 4096 || s.SimulatedBytes != s.BestRawPages+s.DirectoryBytes+s.Search.AllIndexBytes {
		t.Fatalf("%+v", s)
	}
	encoded, _ := json.Marshal(s)
	if bytes.Contains(encoded, []byte("secretword")) {
		t.Fatal("leaked content")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Analyze(ctx, db, "", 1); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestCalls(t *testing.T) {
	c := calls{}
	c.identify("s", "r", []byte(`{"payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"ls\"}","call_id":"c"}}`))
	output := []byte(`{"payload":{"type":"function_call_output","call_id":"c"}}`)
	a, _, _ := c.identify("s", "r", output)
	b, _, _ := c.identify("other", "r", output)
	if a.kind != "command" || b.kind != "" {
		t.Fatal("call scope")
	}
	c.identify("s", "r", []byte(`{"message":{"content":[{"type":"tool_use","id":"u","name":"Bash","input":{"command":"ls"}}]}}`))
	d, _, _ := c.identify("s", "r", []byte(`{"message":{"content":[{"type":"tool_result","tool_use_id":"u"}]}}`))
	if d != a {
		t.Fatal("command mismatch")
	}
	if !(blobs{"ce013625030ba8dba906f756967f9e9ca394464a": true}).matches("hello\n") {
		t.Fatal("Git blob mismatch")
	}
}

func FuzzCodecs(f *testing.F) {
	f.Add([]byte(`{"x":"a\\b\"c","n":0.1,"v":[true,false,null]}`), []byte("base"))
	f.Add(bytes.Repeat([]byte("abcd"), 50), bytes.Repeat([]byte("abcd"), 40))
	f.Fuzz(func(t *testing.T, raw, base []byte) {
		if len(raw)+len(base) > 65536 {
			return
		}
		d, _ := delta(base, raw)
		if !checkDelta(base, raw, d) {
			t.Fatal("delta mismatch")
		}
		if !json.Valid(raw) {
			return
		}
		shapes := templates{}
		var encoded, originals []byte
		for range 2 {
			var err error
			encoded, err = shapes.encode(encoded, raw)
			if err != nil {
				t.Fatal(err)
			}
			originals = field(originals, raw)
		}
		if !checkTemplates(encoded, originals) || checkTemplates(encoded[:len(encoded)-1], originals) {
			t.Fatal("template mismatch")
		}
	})
}
