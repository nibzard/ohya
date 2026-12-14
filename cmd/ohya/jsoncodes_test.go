package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var adrCodeToken = regexp.MustCompile("`([a-z_]+)`")

func TestEveryErrorCodeHasARowInTheADR(t *testing.T) {
	codes := map[string]bool{}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(entry fs.FileInfo) bool {
		return strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					if calledName(node.Fun) == "classify" && len(node.Args) > 1 {
						addCodeLiteral(codes, node.Args[1])
					}
				case *ast.CompositeLit:
					if calledName(node.Type) == "jsonError" {
						for _, elt := range node.Elts {
							if kv, ok := elt.(*ast.KeyValueExpr); ok && calledName(kv.Key) == "Code" {
								addCodeLiteral(codes, kv.Value)
							}
						}
					}
				case *ast.FuncDecl:
					if node.Name.Name != "jsonClassOf" || node.Body == nil {
						return true
					}
					ast.Inspect(node.Body, func(m ast.Node) bool {
						if ret, ok := m.(*ast.ReturnStmt); ok && len(ret.Results) > 1 {
							addCodeLiteral(codes, ret.Results[0])
						}
						return true
					})
					return false
				}
				return true
			})
		}
	}
	if !codes["internal_error"] || !codes["database_open_failed"] {
		t.Fatalf("the scan of the sources found %d codes and not the codes of jsonout.go; it reads the wrong files", len(codes))
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "adr", "0005-json-output.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 || !strings.HasPrefix(cells[1], " `") {
			continue
		}
		for _, token := range adrCodeToken.FindAllStringSubmatch(cells[1], -1) {
			rows[token[1]] = true
		}
	}
	var missing []string
	for code := range codes {
		if !rows[code] {
			missing = append(missing, code)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("codes without a row in the error table of docs/adr/0005-json-output.md: %s; add the row in the commit that adds the code",
			strings.Join(missing, ", "))
	}
}

func calledName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func addCodeLiteral(codes map[string]bool, expr ast.Expr) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return
	}
	code, err := strconv.Unquote(lit.Value)
	if err != nil {
		return
	}
	codes[code] = true
}
