package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreAnalyzeCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "analyze", "--help"); code != 0 || !strings.Contains(out, "--ranges") {
		t.Fatal(code, out)
	}
	if code, out, _ := runCLI("store", "--help"); code != 0 || !strings.Contains(out, "--ranges 10 --repo .") {
		t.Fatal(code, out)
	}
	if code, _, _ := runCLI("store", "analyze"); code != 2 {
		t.Fatal(code)
	}
	if code, _, _ := runCLI("store", "analyze", "--deep", "--ranges", "401"); code != 2 {
		t.Fatal(code)
	}
	db := filepath.Join(t.TempDir(), "missing.db")
	if code, _, _ := runCLI("store", "analyze", "--deep", "--db", db); code != 1 {
		t.Fatal(code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestStoreBenchmarkCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "benchmark", "--help"); code != 0 || !strings.Contains(out, "--ranges") {
		t.Fatal(code, out)
	}
	for _, args := range [][]string{{"--ranges", "0"}, {"--ranges", "41"}, {"--repo", "."}, {"extra"}} {
		if code, _, _ := runCLI(append([]string{"store", "benchmark"}, args...)...); code != 2 {
			t.Fatal(code, args)
		}
	}
	db := filepath.Join(t.TempDir(), "missing.db")
	if code, _, _ := runCLI("store", "benchmark", "--db", db); code != 1 {
		t.Fatal(code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestStoreBenchmarkDiskCLI(t *testing.T) {
	if code, out, _ := runCLI("store", "benchmark", "--help"); code != 0 || !strings.Contains(out, "--disk") {
		t.Fatal(code, out)
	}
	if code, _, _ := runCLI("store", "analyze", "--disk", t.TempDir()); code != 2 {
		t.Fatal(code)
	}
	if code, _, _ := runCLI("store", "benchmark", "--disk"); code != 2 {
		t.Fatal(code)
	}
}
