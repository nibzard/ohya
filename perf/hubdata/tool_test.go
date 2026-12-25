package hubdata

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPublishReportNamesAFailedWrite(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishReport(filepath.Join(blocker, "report.txt"), ""); err == nil {
		t.Fatal("a report that cannot be written gave no error")
	}
}

func TestPublishReportWritesTheText(t *testing.T) {
	out := filepath.Join(t.TempDir(), "sub", "report.txt")
	if err := PublishReport(out, "\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != "\n" {
		t.Fatalf("report = %q, %v", got, err)
	}
}

func TestScratchDirKeepsOnlyANamedDirectory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	named := filepath.Join(t.TempDir(), "named")
	for _, c := range []struct {
		dir  string
		kept bool
	}{{named, true}, {"", false}} {
		dir, cleanup, err := ScratchDir(c.dir, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		}
		cleanup()
		if _, err := os.Stat(dir); (err == nil) != c.kept {
			t.Fatalf("ScratchDir(%q): stat after the cleanup gave %v, want kept = %v", c.dir, err, c.kept)
		}
	}
}
