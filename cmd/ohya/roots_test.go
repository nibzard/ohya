package main

import (
	"flag"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nibzard/ohya/internal/codex"
)

func TestAgentRootFlags(t *testing.T) {
	fs := flag.NewFlagSet("roots", flag.ContinueOnError)
	f := newAgentRootFlags(fs, t.TempDir())
	if err := fs.Parse([]string{"--claude-root", "/sessions", "--codex-root", ""}); err != nil {
		t.Fatal(err)
	}
	roots := f.roots(fs)
	if len(roots) != 4 {
		t.Fatalf("roots = %+v", roots)
	}
	if roots[0].dirs[0].dir != "/sessions" || roots[0].dirs[0].optional {
		t.Fatalf("explicit root = %+v", roots[0])
	}
	if roots[1].agent != "pi" || !roots[1].dirs[0].optional {
		t.Fatalf("default root = %+v", roots[1])
	}
	if roots[2].agent != "antigravity" || !roots[2].dirs[0].optional {
		t.Fatalf("default antigravity root = %+v", roots[2])
	}
	if roots[3].agent != "opencode" || !roots[3].dirs[0].optional || roots[3].database != roots[3].dirs[0].dir {
		t.Fatalf("default opencode root = %+v", roots[3])
	}
}

func TestCodexRootFlags(t *testing.T) {
	home := t.TempDir()
	sessions := filepath.Join(home, ".codex", "sessions")
	archived := filepath.Join(home, ".codex", "archived_sessions")
	for _, tc := range []struct {
		name         string
		codexHome    string
		args         []string
		wantDirs     []string
		wantOptional []bool
	}{
		{name: "defaults", codexHome: "", wantDirs: []string{sessions, archived}, wantOptional: []bool{true, true}},
		{name: "CODEX_HOME", codexHome: "/opt/codex", wantDirs: []string{
			filepath.Join("/opt/codex", "sessions"), filepath.Join("/opt/codex", "archived_sessions")},
			wantOptional: []bool{true, true}},
		{name: "explicit sessions keeps archived", args: []string{"--codex-root", "/elsewhere/sessions"},
			wantDirs: []string{"/elsewhere/sessions", archived}, wantOptional: []bool{false, true}},
		{name: "explicit archived root", args: []string{"--codex-archived-root", "/elsewhere/archived"},
			wantDirs: []string{sessions, "/elsewhere/archived"}, wantOptional: []bool{true, false}},
		{name: "sessions set to the archived dir watches it once", args: []string{"--codex-root", archived},
			wantDirs: []string{archived}, wantOptional: []bool{false}},
		{name: "archived set to the sessions dir watches it once",
			args:     []string{"--codex-root", "/elsewhere/sessions", "--codex-archived-root", "/elsewhere/sessions/"},
			wantDirs: []string{"/elsewhere/sessions"}, wantOptional: []bool{false}},
		{name: "empty archived root watches sessions only", args: []string{"--codex-archived-root", ""},
			wantDirs: []string{sessions}, wantOptional: []bool{true}},
		{name: "empty disables codex", args: []string{"--codex-root", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEX_HOME", tc.codexHome)
			fs := flag.NewFlagSet("roots", flag.ContinueOnError)
			f := newAgentRootFlags(fs, home)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			var got *agentRoot
			for _, r := range f.roots(fs) {
				if r.agent == codex.AgentName {
					got = &r
				}
			}
			if len(tc.wantDirs) == 0 {
				if got != nil {
					t.Fatalf("codex roots = %+v, want none", got)
				}
				return
			}
			if got == nil {
				t.Fatal("codex root missing")
			}
			var dirs []string
			for _, d := range got.dirs {
				dirs = append(dirs, d.dir)
			}
			if !slices.Equal(dirs, tc.wantDirs) {
				t.Fatalf("dirs = %v, want %v", dirs, tc.wantDirs)
			}
			for i, d := range got.dirs {
				if d.optional != tc.wantOptional[i] {
					t.Fatalf("dir %s optional = %v, want %v", d.dir, d.optional, tc.wantOptional[i])
				}
			}
			if len(got.dirs) > 1 && (got.dirs[1].flag != codexArchivedFlag || got.flag != "codex-root") {
				t.Fatalf("codex flags = %q and %q, want --codex-root and --%s", got.flag, got.dirs[1].flag, codexArchivedFlag)
			}
		})
	}
}
