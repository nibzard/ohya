package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/nibzard/ohya/internal/opencode"
)

func bindOpenCode(roots []agentRoot, stateDir string, excludes excludeGlobs, stderr io.Writer) ([]agentRoot, error) {
	bound := make([]agentRoot, 0, len(roots))
	for _, root := range roots {
		if root.agent != opencode.AgentName {
			bound = append(bound, root)
			continue
		}
		excluded, err := excludes.Match(root.database)
		if err != nil {
			return nil, err
		}
		if excluded {
			fmt.Fprintf(stderr, "ohya: opencode: %s matches --exclude; skipping OpenCode\n", root.database)
			continue
		}
		mirror := filepath.Join(stateDir, "opencode")
		exporter := &opencode.Exporter{DBPath: root.database, MirrorDir: mirror}
		var lastProblem []string
		root.dirs = []agentDir{{dir: mirror, optional: true}}
		root.refresh = func(ctx context.Context) {
			stats, err := exporter.Sync(ctx)
			var problems []string
			if err != nil && ctx.Err() == nil {
				problems = append(problems, err.Error())
			}
			problems = append(problems, stats.Skipped...)
			if !slices.Equal(problems, lastProblem) {
				for _, p := range problems {
					fmt.Fprintf(stderr, "ohya: opencode: %s\n", p)
				}
				lastProblem = problems
			}
		}
		bound = append(bound, root)
	}
	return bound, nil
}
