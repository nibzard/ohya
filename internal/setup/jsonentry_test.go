package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func entryFixture(t *testing.T) (JSONEntry, string) {
	t.Helper()
	dir := t.TempDir()
	return JSONEntry{Path: filepath.Join(dir, "client.json"), Parent: "mcpServers", Name: "ohya", Value: json.RawMessage(`{"command":"/bin/ohya","args":["mcp"]}`)}, filepath.Join(dir, "receipts", "client.json")
}

func TestJSONEntryLifecycle(t *testing.T) {
	e, r := entryFixture(t)
	if err := os.WriteFile(e.Path, []byte(`{"model":"keep","mcpServers":{"other":{"url":"https://example.com"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := ApplyJSONEntry(e, r); err != nil || !changed {
		t.Fatalf("apply = %v, %v", changed, err)
	}
	if changed, err := ApplyJSONEntry(e, r); err != nil || changed {
		t.Fatalf("repeat = %v, %v", changed, err)
	}
	e.Value = json.RawMessage(`{"command":"/new/ohya","args":["mcp"]}`)
	if changed, err := ApplyJSONEntry(e, r); err != nil || !changed {
		t.Fatalf("upgrade = %v, %v", changed, err)
	}
	if _, err := RemoveJSONEntry(r); err != nil {
		t.Fatal(err)
	}
	root, children, _, err := readEntry(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(root["model"]) != `"keep"` || children["other"] == nil || children["ohya"] != nil {
		t.Fatalf("remaining config = %v / %v", root, children)
	}
}

func TestJSONEntryPreservesForeignAndEditedEntries(t *testing.T) {
	for _, owned := range []bool{false, true} {
		e, r := entryFixture(t)
		if owned {
			if _, err := ApplyJSONEntry(e, r); err != nil {
				t.Fatal(err)
			}
		}
		before := []byte(`{"mcpServers":{"ohya":{"command":"custom"}}}`)
		if err := os.WriteFile(e.Path, before, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyJSONEntry(e, r); err == nil {
			t.Fatal("replaced foreign entry")
		}
		if owned {
			if _, err := RemoveJSONEntry(r); err == nil {
				t.Fatal("removed edited entry")
			}
		}
		after, _ := os.ReadFile(e.Path)
		if string(after) != string(before) {
			t.Fatal("changed config")
		}
	}
}

func TestJSONEntryResumesPreparedUpdate(t *testing.T) {
	e, r := entryFixture(t)
	if _, err := ApplyJSONEntry(e, r); err != nil {
		t.Fatal(err)
	}
	receipt := entryReceipt{Entry: e, Previous: e.Value}
	receipt.Entry.Value = json.RawMessage(`{"command":"/next/ohya"}`)
	raw, _ := json.Marshal(receipt)
	if err := os.WriteFile(r, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyJSONEntry(receipt.Entry, r); err != nil {
		t.Fatal(err)
	}
}

func TestJSONEntryEmptyAndWhitespaceFiles(t *testing.T) {
	for _, initial := range []string{"", " \n\t "} {
		e, r := entryFixture(t)
		if err := os.WriteFile(e.Path, []byte(initial), 0600); err != nil {
			t.Fatal(err)
		}
		if changed, err := ApplyJSONEntry(e, r); err != nil || !changed {
			t.Fatalf("apply on %q = %v, %v", initial, changed, err)
		}
		if changed, err := ApplyJSONEntry(e, r); err != nil || changed {
			t.Fatalf("repeat on %q = %v, %v", initial, changed, err)
		}
		if _, err := RemoveJSONEntry(r); err != nil {
			t.Fatalf("remove on %q: %v", initial, err)
		}
	}
}

func TestJSONEntryRejectsMalformedAndSymlink(t *testing.T) {
	e, r := entryFixture(t)
	if err := os.WriteFile(e.Path, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyJSONEntry(e, r); err == nil {
		t.Fatal("accepted null")
	}
	if err := os.Remove(e.Path); err != nil {
		t.Fatal(err)
	}
	target := e.Path + ".target"
	if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyJSONEntry(e, r); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatalf("symlink error = %v", err)
	}
}

func TestSameJSONComparesValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b string
		same bool
	}{
		{name: "member order", a: `{"a":1,"b":[true,null]}`, b: `{ "b" : [ true, null ], "a": 1 }`, same: true},
		{name: "string escapes", a: `{"u":"a\/b&z"}`, b: `{"u":"a/b&z"}`, same: true},
		{name: "number formats", a: `[1,100000000000000000000,0.5]`, b: `[1.0,1e20,5e-1]`, same: true},
		{name: "changed string", a: `{"a":"x"}`, b: `{"a":"y"}`},
		{name: "added member", a: `{"a":1}`, b: `{"a":1,"b":2}`},
		{name: "removed member", a: `{"a":1,"b":2}`, b: `{"a":1}`},
		{name: "array order", a: `[1,2]`, b: `[2,1]`},
		{name: "changed types", a: `[1,"1",null,0,false]`, b: `["1",1,null,false,0]`},
		{name: "invalid input", a: `{"a":}`, b: `{"a":}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameJSON(json.RawMessage(tc.a), json.RawMessage(tc.b)); got != tc.same {
				t.Fatalf("sameJSON(%s, %s) = %v", tc.a, tc.b, got)
			}
		})
	}
}

func TestJSONEntryAcceptsAReserializedOwnedEntry(t *testing.T) {
	state := t.TempDir()
	e := JSONEntry{Path: filepath.Join(state, "client.json"), Parent: "mcpServers", Name: "ohya", Value: json.RawMessage(`{"command":"/bin/ohya","args":["mcp"]}`)}
	r := filepath.Join(state, "setup", "clients", "claude.json")
	if _, err := ApplyJSONEntry(e, r); err != nil {
		t.Fatal(err)
	}
	reserialized := `{"mcpServers":{"ohya":{"args":["mcp"],"command":"/bin/ohya"}}}`
	if err := os.WriteFile(e.Path, []byte(reserialized), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := ApplyJSONEntry(e, r); err != nil || changed {
		t.Fatalf("a reserialized owned entry counts as an edit: apply = %v, %v", changed, err)
	}
	if raw, err := os.ReadFile(e.Path); err != nil || string(raw) != reserialized {
		t.Fatalf("rewrote a file that needs no change: %v", err)
	}
	results, err := Inspect(context.Background(), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Component != "claude" || results[0].Status != "ready" {
		t.Fatalf("doctor reports a reserialized owned entry as changed: %+v", results)
	}
	e.Value = json.RawMessage(`{"command":"/new/ohya","args":["mcp"]}`)
	if changed, err := ApplyJSONEntry(e, r); err != nil || !changed {
		t.Fatalf("upgrade after reserialization = %v, %v", changed, err)
	}
	if err := os.WriteFile(e.Path, []byte(reserialized), 0600); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveJSONEntry(r); err != nil || !removed {
		t.Fatalf("remove after reserialization = %v, %v", removed, err)
	}
}
