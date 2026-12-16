package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type finding struct {
	Path    string
	Line    int
	Rule    string
	Message string
}

type goFile struct {
	Path string
	Fset *token.FileSet
	AST  *ast.File
}

var homeFuncs = map[string]bool{"UserHomeDir": true, "UserConfigDir": true, "UserCacheDir": true}

var homeEnvFuncs = map[string]bool{"Getenv": true, "LookupEnv": true}

const notesLimitBytes = 16 << 10

var historyDocuments = map[string]bool{"NOTES.md": true, "learnings.md": true, "brainstorm.md": true}

var (
	codeSpan       = regexp.MustCompile("`[^`\n]+`")
	markdownLink   = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	urlScheme      = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	testName       = regexp.MustCompile(`\b(?:Test|Fuzz|Benchmark)[A-Z][A-Za-z0-9_]*`)
	datedName      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
	closedADRState = regexp.MustCompile(`(?m)^Status: (superseded|rejected)`)
)

func main() {
	root := "."
	if len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: repocheck [root]")
		os.Exit(2)
	}
	if len(os.Args) == 2 {
		root = os.Args[1]
	}
	os.Exit(run(root, os.Stdout, os.Stderr))
}

func run(root string, stdout, stderr io.Writer) int {
	findings, err := check(root)
	if err != nil {
		fmt.Fprintln(stderr, "repocheck:", err)
		return 2
	}
	for _, f := range findings {
		fmt.Fprintf(stdout, "%s:%d: %s: %s\n", f.Path, f.Line, f.Rule, f.Message)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func check(root string) ([]finding, error) {
	files, err := parseGoFiles(root)
	if err != nil {
		return nil, err
	}
	docs, err := markdownFiles(root)
	if err != nil {
		return nil, err
	}
	tests := testFunctions(files)
	var findings []finding
	for _, file := range files {
		findings = append(findings, homeResolution(file)...)
	}
	for _, doc := range docs {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(doc)))
		if err != nil {
			return nil, err
		}
		if doc == "NOTES.md" && len(src) > notesLimitBytes {
			findings = append(findings, finding{Path: doc, Line: 1, Rule: "notes-size", Message: fmt.Sprintf("%d bytes exceed the limit of %d; delete resolved bullets and move durable facts into the documentation", len(src), notesLimitBytes)})
		}
		findings = append(findings, docLinks(root, doc, src)...)
		if !historyDocument(doc, src) {
			findings = append(findings, docTestNames(doc, src, tests)...)
		}
	}
	return findings, nil
}

func markdownFiles(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.md").Output()
	if err != nil {
		return nil, fmt.Errorf("list Markdown files: %w", err)
	}
	var docs []string
	for _, name := range bytes.Split(out, []byte{0}) {
		if len(name) > 0 && !strings.HasPrefix(string(name), "audit/") {
			docs = append(docs, string(name))
		}
	}
	sort.Strings(docs)
	return docs, nil
}

func testFunctions(files []goFile) map[string]bool {
	names := map[string]bool{}
	for _, file := range files {
		if !strings.HasSuffix(file.Path, "_test.go") {
			continue
		}
		for _, decl := range file.AST.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && testName.MatchString(fn.Name.Name) {
				names[fn.Name.Name] = true
			}
		}
	}
	return names
}

func historyDocument(doc string, src []byte) bool {
	if historyDocuments[doc] || datedName.MatchString(path.Base(doc)) {
		return true
	}
	return strings.HasPrefix(doc, "docs/adr/") && closedADRState.Match(src)
}

func docLinks(root, doc string, src []byte) []finding {
	var findings []finding
	for _, line := range proseLines(src) {
		for _, m := range markdownLink.FindAllStringSubmatch(line.Text, -1) {
			target := m[1]
			if urlScheme.MatchString(target) || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "/") {
				continue
			}
			target, _, _ = strings.Cut(target, "#")
			resolved := path.Join(path.Dir(doc), target)
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(resolved))); err != nil {
				findings = append(findings, finding{Path: doc, Line: line.Number, Rule: "doc-link", Message: m[1] + " does not resolve to a file"})
			}
		}
	}
	return findings
}

func docTestNames(doc string, src []byte, tests map[string]bool) []finding {
	var findings []finding
	for _, line := range codeLines(src) {
		for _, name := range testName.FindAllString(line.Text, -1) {
			if !tests[name] {
				findings = append(findings, finding{Path: doc, Line: line.Number, Rule: "doc-test-name", Message: name + " names no test function"})
			}
		}
	}
	return findings
}

type docLine struct {
	Number int
	Text   string
}

func proseLines(src []byte) []docLine {
	var lines []docLine
	for _, line := range splitLines(src) {
		if !line.Fenced {
			lines = append(lines, docLine{Number: line.Number, Text: codeSpan.ReplaceAllString(line.Text, "")})
		}
	}
	return lines
}

func codeLines(src []byte) []docLine {
	var lines []docLine
	for _, line := range splitLines(src) {
		if line.Fenced {
			lines = append(lines, docLine{Number: line.Number, Text: line.Text})
			continue
		}
		if spans := codeSpan.FindAllString(line.Text, -1); len(spans) > 0 {
			lines = append(lines, docLine{Number: line.Number, Text: strings.Join(spans, " ")})
		}
	}
	return lines
}

type markdownLine struct {
	Number int
	Text   string
	Fenced bool
}

func splitLines(src []byte) []markdownLine {
	var lines []markdownLine
	fenced := false
	for i, text := range strings.Split(string(src), "\n") {
		fence := strings.HasPrefix(strings.TrimSpace(text), "```")
		lines = append(lines, markdownLine{Number: i + 1, Text: text, Fenced: fenced || fence})
		if fence {
			fenced = !fenced
		}
	}
	return lines
}

func parseGoFiles(root string) ([]goFile, error) {
	var files []goFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skippedDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, goFile{Path: filepath.ToSlash(rel), Fset: fset, AST: parsed})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("no Go files found under " + root)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func skippedDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor"
}

func homeResolution(file goFile) []finding {
	if file.AST.Name.Name == "main" && !strings.HasSuffix(file.Path, "_test.go") {
		return nil
	}
	osName := importName(file.AST, "os")
	if osName == "" {
		return nil
	}
	var findings []finding
	ast.Inspect(file.AST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != osName {
			return true
		}
		if homeFuncs[sel.Sel.Name] || homeEnvFuncs[sel.Sel.Name] && len(call.Args) == 1 && isStringLiteral(call.Args[0], "HOME") {
			findings = append(findings, finding{
				Path:    file.Path,
				Line:    file.Fset.Position(call.Pos()).Line,
				Rule:    "home-resolution",
				Message: "os." + sel.Sel.Name + " outside a non-test file of package main; take the path as a parameter",
			})
		}
		return true
	})
	return findings
}

func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		value, err := strconv.Unquote(spec.Path.Value)
		if err != nil || value != path {
			continue
		}
		if spec.Name == nil {
			return filepath.Base(path)
		}
		return spec.Name.Name
	}
	return ""
}

func isStringLiteral(expr ast.Expr, want string) bool {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	value, err := strconv.Unquote(lit.Value)
	return err == nil && value == want
}
