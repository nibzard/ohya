package antigravity

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const indexedConversation = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

func conversationTranscript(brain, conversation string) string {
	return filepath.Join(brain, conversation, ".system_generated", "logs", transcriptFileName)
}

func createConversationIndex(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path)+"?_journal_mode=wal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, workspace_uris TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestConversationWorkspaceReadsTheIndex(t *testing.T) {
	root := t.TempDir()
	brain := filepath.Join(root, "brain")
	index := filepath.Join(root, ConversationIndexFile)
	db := createConversationIndex(t, index)
	for _, row := range [][2]any{
		{indexedConversation, `["file:///work/with%20space/app/"]`},
		{"two", `["vscode-remote://ssh-remote+host/home/me/proj","file://localhost/work/second"]`},
		{"null", nil},
		{"empty", `[]`},
		{"malformed", `{"workspace_uris": "/work/x"}`},
		{"remote", `["file://other-host/work/app"]`},
		{"relative", `["file:relative/path"]`},
		{"too long", `["file:///` + strings.Repeat("a", 5000) + `","file:///work/short"]`},
	} {
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		source  string
		path    string
		found   bool
		problem string
	}{
		"percent-encoded": {source: conversationTranscript(brain, indexedConversation), path: "/work/with space/app", found: true},
		"second entry":    {source: conversationTranscript(brain, "two"), path: "/work/second", found: true},
		"null":            {source: conversationTranscript(brain, "null")},
		"empty list":      {source: conversationTranscript(brain, "empty")},
		"malformed":       {source: conversationTranscript(brain, "malformed"), problem: "is not a JSON list"},
		"remote host":     {source: conversationTranscript(brain, "remote")},
		"relative":        {source: conversationTranscript(brain, "relative")},
		"too long":        {source: conversationTranscript(brain, "too long"), path: "/work/short", found: true},
		"missing row":     {source: conversationTranscript(brain, "unknown")},
		"other file":      {source: filepath.Join(brain, "other.jsonl")},
	} {
		path, found, err := ConversationWorkspace(brain, c.source)
		if path != c.path || found != c.found {
			t.Errorf("%s: ConversationWorkspace = (%q, %v); want (%q, %v)", name, path, found, c.path, c.found)
		}
		switch {
		case c.problem == "" && err != nil:
			t.Errorf("%s: unexpected error: %v", name, err)
		case c.problem != "" && (err == nil || !strings.Contains(err.Error(), c.problem)):
			t.Errorf("%s: error = %v; want one that says %q", name, err, c.problem)
		}
	}

	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the lookup changed the index")
	}
	for _, sidecar := range []string{index + "-wal", index + "-shm"} {
		if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after the lookup", filepath.Base(sidecar))
		}
	}
}

func directoryFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(data)
	}
	return files
}

func TestConversationWorkspaceLeavesALiveIndexAlone(t *testing.T) {
	root := t.TempDir()
	brain := filepath.Join(root, "brain")
	writer := createConversationIndex(t, filepath.Join(root, ConversationIndexFile))
	defer writer.Close()
	if _, err := writer.Exec(`INSERT INTO conversation_summaries VALUES (?, '["file:///work/app"]')`, indexedConversation); err != nil {
		t.Fatal(err)
	}
	before := directoryFiles(t, root)

	ConversationWorkspace(brain, conversationTranscript(brain, indexedConversation))

	after := directoryFiles(t, root)
	if len(before) != len(after) {
		t.Fatalf("the index directory holds %d files before and %d after the lookup", len(before), len(after))
	}
	for name, data := range before {
		if after[name] != data {
			t.Fatalf("%s changed during the lookup", name)
		}
	}
}

func TestConversationWorkspaceResolvesUncleanBrainRoot(t *testing.T) {
	root := t.TempDir()
	brain := filepath.Join(root, "brain")
	if err := os.MkdirAll(brain, 0o700); err != nil {
		t.Fatal(err)
	}
	db := createConversationIndex(t, filepath.Join(root, ConversationIndexFile))
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, '["file:///work/app"]')`, indexedConversation); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source := conversationTranscript(brain, indexedConversation)
	t.Chdir(root)

	for _, brainArg := range []string{
		brain + string(filepath.Separator),
		brain + string(filepath.Separator) + ".",
		"brain" + string(filepath.Separator),
		"brain",
	} {
		path, found, err := ConversationWorkspace(brainArg, source)
		if err != nil {
			t.Fatalf("ConversationWorkspace(%q): %v", brainArg, err)
		}
		if !found || path != "/work/app" {
			t.Fatalf("ConversationWorkspace(%q) = (%q, %v); want (/work/app, true)", brainArg, path, found)
		}
	}
}
