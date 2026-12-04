package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeValidRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "go.mod", strings.Join([]string{
		"module example.com/ohya",
		"",
		"go 1.27.3",
		"",
		"require (",
		"\tgithub.com/klauspost/compress v1.20.0",
		"\tgithub.com/mattn/go-sqlite3 v1.14.53",
		"\tgithub.com/modelcontextprotocol/go-sdk v1.8.0",
		"\tgithub.com/pelletier/go-toml/v2 v2.4.3",
		"\tgithub.com/tailscale/tailcat v0.7.0",
		"\tgolang.org/x/sys v0.49.0",
		"\tgolang.org/x/term v0.47.0",
		"\ttailscale.com v1.104.4",
		")",
		"",
		"require (",
		"\texample.com/indirect/dep v0.1.0 // indirect",
		")",
		"",
	}, "\n"))
	writeFile(t, root, "AGENTS.md", "# Agents\nSee [README](README.md) and [external](https://example.com) and `/notes/x.md`.\n")
	writeFile(t, root, "CLAUDE.md", "@AGENTS.md\n")
	writeFile(t, root, "README.md", "# Repo\nSee [agents](AGENTS.md#agents) and `[broken](does-not-exist.md)`.\n```md\n[also-ignored](missing.md)\n```\n")
	writeFile(t, root, "cmd/ohya/main.go", "package main\n\nimport \"flag\"\n\nfunc main() { flag.Parse() }\n")
	writeFile(t, root, "cmd/ohya/serve.go", "package main\n\nimport _ \"tailscale.com/tailcfg\"\n")
	writeFile(t, root, "cmd/genfixture/main.go", "package main\n\nimport _ \"example.com/ohya/internal/fixgen\"\n")
	writeFile(t, root, "internal/fixgen/gen.go", "package fixgen\n")
	writeFile(t, root, "internal/workspace/ws.go", "package workspace\n")
	writeFile(t, root, "internal/secrets/secrets.go", "package secrets\n\nimport \"strings\"\n\nvar _ = strings.TrimSpace\n")
	writeFile(t, root, "internal/device/device.go", "package device\n\nimport _ \"crypto/rand\"\n")
	writeFile(t, root, "internal/store/migrate.go", "package store\n\nimport \"embed\"\n\n//go:embed migrations/*.sql\nvar migrationsFS embed.FS\n")
	writeFile(t, root, "internal/store/rederive.go", "package store\n\nconst q = \"UPDATE events SET text = ?\"\n")
	writeFile(t, root, "internal/store/migrations/001_initial.sql", "-- PRAGMA foreign_keys = ON;\nCREATE TABLE t (id INTEGER PRIMARY KEY);\n")
	writeFile(t, root, "internal/store/migrations/002_second.sql", "ALTER TABLE t ADD COLUMN name TEXT;\n")
	writeFile(t, root, "internal/transport/address/addr.go", "package address\n\nimport _ \"github.com/tailscale/tailcat\"\n")
	writeFile(t, root, "internal/opencode/export.go", "package opencode\n\nimport (\n\t\"database/sql\"\n\t_ \"github.com/mattn/go-sqlite3\"\n)\n\nvar _ *sql.DB\n")

	parsers := map[string]string{
		"claudecode":  "claude-code",
		"codex":       "codex",
		"pi":          "pi",
		"antigravity": "antigravity",
		"opencode":    "opencode",
	}
	for dir, agent := range parsers {
		extraImport := ""
		if dir == "codex" {
			extraImport = "\nimport _ \"example.com/ohya/internal/workspace\"\n"
		}
		writeFile(t, root, "internal/"+dir+"/parser.go", "package "+dir+"\n"+extraImport+
			"\nconst AgentName = \""+agent+"\"\nconst OutputVersion = 1\nconst DefaultMaxRecordBytes = 32 << 20\n\nfunc Parse(b []byte) {}\n")
		writeFile(t, root, "internal/"+dir+"/fuzz_test.go", "package "+dir+"\n\nimport \"testing\"\n\nfunc FuzzParse(f *testing.F) {}\n")
	}

	writeFile(t, root, "macos/OhyaMenuBar/Package.swift", "// swift-tools-version: 6.0\nimport PackageDescription\nlet package = Package(name: \"OhyaMenuBar\")\n")
	writeFile(t, root, "macos/OhyaMenuBar/Sources/App.swift", "// hub.db is never opened here\nimport Foundation\n")
	writeFile(t, root, "tla/run-tlc.sh", "#!/bin/sh\nTLA_VERSION=1.8.0\n")
	writeFile(t, root, "tla/vendor/tla2tools-1.8.0.jar", "jar")
	return root
}

func assertPasses(t *testing.T, root string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(root, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("archcheck returned %d (want 0)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
}

func assertFailsWith(t *testing.T, root, wantRule, wantSubstr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(root, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("archcheck returned %d (want 1)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "["+wantRule+"]") {
		t.Fatalf("output missing rule [%s]:\n%s", wantRule, out)
	}
	if wantSubstr != "" && !strings.Contains(out, wantSubstr) {
		t.Fatalf("output missing %q:\n%s", wantSubstr, out)
	}
}

func TestCurrentRepoPasses(t *testing.T) {
	assertPasses(t, filepath.Join("..", ".."))
}

func TestValidSyntheticRepoPasses(t *testing.T) {
	assertPasses(t, makeValidRepo(t))
}

func TestGoModAllowlistViolation(t *testing.T) {
	root := makeValidRepo(t)
	writeFile(t, root, "go.mod", "module example.com/ohya\n\ngo 1.27.3\n\nrequire github.com/spf13/cobra v1.9.0\n")
	assertFailsWith(t, root, "go-mod-allowlist", "github.com/spf13/cobra")
}

func TestTransportIsolationViolations(t *testing.T) {
	t.Run("tailcat outside transport/address", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/hubsync/bad.go", "package hubsync\n\nimport _ \"github.com/tailscale/tailcat\"\n")
		assertFailsWith(t, root, "transport-isolation", "tailcat")
	})
	t.Run("hubsync imports transport/address", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/hubsync/bad.go", "package hubsync\n\nimport _ \"example.com/ohya/internal/transport/address\"\n")
		assertFailsWith(t, root, "package-boundary", "internal/transport/address")
	})
	t.Run("tailscale.com outside serve.go", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "cmd/ohya/other.go", "package main\n\nimport _ \"tailscale.com/tailcfg\"\n")
		assertFailsWith(t, root, "transport-isolation", "tailscale.com/tailcfg")
	})
}

func TestDependencyIsolationViolations(t *testing.T) {
	t.Run("mcp sdk in store", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/bad.go", "package store\n\nimport _ \"github.com/modelcontextprotocol/go-sdk/mcp\"\n")
		assertFailsWith(t, root, "dep-isolation", "go-sdk/mcp")
	})
	t.Run("mcp jsonrpc forbidden", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/mcpserver/bad.go", "package mcpserver\n\nimport _ \"github.com/modelcontextprotocol/go-sdk/jsonrpc\"\n")
		assertFailsWith(t, root, "dep-isolation", "jsonrpc")
	})
	t.Run("zstd in store", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/bad.go", "package store\n\nimport _ \"github.com/klauspost/compress/zstd\"\n")
		assertFailsWith(t, root, "dep-isolation", "compress/zstd")
	})
	t.Run("toml outside setup", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/device/bad.go", "package device\n\nimport _ \"github.com/pelletier/go-toml/v2\"\n")
		assertFailsWith(t, root, "dep-isolation", "go-toml/v2")
	})
}

func TestSQLiteOwnershipViolations(t *testing.T) {
	t.Run("go-sqlite3 in hubsync", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/hubsync/bad.go", "package hubsync\n\nimport _ \"github.com/mattn/go-sqlite3\"\n")
		assertFailsWith(t, root, "sqlite-ownership", "go-sqlite3")
	})
	t.Run("database/sql in watch", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/watch/bad.go", "package watch\n\nimport _ \"database/sql\"\n")
		assertFailsWith(t, root, "sqlite-ownership", "database/sql")
	})
}

func TestParserPurityViolations(t *testing.T) {
	t.Run("claudecode imports os", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/claudecode/bad.go", "package claudecode\n\nimport _ \"os\"\n")
		assertFailsWith(t, root, "parser-purity", `"os"`)
	})
	t.Run("opencode parser imports database/sql", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/opencode/parser.go", "package opencode\n\nimport _ \"database/sql\"\n\nconst AgentName = \"opencode\"\nconst OutputVersion = 1\nconst DefaultMaxRecordBytes = 32 << 20\n\nfunc Parse(b []byte) {}\n")
		assertFailsWith(t, root, "parser-purity", `"database/sql"`)
	})
	t.Run("events imports os", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/events/bad.go", "package events\n\nimport _ \"os\"\n")
		assertFailsWith(t, root, "parser-purity", `"os"`)
	})
}

func TestPackageBoundaryAndLeafViolations(t *testing.T) {
	t.Run("store imports events", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/bad.go", "package store\n\nimport _ \"example.com/ohya/internal/events\"\n")
		assertFailsWith(t, root, "package-boundary", "internal/events")
	})
	t.Run("registry imports store", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/registry/bad.go", "package registry\n\nimport _ \"example.com/ohya/internal/store\"\n")
		assertFailsWith(t, root, "package-boundary", "internal/store")
	})
	t.Run("mcpserver imports hubsync", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/mcpserver/bad.go", "package mcpserver\n\nimport _ \"example.com/ohya/internal/hubsync\"\n")
		assertFailsWith(t, root, "package-boundary", "internal/hubsync")
	})
	t.Run("leaf imports internal", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/secrets/bad.go", "package secrets\n\nimport _ \"example.com/ohya/internal/observe\"\n")
		assertFailsWith(t, root, "leaf-purity", "internal/observe")
	})
	t.Run("leaf imports external", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/observe/bad.go", "package observe\n\nimport _ \"golang.org/x/sys/unix\"\n")
		assertFailsWith(t, root, "leaf-purity", "stdlib-only")
	})
	t.Run("non-test imports test helper", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/bad.go", "package store\n\nimport _ \"example.com/ohya/internal/fixgen\"\n")
		assertFailsWith(t, root, "test-helper-isolation", "internal/fixgen")
	})
	t.Run("test file may import test helper", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/ok_test.go", "package store\n\nimport _ \"example.com/ohya/internal/fixgen\"\n")
		assertPasses(t, root)
	})
}

func TestCryptoRandAndCLIFlagDiscipline(t *testing.T) {
	t.Run("device uses math/rand", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/device/bad.go", "package device\n\nimport _ \"math/rand/v2\"\n")
		assertFailsWith(t, root, "crypto-rand", "math/rand/v2")
	})
	t.Run("cmd/ohya imports cobra", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "cmd/ohya/bad.go", "package main\n\nimport _ \"github.com/spf13/cobra\"\n")
		assertFailsWith(t, root, "cli-flag-discipline", "github.com/spf13/cobra")
	})
}

func TestDurableWritesAndEventsTextImmutability(t *testing.T) {
	t.Run("os.WriteFile in device", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/device/bad.go", "package device\n\nimport \"os\"\n\nfunc f() { _ = os.WriteFile(\"x\", nil, 0o600) }\n")
		assertFailsWith(t, root, "durable-writes", "os.WriteFile")
	})
	t.Run("os.Rename in watch", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/watch/bad.go", "package watch\n\nimport \"os\"\n\nfunc f() { _ = os.Rename(\"a\", \"b\") }\n")
		assertFailsWith(t, root, "durable-writes", "os.Rename")
	})
	t.Run("UPDATE events SET text outside rederive", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/bad.go", "package store\n\nconst badSQL = \"UPDATE events SET text = 'x' WHERE id = 1\"\n")
		assertFailsWith(t, root, "events-text-immutable", "rederive.go")
	})
}

func TestParserContractAndFuzzViolations(t *testing.T) {
	t.Run("missing Fuzz test", func(t *testing.T) {
		root := makeValidRepo(t)
		if err := os.Remove(filepath.Join(root, "internal", "antigravity", "fuzz_test.go")); err != nil {
			t.Fatal(err)
		}
		assertFailsWith(t, root, "parser-fuzz", "internal/antigravity")
	})
	t.Run("OutputVersion zero", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/pi/parser.go", "package pi\n\nconst AgentName = \"pi\"\nconst OutputVersion = 0\nconst DefaultMaxRecordBytes = 32 << 20\n\nfunc Parse(b []byte) {}\n")
		assertFailsWith(t, root, "parser-contract", "OutputVersion")
	})
}

func TestMigrationViolations(t *testing.T) {
	t.Run("non-sequential gap", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/migrations/004_gap.sql", "CREATE TABLE g (id INTEGER);\n")
		assertFailsWith(t, root, "migrations", "non-sequential")
	})
	t.Run("duplicate version", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/migrations/002_dup.sql", "CREATE TABLE d (id INTEGER);\n")
		assertFailsWith(t, root, "migrations", "duplicate")
	})
	t.Run("PRAGMA in migration SQL", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/migrations/003_pragma.sql", "PRAGMA journal_mode = WAL;\n")
		assertFailsWith(t, root, "migrations", "PRAGMA")
	})
	t.Run("missing go:embed directive", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "internal/store/migrate.go", "package store\n")
		assertFailsWith(t, root, "migrations", "go:embed")
	})
}

func TestSwiftAndTLCViolations(t *testing.T) {
	t.Run("Package.swift external dep", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "macos/OhyaMenuBar/Package.swift", "let package = Package(dependencies: [.package(url: \"https://x\", from: \"1.0.0\")])\n")
		assertFailsWith(t, root, "swift-boundaries", "Package.swift")
	})
	t.Run("Swift imports SQLite3", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "macos/OhyaMenuBar/Sources/Bad.swift", "import SQLite3\n")
		assertFailsWith(t, root, "swift-boundaries", "SQLite3")
	})
	t.Run("TLC script uses curl", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "tla/run-tlc.sh", "#!/bin/sh\nTLA_VERSION=1.8.0\ncurl -O https://example.com/jar\n")
		assertFailsWith(t, root, "tlc-vendoring", "offline")
	})
	t.Run("TLC vendored jar missing", func(t *testing.T) {
		root := makeValidRepo(t)
		if err := os.Remove(filepath.Join(root, "tla", "vendor", "tla2tools-1.8.0.jar")); err != nil {
			t.Fatal(err)
		}
		assertFailsWith(t, root, "tlc-vendoring", "missing")
	})
}

func TestMarkdownLinkAndClaudeDelegationViolations(t *testing.T) {
	t.Run("broken relative markdown link", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "docs/guide.md", "See [missing](../NOPE.md).\n")
		assertFailsWith(t, root, "markdown-links", "../NOPE.md")
	})
	t.Run("CLAUDE.md bad delegation", func(t *testing.T) {
		root := makeValidRepo(t)
		writeFile(t, root, "CLAUDE.md", "# Duplicated instructions\n")
		assertFailsWith(t, root, "claude-delegation", "@AGENTS.md")
	})
	t.Run("missing AGENTS.md", func(t *testing.T) {
		root := makeValidRepo(t)
		if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
			t.Fatal(err)
		}
		assertFailsWith(t, root, "claude-delegation", "AGENTS.md")
	})
}
