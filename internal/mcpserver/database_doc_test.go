package mcpserver

import (
	"os"
	"path/filepath"
	"testing"
)

const databaseDocSQLBlockCount = 31

func databaseDoc(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "DB.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
