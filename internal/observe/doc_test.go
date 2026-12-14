package observe

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestADR0005NamesTheRefusalOfAMalformedInstanceID(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "adr", "0005-json-output.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, amendment, ok := strings.Cut(string(raw), "## Amendment (2026-12-14): `--instance` of the observability reports")
	if !ok {
		t.Fatal("ADR 0005 has no amendment about --instance of the observability reports")
	}
	_, err = LoadInstanceView(t.TempDir(), "short")
	if err == nil || errors.Is(err, ErrInstanceNotFound) {
		t.Fatalf("LoadInstanceView does not refuse the id short: %v", err)
	}
	for _, want := range []string{"`observe.LoadInstanceView`", err.Error()} {
		if !strings.Contains(amendment, want) {
			t.Errorf("the amendment of ADR 0005 about --instance does not name %q", want)
		}
	}
}
