package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

func buildReport(records []runRecord, questions []Question, opts benchOptions) string {
	arms := reportArms(records, opts.arms)
	now := time.Now().UTC().Format("2006-01-02 15:04 UTC")
	var b strings.Builder
	fmt.Fprintf(&b, "# Recall bench report\n\n")
	fmt.Fprintf(&b, "- date: %s\n", now)
	fmt.Fprintf(&b, "- runs: %d (%d questions x %d arms x %d repeats)\n", len(records), len(questions), len(arms), opts.repeats)
	fmt.Fprintf(&b, "- arms: %s\n", strings.Join(arms, ", "))
	if opts.model != "" {
		fmt.Fprintf(&b, "- requested model: %s\n", opts.model)
	}
	fmt.Fprintf(&b, "- models seen: %s\n", strings.Join(uniqueModels(records), ", "))
	timeoutNote := opts.timeout.String()
	if opts.timeout == 0 {
		timeoutNote = "not recorded (regrade)"
	}
	fmt.Fprintf(&b, "- timeout per run: %s\n", timeoutNote)

	perArm := map[string]armTotals{}
	for _, r := range records {
		t := perArm[r.Arm]
		t.runs++
		t.wall += r.WallSeconds
		t.input += r.InputTokens
		t.output += r.OutputTokens
		t.cacheRead += r.CacheReadTokens
		t.cacheNew += r.CacheNewTokens
		t.resultBytes += r.ToolResultBytes
		t.cost += r.CostUSD
		if isUnbilledPartial(r) {
			t.unbilled++
		}
		perArm[r.Arm] = t
	}

	fmt.Fprintf(&b, "\n## Totals per arm\n\n")
	fmt.Fprintf(&b, "| arm | runs | wall (s) | input tok | output tok | cache read tok | tool result KB | cost $ |\n")
	fmt.Fprintf(&b, "|---|---|---|---|---|---|---|---|\n")
	var unbilledNotes []string
	for _, arm := range arms {
		t := perArm[arm]
		costCell := fmt.Sprintf("%.2f", t.cost)
		if t.unbilled > 0 {
			costCell += "*"
			unbilledNotes = append(unbilledNotes, fmt.Sprintf("%s: %d", arm, t.unbilled))
		}
		fmt.Fprintf(&b, "| %s | %d | %.0f | %d | %d | %d | %.0f | %s |\n",
			arm, t.runs, t.wall, t.input, t.output, t.cacheRead, float64(t.resultBytes)/1024, costCell)
	}
	if len(unbilledNotes) > 0 {
		fmt.Fprintf(&b, "\n*Lower bound: excludes unbilled cost from timed-out/errored runs that exited before emitting a final result usage event (%s).\n", strings.Join(unbilledNotes, ", "))
	}

	fmt.Fprintf(&b, "\n## Per question\n\n")
	fmt.Fprintf(&b, "| question | tier | arm | verdicts | wall med (s) | in/out tok med | calls med | result KB med |\n")
	fmt.Fprintf(&b, "|---|---|---|---|---|---|---|---|\n")
	var invalid []runRecord
	for _, q := range questions {
		for _, arm := range arms {
			rs := filter(records, q.Key, arm)
			if len(rs) == 0 {
				continue
			}
			for _, r := range rs {
				if r.Verdict == "invalid" {
					invalid = append(invalid, r)
				}
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %.1f | %s/%s | %.0f | %.1f |\n",
				q.Key, q.Tier, arm,
				verdictSummary(rs),
				medianFloat(mapTo(rs, func(r runRecord) float64 { return r.WallSeconds })),
				medianInt(mapTo(rs, func(r runRecord) int64 { return r.InputTokens })),
				medianInt(mapTo(rs, func(r runRecord) int64 { return r.OutputTokens })),
				medianFloat(mapTo(rs, func(r runRecord) float64 { return float64(r.ToolCalls) })),
				medianFloat(mapTo(rs, func(r runRecord) float64 { return float64(r.ToolResultBytes) / 1024 })),
			)
		}
	}

	fmt.Fprintf(&b, "\n## Tier summary (success fraction over all repeats)\n\n")
	tiers := uniqueTiers(questions)
	fmt.Fprintf(&b, "| tier | %s |\n", strings.Join(arms, " | "))
	seps := make([]string, len(arms)+1)
	for i := range seps {
		seps[i] = "---"
	}
	fmt.Fprintf(&b, "|%s|\n", strings.Join(seps, "|"))
	for _, tier := range tiers {
		cells := make([]string, 0, len(arms))
		for _, arm := range arms {
			cells = append(cells, tierFractions(records, questions, tier, arm))
		}
		fmt.Fprintf(&b, "| %s | %s |\n", tier, strings.Join(cells, " | "))
	}

	if len(invalid) > 0 {
		fmt.Fprintf(&b, "\n## Invalid runs (excluded from interpretation)\n\n")
		for _, r := range invalid {
			kinds := sortedKeys(r.ToolKinds)
			fmt.Fprintf(&b, "- %s %s r%d: %v\n", r.Question, r.Arm, r.Repeat, kinds)
		}
	}

	var deadlineRows []string
	for _, r := range records {
		for _, ph := range r.DeadlinePhases {
			deadlineRows = append(deadlineRows, fmt.Sprintf("| %s | %s | r%d | %.1f | %.1f | %.1f | %.1f | %.1f |",
				r.Question, r.Arm, r.Repeat,
				ph.AdmissionWaitMS, ph.ReaderWaitMS, ph.FirstRowMS, ph.IterationMS, ph.TotalMS))
		}
	}
	if len(deadlineRows) > 0 {
		fmt.Fprintf(&b, "\n## Deadline phase timings\n\n")
		fmt.Fprintf(&b, "| question | arm | repeat | admission ms | reader ms | first row ms | iteration ms | total ms |\n")
		fmt.Fprintf(&b, "|---|---|---|---|---|---|---|---|\n")
		for _, row := range deadlineRows {
			fmt.Fprintf(&b, "%s\n", row)
		}
	}

	var problems []string
	for _, r := range records {
		if len(r.Problems) > 0 {
			problems = append(problems, fmt.Sprintf("%s %s r%d: %s", r.Question, r.Arm, r.Repeat, strings.Join(r.Problems, "; ")))
		}
	}
	if len(problems) > 0 {
		fmt.Fprintf(&b, "\n## Run problems\n\n")
		for _, p := range problems {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	return b.String()
}

func reportArms(records []runRecord, configured []string) []string {
	var seen []string
	for _, r := range records {
		seen = append(seen, r.Arm)
	}
	arms := orderedArms(configured, seen)
	if len(arms) == 0 {
		return defaultArms()
	}
	return arms
}

type armTotals struct {
	runs        int
	wall        float64
	input       int64
	output      int64
	cacheRead   int64
	cacheNew    int64
	resultBytes int64
	cost        float64
	unbilled    int
}

func isUnbilledPartial(r runRecord) bool {
	return (r.Verdict == "timeout" || r.Verdict == "error") && r.CostUSD == 0 &&
		(r.ToolCalls > 0 || r.InputTokens > 0 || r.OutputTokens > 0 || r.ToolResultBytes > 0)
}

func filter(records []runRecord, key, arm string) []runRecord {
	var out []runRecord
	for _, r := range records {
		if r.Question == key && r.Arm == arm {
			out = append(out, r)
		}
	}
	return out
}

func verdictSummary(rs []runRecord) string {
	counts := map[string]int{}
	for _, r := range rs {
		counts[r.Verdict]++
	}
	if len(counts) == 1 {
		for v, n := range counts {
			return fmt.Sprintf("%d %s", n, v)
		}
	}
	var parts []string
	for _, v := range sortedVerdicts(counts) {
		parts = append(parts, fmt.Sprintf("%d %s", counts[v], v))
	}
	return strings.Join(parts, ", ")
}

func sortedVerdicts(counts map[string]int) []string {
	out := make([]string, 0, len(counts))
	for v := range counts {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func tierFractions(records []runRecord, questions []Question, tier, arm string) string {
	var rs []runRecord
	for _, r := range records {
		if r.Arm != arm {
			continue
		}
		if q, ok := questionByKey(questions, r.Question); ok && q.Tier == tier {
			rs = append(rs, r)
		}
	}
	if len(rs) == 0 {
		return "-"
	}
	success := 0
	for _, r := range rs {
		if r.Verdict == "correct" || r.Verdict == "negative-correct" {
			success++
		}
	}
	return fmt.Sprintf("%d/%d", success, len(rs))
}

func questionByKey(questions []Question, key string) (Question, bool) {
	for _, q := range questions {
		if q.Key == key {
			return q, true
		}
	}
	return Question{}, false
}

func uniqueTiers(questions []Question) []string {
	seen := map[string]bool{}
	var out []string
	for _, q := range questions {
		if !seen[q.Tier] {
			seen[q.Tier] = true
			out = append(out, q.Tier)
		}
	}
	sort.Strings(out)
	return out
}

func uniqueModels(records []runRecord) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range records {
		if r.Model != "" && !seen[r.Model] {
			seen[r.Model] = true
			out = append(out, r.Model)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{"(none recorded)"}
	}
	return out
}

func mapTo[T any](rs []runRecord, f func(runRecord) T) []T {
	out := make([]T, 0, len(rs))
	for _, r := range rs {
		out = append(out, f(r))
	}
	return out
}

func medianFloat(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sort.Float64s(xs)
	return xs[len(xs)/2]
}

func medianInt(xs []int64) string {
	if len(xs) == 0 {
		return "-"
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	return fmt.Sprintf("%d", xs[len(xs)/2])
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
