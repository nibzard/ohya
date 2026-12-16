package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return root
}

func runCheck(t *testing.T, root string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(root, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestHomeResolutionAllowedInMainSource(t *testing.T) {
	root := writeTree(t, map[string]string{
		"cmd/tool/main.go": "package main\n\nimport \"os\"\n\nfunc main() {\n\t_, _ = os.UserHomeDir()\n\t_ = os.Getenv(\"HOME\")\n}\n",
		"lib/lib.go":       "package lib\n\nimport \"os\"\n\nfunc F() string { return os.Getenv(\"PATH\") }\n",
		"lib/lib_test.go":  "package lib\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { t.Setenv(\"HOME\", t.TempDir()) }\n",
	})
	code, out, errOut := runCheck(t, root)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q; want clean pass", code, out, errOut)
	}
}

func TestHomeResolutionRejected(t *testing.T) {
	cases := map[string]struct {
		path string
		src  string
		want string
	}{
		"library UserHomeDir": {"lib/lib.go", "package lib\n\nimport \"os\"\n\nfunc F() {\n\t_, _ = os.UserHomeDir()\n}\n", "lib/lib.go:6: home-resolution: os.UserHomeDir"},
		"library Getenv HOME": {"lib/lib.go", "package lib\n\nimport \"os\"\n\nfunc F() string {\n\treturn os.Getenv(\"HOME\")\n}\n", "lib/lib.go:6: home-resolution: os.Getenv"},
		"library LookupEnv":   {"lib/lib.go", "package lib\n\nimport \"os\"\n\nfunc F() {\n\t_, _ = os.LookupEnv(\"HOME\")\n}\n", "lib/lib.go:6: home-resolution: os.LookupEnv"},
		"library config dir":  {"lib/lib.go", "package lib\n\nimport \"os\"\n\nfunc F() {\n\t_, _ = os.UserConfigDir()\n}\n", "lib/lib.go:6: home-resolution: os.UserConfigDir"},
		"aliased import":      {"lib/lib.go", "package lib\n\nimport sys \"os\"\n\nfunc F() {\n\t_, _ = sys.UserCacheDir()\n}\n", "lib/lib.go:6: home-resolution: os.UserCacheDir"},
		"main test file":      {"cmd/tool/main_test.go", "package main\n\nimport \"os\"\n\nfunc f() {\n\t_, _ = os.UserHomeDir()\n}\n", "cmd/tool/main_test.go:6: home-resolution: os.UserHomeDir"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeTree(t, map[string]string{tc.path: tc.src})
			code, out, _ := runCheck(t, root)
			if code != 1 || !bytes.HasPrefix([]byte(out), []byte(tc.want)) {
				t.Fatalf("code = %d, stdout = %q; want exit 1 with prefix %q", code, out, tc.want)
			}
		})
	}
}

const testSource = "package a\n\nimport \"testing\"\n\nfunc TestKnown(t *testing.T) {}\n\nfunc FuzzKnown(f *testing.F) {}\n"

func TestDocumentsPass(t *testing.T) {
	root := writeTree(t, map[string]string{
		"a/a_test.go":               testSource,
		"a/b.md":                    "x\n",
		"README.md":                 "See [b](a/b.md#top), [web](https://example.com), [self](#here), [notes](/notes/x.md).\n\nRun `go test -run '^(TestKnown)$'` or `FuzzKnown`.\n\n```sh\ngo test -run TestKnown\n```\n\nProse may name TestGone outside code.\n",
		"NOTES.md":                  "Renamed `TestGone` to `TestKnown`.\n",
		"docs/adr/0001-old.md":      "# Old\n\nStatus: superseded by ADR 0002.\n\n`TestGone`\n",
		"docs/report-2026-12-01.md": "`TestGone`\n",
		"audit/x.md":                "[gone](nowhere.md)\n",
		"ignored/.gitignore":        "*\n",
		"ignored/x.md":              "[gone](nowhere.md)\n",
	})
	code, out, errOut := runCheck(t, root)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q; want clean pass", code, out, errOut)
	}
}

func TestDocumentFindings(t *testing.T) {
	cases := map[string]struct {
		path string
		src  string
		want string
	}{
		"missing file":          {"docs/x.md", "a\n[b](../nowhere.md)\n", "docs/x.md:2: doc-link: ../nowhere.md does not resolve to a file"},
		"missing file anchor":   {"x.md", "[b](gone.md#part)\n", "x.md:1: doc-link: gone.md#part does not resolve to a file"},
		"wrong relative depth":  {"docs/adr/0001-x.md", "[a](../a/a_test.go)\n", "docs/adr/0001-x.md:1: doc-link: ../a/a_test.go does not resolve to a file"},
		"code span test":        {"x.md", "Run `TestGone`.\n", "x.md:1: doc-test-name: TestGone names no test function"},
		"run pattern":           {"x.md", "```sh\ngo test -run '^(TestKnown|TestGone)$'\n```\n", "x.md:2: doc-test-name: TestGone names no test function"},
		"benchmark":             {"x.md", "`BenchmarkGone`\n", "x.md:1: doc-test-name: BenchmarkGone names no test function"},
		"accepted ADR":          {"docs/adr/0002-x.md", "Status: accepted.\n\n`FuzzGone`\n", "docs/adr/0002-x.md:3: doc-test-name: FuzzGone names no test function"},
		"link inside prose ADR": {"docs/adr/0003-x.md", "Status: rejected.\n\n[a](gone.md)\n", "docs/adr/0003-x.md:3: doc-link: gone.md does not resolve to a file"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeTree(t, map[string]string{"a/a_test.go": testSource, tc.path: tc.src})
			code, out, _ := runCheck(t, root)
			if code != 1 || out != tc.want+"\n" {
				t.Fatalf("code = %d, stdout = %q; want exit 1 with %q", code, out, tc.want)
			}
		})
	}
}

func TestNotesSize(t *testing.T) {
	small := writeTree(t, map[string]string{"a/a_test.go": testSource, "NOTES.md": strings.Repeat("x", notesLimitBytes)})
	if code, out, errOut := runCheck(t, small); code != 0 {
		t.Fatalf("NOTES.md at the limit: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	large := writeTree(t, map[string]string{"a/a_test.go": testSource, "NOTES.md": strings.Repeat("x", notesLimitBytes+1)})
	code, out, _ := runCheck(t, large)
	if want := "NOTES.md:1: notes-size: 16385 bytes exceed the limit of 16384"; code != 1 || !strings.HasPrefix(out, want) {
		t.Fatalf("code = %d, stdout = %q; want exit 1 with prefix %q", code, out, want)
	}
	nested := writeTree(t, map[string]string{"a/a_test.go": testSource, "docs/NOTES.md": strings.Repeat("x", notesLimitBytes+1)})
	if code, out, _ := runCheck(t, nested); code != 0 {
		t.Fatalf("a nested NOTES.md: code = %d, stdout = %q", code, out)
	}
}
