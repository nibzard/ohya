package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nibzard/ohya/internal/antigravity"
	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/codex"
	"github.com/nibzard/ohya/internal/opencode"
	"github.com/nibzard/ohya/internal/pi"
)

const codexArchivedFlag = "codex-archived-root"

type agentRootFlags struct {
	claude, codex, pi, antigravity, opencode *string
	codexArchived                            *string
}

func newAgentRootFlags(fs *flag.FlagSet, home string) agentRootFlags {
	return agentRootFlags{
		claude:        fs.String("claude-root", filepath.Join(home, ".claude", "projects"), "Claude Code projects `directory` to watch; empty disables Claude Code"),
		codex:         fs.String("codex-root", defaultCodexRoot(home), "Codex sessions `directory` to watch; empty disables Codex"),
		codexArchived: fs.String(codexArchivedFlag, defaultCodexArchivedRoot(home), "Codex archived sessions `directory` to watch in addition to --codex-root; empty watches none"),
		pi:            fs.String("pi-root", defaultPiRoot(home), "Pi agent sessions `directory` to watch; empty disables Pi"),
		antigravity:   fs.String("antigravity-root", defaultAntigravityRoot(home), "Antigravity brain `directory` to watch; empty disables Antigravity"),
		opencode:      fs.String("opencode-db", defaultOpenCodeDatabase(home), "OpenCode SQLite `file` to read; empty disables OpenCode; ohya mirrors its sessions under the state directory"),
	}
}

func (d agentDir) flagOr(primary string) string {
	if d.flag != "" {
		return d.flag
	}
	return primary
}

func statAgentDir(root agentRoot, d agentDir, allowEmpty bool) (bool, error) {
	_, err := os.Stat(d.dir)
	switch {
	case err == nil:
		return true, nil
	case !errors.Is(err, os.ErrNotExist):
		return false, fmt.Errorf("stat %s: %w", d.dir, err)
	case d.optional || allowEmpty:
		return false, nil
	}
	return false, classify(fmt.Errorf("%s session directory %s does not exist; pass --%s", root.agent, d.dir, d.flagOr(root.flag)),
		"missing_agent_root", "pass the named --<agent>-root flag, or create the directory")
}

func (f agentRootFlags) roots(fs *flag.FlagSet) []agentRoot {
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	var roots []agentRoot
	for _, r := range []struct {
		agent string
		flag  string
		dirs  []agentDir
	}{
		{agent: claudecode.AgentName, flag: "claude-root",
			dirs: []agentDir{{dir: *f.claude, optional: !explicit["claude-root"]}}},
		{agent: codex.AgentName, flag: "codex-root",
			dirs: []agentDir{
				{dir: *f.codex, optional: !explicit["codex-root"]},
				{dir: *f.codexArchived, optional: !explicit[codexArchivedFlag], flag: codexArchivedFlag},
			}},
		{agent: pi.AgentName, flag: "pi-root",
			dirs: []agentDir{{dir: *f.pi, optional: !explicit["pi-root"]}}},
		{agent: antigravity.AgentName, flag: "antigravity-root",
			dirs: []agentDir{{dir: *f.antigravity, optional: !explicit["antigravity-root"]}}},
		{agent: opencode.AgentName, flag: "opencode-db",
			dirs: []agentDir{{dir: *f.opencode, optional: !explicit["opencode-db"]}}},
	} {
		if r.dirs[0].dir == "" {
			continue
		}
		if len(r.dirs) > 1 && (r.dirs[1].dir == "" || filepath.Clean(r.dirs[1].dir) == filepath.Clean(r.dirs[0].dir)) {
			r.dirs = r.dirs[:1]
		}
		root := agentRoot{agent: r.agent, flag: r.flag, dirs: r.dirs}
		if r.agent == opencode.AgentName {
			root.database = r.dirs[0].dir
		}
		roots = append(roots, root)
	}
	return roots
}
