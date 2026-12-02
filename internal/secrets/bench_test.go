package secrets

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
)

func corpusLines(tb testing.TB) []string {
	tb.Helper()
	paths, err := filepath.Glob("../../testdata/*/*.jsonl")
	if err != nil || len(paths) == 0 {
		tb.Fatalf("no corpus files: %v", err)
	}
	var lines []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			tb.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		f.Close()
	}
	return lines
}

func benchCorpus(b *testing.B, fn func(string)) {
	lines := corpusLines(b)
	size := 0
	for _, l := range lines {
		size += len(l)
	}
	b.SetBytes(int64(size))
	b.ResetTimer()
	for range b.N {
		for _, l := range lines {
			fn(l)
		}
	}
}

func BenchmarkRedactCorpus(b *testing.B) {
	benchCorpus(b, func(s string) { Redact(s) })
}

func BenchmarkCountCorpus(b *testing.B) {
	benchCorpus(b, func(s string) { Count(s) })
}

func BenchmarkInjectionFlagsCorpus(b *testing.B) {
	benchCorpus(b, func(s string) { InjectionFlags(s) })
}
