package main

import (
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/antigravity"
)

func antigravitySourceWorkspace(brainRoot string, log io.Writer) func(sourcePath string) (string, bool) {
	reported := false
	return func(sourcePath string) (string, bool) {
		path, found, err := antigravity.ConversationWorkspace(brainRoot, sourcePath)
		if err != nil && !reported {
			reported = true
			fmt.Fprintf(log, "ohya: %v; sessions stay without a working directory while the index cannot be read\n", err)
		}
		return path, found
	}
}
