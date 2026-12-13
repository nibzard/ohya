package memory

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const planTestCeiling = 128 << 20

func planListing(t *testing.T, lines ...string) []planInstruction {
	t.Helper()
	program := make([]planInstruction, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 4 || len(fields) > 5 {
			t.Fatalf("listing line %q: want an opcode, three operands, and one text at most", line)
		}
		in := planInstruction{opcode: fields[0]}
		for i, operand := range []*int{&in.p1, &in.p2, &in.p3} {
			value, err := strconv.Atoi(fields[i+1])
			if err != nil {
				t.Fatalf("listing line %q: operand %d is not an integer", line, i+1)
			}
			*operand = value
		}
		if len(fields) == 5 {
			in.p4 = fields[4]
		}
		program = append(program, in)
	}
	return program
}

func planProgram(t *testing.T, body ...string) []planInstruction {
	t.Helper()
	lines := append([]string{"Init 0 0 0"}, body...)
	program := planListing(t, append(lines, "Halt 0 0 0", "Transaction 0 0 62", "Goto 0 1 0")...)
	program[0].p2 = len(program) - 2
	return program
}

func planWideValues(count int) string {
	return fmt.Sprintf(wideValuesReason, count)
}

func planSame(got, want statementPlan) bool {
	return got.values == want.values && got.accumulators == want.accumulators && got.documents == want.documents &&
		got.sorted == want.sorted && got.spillers == want.spillers && got.temporaries == want.temporaries &&
		got.highlight == want.highlight && slices.Equal(got.caps, want.caps)
}

func planColumns(count int) []string {
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("Column 0 8 %d", i+1)
	}
	return lines
}

func TestPlanLimitFollowsTheCostModel(t *testing.T) {
	copies := planColumns(47)
	for i := 1; i <= 47; i++ {
		copies = append(copies, fmt.Sprintf("Copy %d %d 0", i, 47+i))
	}
	sorter := func(cursor int) []string {
		return []string{
			fmt.Sprintf("Column 0 8 %d", 2*cursor),
			fmt.Sprintf("MakeRecord %d 1 %d", 2*cursor, 2*cursor+1),
			fmt.Sprintf("SorterOpen %d 0 2 k(1,B,B)", cursor),
			fmt.Sprintf("SorterInsert %d %d 0", cursor, 2*cursor+1),
		}
	}
	var threeSorters, fourSorters, fiveTables []string
	for cursor := 1; cursor <= 4; cursor++ {
		if cursor <= 3 {
			threeSorters = append(threeSorters, sorter(cursor)...)
		}
		fourSorters = append(fourSorters, sorter(cursor)...)
		fiveTables = append(fiveTables, fmt.Sprintf("OpenEphemeral %d 1 0 k(1,)", cursor))
	}
	fiveTables = append(fiveTables, "OpenEphemeral 5 1 0 k(1,)")
	ceiling := statementLimit{bytes: planTestCeiling}
	cases := []struct {
		name   string
		body   []string
		plan   statementPlan
		limit  statementLimit
		refuse error
		data   int
	}{
		{"integers only", []string{"Integer 7 1 0", "ResultRow 1 1 0"}, statementPlan{}, ceiling, nil, 0},
		{"one column", []string{"OpenRead 0 8 0 9", "Integer 5 1 0", "SeekRowid 0 6 1", "Column 0 8 2", "ResultRow 2 1 0"},
			statementPlan{values: 1}, statementLimit{bytes: 50331648, reason: planWideValues(1)}, nil, 0},
		{"columns and their copies", copies, statementPlan{values: 94},
			statementLimit{bytes: 535443, reason: planWideValues(94)}, nil, 0},
		{"wide sort", []string{"OpenRead 0 8 0 9", "Column 0 8 3", "MakeRecord 3 1 4", "SorterOpen 1 0 2 k(1,B,B)", "SorterInsert 1 4 0"},
			statementPlan{values: 2, sorted: 1, spillers: 1, temporaries: 1},
			statementLimit{bytes: 2685440, reason: planWideValues(16)}, nil, sorterDataBudget},
		{"narrow sort with one column", []string{"OpenRead 0 8 0 9", "Column 0 9 3", "Rowid 0 4 0", "MakeRecord 4 1 5", "SorterOpen 1 0 2 k(1,B,B)", "SorterInsert 1 5 0"},
			statementPlan{values: 1, spillers: 1, temporaries: 1},
			statementLimit{bytes: 49307648, reason: planWideValues(1)}, nil, temporaryDataBudget},
		{"three wide sorters", threeSorters, statementPlan{values: 6, sorted: 3, spillers: 3, temporaries: 3},
			statementLimit{bytes: 720384, reason: planWideValues(48)}, nil, sorterDataBudget},
		{"four wide sorters", fourSorters, statementPlan{values: 8, sorted: 4, spillers: 4, temporaries: 4},
			statementLimit{}, ErrTooManyTemporaries, sorterDataBudget},
		{"five ephemeral tables", fiveTables, statementPlan{temporaries: 5}, ceiling, nil, 0},
		{"JSON function on a column", []string{"Column 0 8 3", "Function 0 3 4 json_extract(1)", "ResultRow 4 1 0"},
			statementPlan{values: 2, documents: 1}, statementLimit{bytes: 6291456, reason: planWideValues(8)}, nil, 0},
		{"wide argument of a virtual table", []string{"Column 0 8 3", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 6 1", "ResultRow 0 0 0"},
			statementPlan{values: 1, documents: 1}, statementLimit{bytes: 7190235, reason: planWideValues(7)}, nil, 0},
		{"accumulators", []string{"Column 0 8 3", "AggStep 0 3 4 group_concat(2)", "AggFinal 4 1 5", "ResultRow 5 1 0"},
			statementPlan{values: 3, accumulators: 2}, statementLimit{bytes: 10066329, reason: planWideValues(5)}, nil, 0},
		{"highlight", []string{"Column 0 8 3", "Function 0 3 4 highlight(2)", "ResultRow 4 1 0"},
			statementPlan{values: 2, highlight: true}, statementLimit{bytes: 65536, reason: highlightReason, highlight: true}, nil, 0},
		{"too many values", planColumns(1000), statementPlan{values: 1000}, statementLimit{}, ErrTooManyValues, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			program := planProgram(t, c.body...)
			plan, err := measureStatement(program)
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			if !planSame(plan, c.plan) {
				t.Fatalf("plan = %+v, want %+v", plan, c.plan)
			}
			got, err := plan.limit(planTestCeiling)
			if !errors.Is(err, c.refuse) {
				t.Fatalf("limit error = %v, want %v", err, c.refuse)
			}
			if got != c.limit {
				t.Fatalf("limit = %+v, want %+v", got, c.limit)
			}
			if c.data != 0 && plan.dataBudget() != c.data {
				t.Fatalf("temporary data budget = %d, want %d", plan.dataBudget(), c.data)
			}
		})
	}
}

func TestPlanLimitAtTheValueBoundary(t *testing.T) {
	cases := []struct {
		name   string
		body   []string
		limit  statementLimit
		refuse error
	}{
		{"cost 1536 stays", planColumns(768), statementLimit{bytes: 65536, reason: planWideValues(768)}, nil},
		{"cost 1538 refuses", planColumns(769), statementLimit{}, ErrTooManyValues},
		{"highlight below the wide value limit",
			append(planColumns(766), "Function 0 1 767 highlight(2)"),
			statementLimit{bytes: 65536, reason: highlightReason, highlight: true}, nil},
		{"wide value limit below highlight",
			append(planColumns(767), "Function 0 1 768 highlight(2)"),
			statementLimit{bytes: 65536, reason: planWideValues(768), highlight: true}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := measureStatement(planProgram(t, c.body...))
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			got, err := plan.limit(planTestCeiling)
			if !errors.Is(err, c.refuse) {
				t.Fatalf("limit error = %v, want %v", err, c.refuse)
			}
			if got != c.limit {
				t.Fatalf("limit = %+v, want %+v", got, c.limit)
			}
		})
	}
}

func planJSONPaths(first, count int) []string {
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("String8 0 %d 0 $.p%d", first+i, i)
	}
	return lines
}

func TestPlanCapsTimeBoundedFunctions(t *testing.T) {
	charNeedle := []string{"Column 0 8 3"}
	for r := 6; r <= 15; r++ {
		charNeedle = append(charNeedle, fmt.Sprintf("Integer 1 %d 0", r))
	}
	charNeedle = append(charNeedle, "Function 1023 6 4 char(-1)", "Function 2 3 5 instr(2)", "ResultRow 5 1 0")
	jsonExtract := func(arguments int, extra ...string) []string {
		lines := append([]string{"Column 0 8 3"}, planJSONPaths(4, arguments-1)...)
		lines = append(lines, extra...)
		lines = append(lines, fmt.Sprintf("Function %d 3 %d json_extract(-1)", 1<<arguments-2, 3+arguments), fmt.Sprintf("ResultRow %d 1 0", 3+arguments))
		return lines
	}
	walk := func(arguments int) []valueCap {
		if arguments <= 2 {
			return nil
		}
		return []valueCap{{bytes: int(walkBudget / int64(arguments-1)), reason: walkReason("json_extract")}}
	}
	cases := []struct {
		name  string
		body  []string
		plan  statementPlan
		caps  []valueCap
		limit statementLimit
	}{
		{"instr with a literal needle", []string{"Column 0 8 3", "String 100000 4 0 x", "Function 2 3 5 instr(2)", "ResultRow 5 1 0"},
			statementPlan{values: 1}, []valueCap{{bytes: 343597, reason: needleReason("instr")}}, statementLimit{bytes: 343597, reason: needleReason("instr")}},
		{"instr with a text column", []string{"Column 0 8 3", "Column 0 9 4", "Function 0 3 5 instr(2)", "ResultRow 5 1 0"},
			statementPlan{values: 2}, []valueCap{{bytes: 185363, reason: needleReason("instr")}}, statementLimit{bytes: 185363, reason: needleReason("instr")}},
		{"instr with a char needle", charNeedle,
			statementPlan{values: 1}, []valueCap{{bytes: 858993459, reason: needleReason("instr")}}, statementLimit{bytes: 50331648, reason: planWideValues(1)}},
		{"instr with one argument", []string{"Column 0 8 3", "Function 0 3 4 instr(1)", "ResultRow 4 1 0"},
			statementPlan{values: 1}, nil, statementLimit{bytes: 50331648, reason: planWideValues(1)}},
		{"instr with integer arguments", []string{"Integer 7 3 0", "Integer 7 4 0", "Function 3 3 1 instr(2)", "ResultRow 1 1 0"},
			statementPlan{}, []valueCap{{bytes: 34359738368, reason: needleReason("instr")}}, statementLimit{bytes: planTestCeiling}},
		{"trim with a literal needle", []string{"Column 0 8 3", "String8 0 4 0 " + strings.Repeat("x", 1000), "Function 2 3 5 trim(2)", "ResultRow 5 1 0"},
			statementPlan{values: 2}, []valueCap{{bytes: 536870, reason: needleReason("trim")}}, statementLimit{bytes: 536870, reason: needleReason("trim")}},
		{"rtrim with a text column", []string{"Column 0 8 3", "Column 0 9 4", "Function 0 3 5 rtrim(2)", "ResultRow 5 1 0"},
			statementPlan{values: 3}, []valueCap{{bytes: 23170, reason: needleReason("rtrim")}}, statementLimit{bytes: 23170, reason: needleReason("rtrim")}},
		{"unhex with a literal", []string{"Column 0 8 3", "String8 0 4 0 cd", "Function 2 3 5 unhex(2)", "ResultRow 5 1 0"},
			statementPlan{values: 2}, []valueCap{{bytes: 1073741824, reason: needleReason("unhex")}}, statementLimit{bytes: 25165824, reason: planWideValues(2)}},
		{"json_extract with one path", jsonExtract(2), statementPlan{values: 2, documents: 1}, nil, statementLimit{bytes: 6291456, reason: planWideValues(8)}},
		{"json_extract with two paths", jsonExtract(3), statementPlan{values: 2, documents: 1}, walk(3), statementLimit{bytes: 6291456, reason: planWideValues(8)}},
		{"json_extract with three paths", jsonExtract(4), statementPlan{values: 2, documents: 1}, walk(4), statementLimit{bytes: 6291456, reason: planWideValues(8)}},
		{"json_extract with 399 paths", jsonExtract(400), statementPlan{values: 2, documents: 1}, walk(400), statementLimit{bytes: 1345541, reason: walkReason("json_extract")}},
		{"a result register above the arguments is no argument", []string{"Column 0 8 3", "String8 0 4 0 $.p0", "Function 2 3 20 json_extract(-1)", "ResultRow 20 1 0"},
			statementPlan{values: 2, documents: 1}, nil, statementLimit{bytes: 6291456, reason: planWideValues(8)}},
		{"registers above the arguments bound their number", jsonExtract(2, "Column 0 9 9"), statementPlan{values: 3, documents: 1}, walk(7),
			statementLimit{bytes: 5592405, reason: planWideValues(9)}},
		{"the smallest cap wins", append([]string{"Column 0 8 3", "String 100000 4 0 x", "Function 2 3 11 instr(2)"},
			append(planJSONPaths(5, 2), "Function 14 3 7 json_extract(-1)", "ResultRow 5 1 0")...),
			statementPlan{values: 2, documents: 1},
			[]valueCap{{bytes: 343597, reason: needleReason("instr")}, walk(4)[0]},
			statementLimit{bytes: 343597, reason: needleReason("instr")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := measureStatement(planProgram(t, c.body...))
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			want := c.plan
			want.caps = c.caps
			if !planSame(plan, want) {
				t.Fatalf("plan = %+v, want %+v", plan, want)
			}
			if got, err := plan.limit(planTestCeiling); err != nil || got != c.limit {
				t.Fatalf("limit = %+v, %v, want %+v", got, err, c.limit)
			}
		})
	}
}

func TestPlanRefusesWhatItCannotMeasure(t *testing.T) {
	cases := []struct {
		name, line, message string
	}{
		{"function without an argument count", "Function 0 3 5 instr", "lists no argument count"},
		{"register above the register limit", "Column 0 8 1048577", "a register operand is out of range"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := measureStatement(planListing(t, "Init 0 1 0", c.line, "Halt 0 0 0"))
			if !errors.Is(err, ErrUnknownOpcode) || !strings.Contains(err.Error(), c.message) {
				t.Fatalf("error = %v, want %v with %q", err, ErrUnknownOpcode, c.message)
			}
		})
	}
}

func TestPlanArgumentCount(t *testing.T) {
	jsonCall := func(extra ...string) []string {
		return append([]string{"Column 0 8 3", "String8 0 4 0 $.a"}, extra...)
	}
	cases := []struct {
		name string
		body []string
		call int
		want int
	}{
		{"a function with a fixed number of arguments", []string{"Column 0 8 3", "Column 0 9 4", "Function 0 3 5 instr(2)"}, 2, 2},
		{"a function without arguments", []string{"Function 0 0 1 random(0)"}, 0, 0},
		{"a variadic function without arguments", []string{"Function 0 0 1 printf(-1)"}, 0, 0},
		{"a function that takes any number", jsonCall("Function 2 3 5 json_extract(-1)"), 2, 2},
		{"the result register is no argument", jsonCall("Function 2 3 9 json_extract(-1)"), 2, 2},
		{"a register above the arguments", jsonCall("Column 0 9 9", "Function 2 3 5 json_extract(-1)"), 3, 7},
		{"a block above the arguments", []string{"Copy 1 5 3", "Function 7 2 1 printf(-1)"}, 1, 7},
		{"the result register ends a block", []string{"Copy 1 4 0", "Function 0 2 4 printf(-1)"}, 1, 0},
		{"the result register starts a block", []string{"Copy 1 4 2", "Function 3 2 4 printf(-1)"}, 1, 5},
		{"the result register is inside a block", []string{"Copy 1 4 1", "Function 3 2 5 printf(-1)"}, 1, 3},
		{"a block below the arguments", []string{"Copy 1 0 1", "Function 0 2 1 random(0)"}, 1, 0},
		{"no register at or above the arguments", []string{"Column 0 2 1", "Function 0 4 1 printf(-1)"}, 1, 0},
		{"a writer after the call", jsonCall("Function 2 3 5 json_extract(-1)", "Column 0 9 9"), 2, 2},
		{"a register above the arguments written earlier", append([]string{"Column 0 20 20"}, jsonCall("Function 2 3 5 json_extract(-1)")...), 3, 2},
		{"a temporary above the arguments written between them", []string{"Column 0 8 3", "Column 0 9 20", "Column 0 10 4", "Function 0 3 6 printf(-1)"}, 3, 2},
		{"a lower argument written after a higher one", []string{"Column 0 8 4", "Column 0 9 3", "Column 0 20 20", "Function 0 3 6 printf(-1)"}, 3, 1},
		{"a register above the arguments written before the argument code", []string{"Column 0 20 20", "Column 0 8 3", "Function 0 3 5 json_extract(-1)"}, 2, 1},
		{"arguments written by one block", []string{"Null 0 3 5", "Function 7 3 6 printf(-1)"}, 1, 3},
		{"the result register ends a block of arguments", []string{"Null 0 3 6", "Function 0 3 6 printf(-1)"}, 1, 3},
		{"arguments at the end of a block of registers", []string{"Column 0 8 126", "Column 0 9 127", "Function 0 126 128 printf(-1)"}, 2, 2},
		{"a register reused by a later call", []string{"Column 0 8 3", "Function 2 3 5 printf(-1)", "Column 0 9 3", "Function 2 3 6 printf(-1)"}, 3, 2},
		{"a writer in the other section", []string{"Init 0 3 0", "Function 0 3 5 printf(-1)", "Halt 0 0 0", "Column 0 9 3"}, 1, 0},
		{"arguments in a later block of registers", []string{"Column 0 8 3", "Column 0 9 70", "Function 0 3 71 printf(-1)"}, 2, 68},
		{"the first written register is above the first argument", []string{"Column 0 8 70", "Function 0 3 71 printf(-1)"}, 1, 68},
		{"a later constant with a set mask bit", []string{"Init 0 4 0", "Column 0 8 3", "Function 2 3 5 json_extract(-1)", "Column 0 9 9", "String8 0 4 0 $.a"}, 2, 2},
		{"a later constant with a clear mask bit", []string{"Init 0 4 0", "Column 0 8 3", "Function 0 3 5 json_extract(-1)", "Column 0 9 9", "String8 0 4 0 $.a"}, 2, 1},
		{"a constant far above with a set mask bit", []string{"Init 0 3 0", "Column 0 8 3", "Function 66 3 5 json_extract(-1)", "Noop 0 0 0", "String8 0 9 0 x"}, 2, 7},
		{"a constant far above with a clear mask bit", []string{"Init 0 3 0", "Column 0 8 3", "Function 2 3 5 json_extract(-1)", "Noop 0 0 0", "String8 0 9 0 x"}, 2, 2},
		{"a mask bit above the thirty-first is ignored", []string{"Column 0 8 3", "Function 4294967296 3 5 printf(-1)"}, 1, 1},
		{"a call in the setup section", []string{"Init 0 3 0", "Column 0 9 9", "Halt 0 0 0", "String8 0 4 0 $.a", "Function 2 3 5 json_extract(-1)", "String8 0 12 0 $.b"}, 4, 2},
		{"a constant first argument", []string{"Init 0 4 0", "Column 0 8 4", "Function 2 3 5 json_extract(-1)", "Noop 0 0 0", "String8 0 3 0 $.a"}, 2, 2},
		{"a constant argument between written ones", []string{"Init 0 6 0", "Column 0 8 3", "Noop 0 0 0", "Column 0 9 5", "Function 6 3 6 json_extract(-1)", "Halt 0 0 0", "String8 0 4 0 $.a", "Goto 0 1 0"}, 4, 3},
		{"a narrow call ignores the constants beyond the mask", append([]string{"Init 0 34 0"}, append(planIntegers(65, 2, 31), "Function 2147483647 2 1 char(-1)", "Halt 0 0 0", "String8 0 40 0 x")...), 32, 31},
		{"a wide call counts the constants beyond the mask", append([]string{"Init 0 35 0"}, append(planIntegers(65, 2, 32), "Function -1 2 1 char(-1)", "Halt 0 0 0", "String8 0 40 0 x")...), 33, 39},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			program := planListing(t, c.body...)
			if got := argumentCounts(program)[c.call]; got != c.want {
				t.Fatalf("argumentCounts = %d, want %d", got, c.want)
			}
		})
	}
}

func planIntegers(value, first, count int) []string {
	lines := make([]string, count)
	for i := range lines {
		lines[i] = fmt.Sprintf("Integer %d %d 0", value, first+i)
	}
	return lines
}

func planFilterUses(program []planInstruction) []patternUse {
	var uses []patternUse
	for a, in := range program {
		if in.opcode == "VFilter" {
			uses = append(uses, patternUse{statement: a, register: in.p3 + 2})
		}
	}
	return uses
}

func TestPlanPatternBound(t *testing.T) {
	block := func(bytes int) []string {
		return []string{
			"Init 0 13 0", "VOpen 0 0 0", "Once 0 5 0", "String8 0 5 0 ABCD", "Function 1 5 4 cjk_bigrams(1)",
			"Concat 6 4 3", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 12 1 M1", "Rowid 0 7 0",
			"ResultRow 7 1 0", "VNext 0 9 0", "Halt 0 0 0", "Transaction 0 0 62", "String8 0 6 0 " + strings.Repeat("x", bytes), "Goto 0 1 0",
		}
	}
	cases := []struct {
		name  string
		lines []string
		want  []int
	}{
		{"literal before the filter", []string{
			"Init 0 10 0", "VOpen 0 0 0", "String8 0 3 0 abc", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 9 1 M1",
			"Rowid 0 4 0", "ResultRow 4 1 0", "VNext 0 6 0", "Halt 0 0 0", "Transaction 0 0 62", "Goto 0 1 0"}, []int{3}},
		{"constant block at the maximum", block(1012), []int{1024}},
		{"constant block one byte over", block(1013), []int{1025}},
		{"constant block saturation", block(2000), []int{patternCeiling}},
		{"concatenation of two literals", []string{
			"Init 0 1 0", "Integer 0 3 0", "Integer 1 4 0", "String8 0 6 0 ab", "String8 0 7 0 cde", "Concat 6 7 5",
			"VFilter 0 8 3 M1", "Halt 0 0 0"}, []int{5}},
		{"copies and moves", []string{
			"Init 0 1 0", "String8 0 3 0 ab", "String8 0 4 0 cde", "Copy 3 5 1", "Move 5 7 2", "SCopy 8 3 0",
			"Integer 0 1 0", "Integer 1 2 0", "VFilter 0 10 1 M1", "Halt 0 0 0"}, []int{3}},
		{"cjk_bigrams of a literal", []string{
			"Init 0 1 0", "String8 0 5 0 " + strings.Repeat("漢", 12), "Function 1 5 4 cjk_bigrams(1)", "SCopy 4 3 0",
			"Integer 0 1 0", "Integer 1 2 0", "VFilter 0 9 1 M1", "Halt 0 0 0"}, []int{108}},
		{"cjk_bigrams twice", []string{
			"Init 0 1 0", "String8 0 5 0 abcd", "Function 1 5 4 cjk_bigrams(1)", "Function 1 4 3 cjk_bigrams(1)",
			"Integer 0 1 0", "Integer 1 2 0", "VFilter 0 9 1 M1", "Halt 0 0 0"}, []int{36}},
		{"straight line growth of the same register", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "String8 0 4 0 de", "Concat 4 3 3", "Integer 0 1 0", "Integer 1 2 0",
			"VFilter 0 8 1 M1", "Halt 0 0 0"}, []int{5}},
		{"concatenation in a loop that feeds itself", []string{
			"Init 0 2 0", "String8 0 3 0 abc", "String8 0 4 0 de", "VFilter 0 7 1 M1", "Concat 4 3 3", "Goto 0 3 0", "Halt 0 0 0"}, []int{opaquePattern}},
		{"cjk_bigrams in a loop that feeds itself", []string{
			"Init 0 2 0", "String8 0 3 0 abc", "VFilter 0 6 1 M1", "Function 0 3 3 cjk_bigrams(1)", "Goto 0 2 0", "Halt 0 0 0"}, []int{opaquePattern}},
		{"concatenation in a loop without feedback", []string{
			"Init 0 2 0", "String8 0 3 0 abc", "String8 0 4 0 de", "VFilter 0 7 1 M1", "Concat 4 4 3", "Goto 0 3 0", "Halt 0 0 0"}, []int{4}},
		{"column overwrites the literal", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "Column 0 8 3", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 7 1 M1", "Halt 0 0 0"}, []int{opaquePattern}},
		{"two literal branches", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "If 1 4 1", "String8 0 3 0 de", "Integer 0 1 0", "Integer 1 2 0",
			"VFilter 0 8 1 M1", "Halt 0 0 0"}, []int{3}},
		{"one computed branch", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "If 1 4 1", "Function 1 3 3 lower(1)", "Integer 0 1 0", "Integer 1 2 0",
			"VFilter 0 8 1 M1", "Halt 0 0 0"}, []int{opaquePattern}},
		{"column rewrites the register each pass", []string{
			"Init 0 2 0", "String8 0 3 0 abc", "VFilter 0 6 1 M1", "Column 0 8 3", "Goto 0 2 0", "Halt 0 0 0"}, []int{opaquePattern}},
		{"subroutine writes the pattern", []string{
			"Init 0 1 0", "BeginSubrtn 0 4 0", "String8 0 3 0 abc", "Gosub 4 7 0", "VFilter 0 9 1 M1", "ResultRow 0 0 0",
			"Halt 0 0 0", "String8 0 3 0 defg", "Return 4 0 0", "Halt 0 0 0"}, []int{4}},
		{"return falls through", []string{
			"Init 0 1 0", "BeginSubrtn 0 4 0", "Gosub 4 6 0", "VFilter 0 8 1 M1", "ResultRow 0 0 0", "Halt 0 0 0",
			"String8 0 3 0 de", "Return 4 0 1", "VFilter 0 10 1 M1", "ResultRow 0 0 0", "Halt 0 0 0"}, []int{2, 2}},
		{"return to an address that no instruction wrote", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "String8 0 4 0 x", "Return 4 0 0", "Halt 0 0 0", "String8 0 3 0 de",
			"VFilter 0 8 1 M1", "Halt 0 0 0"}, []int{3}},
		{"jump to three addresses", []string{
			"Init 0 1 0", "String8 0 3 0 ab", "Jump 4 5 6", "Halt 0 0 0", "String8 0 3 0 cde", "String8 0 3 0 f",
			"VFilter 0 8 1 M1", "Halt 0 0 0"}, []int{2}},
		{"jump into a block that nothing else reaches", []string{
			"Init 0 1 0", "String8 0 3 0 abc", "Jump 4 4 4", "Halt 0 0 0", "VFilter 0 6 1 M1", "Halt 0 0 0"}, []int{3}},
		{"coroutine writes the pattern", []string{
			"Init 0 1 0", "InitCoroutine 5 0 5", "Yield 5 0 0", "VFilter 0 8 1 M1", "Halt 0 0 0", "String8 0 3 0 abcd",
			"Yield 5 9 0", "EndCoroutine 5 0 0", "Halt 0 0 0", "Halt 0 0 0"}, []int{4}},
		{"constant block that no jump returns to", []string{
			"Init 0 3 0", "String8 0 3 0 abc", "Halt 0 0 0", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 7 1 M1", "Halt 0 0 0"}, []int{opaquePattern}},
		{"register that no instruction writes", []string{
			"Init 0 1 0", "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 5 1 M1", "Halt 0 0 0"}, []int{opaquePattern}},
		{"pattern after a column of a right join", []string{
			"Init 0 1 8", "String8 0 3 0 abcde", "Column 0 8 2", "Halt 0 0 0", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0", "Halt 0 0 0",
			"VFilter 0 10 1 M1", "Halt 0 0 0"}, []int{5}},
		{"two calls of one subroutine", []string{
			"Init 0 1 0", "String8 0 3 0 abcd", "BeginSubrtn 0 5 0", "Gosub 5 10 0", "VFilter 0 12 1 M1", "Gosub 5 10 0", "VFilter 0 12 1 M1",
			"Halt 0 0 0", "Noop 0 0 0", "Noop 0 0 0", "String8 0 3 0 ab", "Return 5 0 0", "Halt 0 0 0"}, []int{2, 2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			program := planListing(t, c.lines...)
			if got := tracePatterns(program, planFilterUses(program)); !slices.Equal(got, c.want) {
				t.Fatalf("bounds = %v, want %v", got, c.want)
			}
		})
	}
	if got := tracePatterns(planListing(t, "Halt 0 0 0"), []patternUse{{statement: 0, register: -1}}); !slices.Equal(got, []int{opaquePattern}) {
		t.Fatalf("a register without a number gives %v, want %d", got, opaquePattern)
	}
}

func TestPlanPatternWriterForms(t *testing.T) {
	cases := map[string]int{
		"Copy 3 3 0":                    3,
		"SCopy 3 3 0":                   3,
		"PureFunc 1 3 3 cjk_bigrams(1)": 9,
		"String 5 3 0 abcde":            5,
		"String 0 3 0 abcde":            0,
		"Function 1 3 3 cjk_bigrams(2)": opaquePattern,
		"Function 1 3 3 char(1)":        opaquePattern,
		"Function 1 3 3 lower(1)":       opaquePattern,
		"Function 1 3 3 substr(3)":      opaquePattern,
		"Cast 3 68 0":                   opaquePattern,
		"Affinity 3 1 0 TEXT":           opaquePattern,
		"MustBeInt 3 0 0":               opaquePattern,
		"TypeCheck 3 1 1 TEXT":          opaquePattern,
		"Column 0 8 3":                  opaquePattern,
	}
	var names []string
	for name := range cases {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			program := planListing(t, "Init 0 1 0", "String8 0 3 0 abc", name, "VFilter 0 5 1 M1", "Halt 0 0 0")
			if got := tracePatterns(program, planFilterUses(program)); !slices.Equal(got, []int{cases[name]}) {
				t.Fatalf("bound = %v, want %d", got, cases[name])
			}
		})
	}
}

func TestPlanPatternWalkBudget(t *testing.T) {
	const filters = 3000
	lines := []string{"Init 0 1 0", "String8 0 3 0 abc"}
	for range filters {
		lines = append(lines, "VFilter 0 0 1 M1")
	}
	program := planListing(t, lines...)
	bounds := tracePatterns(program, planFilterUses(program))
	if len(bounds) != filters || bounds[0] != 3 || bounds[filters-1] != opaquePattern {
		t.Fatalf("first bound = %v, last bound = %v", bounds[0], bounds[filters-1])
	}
	first := 2
	for first*(first+1) <= 2*(patternWalkSteps+1) {
		first++
	}
	if first >= filters || bounds[first-3] != 3 || bounds[first-2] != opaquePattern {
		t.Fatalf("the walk budget ends at filter %d, bounds there = %v, %v", first, bounds[first-3], bounds[first-2])
	}
	for _, bound := range bounds[first-2:] {
		if bound != opaquePattern {
			t.Fatalf("a bound after the walk budget = %d, want %d", bound, opaquePattern)
		}
	}
}

func TestPlanPatternRefusalAndCap(t *testing.T) {
	filter := func(bytes int) []planInstruction {
		return planProgram(t, "VOpen 0 0 0", "String8 0 3 0 "+strings.Repeat("x", bytes), "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 7 1 M1")
	}
	plan, err := measureStatement(filter(maxMatchPatternBytes))
	if err != nil || len(plan.caps) != 0 {
		t.Fatalf("pattern of %d bytes: plan = %+v, %v", maxMatchPatternBytes, plan, err)
	}
	_, err = measureStatement(filter(maxMatchPatternBytes + 1))
	if !errors.Is(err, ErrMatchPatternTooLong) || !strings.Contains(err.Error(), "more than 1024 bytes, at most 1024 bytes") {
		t.Fatalf("pattern of %d bytes: %v", maxMatchPatternBytes+1, err)
	}
	_, err = measureStatement(filter(10 * maxMatchPatternBytes))
	if !errors.Is(err, ErrMatchPatternTooLong) || !strings.Contains(err.Error(), "more than 1024 bytes") {
		t.Fatalf("pattern of %d bytes: %v", 10*maxMatchPatternBytes, err)
	}
	plan, err = measureStatement(planProgram(t, "VOpen 0 0 0", "String8 0 5 0 ABCD", "Once 0 5 0", "Function 1 5 4 cjk_bigrams(1)", "SCopy 4 3 0",
		"Integer 0 1 0", "Integer 1 2 0", "VFilter 0 10 1 M1"))
	if err != nil || len(plan.caps) != 0 {
		t.Fatalf("cjk_bigrams pattern: plan = %+v, %v", plan, err)
	}
	for _, name := range []string{"lower(1)", "cast", "column"} {
		lines := []string{"VOpen 0 0 0", "String8 0 5 0 ABCD", "Once 0 5 0"}
		switch name {
		case "lower(1)":
			lines = append(lines, "Function 1 5 4 lower(1)", "SCopy 4 3 0")
		case "cast":
			lines = append(lines, "String8 0 3 0 ABCD", "Cast 3 68 0")
		case "column":
			lines = append(lines, "OpenRead 0 8 0 9", "Column 0 8 3")
		}
		lines = append(lines, "Integer 0 1 0", "Integer 1 2 0", "VFilter 0 12 1 M1")
		plan, err = measureStatement(planProgram(t, lines...))
		if err != nil || !slices.Equal(plan.caps, []valueCap{{bytes: maxMatchPatternBytes, reason: computedMatchReason}}) {
			t.Fatalf("%s pattern: plan = %+v, %v", name, plan, err)
		}
	}
}

func TestPlanMatchPatterns(t *testing.T) {
	cases := map[string][]patternUse{
		"M1":   {{0, 3}},
		"M12":  {{0, 3}},
		"M0M1": {{0, 3}, {0, 4}},
		"rM0":  {{0, 4}},
		"M1r":  {{0, 3}},
		"L0G1": nil,
		"=<>":  nil,
		"D":    {{0, 3}, {0, 4}},
		"xM1":  {{0, 3}, {0, 4}},
		"Mx":   {{0, 3}, {0, 4}},
		"M 1":  {{0, 3}, {0, 4}},
	}
	var names []string
	for name := range cases {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		in := planInstruction{opcode: "VFilter", p1: 0, p2: 9, p3: 1, p4: name}
		if got := matchPatterns(0, in, 6, 2); !slices.Equal(got, cases[name]) {
			t.Fatalf("filter string %q gives %v, want %v", name, got, cases[name])
		}
	}
	in := planInstruction{opcode: "VFilter", p3: 3, p4: "M1"}
	if got := matchPatterns(0, in, 5, 1); !slices.Equal(got, []patternUse{{0, -1}}) {
		t.Fatalf("argument above the register count gives %v", got)
	}
	if got := matchPatterns(0, in, 6, 0); !slices.Equal(got, []patternUse{{0, 5}}) {
		t.Fatalf("a filter without an integer argument count gives %v", got)
	}
}

func TestPlanFlowEdges(t *testing.T) {
	cases := []struct {
		name      string
		lines     []string
		unbounded []int
		from      []int
		want      [][]int
	}{
		{"fall through", []string{"Init 0 1 0", "Noop 0 0 0", "Noop 0 0 0"}, nil, []int{1, 2}, [][]int{{0}, {1}}},
		{"halt", []string{"Init 0 1 0", "Noop 0 0 0", "Halt 0 0 0", "Noop 0 0 0"}, nil, []int{3}, [][]int{nil}},
		{"init", []string{"Init 0 3 0", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0"}, nil, []int{1, 3}, [][]int{nil, {0, 2}}},
		{"goto", []string{"Init 0 1 0", "Goto 0 3 0", "Noop 0 0 0", "Noop 0 0 0"}, nil, []int{2, 3}, [][]int{nil, {1, 2}}},
		{"gosub and return", []string{"Init 0 1 0", "Gosub 2 4 0", "Noop 0 0 0", "Noop 0 0 0", "Return 2 0 0"}, nil,
			[]int{1, 2, 3, 4}, [][]int{{0}, {4}, {2}, {1, 3}}},
		{"a return address of two calls", []string{"Null 0 2 2", "Gosub 2 6 0", "Gosub 2 6 0", "Noop 0 0 0", "Noop 0 0 0", "Return 2 0 0", "Noop 0 0 0"}, nil,
			[]int{2, 3, 6}, [][]int{{5}, {5}, {1, 2, 5}}},
		{"return without a writer falls through", []string{"Return 2 0 1", "Noop 0 0 0"}, []int{0}, []int{1}, [][]int{{0}}},
		{"condition", []string{"Ge 1 3 2", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0"}, nil, []int{1, 3}, [][]int{{0}, {0, 2}}},
		{"seek that can skip one", []string{"SeekGE 2 4 2 1", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0"}, nil,
			[]int{1, 2, 3, 4}, [][]int{{0}, {0, 1}, {2}, {0, 3}}},
		{"seek end without a target", []string{"SeekEnd 0 0 0", "Noop 0 0 0"}, nil, []int{1}, [][]int{{0}}},
		{"once", []string{"Once 0 3 0", "Noop 0 0 0", "Noop 0 0 0", "Noop 0 0 0"}, nil, []int{1, 3}, [][]int{{0}, {0, 2}}},
		{"end of a coroutine", []string{"Init 0 1 0", "Noop 0 0 0", "Yield 5 6 0", "EndCoroutine 5 0 0", "Noop 0 0 0",
			"Yield 5 0 0", "Noop 0 0 0"}, []int{3}, []int{3, 4, 6}, [][]int{{2, 5}, nil, {2, 5}}},
		{"column of a right join", []string{"Init 0 1 5", "Noop 0 0 0", "Column 0 8 1", "Halt 0 0 0", "Noop 0 0 0", "Noop 0 0 0"}, nil,
			[]int{3, 5}, [][]int{{2}, {2, 4}}},
		{"a Null block over the register of a coroutine", []string{"Null 0 2 3", "InitCoroutine 3 2 5", "Yield 3 6 0", "Noop 0 0 0", "Noop 0 0 0",
			"EndCoroutine 3 0 0", "Noop 0 0 0"}, []int{2, 5}, nil, nil},
		{"jump", []string{"Gosub 1 9 0", "Jump 1 2 3", "Noop 0 0 0", "Noop 0 0 0"}, []int{1}, []int{1, 2, 3}, [][]int{nil, nil, {2}}},
		{"coroutine", []string{"Init 0 1 0", "InitCoroutine 5 0 5", "Yield 5 0 0", "VFilter 0 8 1 M1", "Halt 0 0 0", "String8 0 3 0 abcd",
			"Yield 5 9 0", "EndCoroutine 5 0 0", "Halt 0 0 0", "Halt 0 0 0"}, []int{7},
			[]int{1, 2, 3, 4, 5, 6, 7, 8, 9},
			[][]int{{0}, {1}, {2, 6}, {3}, {2, 6}, {5}, {2, 6}, {3}, {2, 6}}},
		{"out of range targets", []string{"Goto 0 9 0", "Noop 0 0 0"}, nil, []int{1}, [][]int{nil}},
		{"the end of a coroutine that has no start", []string{"Yield 5 3 0", "Noop 0 0 0", "EndCoroutine 5 0 0"}, []int{2},
			[]int{1, 2}, [][]int{{0}, {0, 1}}},
		{"a yield through a register that a Null wrote", []string{"Null 0 2 2", "Gosub 2 5 0", "Yield 2 0 0", "Noop 0 0 0", "Return 2 0 0", "Noop 0 0 0"}, []int{2},
			[]int{2, 5}, [][]int{{4}, {1, 4}}},
		{"a return address that an integer wrote", []string{"Integer 7 2 0", "Return 2 0 0", "Noop 0 0 0"}, []int{1},
			[]int{2}, [][]int{{1}}},
		{"the code after a coroutine ends", []string{"Init 0 1 0", "InitCoroutine 5 0 6", "Yield 5 9 0", "VFilter 0 0 1 M1", "Halt 0 0 0", "Halt 0 0 0",
			"Yield 5 0 0", "EndCoroutine 5 0 0", "Halt 0 0 0", "Noop 0 0 0"}, []int{7},
			[]int{9}, [][]int{{2, 6}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			flow := newPatternFlow(planListing(t, c.lines...))
			if !slices.Equal(flow.unbounded, c.unbounded) {
				t.Fatalf("unbounded = %v, want %v", flow.unbounded, c.unbounded)
			}
			for i, at := range c.from {
				if got := planFlowSources(flow, at); !slices.Equal(got, c.want[i]) {
					t.Fatalf("sources of %d = %v, want %v", at, got, c.want[i])
				}
			}
		})
	}
}

func planFlowSources(flow *patternFlow, at int) []int {
	all := append([]int(nil), flow.predecessors[at]...)
	for _, register := range flow.reached[at] {
		all = append(all, flow.transfers[register]...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func TestPlanSmallParts(t *testing.T) {
	keywords := map[string]string{
		"SELECT 1":                         "SELECT",
		"  select 1":                       "SELECT",
		"\n\tPRAGMA table_info(events)":    "PRAGMA",
		"-- comment\nSELECT 1":             "SELECT",
		"/* block */ SELECT 1":             "SELECT",
		"/* a */ /* b */ EXPLAIN SELECT 1": "EXPLAIN",
		"/* unterminated":                  "",
		"-- only a comment":                "",
		"":                                 "",
		"   ":                              "",
		"EXPLAINED SELECT 1":               "EXPLAINED",
	}
	for query, want := range keywords {
		if got := firstKeyword(query); got != want {
			t.Errorf("first keyword of %q = %q, want %q", query, got, want)
		}
	}
	planned := map[string]bool{
		"SELECT 1": true, "explain select 1": false, "PRAGMA table_info(events)": false,
		" /* x */ pragma table_xinfo(events)": false, "-- note\nSELECT 1": true, "WITH t AS (SELECT 1) SELECT * FROM t": true,
	}
	for query, want := range planned {
		if got := statementNeedsPlan(query); got != want {
			t.Errorf("statementNeedsPlan(%q) = %t, want %t", query, got, want)
		}
	}
	calls := []struct {
		p4      string
		name    string
		count   int
		counted bool
	}{
		{"instr(2)", "instr", 2, true},
		{"strftime(-1)", "strftime", -1, true},
		{"cjk_bigrams(1)", "cjk_bigrams", 1, true},
		{"substring(-2)", "substring", -2, true},
		{"count(0)", "count", 0, true},
		{"max(0)", "max", 0, true},
		{"instr", "instr", 0, false},
		{"instr(x)", "instr", 0, false},
		{"json_object(", "json_object(", 0, false},
	}
	for _, c := range calls {
		name, count, counted := functionCall(c.p4)
		if name != c.name || count != c.count || counted != c.counted {
			t.Errorf("functionCall(%q) = %q, %d, %t", c.p4, name, count, counted)
		}
	}
	blocks := map[string][2]int{
		"Copy 3 5 1": {5, 2}, "Move 3 7 2": {7, 2}, "Null 0 2 4": {2, 3}, "Null 0 4 2": {0, 0}, "BeginSubrtn 0 2 0": {0, 0},
		"Affinity 2 0 0 TEXT": {2, 4}, "TypeCheck 2 3 0": {2, 3}, "MakeRecord 3 2 5": {3, 2}, "ReleaseReg 2 2 0": {2, 2},
		"Checkpoint 0 0 1": {1, 3}, "IntegrityCk 2 0 0": {2, 2}, "Column 0 8 3": {0, 0},
	}
	var lines []string
	for line := range blocks {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	for _, line := range lines {
		block := planListing(t, line)[0].block()
		if block.first != blocks[line][0] || block.count != blocks[line][1] {
			t.Errorf("%s writes registers %d..%d, want %d and %d", line, block.first, block.count, blocks[line][0], blocks[line][1])
		}
	}
	writes := []struct {
		line           string
		register, want int
	}{
		{"Copy 3 5 1", 5, 1}, {"Copy 3 5 1", 6, 1}, {"Copy 3 5 1", 7, 0}, {"Copy 3 5 1", 3, 0},
		{"AggFinal 1 0 3", 1, 1}, {"AggFinal 1 0 3", 3, 1}, {"AggFinal 1 0 3", 2, 0}, {"VFilter 0 0 1", 1, 0},
		{"Null 0 2 4", 3, 1}, {"Affinity 2 2 0 TEXT", 3, 1},
	}
	for _, w := range writes {
		if got := writesRegister(planListing(t, w.line)[0], w.register); got != (w.want == 1) {
			t.Errorf("%s writes register %d = %t, want %t", w.line, w.register, got, w.want == 1)
		}
	}
}

const (
	planNull planKind = iota
	planText
	planAddress
)

type planKind uint8

type planCell struct {
	kind   planKind
	size   int
	origin int
}

type planExecution struct {
	pc     int
	cells  [6]planCell
	passed uint16
}

func planRegister(number int) bool { return number >= 1 && number < 6 }

type planTruth struct {
	sizes     map[patternUse]int
	reached   []bool
	truncated bool
}

func planPatternTruth(program []planInstruction) *planTruth {
	const stepLimit = 2000
	truth := planTruth{sizes: map[patternUse]int{}, reached: make([]bool, len(program))}
	visited := map[planExecution]bool{}
	queue := []planExecution{{}}
	textSize := func(cell planCell) int {
		if cell.kind == planAddress {
			return len(strconv.Itoa(cell.size))
		}
		return cell.size
	}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > stepLimit {
			truth.truncated = true
			break
		}
		state := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if visited[state] {
			continue
		}
		visited[state] = true
		truth.reached[state.pc] = true
		for r := 1; r <= 3; r++ {
			truth.sizes[patternUse{statement: state.pc, register: r}] = state.cells[r].size
		}
		in := program[state.pc]
		next := state
		next.pc++
		branch := func(target int) {
			if target >= 0 && target < len(program) {
				other := next
				other.pc = target
				queue = append(queue, other)
			}
		}
		address := planCell{kind: planAddress, size: state.pc, origin: state.pc}
		switch in.opcode {
		case "Halt":
			continue
		case "String8":
			if !planRegister(in.p2) {
				return nil
			}
			next.cells[in.p2] = planCell{kind: planText, size: len(in.p4), origin: state.pc}
		case "Concat":
			if !planRegister(in.p1) || !planRegister(in.p2) || !planRegister(in.p3) {
				return nil
			}
			first, second := state.cells[in.p1], state.cells[in.p2]
			next.cells[in.p3] = planCell{kind: planText, size: min(textSize(first)+textSize(second), patternCeiling), origin: state.pc}
		case "Copy", "Move":
			count := in.p3
			if in.opcode == "Copy" {
				count++
			}
			if in.p1+count > 6 || in.p2+count > 6 || in.p1 < 1 || in.p2 < 1 || count < 1 {
				return nil
			}
			for i := range count {
				next.cells[in.p2+i] = state.cells[in.p1+i]
				if in.opcode == "Move" {
					next.cells[in.p1+i] = planCell{}
				}
			}
		case "SCopy":
			if !planRegister(in.p1) || !planRegister(in.p2) {
				return nil
			}
			next.cells[in.p2] = state.cells[in.p1]
		case "Function":
			if !planRegister(in.p2) || !planRegister(in.p3) {
				return nil
			}
			next.cells[in.p3] = planCell{kind: planText, size: min(3*textSize(state.cells[in.p2]), patternCeiling), origin: state.pc}
		case "Goto":
			next.pc = in.p2
		case "If":
			branch(in.p2)
		case "SeekGE":
			branch(in.p2)
			branch(next.pc + 1)
		case "Once":
			if state.passed&(1<<state.pc) != 0 {
				next.pc = in.p2
			} else {
				next.passed |= 1 << state.pc
			}
		case "Gosub":
			if !planRegister(in.p1) {
				return nil
			}
			next.cells[in.p1] = address
			next.pc = in.p2
		case "BeginSubrtn", "Null":
			if in.p2 < 1 || in.p3 >= 6 {
				return nil
			}
			for r := in.p2; r <= in.p3; r++ {
				next.cells[r] = planCell{}
			}
			if in.p3 < in.p2 {
				next.cells[in.p2] = planCell{}
			}
		case "Return":
			cell := state.cells[in.p1]
			switch {
			case cell.kind == planAddress:
				next.pc = cell.size + 1
			case in.p3 != 1:
				return nil
			}
		case "InitCoroutine":
			if !planRegister(in.p1) {
				return nil
			}
			next.cells[in.p1] = planCell{kind: planAddress, size: in.p3 - 1, origin: state.pc}
			if in.p2 != 0 {
				next.pc = in.p2
			}
		case "Yield":
			cell := state.cells[in.p1]
			if cell.kind != planAddress {
				continue
			}
			next.cells[in.p1] = address
			next.pc = cell.size + 1
		case "EndCoroutine":
			cell := state.cells[in.p1]
			if cell.kind != planAddress || cell.size < 0 || cell.size >= len(program) || program[cell.size].opcode != "Yield" {
				continue
			}
			next.cells[in.p1] = planCell{kind: planAddress, size: state.pc - 1, origin: state.pc}
			next.pc = program[cell.size].p2
		case "Jump":
			branch(in.p1)
			branch(in.p2)
			next.pc = in.p3
		}
		if next.pc >= 0 && next.pc < len(program) {
			queue = append(queue, next)
		}
	}
	return &truth
}

func planRandomProgram(random *rand.Rand) []planInstruction {
	length := 4 + random.IntN(6)
	program := make([]planInstruction, length)
	target := func() int { return 1 + random.IntN(length) }
	text := func() int { return 1 + random.IntN(3) }
	subroutine := func() int {
		if random.IntN(8) == 0 {
			return text()
		}
		return 4
	}
	coroutine := func() int {
		if random.IntN(8) == 0 {
			return text()
		}
		return 5
	}
	for at := range program {
		switch choice := random.IntN(29); {
		case choice < 5:
			program[at] = planInstruction{opcode: "String8", p2: text(), p4: strings.Repeat("x", text())}
		case choice < 8:
			program[at] = planInstruction{opcode: "Concat", p1: text(), p2: text(), p3: text()}
		case choice == 8:
			program[at] = planInstruction{opcode: "Copy", p1: text(), p2: text(), p3: random.IntN(2)}
		case choice == 9:
			program[at] = planInstruction{opcode: "Move", p1: text(), p2: text(), p3: 1}
		case choice == 10:
			program[at] = planInstruction{opcode: "SCopy", p1: text(), p2: text()}
		case choice == 11:
			program[at] = planInstruction{opcode: "Function", p2: text(), p3: text(), p4: "cjk_bigrams(1)"}
		case choice == 12:
			program[at] = planInstruction{opcode: "Goto", p2: target()}
		case choice == 13:
			program[at] = planInstruction{opcode: "Jump", p1: target(), p2: target(), p3: target()}
		case choice == 14, choice == 15:
			program[at] = planInstruction{opcode: "If", p1: 1, p2: target(), p3: text()}
		case choice == 16:
			program[at] = planInstruction{opcode: "SeekGE", p2: target()}
		case choice == 17:
			program[at] = planInstruction{opcode: "Once", p2: target()}
		case choice == 18:
			program[at] = planInstruction{opcode: "Gosub", p1: subroutine(), p2: target()}
		case choice == 19:
			program[at] = planInstruction{opcode: "BeginSubrtn", p2: subroutine()}
		case choice == 20:
			program[at] = planInstruction{opcode: "Return", p1: subroutine(), p3: 1}
		case choice == 21:
			program[at] = planInstruction{opcode: "InitCoroutine", p1: coroutine(), p2: target(), p3: target()}
		case choice == 22:
			program[at] = planInstruction{opcode: "Yield", p1: coroutine(), p2: target()}
		case choice == 23:
			program[at] = planInstruction{opcode: "EndCoroutine", p1: coroutine()}
		default:
			program[at] = planInstruction{opcode: "VFilter", p2: target(), p3: 2, p4: "M1"}
		}
	}
	var subroutines, coroutines bool
	for _, in := range program {
		if in.opcode != "Return" && in.opcode != "Yield" && in.opcode != "EndCoroutine" || in.p1 < 4 {
			continue
		}
		written := false
		for _, other := range program {
			written = written || writesRegister(other, in.p1)
		}
		subroutines = subroutines || !written && in.opcode == "Return"
		coroutines = coroutines || !written && in.opcode != "Return"
	}
	repairs := []struct {
		missing bool
		in      planInstruction
	}{
		{subroutines, planInstruction{opcode: "BeginSubrtn", p2: 4, p3: 4}},
		{coroutines, planInstruction{opcode: "InitCoroutine", p1: 5, p2: target(), p3: target()}},
	}
	for _, repair := range repairs {
		if repair.missing {
			program[random.IntN(length)] = repair.in
		}
	}
	var writers []int
	for _, in := range program {
		if in.opcode == "String8" || in.opcode == "Concat" || in.opcode == "Function" || in.opcode == "Copy" || in.opcode == "Move" || in.opcode == "SCopy" {
			for r := 2; r <= 3; r++ {
				if writesRegister(in, r) {
					writers = append(writers, r)
				}
			}
		}
	}
	for at := range program {
		if program[at].opcode == "VFilter" && len(writers) > 0 && random.IntN(8) != 0 {
			program[at].p3 = writers[random.IntN(len(writers))] - 2
		}
	}
	return program
}

func planDescribe(program []planInstruction) string {
	var lines []string
	for at, in := range program {
		lines = append(lines, fmt.Sprintf("%d %s %d %d %d %s", at, in.opcode, in.p1, in.p2, in.p3, in.p4))
	}
	return strings.Join(lines, "\n")
}

func TestPlanPatternFlowMatchesExecutions(t *testing.T) {
	const programs = 6000
	var checked, known, growing, both, invalid, truncated int
	for seed := range programs {
		random := rand.New(rand.NewPCG(uint64(seed), 0x5eed))
		program := planRandomProgram(random)
		truth := planPatternTruth(program)
		if truth == nil {
			invalid++
			continue
		}
		if truth.truncated {
			truncated++
		}
		var uses []patternUse
		for at := range program {
			if truth.reached[at] {
				for r := 1; r <= 3; r++ {
					uses = append(uses, patternUse{statement: at, register: r})
				}
			}
		}
		for i, bound := range tracePatterns(program, uses) {
			want := truth.sizes[uses[i]]
			if bound != opaquePattern && bound < want {
				t.Fatalf("seed %d: register %d on entry to %d has bound %d, but an execution holds %d bytes\n%s", seed, uses[i].register, uses[i].statement, bound, want, planDescribe(program))
			}
			checked++
			if bound != opaquePattern {
				known++
				if want > 0 {
					both++
				}
			}
			if want > 0 {
				growing++
			}
		}
	}
	if checked < 60000 || both < 5000 || invalid > programs/2 {
		t.Fatalf("checked %d register values: %d with a known bound, %d with a value, %d with both; %d of %d programs are not executable and %d end at the step limit", checked, known, growing, both, invalid, programs, truncated)
	}
}

func TestPlanValuesFollowRegisters(t *testing.T) {
	const column = "Column 0 8 3"
	ceiling := statementLimit{bytes: planTestCeiling}
	cases := []struct {
		name  string
		body  []string
		plan  statementPlan
		caps  []valueCap
		limit statementLimit
	}{
		{"a copy of an integer", []string{"Integer 5 1 0", "Copy 1 2 0", "ResultRow 2 1 0"}, statementPlan{}, nil, ceiling},
		{"copies of a column", []string{column, "Copy 3 4 0", "Move 4 5 1", "SCopy 5 6 0", "ResultRow 6 1 0"},
			statementPlan{values: 4}, nil, statementLimit{bytes: 12582912, reason: planWideValues(4)}},
		{"a move and a shallow copy of an integer", []string{"Integer 5 1 0", "Move 1 3 1", "SCopy 3 4 0", "ResultRow 4 1 0"}, statementPlan{}, nil, ceiling},
		{"a copy of a block of columns", []string{column, "Column 0 9 4", "Copy 3 5 1", "ResultRow 6 1 0"},
			statementPlan{values: 4}, nil, statementLimit{bytes: 12582912, reason: planWideValues(4)}},
		{"a narrow result", []string{column, "Function 1 3 4 length(1)", "ResultRow 4 1 0"},
			statementPlan{values: 1}, nil, statementLimit{bytes: 50331648, reason: planWideValues(1)}},
		{"a result that is one of its arguments", []string{column, "Column 0 9 4", "Function 0 3 5 coalesce(2)", "ResultRow 5 1 0"},
			statementPlan{values: 3}, nil, statementLimit{bytes: 16777216, reason: planWideValues(3)}},
		{"a result of integer arguments", []string{"Integer 1 3 0", "Integer 2 4 0", "Function 2 3 5 coalesce(2)", "ResultRow 5 1 0"},
			statementPlan{}, nil, ceiling},
		{"a result of three arguments", []string{"Integer 1 3 0", "Integer 2 4 0", "Column 0 8 5", "Function 2 3 6 coalesce(3)", "ResultRow 6 1 0"},
			statementPlan{values: 2}, nil, statementLimit{bytes: 25165824, reason: planWideValues(2)}},
		{"a condition, a literal, and a column", []string{"Integer 0 3 0", "String8 0 4 0 no", "Column 0 8 5", "Function 0 3 6 iif(3)", "ResultRow 6 1 0"},
			statementPlan{values: 2}, nil, statementLimit{bytes: 25165824, reason: planWideValues(2)}},
		{"a char result bounds its copy", []string{"Function 0 3 4 char(3)", "Copy 4 6 0", "Column 0 8 5", "Function 2 5 5 trim(2)", "ResultRow 5 1 0"},
			statementPlan{values: 1}, []valueCap{{bytes: 44739242, reason: needleReason("trim")}},
			statementLimit{bytes: 44739242, reason: needleReason("trim")}},
		{"a copy of a literal needle", []string{"String8 0 4 0 " + strings.Repeat("x", 1000), "SCopy 4 6 0", "Column 0 8 5", "Function 2 5 7 instr(2)", "ResultRow 7 1 0"},
			statementPlan{values: 1}, []valueCap{{bytes: 34359738, reason: needleReason("instr")}},
			statementLimit{bytes: 34359738, reason: needleReason("instr")}},
		{"a column that replaces a char result", []string{"Function 0 3 4 char(3)", "Copy 4 6 0", "Column 0 9 4", "Column 0 8 5", "Function 2 5 7 trim(2)", "ResultRow 7 1 0"},
			statementPlan{values: 4}, []valueCap{{bytes: 23170, reason: needleReason("trim")}},
			statementLimit{bytes: 23170, reason: needleReason("trim")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := measureStatement(planProgram(t, c.body...))
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			want := c.plan
			want.caps = c.caps
			if !planSame(plan, want) {
				t.Fatalf("plan = %+v, want %+v", plan, want)
			}
			if got, err := plan.limit(planTestCeiling); err != nil || got != c.limit {
				t.Fatalf("limit = %+v, %v, want %+v", got, err, c.limit)
			}
		})
	}
}

func TestPlanColumnsOfTemporaryTables(t *testing.T) {
	const (
		wide   = "Column 0 8 4"
		narrow = "Integer 5 4 0"
		record = "MakeRecord 4 1 5"
		open   = "OpenEphemeral 1 1 0 k(1,B)"
	)
	ceiling := statementLimit{bytes: planTestCeiling}
	const gap = 32
	atGap := append([]string{narrow, record}, slices.Repeat([]string{"Noop 0 0 0"}, gap-2)...)
	pastGap := append([]string{narrow, record}, slices.Repeat([]string{"Noop 0 0 0"}, gap-1)...)
	cases := []struct {
		name  string
		body  []string
		plan  statementPlan
		limit statementLimit
	}{
		{"a wide column of a temporary table", []string{wide, record, open, "Insert 1 5 0", "Column 1 0 6"},
			statementPlan{values: 3, temporaries: 1}, statementLimit{bytes: 16435882, reason: planWideValues(3)}},
		{"a narrow column of a temporary table", []string{narrow, record, open, "Insert 1 5 0", "Column 1 0 6"},
			statementPlan{temporaries: 1}, ceiling},
		{"the second column of a record", []string{narrow, "Column 0 8 5", "MakeRecord 4 2 6", open, "Insert 1 6 0", "Column 1 1 8"},
			statementPlan{values: 3, temporaries: 1}, statementLimit{bytes: 16435882, reason: planWideValues(3)}},
		{"the first column of a record", []string{narrow, "Column 0 8 5", "MakeRecord 4 2 6", open, "Insert 1 6 0", "Column 1 0 8"},
			statementPlan{values: 2, temporaries: 1}, statementLimit{bytes: 24653824, reason: planWideValues(2)}},
		{"a record next to another", []string{narrow, record, "Column 0 8 7", "MakeRecord 7 1 9", open, "Insert 1 5 0", "Column 1 0 6"},
			statementPlan{values: 2, temporaries: 1}, statementLimit{bytes: 24653824, reason: planWideValues(2)}},
		{"a record made at the gap", append(atGap, open, "Insert 1 5 0", "Column 1 0 6"),
			statementPlan{temporaries: 1}, ceiling},
		{"a record made one instruction past the gap", append(pastGap, open, "Insert 1 5 0", "Column 1 0 6"),
			statementPlan{values: 1, temporaries: 1}, statementLimit{bytes: 49307648, reason: planWideValues(1)}},
		{"a record made before a branch", []string{narrow, record, "Goto 0 7 0", "Noop 0 0 0", "Noop 0 0 0", open, "Insert 1 5 0", "Column 1 0 6"},
			statementPlan{values: 1, temporaries: 1}, statementLimit{bytes: 49307648, reason: planWideValues(1)}},
		{"a wide column of a duplicated cursor", []string{wide, record, open, "Insert 1 5 0", "OpenDup 2 1 0", "Column 2 0 6"},
			statementPlan{values: 3, temporaries: 1}, statementLimit{bytes: 16435882, reason: planWideValues(3)}},
		{"a narrow column of a duplicated cursor", []string{narrow, record, open, "Insert 1 5 0", "OpenDup 2 1 0", "Column 2 0 6"},
			statementPlan{temporaries: 1}, ceiling},
		{"a narrow column of a duplicated table cursor", []string{"OpenRead 0 8 0 9", narrow, record, "OpenDup 2 0 0", "Column 2 0 6"},
			statementPlan{values: 1}, statementLimit{bytes: 50331648, reason: planWideValues(1)}},
		{"a column of a table cursor and a temporary table", []string{narrow, record, open, "Insert 1 5 0", "Close 1 0 0", "OpenRead 1 8 0 9", "Column 1 0 6"},
			statementPlan{values: 1, temporaries: 1}, statementLimit{bytes: 49307648, reason: planWideValues(1)}},
		{"a wide record in the output of a sorter", []string{wide, record, "SorterOpen 1 0 2 k(1,B,B)", "SorterInsert 1 5 0", "SorterSort 1 0 0", "SorterData 1 6 3", "OpenPseudo 3 6 2", "Column 3 0 7"},
			statementPlan{values: 4, sorted: 1, spillers: 1, temporaries: 1}, statementLimit{bytes: 2387057, reason: planWideValues(18)}},
		{"a narrow record in the output of a sorter", []string{narrow, record, "SorterOpen 1 0 2 k(1,B,B)", "SorterInsert 1 5 0", "SorterSort 1 0 0", "SorterData 1 6 3", "OpenPseudo 3 6 2", "Column 3 0 7"},
			statementPlan{values: 1, spillers: 1, temporaries: 1}, statementLimit{bytes: 49307648, reason: planWideValues(1)}},
		{"a wide row of a temporary table", []string{wide, record, open, "Insert 1 5 0", "RowData 1 6 0", "OpenPseudo 3 6 2", "Column 3 0 7"},
			statementPlan{values: 4, temporaries: 1}, statementLimit{bytes: 12326912, reason: planWideValues(4)}},
		{"a narrow row of a temporary table", []string{narrow, record, open, "Insert 1 5 0", "RowData 1 6 0", "OpenPseudo 3 6 2", "Column 3 0 7"},
			statementPlan{values: 1, temporaries: 1}, statementLimit{bytes: 49307648, reason: planWideValues(1)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, err := measureStatement(planProgram(t, c.body...))
			if err != nil {
				t.Fatalf("measure: %v", err)
			}
			if !planSame(plan, c.plan) {
				t.Fatalf("plan = %+v, want %+v", plan, c.plan)
			}
			if got, err := plan.limit(planTestCeiling); err != nil || got != c.limit {
				t.Fatalf("limit = %+v, %v, want %+v", got, err, c.limit)
			}
		})
	}
}
