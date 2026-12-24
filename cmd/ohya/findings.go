package main

import (
	"fmt"
	"io"
	"slices"
)

const (
	sevOK      = "ok"
	sevWarn    = "warn"
	sevError   = "error"
	sevUnknown = "unknown"
)

type statusFinding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Evidence string `json:"evidence"`
	Hint     string `json:"hint,omitempty"`
}

func findingsDegraded(findings []statusFinding) bool {
	return slices.ContainsFunc(findings, func(f statusFinding) bool {
		return f.Severity == sevWarn || f.Severity == sevError
	})
}

func writeStatusFindingsText(w io.Writer, s cliStyle, findings []statusFinding) {
	if len(findings) == 0 {
		return
	}
	if len(findings) == 1 && findings[0].Severity == sevOK {
		f := findings[0]
		fmt.Fprintf(w, "\n%s\n", s.wrapHanging(fmt.Sprintf("%s %s %s", s.severityTag(f.Severity), s.bold(f.Code+":"), f.Evidence), 2))
		return
	}
	fmt.Fprintf(w, "\n%s\n", s.section("Findings"))
	hintIndent := "        "
	if s.color {
		hintIndent = "    "
	}
	seenHints := map[string]bool{}
	for _, f := range findings {
		fmt.Fprintf(w, "  %s\n", s.wrapHanging(fmt.Sprintf("%s %s %s", s.severityTag(f.Severity), s.bold(f.Code+":"), f.Evidence), len(hintIndent)))
		if f.Hint != "" && !seenHints[f.Hint] {
			seenHints[f.Hint] = true
			fmt.Fprintf(w, "%s%s\n", hintIndent, s.dim(s.wrapHanging("→ "+f.Hint, len(hintIndent)+2)))
		}
	}
}
