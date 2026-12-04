package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var allowedDirectDeps = map[string]bool{
	"github.com/klauspost/compress":          true,
	"github.com/mattn/go-sqlite3":            true,
	"github.com/modelcontextprotocol/go-sdk": true,
	"github.com/pelletier/go-toml/v2":        true,
	"github.com/tailscale/tailcat":           true,
	"golang.org/x/sys":                       true,
	"golang.org/x/term":                      true,
	"tailscale.com":                          true,
}

var parserPackages = []string{
	"internal/claudecode",
	"internal/codex",
	"internal/pi",
	"internal/antigravity",
	"internal/opencode",
}

var leafPackages = map[string]bool{
	"internal/buildinfo":   true,
	"internal/durablefile": true,
	"internal/secrets":     true,
	"internal/observe":     true,
	"internal/workspace":   true,
	"internal/transport":   true,
}

var testOnlyPackages = map[string]bool{
	"internal/fixgen":               true,
	"internal/recalleval":           true,
	"internal/observe/observertest": true,
}

var cryptoRandPackages = map[string]bool{
	"internal/device":            true,
	"internal/watch":             true,
	"internal/registry":          true,
	"internal/observe":           true,
	"internal/install":           true,
	"internal/setup":             true,
	"internal/transport/address": true,
}

var cmdOhyaExternalAllowlist = map[string]bool{
	"github.com/mattn/go-sqlite3": true,
	"golang.org/x/term":           true,
	"tailscale.com/tailcfg":       true,
}

var forbiddenInternalImports = map[string]map[string]bool{
	"internal/hubsync": {
		"internal/transport":         true,
		"internal/transport/address": true,
	},
	"internal/uploader": {
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/store":             true,
		"internal/registry":          true,
		"internal/mcpserver":         true,
		"internal/setup":             true,
		"internal/install":           true,
		"internal/claudecode":        true,
		"internal/codex":             true,
		"internal/pi":                true,
		"internal/antigravity":       true,
		"internal/opencode":          true,
	},
	"internal/store": {
		"internal/events":            true,
		"internal/claudecode":        true,
		"internal/codex":             true,
		"internal/pi":                true,
		"internal/antigravity":       true,
		"internal/opencode":          true,
		"internal/registry":          true,
		"internal/hubsync":           true,
		"internal/uploader":          true,
		"internal/mcpserver":         true,
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/setup":             true,
		"internal/install":           true,
		"internal/watch":             true,
	},
	"internal/registry": {
		"internal/store":             true,
		"internal/mcpserver":         true,
		"internal/uploader":          true,
		"internal/watch":             true,
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/events":            true,
		"internal/setup":             true,
		"internal/install":           true,
	},
	"internal/mcpserver": {
		"internal/registry":          true,
		"internal/hubsync":           true,
		"internal/uploader":          true,
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/watch":             true,
		"internal/setup":             true,
		"internal/install":           true,
	},
	"internal/setup": {
		"internal/hubsync":           true,
		"internal/uploader":          true,
		"internal/watch":             true,
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/claudecode":        true,
		"internal/codex":             true,
		"internal/pi":                true,
		"internal/antigravity":       true,
		"internal/opencode":          true,
	},
	"internal/install": {
		"internal/setup":             true,
		"internal/store":             true,
		"internal/registry":          true,
		"internal/hubsync":           true,
		"internal/mcpserver":         true,
		"internal/transport":         true,
		"internal/transport/address": true,
	},
	"internal/events": {
		"internal/hubsync":           true,
		"internal/uploader":          true,
		"internal/watch":             true,
		"internal/registry":          true,
		"internal/transport":         true,
		"internal/transport/address": true,
		"internal/setup":             true,
		"internal/install":           true,
		"internal/mcpserver":         true,
	},
}

var (
	migrationNameRE     = regexp.MustCompile(`^([0-9]{3})_([a-z0-9]+(?:_[a-z0-9]+)*)\.sql$`)
	sqlPragmaRE         = regexp.MustCompile(`(?i)\bPRAGMA\b`)
	eventsTextUpdateRE  = regexp.MustCompile(`(?is)\bUPDATE\s+events\b.*\btext\s*=`)
	swiftForbiddenRE    = regexp.MustCompile(`\bimport\s+(SQLite3|GRDB)\b|hub\.db|registry\.db|credential\.json`)
	tlcVersionRE        = regexp.MustCompile(`(?m)^TLA_VERSION=([0-9A-Za-z._-]+)\s*$`)
	tlcNetworkRE        = regexp.MustCompile(`(?i)\b(curl|wget)\b|https?://`)
	uriSchemeRE         = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	sqlBlockCommentRE   = regexp.MustCompile(`(?s)/\*.*?\*/`)
	sqlLineCommentRE    = regexp.MustCompile(`(?m)--[^\n]*`)
	swiftLineCommentRE  = regexp.MustCompile(`(?m)//[^\n]*`)
	swiftBlockCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

type violation struct {
	Rule    string
	Path    string
	Line    int
	Message string
}

func (v violation) String() string {
	if v.Line > 0 {
		return fmt.Sprintf("%s:%d: [%s] %s", v.Path, v.Line, v.Rule, v.Message)
	}
	return fmt.Sprintf("%s: [%s] %s", v.Path, v.Rule, v.Message)
}

type parsedGoFile struct {
	rel     string
	pkgDir  string
	isTest  bool
	fset    *token.FileSet
	astFile *ast.File
	src     []byte
}

func main() {
	root := "."
	if len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: archcheck [root]")
		os.Exit(2)
	}
	if len(os.Args) == 2 {
		root = os.Args[1]
	}
	os.Exit(run(root, os.Stdout, os.Stderr))
}

func run(root string, stdout, stderr io.Writer) int {
	violations, err := checkRepo(root)
	if err != nil {
		fmt.Fprintln(stderr, "archcheck:", err)
		return 2
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Path != violations[j].Path {
			return violations[i].Path < violations[j].Path
		}
		if violations[i].Line != violations[j].Line {
			return violations[i].Line < violations[j].Line
		}
		if violations[i].Rule != violations[j].Rule {
			return violations[i].Rule < violations[j].Rule
		}
		return violations[i].Message < violations[j].Message
	})
	for _, v := range violations {
		fmt.Fprintln(stdout, v.String())
	}
	if len(violations) > 0 {
		return 1
	}
	return 0
}

func checkRepo(root string) ([]violation, error) {
	modPath, modViolations, err := checkGoMod(root)
	if err != nil {
		return nil, err
	}
	var all []violation
	all = append(all, modViolations...)

	files, err := parseGoFiles(root)
	if err != nil {
		return nil, err
	}

	all = append(all, checkGoBoundaries(modPath, files)...)
	all = append(all, checkParserContracts(files)...)
	all = append(all, checkMigrations(root)...)
	all = append(all, checkSwiftBoundaries(root)...)
	all = append(all, checkTLCVendoring(root)...)
	all = append(all, checkMarkdownLinks(root)...)
	all = append(all, checkClaudeDelegation(root)...)

	return all, nil
}

func checkGoMod(root string) (string, []violation, error) {
	path := filepath.Join(root, "go.mod")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var modPath string
	var violations []violation
	inRequire := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	lineNum := 0
	for sc.Scan() {
		lineNum++
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if strings.HasPrefix(trimmed, "module ") {
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				modPath = fields[1]
			}
			continue
		}
		if strings.HasPrefix(trimmed, "require (") || trimmed == "require(" {
			inRequire = true
			continue
		}
		if inRequire {
			if trimmed == ")" {
				inRequire = false
				continue
			}
			if isIndirectRequire(raw) {
				continue
			}
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 {
				dep := fields[0]
				if !allowedDirectDeps[dep] {
					violations = append(violations, violation{
						Rule:    "go-mod-allowlist",
						Path:    "go.mod",
						Line:    lineNum,
						Message: fmt.Sprintf("unapproved direct dependency %q", dep),
					})
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "require ") {
			if isIndirectRequire(raw) {
				continue
			}
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 {
				dep := fields[1]
				if !allowedDirectDeps[dep] {
					violations = append(violations, violation{
						Rule:    "go-mod-allowlist",
						Path:    "go.mod",
						Line:    lineNum,
						Message: fmt.Sprintf("unapproved direct dependency %q", dep),
					})
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", nil, err
	}
	if modPath == "" {
		return "", nil, errors.New("go.mod missing module directive")
	}
	return modPath, violations, nil
}

func isIndirectRequire(line string) bool {
	idx := strings.Index(line, "//")
	if idx < 0 {
		return false
	}
	return strings.Contains(strings.ToLower(line[idx:]), "indirect")
}

func parseGoFiles(root string) ([]parsedGoFile, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skippedGoDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	files := make([]parsedGoFile, 0, len(paths))
	for _, path := range paths {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		astFile, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		pkgDir := filepath.ToSlash(filepath.Dir(rel))
		files = append(files, parsedGoFile{
			rel:     rel,
			pkgDir:  pkgDir,
			isTest:  strings.HasSuffix(rel, "_test.go"),
			fset:    fset,
			astFile: astFile,
			src:     src,
		})
	}
	return files, nil
}

func skippedGoDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor"
}

func checkGoBoundaries(modPath string, files []parsedGoFile) []violation {
	var violations []violation
	modPrefix := modPath + "/"

	for _, f := range files {
		if f.isTest {
			continue
		}
		for _, impSpec := range f.astFile.Imports {
			imp, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil {
				continue
			}
			line := f.fset.Position(impSpec.Pos()).Line
			relImp, isInternal := strings.CutPrefix(imp, modPrefix)

			violations = append(violations, checkImportRules(f, line, imp, relImp, isInternal)...)
		}

		if f.pkgDir == "internal/device" || f.pkgDir == "internal/watch" || f.pkgDir == "internal/transport/address" {
			violations = append(violations, checkForbiddenOSCalls(f, true, true)...)
		}
		if f.pkgDir == "internal/install" || f.pkgDir == "internal/setup" {
			violations = append(violations, checkForbiddenOSCalls(f, true, false)...)
		}
		if f.pkgDir == "internal/store" && f.rel != "internal/store/rederive.go" {
			violations = append(violations, checkNoEventsTextUpdate(f)...)
		}
	}
	return violations
}

func checkImportRules(f parsedGoFile, line int, imp, relImp string, isInternal bool) []violation {
	var out []violation
	add := func(rule, msg string) {
		out = append(out, violation{Rule: rule, Path: f.rel, Line: line, Message: msg})
	}

	if imp == "github.com/tailscale/tailcat" || strings.HasPrefix(imp, "github.com/tailscale/tailcat/") ||
		imp == "tailscale.com" || strings.HasPrefix(imp, "tailscale.com/") {
		allowed := f.pkgDir == "internal/transport/address" ||
			(f.rel == "cmd/ohya/serve.go" && imp == "tailscale.com/tailcfg")
		if !allowed {
			add("transport-isolation", fmt.Sprintf("forbidden Tailcat/Tailscale import %q outside internal/transport/address", imp))
		}
	}

	if imp == "github.com/modelcontextprotocol/go-sdk" || strings.HasPrefix(imp, "github.com/modelcontextprotocol/go-sdk/") {
		if imp != "github.com/modelcontextprotocol/go-sdk/mcp" {
			add("dep-isolation", fmt.Sprintf("forbidden MCP SDK subpackage %q", imp))
		} else {
			allowed := f.pkgDir == "internal/mcpserver" ||
				f.pkgDir == "internal/setup" ||
				f.pkgDir == "cmd/memory-e2e" ||
				f.pkgDir == "cmd/recall-bench"
			if !allowed {
				add("dep-isolation", fmt.Sprintf("forbidden MCP SDK import %q in %s", imp, f.pkgDir))
			}
		}
	}

	if imp == "github.com/klauspost/compress" || strings.HasPrefix(imp, "github.com/klauspost/compress/") {
		allowed := f.pkgDir == "internal/hubsync" ||
			f.pkgDir == "internal/setup" ||
			strings.HasPrefix(f.pkgDir, "perf/")
		if !allowed {
			add("dep-isolation", fmt.Sprintf("forbidden compress import %q in %s", imp, f.pkgDir))
		}
	}

	if imp == "github.com/pelletier/go-toml/v2" || strings.HasPrefix(imp, "github.com/pelletier/go-toml/v2/") {
		if f.pkgDir != "internal/setup" {
			add("dep-isolation", fmt.Sprintf("forbidden TOML import %q outside internal/setup", imp))
		}
	}

	if imp == "github.com/mattn/go-sqlite3" {
		allowed := f.pkgDir == "internal/store" ||
			f.pkgDir == "internal/registry" ||
			f.pkgDir == "internal/mcpserver" ||
			f.rel == "internal/opencode/export.go" ||
			f.rel == "cmd/ohya/antigravity_workspace.go" ||
			strings.HasPrefix(f.pkgDir, "perf/")
		if !allowed {
			add("sqlite-ownership", fmt.Sprintf("forbidden go-sqlite3 import in %s", f.rel))
		}
	}

	if imp == "database/sql" || imp == "database/sql/driver" {
		allowed := f.pkgDir == "internal/store" ||
			f.pkgDir == "internal/registry" ||
			f.pkgDir == "internal/mcpserver" ||
			f.rel == "internal/opencode/export.go" ||
			f.rel == "cmd/ohya/antigravity_workspace.go" ||
			f.rel == "cmd/ohya/usage.go" ||
			f.rel == "cmd/ohya/secrets.go" ||
			strings.HasPrefix(f.pkgDir, "perf/")
		if !allowed {
			add("sqlite-ownership", fmt.Sprintf("forbidden %q import in %s", imp, f.rel))
		}
	}

	if isPureParserFile(f) {
		if imp == "os" || imp == "io/fs" || imp == "net" || imp == "net/http" || imp == "os/exec" ||
			imp == "database/sql" || imp == "github.com/mattn/go-sqlite3" {
			add("parser-purity", fmt.Sprintf("pure parser must not import %q", imp))
		}
		if isInternal {
			allowed := f.pkgDir == "internal/codex" && relImp == "internal/workspace"
			if !allowed {
				add("parser-purity", fmt.Sprintf("pure parser must not import internal package %q", relImp))
			}
		}
	}

	if f.pkgDir == "internal/events" {
		if imp == "os" || imp == "io/fs" || imp == "net" || imp == "net/http" || imp == "os/exec" ||
			imp == "database/sql" || imp == "github.com/mattn/go-sqlite3" {
			add("parser-purity", fmt.Sprintf("internal/events must not import %q", imp))
		}
	}

	if isInternal {
		if forbidden, ok := forbiddenInternalImports[f.pkgDir]; ok && forbidden[relImp] {
			add("package-boundary", fmt.Sprintf("%s must not import %s", f.pkgDir, relImp))
		}
		if leafPackages[f.pkgDir] && strings.HasPrefix(relImp, "internal/") {
			add("leaf-purity", fmt.Sprintf("leaf package %s must not import %s", f.pkgDir, relImp))
		}
		if testOnlyPackages[relImp] && (strings.HasPrefix(f.pkgDir, "internal/") || strings.HasPrefix(f.pkgDir, "cmd/")) {
			if !(f.pkgDir == "cmd/genfixture" && relImp == "internal/fixgen") {
				add("test-helper-isolation", fmt.Sprintf("non-test code in %s must not import test helper %s", f.pkgDir, relImp))
			}
		}
	} else {
		if leafPackages[f.pkgDir] && isExternalImport(imp) {
			add("leaf-purity", fmt.Sprintf("leaf package %s must remain stdlib-only (found %q)", f.pkgDir, imp))
		}
		if f.pkgDir == "cmd/ohya" && isExternalImport(imp) && !cmdOhyaExternalAllowlist[imp] {
			add("cli-flag-discipline", fmt.Sprintf("cmd/ohya must not import external package %q (use stdlib flag)", imp))
		}
	}

	if cryptoRandPackages[f.pkgDir] && (imp == "math/rand" || imp == "math/rand/v2") {
		add("crypto-rand", fmt.Sprintf("%s must use crypto/rand, not %q", f.pkgDir, imp))
	}

	return out
}

func isPureParserFile(f parsedGoFile) bool {
	switch f.pkgDir {
	case "internal/claudecode", "internal/codex", "internal/pi", "internal/antigravity":
		return true
	case "internal/opencode":
		return f.rel == "internal/opencode/parser.go"
	default:
		return false
	}
}

func isExternalImport(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return strings.Contains(first, ".")
}

func checkForbiddenOSCalls(f parsedGoFile, forbidWriteFile, forbidRename bool) []violation {
	osAliases := map[string]bool{}
	for _, imp := range f.astFile.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "os" {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name != "_" && imp.Name.Name != "." {
				osAliases[imp.Name.Name] = true
			}
		} else {
			osAliases["os"] = true
		}
	}
	if len(osAliases) == 0 {
		return nil
	}
	var out []violation
	ast.Inspect(f.astFile, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || !osAliases[ident.Name] {
			return true
		}
		if forbidWriteFile && sel.Sel.Name == "WriteFile" {
			out = append(out, violation{
				Rule:    "durable-writes",
				Path:    f.rel,
				Line:    f.fset.Position(call.Pos()).Line,
				Message: "direct os.WriteFile forbidden; use internal/durablefile.Write",
			})
		}
		if forbidRename && sel.Sel.Name == "Rename" {
			out = append(out, violation{
				Rule:    "durable-writes",
				Path:    f.rel,
				Line:    f.fset.Position(call.Pos()).Line,
				Message: "direct os.Rename forbidden; use internal/durablefile.Write",
			})
		}
		return true
	})
	return out
}

func checkNoEventsTextUpdate(f parsedGoFile) []violation {
	var out []violation
	ast.Inspect(f.astFile, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if eventsTextUpdateRE.MatchString(val) {
			out = append(out, violation{
				Rule:    "events-text-immutable",
				Path:    f.rel,
				Line:    f.fset.Position(lit.Pos()).Line,
				Message: "UPDATE events SET text is only permitted inside internal/store/rederive.go",
			})
		}
		return true
	})
	return out
}

func checkParserContracts(files []parsedGoFile) []violation {
	type contract struct {
		present               bool
		hasOutputVersion      bool
		outputVersionPositive bool
		hasAgentName          bool
		hasDefaultMaxRecord   bool
		hasParseFunc          bool
		hasFuzzTarget         bool
	}
	byPkg := map[string]*contract{}
	for _, pkg := range parserPackages {
		byPkg[pkg] = &contract{}
	}

	for _, f := range files {
		c, ok := byPkg[f.pkgDir]
		if !ok {
			continue
		}
		c.present = true
		for _, decl := range f.astFile.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if f.isTest || d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						switch name.Name {
						case "OutputVersion":
							c.hasOutputVersion = true
							if i < len(vs.Values) {
								if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.INT {
									if v, err := strconv.Atoi(lit.Value); err == nil && v >= 1 {
										c.outputVersionPositive = true
									}
								}
							}
						case "AgentName":
							c.hasAgentName = true
						case "DefaultMaxRecordBytes":
							c.hasDefaultMaxRecord = true
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv != nil {
					continue
				}
				if !f.isTest && d.Name.Name == "Parse" {
					c.hasParseFunc = true
				}
				if f.isTest && isFuzzFunc(d) {
					c.hasFuzzTarget = true
				}
			}
		}
	}

	var out []violation
	for _, pkg := range parserPackages {
		c := byPkg[pkg]
		if !c.present {
			continue
		}
		if !c.hasOutputVersion || !c.outputVersionPositive {
			out = append(out, violation{
				Rule:    "parser-contract",
				Path:    pkg,
				Message: "parser package must export const OutputVersion >= 1",
			})
		}
		if !c.hasAgentName {
			out = append(out, violation{
				Rule:    "parser-contract",
				Path:    pkg,
				Message: "parser package must export const AgentName",
			})
		}
		if !c.hasDefaultMaxRecord {
			out = append(out, violation{
				Rule:    "parser-contract",
				Path:    pkg,
				Message: "parser package must export const DefaultMaxRecordBytes",
			})
		}
		if !c.hasParseFunc {
			out = append(out, violation{
				Rule:    "parser-contract",
				Path:    pkg,
				Message: "parser package must export func Parse",
			})
		}
		if !c.hasFuzzTarget {
			out = append(out, violation{
				Rule:    "parser-fuzz",
				Path:    pkg,
				Message: "parser package must define at least one Fuzz*(f *testing.F) test",
			})
		}
	}
	return out
}

func isFuzzFunc(fn *ast.FuncDecl) bool {
	if !strings.HasPrefix(fn.Name.Name, "Fuzz") || fn.Type.Params == nil {
		return false
	}
	totalParams := 0
	var paramType ast.Expr
	for _, field := range fn.Type.Params.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		totalParams += n
		paramType = field.Type
	}
	if totalParams != 1 {
		return false
	}
	star, ok := paramType.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == "testing" && sel.Sel.Name == "F"
}

func checkMigrations(root string) []violation {
	dir := filepath.Join(root, "internal", "store", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return []violation{{Rule: "migrations", Path: "internal/store/migrations", Message: err.Error()}}
	}

	var out []violation
	type mig struct {
		num  int
		name string
	}
	var migs []mig

	for _, e := range entries {
		name := e.Name()
		rel := "internal/store/migrations/" + name
		if e.IsDir() {
			out = append(out, violation{Rule: "migrations", Path: rel, Message: "unexpected subdirectory in migrations"})
			continue
		}
		parts := migrationNameRE.FindStringSubmatch(name)
		if parts == nil {
			out = append(out, violation{Rule: "migrations", Path: rel, Message: "migration filename must match NNN_name.sql"})
			continue
		}
		num, err := strconv.Atoi(parts[1])
		if err != nil {
			out = append(out, violation{Rule: "migrations", Path: rel, Message: "invalid migration number"})
			continue
		}
		migs = append(migs, mig{num: num, name: name})

		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			out = append(out, violation{Rule: "migrations", Path: rel, Message: err.Error()})
			continue
		}
		stripped := stripSQLComments(string(data))
		if sqlPragmaRE.MatchString(stripped) {
			out = append(out, violation{
				Rule:    "migrations",
				Path:    rel,
				Message: "migration SQL must not contain PRAGMA statements (configure pragmas in internal/store)",
			})
		}
	}

	sort.Slice(migs, func(i, j int) bool {
		if migs[i].num != migs[j].num {
			return migs[i].num < migs[j].num
		}
		return migs[i].name < migs[j].name
	})
	if len(migs) == 0 {
		out = append(out, violation{Rule: "migrations", Path: "internal/store/migrations", Message: "no migrations found"})
	} else {
		seen := map[int]string{}
		want := 1
		for _, m := range migs {
			if prev, dup := seen[m.num]; dup {
				out = append(out, violation{
					Rule:    "migrations",
					Path:    "internal/store/migrations/" + m.name,
					Message: fmt.Sprintf("duplicate migration version %03d (conflicts with %s)", m.num, prev),
				})
				continue
			}
			seen[m.num] = m.name
			if m.num != want {
				out = append(out, violation{
					Rule:    "migrations",
					Path:    "internal/store/migrations/" + m.name,
					Message: fmt.Sprintf("non-sequential migration version %03d (expected %03d)", m.num, want),
				})
				break
			}
			want++
		}
	}

	migrateFile := filepath.Join(root, "internal", "store", "migrate.go")
	data, err := os.ReadFile(migrateFile)
	if err != nil {
		out = append(out, violation{Rule: "migrations", Path: "internal/store/migrate.go", Message: "missing internal/store/migrate.go"})
	} else if !bytes.Contains(data, []byte("//go:embed migrations/*.sql")) {
		out = append(out, violation{
			Rule:    "migrations",
			Path:    "internal/store/migrate.go",
			Message: "migrate.go must retain //go:embed migrations/*.sql",
		})
	}
	return out
}

func stripSQLComments(s string) string {
	s = sqlBlockCommentRE.ReplaceAllString(s, " ")
	s = sqlLineCommentRE.ReplaceAllString(s, " ")
	return s
}

func checkSwiftBoundaries(root string) []violation {
	var out []violation
	pkgPath := filepath.Join(root, "macos", "OhyaMenuBar", "Package.swift")
	if data, err := os.ReadFile(pkgPath); err == nil {
		cleaned := stripSwiftComments(string(data))
		if strings.Contains(cleaned, ".package(") {
			out = append(out, violation{
				Rule:    "swift-boundaries",
				Path:    "macos/OhyaMenuBar/Package.swift",
				Message: "Package.swift must declare zero external SwiftPM package dependencies",
			})
		}
	}

	sourcesDir := filepath.Join(root, "macos", "OhyaMenuBar", "Sources")
	if _, err := os.Stat(sourcesDir); err != nil {
		return out
	}
	_ = filepath.WalkDir(sourcesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".swift") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		cleaned := stripSwiftComments(string(data))
		if m := swiftForbiddenRE.FindString(cleaned); m != "" {
			out = append(out, violation{
				Rule:    "swift-boundaries",
				Path:    rel,
				Message: fmt.Sprintf("Swift companion must not import SQLite/GRDB or access hub files directly (found %q)", m),
			})
		}
		return nil
	})
	return out
}

func stripSwiftComments(s string) string {
	s = swiftBlockCommentRE.ReplaceAllString(s, " ")
	s = swiftLineCommentRE.ReplaceAllString(s, " ")
	return s
}

func checkTLCVendoring(root string) []violation {
	scriptPath := filepath.Join(root, "tla", "run-tlc.sh")
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		return nil
	}
	var out []violation
	content := string(data)
	if m := tlcNetworkRE.FindString(content); m != "" {
		out = append(out, violation{
			Rule:    "tlc-vendoring",
			Path:    "tla/run-tlc.sh",
			Message: fmt.Sprintf("tla/run-tlc.sh must stay offline (found %q)", m),
		})
	}
	match := tlcVersionRE.FindStringSubmatch(content)
	if match == nil {
		out = append(out, violation{
			Rule:    "tlc-vendoring",
			Path:    "tla/run-tlc.sh",
			Message: "tla/run-tlc.sh must pin TLA_VERSION",
		})
		return out
	}
	jarRel := fmt.Sprintf("tla/vendor/tla2tools-%s.jar", match[1])
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(jarRel))); err != nil {
		out = append(out, violation{
			Rule:    "tlc-vendoring",
			Path:    jarRel,
			Message: "vendored TLC jar referenced by tla/run-tlc.sh is missing",
		})
	}
	return out
}

func checkMarkdownLinks(root string) []violation {
	var out []violation
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (name == ".git" || name == "vendor" || name == "node_modules" || name == "recall-runs") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		out = append(out, checkMarkdownFileLinks(root, filepath.Dir(path), rel, string(data))...)
		return nil
	})
	return out
}

func checkMarkdownFileLinks(root, fileDir, rel, content string) []violation {
	var out []violation
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	lines := strings.Split(content, "\n")
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if ch, n := fencePrefix(trimmed); n >= 3 {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				continue
			}
		}
		if inFence {
			continue
		}
		cleaned := stripInlineCode(line)
		for _, target := range extractMarkdownLinkTargets(cleaned) {
			if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "/") || uriSchemeRE.MatchString(target) {
				continue
			}
			filePart := target
			if idx := strings.IndexAny(filePart, "#?"); idx >= 0 {
				filePart = filePart[:idx]
			}
			if filePart == "" {
				continue
			}
			resolved := filepath.Join(fileDir, filepath.FromSlash(filePart))
			if _, err := os.Stat(resolved); err != nil {
				out = append(out, violation{
					Rule:    "markdown-links",
					Path:    rel,
					Line:    i + 1,
					Message: fmt.Sprintf("broken relative link %q", target),
				})
			}
		}
	}
	return out
}

func fencePrefix(s string) (byte, int) {
	if len(s) < 3 {
		return 0, 0
	}
	ch := s[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	return ch, n
}

func stripInlineCode(line string) string {
	var b strings.Builder
	i := 0
	for i < len(line) {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		ticks := 0
		for i+ticks < len(line) && line[i+ticks] == '`' {
			ticks++
		}
		closeIdx := strings.Index(line[i+ticks:], strings.Repeat("`", ticks))
		if closeIdx < 0 {
			b.WriteString(line[i : i+ticks])
			i += ticks
			continue
		}
		i += ticks + closeIdx + ticks
	}
	return b.String()
}

func extractMarkdownLinkTargets(line string) []string {
	var targets []string
	i := 0
	for i < len(line) {
		openBracket := strings.IndexByte(line[i:], '[')
		if openBracket < 0 {
			break
		}
		pos := i + openBracket + 1
		depth := 1
		for pos < len(line) && depth > 0 {
			switch line[pos] {
			case '\\':
				pos += 2
				continue
			case '[':
				depth++
			case ']':
				depth--
			}
			pos++
		}
		if depth != 0 || pos >= len(line) || line[pos] != '(' {
			i = i + openBracket + 1
			continue
		}
		pos++
		start := pos
		parenDepth := 1
		for pos < len(line) && parenDepth > 0 {
			switch line[pos] {
			case '\\':
				pos += 2
				continue
			case '(':
				parenDepth++
			case ')':
				parenDepth--
			}
			pos++
		}
		if parenDepth != 0 {
			i = start
			continue
		}
		raw := strings.TrimSpace(line[start : pos-1])
		if strings.HasPrefix(raw, "<") {
			if end := strings.IndexByte(raw, '>'); end > 1 {
				raw = raw[1:end]
			}
		} else if fields := strings.Fields(raw); len(fields) > 0 {
			raw = fields[0]
		}
		targets = append(targets, raw)
		i = pos
	}
	return targets
}

func checkClaudeDelegation(root string) []violation {
	var out []violation
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err != nil {
		out = append(out, violation{
			Rule:    "claude-delegation",
			Path:    "AGENTS.md",
			Message: "AGENTS.md must exist",
		})
	}
	data, err := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if err != nil {
		out = append(out, violation{
			Rule:    "claude-delegation",
			Path:    "CLAUDE.md",
			Message: "CLAUDE.md must exist and delegate to @AGENTS.md",
		})
		return out
	}
	if strings.TrimSpace(string(data)) != "@AGENTS.md" {
		out = append(out, violation{
			Rule:    "claude-delegation",
			Path:    "CLAUDE.md",
			Message: "CLAUDE.md must contain only @AGENTS.md",
		})
	}
	return out
}
