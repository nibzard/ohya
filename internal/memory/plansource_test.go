package memory

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	reviewedSQLiteVersion = "3.54.1"
	sqliteJumpMove        = "pOp = &aOp[pOp->p2 - 1]"
	sqlitePointerName     = `[A-Za-z_][\w.>-]*`
)

var sqliteUnclassified = []string{"Abortable", "Explain", "Noop", "ReleaseReg"}

var sqliteComputedJumps = []string{"Goto", "Jump"}

var sqliteNoP2Jump = []string{"Jump", "Program", "Yield"}

var sqliteUnflaggedJumps = []string{"SeekEnd", "SeekScan", "SequenceTest", "SorterCompare", "Trace"}

var sqliteOtherMoves = map[string][]string{
	"Column":       {"pOp = &aOp[aOp[0].p3-1]"},
	"EndCoroutine": {"pOp = &aOp[pCaller->p2 - 1]"},
	"Halt":         {"pOp = &aOp[pcx]"},
	"HaltIfNull":   {"pOp = &aOp[pcx]"},
	"Jump":         {"pOp = &aOp[pOp->p1 - 1]", "pOp = &aOp[pOp->p2 - 1]", "pOp = &aOp[pOp->p3 - 1]"},
	"Program":      {"pOp = &aOp[-1]"},
	"Return":       {"pOp = &aOp[pIn1->u.i]"},
	"SeekGE":       {"pOp++"},
	"SeekGT":       {"pOp++"},
	"SeekLE":       {"pOp++"},
	"SeekLT":       {"pOp++"},
	"SeekScan":     {"pOp++"},
	"Yield":        {"pOp = &aOp[pcDest]"},
}

var sqliteLabels = []string{
	"abort_due_to_error", "abort_due_to_interrupt", "arithmetic_result_is_null", "check_for_interrupt", "fp_math",
	"int_math", "jump_to_p2", "jump_to_p2_and_check_for_interrupt", "next_tail", "no_mem", "notExistsWithKey",
	"op_column_corrupt", "op_column_out", "op_column_read_header", "op_column_restart", "open_cursor_set_hints",
	"seek_not_found", "seekscan_search_fail", "too_big", "vdbe_return", "vdbe_type_error",
}

var sqliteRefused = []string{"Program", "RowSetAdd", "RowSetRead", "RowSetTest"}

var sqliteRangeWriters = []string{"Affinity", "BeginSubrtn", "Checkpoint", "Copy", "IntegrityCk", "MakeRecord", "Move", "Null", "TypeCheck"}

var sqliteExposedOperands = map[string]operandMask{
	"AggInverse": writesP2, "AggStep": writesP2, "AggStep1": writesP2, "Concat": writesP1 | writesP2,
	"DeferredSeek": writesP2, "Eq": writesP1 | writesP3, "Found": writesP3, "Function": writesP2, "Ge": writesP1 | writesP3,
	"Gt": writesP1 | writesP3, "IdxInsert": writesP2, "IfNoHope": writesP3, "Le": writesP1 | writesP3, "Lt": writesP1 | writesP3,
	"Ne": writesP1 | writesP3, "NoConflict": writesP3, "NotFound": writesP3, "OpenRead": writesP2, "OpenWrite": writesP2,
	"PureFunc": writesP2, "ReopenIdx": writesP2, "ResultRow": writesP1, "SeekGE": writesP3, "SeekGT": writesP3,
	"SeekLE": writesP3, "SeekLT": writesP3, "SorterInsert": writesP2, "VFilter": writesP3, "VUpdate": writesP3,
}

var sqliteUnattributed = []string{"AggInverse", "AggStep", "AggStep1", "Program"}

var sqliteReadFunctions = []string{
	"NEVER", "REGISTER_TRACE", "UPDATE_MAX_BLOBSIZE", "VdbeMemDynamic", "filterHash", "memAboutToChange",
	"numericType", "sqlite3BtreeCursorHint", "sqlite3BtreeIndexMoveto", "sqlite3BtreeInsert", "sqlite3MemCompare",
	"sqlite3RunVacuum", "sqlite3ValueText", "sqlite3VdbeBooleanValue", "sqlite3VdbeFindIndexKey",
	"sqlite3VdbeIdxKeyCompare", "sqlite3VdbeIntValue", "sqlite3VdbeRealValue", "sqlite3VdbeRecordCompareWithSkip",
	"sqlite3VdbeRecordUnpack", "sqlite3VdbeSorterCompare", "sqlite3VdbeSorterWrite", "sqlite3_value_text",
	"sqlite3_value_type", "vdbeIndexKeyCompare", "vdbeMemTypeName",
}

var sqliteFirstArgumentWrites = []string{
	"Deephemeralize", "ExpandBlob", "MemSetTypeFlag", "applyAffinity", "applyNumericAffinity", "memcpy",
	"sqlite3VdbeChangeEncoding", "sqlite3VdbeMemCast", "sqlite3VdbeMemClearAndResize", "sqlite3VdbeMemCopy",
	"sqlite3VdbeMemExpandBlob", "sqlite3VdbeMemFinalize", "sqlite3VdbeMemGrow", "sqlite3VdbeMemIntegerify",
	"sqlite3VdbeMemMove",
	"sqlite3VdbeMemRealify", "sqlite3VdbeMemRelease", "sqlite3VdbeMemSetInt64", "sqlite3VdbeMemSetNull",
	"sqlite3VdbeMemSetPointer", "sqlite3VdbeMemSetRowSet", "sqlite3VdbeMemSetStr", "sqlite3VdbeMemSetZeroBlob",
	"sqlite3VdbeMemShallowCopy", "sqlite3VdbeMemStringify",
}

var sqliteOtherWrites = []string{
	"sqlite3BtreeIntegrityCheck", "sqlite3VdbeMemAggValue", "sqlite3VdbeMemFromBtreeZeroOffset",
	"sqlite3VdbeSerialGet", "sqlite3VdbeSorterRowkey", "vdbeColumnFromOverflow",
}

var sqliteValueCopies = []string{
	"memcpy", "memcpy z", "sqlite3VdbeMemAggValue", "sqlite3VdbeMemClearAndResize", "sqlite3VdbeMemCopy",
	"sqlite3VdbeMemFinalize", "sqlite3VdbeMemFromBtreeZeroOffset", "sqlite3VdbeMemGrow", "sqlite3VdbeMemMove",
	"sqlite3VdbeMemSetStr",
	"sqlite3VdbeMemSetZeroBlob", "sqlite3VdbeMemShallowCopy", "sqlite3VdbeSerialGet", "sqlite3VdbeSorterRowkey",
	"vdbeColumnFromOverflow",
}

var sqliteBoundedWrites = []string{
	"Deephemeralize", "ExpandBlob", "MemSetTypeFlag", "applyAffinity", "applyNumericAffinity", "memcpy",
	"sqlite3BtreeIntegrityCheck", "sqlite3VdbeChangeEncoding", "sqlite3VdbeMemCast", "sqlite3VdbeMemExpandBlob",
	"sqlite3VdbeMemIntegerify", "sqlite3VdbeMemRealify", "sqlite3VdbeMemRelease", "sqlite3VdbeMemSetInt64",
	"sqlite3VdbeMemSetNull", "sqlite3VdbeMemSetPointer", "sqlite3VdbeMemSetRowSet", "sqlite3VdbeMemStringify",
}

var sqliteCallbackResults = map[string]operandMask{"Function": writesP3, "PureFunc": writesP3, "VColumn": writesP3}

var sqliteAccumulatorOperands = map[string]operandMask{"AggFinal": writesP1, "AggValue": writesP1}

var sqliteRecordOperands = map[string]operandMask{"MakeRecord": writesP3}

var sqliteLiteralOperands = map[string]operandMask{"String8": writesP2}

var sqliteMessageOperands = map[string]operandMask{"IntegrityCk": writesP1, "VCheck": writesP2}

var sqliteKeyword = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "sizeof": true, "return": true}

var (
	sqliteCall         = sqlitePattern(`\b([A-Za-z_]\w*)\s*\(`)
	sqliteGoto         = sqlitePattern(`\bgoto\s+([A-Za-z_]\w*)`)
	sqliteCondition    = sqlitePattern(`\b(?:for|if|switch|while)\b`)
	sqliteMarker       = sqlitePattern(`\bdeliberate_fall_through\b`)
	sqliteTerminator   = sqlitePattern(`^(?:break|continue)\s*;|^(?:return|goto)\b`)
	sqlitePointerDecl  = sqlitePattern(`\bMem\s*\*((?:[A-Za-z_]\w*\s*,\s*\*\s*)*[A-Za-z_]\w*)\s*[=;]`)
	sqliteLocalDecl    = sqlitePattern(`\bMem\s+([A-Za-z_]\w*)\s*[;=\[]`)
	sqliteMemberPtr    = sqlitePattern(`\b([A-Za-z_]\w*\.aMem|pCtx->pOut)\b`)
	sqliteAliasAssign  = sqlitePattern(`\b([A-Za-z_]\w*)\s*=\s*(?:\([^()]*\)\s*)?pOp->p([123])\s*;`)
	sqliteToRegister   = sqlitePattern(`^\s*(name)\s*=\s*&?(?:p->)?aMem(?:\[([^\]]*)\]|\s*\+\s*([^;)]+))`)
	sqliteToElsewhere  = sqlitePattern(`^\s*(name)\s*=\s*(?:0\s*;|pDb->pBt\s*;|\(Mem\*\)\(\(u8\*\)pCtx\s*\+\s*nAlloc\)\s*;|&p->aVar\[|&?pFrame->aMem|&?VdbeFrameMem\()`)
	sqliteRelease      = sqlitePattern(`^\s*(name)\s*=\s*out([23])Prerelease\w*\(\s*p\s*,\s*pOp\s*[,)]`)
	sqliteToElement    = sqlitePattern(`^\s*(name)\s*=\s*&(name)\[([^\]]*)\]`)
	sqliteCopy         = sqlitePattern(`^\s*(name)\s*=\s*([A-Za-z_]\w*)([^;]*);`)
	sqliteDeclaration  = sqlitePattern(`^\s*(?:const\s+|unsigned\s+|struct\s+)*[A-Za-z_]\w*\s*\*+\s*(?:[A-Za-z_]\w*\s*,\s*\*+\s*)*[A-Za-z_]\w*\s*;\s*$`)
	sqliteArrayRestore = sqlitePattern(`\baMem\s*=\s*p->aMem\s*;`)
	sqliteArrayUse     = sqlitePattern(`\b(?:p->)?aMem\b`)
	sqliteArrayIndex   = sqlitePattern(`\b(?:p->)?aMem\s*(\[([^\]]*)\]|\+\s*(pOp->p[123]))`)
	sqliteAddressWrite = sqlitePattern(`->u\.i\s*=\s*(?:\(int\))?\s*\(?pOp\s*-\s*(?:p->)?aOp\b|->u\.i\s*=\s*pOp->p3\s*-\s*1\s*;`)
	sqliteFirstField   = sqlitePattern(`^\s*&?\s*((?:p->)?aMem\s*\[[^\]]*\]|[A-Za-z_]\w*)\s*(->|\.)\s*([A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*)`)
	sqliteInstruction  = sqlitePattern(`\bpOp\s*(\+\+|--|\+=|-=|=)`)
	sqliteLabelPrefix  = sqlitePattern(`^(?:case\s+OP_([A-Za-z0-9]+)\s*:|([A-Za-z_]\w*)\s*:|case\b[^:{};]*:)`)
	sqliteOperand      = sqlitePattern(`^(?:pOp->p([123])|pOp\[1\]\.p([123]))`)
	sqliteVariable     = sqlitePattern(`^([A-Za-z_]\w*)(\s*[+-].*)?$`)
	sqlitePreprocessor = sqlitePattern(`(?m)^[ \t]*#.*`)
	sqliteLoopHeader   = sqlitePattern(`\b(?:for|while)\s*\(`)
	sqliteSwitchHeader = sqlitePattern(`^\s*switch\s*\(`)
	sqliteCaseLabel    = sqlitePattern(`^\s*(?:case\b[^:{};]*|default)\s*:`)
)

type sqliteBind struct {
	mask     operandMask
	ranged   bool
	unknown  bool
	external bool
}

type sqliteNote struct {
	bind    sqliteBind
	form    string
	context string
}

type sqliteStruct struct {
	member  string
	address *regexp.Regexp
}

type sqliteFlow struct {
	chunks     []string
	next       [][]int
	switchAt   int
	caseAt     map[string]int
	labelAt    map[string]int
	pointers   []string
	locals     []string
	aliases    []string
	structs    []sqliteStruct
	assignTo   *regexp.Regexp
	step       *regexp.Regexp
	compare    *regexp.Regexp
	pointerUse *regexp.Regexp
}

type sqliteFacts struct {
	reached  []int
	moves    []string
	received []string
	notes    []sqliteNote
}

func TestSQLiteVersionReviewed(t *testing.T) {
	version, _, _ := sqlite3.Version()
	if version != reviewedSQLiteVersion {
		t.Fatalf("SQLite %s is not %s, the version against which the opcode tables of plan.go were verified; follow the driver upgrade procedure in docs/adr/0026-statement-memory-budget.md, then update reviewedSQLiteVersion", version, reviewedSQLiteVersion)
	}
}

func TestOpcodeTablesMatchSQLiteSource(t *testing.T) {
	source, ok := sqliteAmalgamation()
	if !ok {
		t.Skip("the SQLite amalgamation of the driver is not available")
	}
	names, flags := sqliteOpcodes(t, source)
	flow, problems := sqliteFlowOf(sqliteInterpreter(t, source))
	facts := map[string]sqliteFacts{}
	for _, name := range names {
		facts[name] = flow.facts(name)
	}
	problems = append(problems, sqliteTableProblems(names, flags, flow, facts)...)
	if len(problems) > 0 {
		t.Fatalf("the opcode tables of plan.go differ from the SQLite source:\n%s", strings.Join(problems, "\n"))
	}
}

type sqliteProblemList []string

func (p *sqliteProblemList) add(format string, args ...any) {
	*p = append(*p, fmt.Sprintf(format, args...))
}

func sqliteSameList(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

type sqliteSeen struct {
	skips, ranged, addresses []string
	called                   map[string]bool
	exposed, copies, changed map[string]operandMask
}

func sqliteTableProblems(names []string, flags []byte, flow sqliteFlow, facts map[string]sqliteFacts) []string {
	var all sqliteProblemList
	all = append(all, sqliteFlagProblems(names, flags, flow)...)
	if labels := slices.Sorted(maps.Keys(flow.labelAt)); !sqliteSameList(labels, sqliteLabels) {
		all.add("goto labels of the interpreter:\n got %v\nwant %v", labels, sqliteLabels)
	}
	seen := sqliteObserve(names, flags, facts, &all)
	seen.compare(names, &all)
	all = append(all, sqliteWidthProblems(names, seen)...)
	if unreached := flow.unreached(names, facts); len(unreached) > 0 {
		all.add("statements of the interpreter that no opcode reaches:\n%s", strings.Join(unreached, "\n"))
	}
	return all
}

func sqliteFlagProblems(names []string, flags []byte, flow sqliteFlow) []string {
	var p sqliteProblemList
	flagged := func(name string) bool {
		i := slices.Index(names, name)
		return i >= 0 && flags[i]&1 != 0
	}
	if !sqliteSameList(knownOpcodes, names) {
		p.add("knownOpcodes differs from the opcodes of the driver:\n got %v\nwant %v", knownOpcodes, names)
	}
	for name, mask := range registerWriters {
		switch {
		case !slices.Contains(names, name):
			p.add("registerWriters lists %s, which is not an opcode", name)
		case mask == 0:
			p.add("registerWriters lists %s without an operand", name)
		}
	}
	for name, mask := range largeWriters {
		if !slices.Contains(names, name) || registerWriters[name]&mask != mask {
			p.add("largeWriters lists an operand of %s that registerWriters does not write", name)
		}
	}
	if refused := slices.Sorted(maps.Keys(refusedOpcodes)); !sqliteSameList(refused, sqliteRefused) {
		p.add("refusedOpcodes:\n got %v\nwant %v", refused, sqliteRefused)
	}
	for name := range addressWriters {
		if registerWriters[name]&writesP1 == 0 {
			p.add("addressWriters lists %s, which does not write P1", name)
		}
	}
	var unclassified []string
	for i, name := range names {
		if _, listed := flow.caseAt[name]; !listed {
			unclassified = append(unclassified, name)
		}
		if flags[i]&1 != 0 && !slices.Contains(jumpOpcodes, name) && !slices.Contains(sqliteComputedJumps, name) {
			p.add("%s has the jump flag but jumpOpcodes does not list it", name)
		}
		if flags[i]&0x10 != 0 && registerWriters[name]&writesP2 == 0 && name != "DeferredSeek" {
			p.add("%s has the out2 flag but registerWriters does not list P2", name)
		}
		if flags[i]&0x20 != 0 && registerWriters[name]&writesP3 == 0 {
			p.add("%s has the out3 flag but registerWriters does not list P3", name)
		}
	}
	if !sqliteSameList(unclassified, sqliteUnclassified) {
		p.add("opcodes without a case in a production build:\n got %v\nwant %v", unclassified, sqliteUnclassified)
	}
	for _, name := range jumpOpcodes {
		if !flagged(name) && !slices.Contains(sqliteUnflaggedJumps, name) {
			p.add("jumpOpcodes lists %s, which neither has the jump flag nor is an unflagged jump", name)
		}
		if slices.Contains(sqliteComputedJumps, name) {
			p.add("%s is listed as a computed jump and as a jump opcode", name)
		}
	}
	for _, name := range sqliteUnflaggedJumps {
		if flagged(name) || !slices.Contains(jumpOpcodes, name) {
			p.add("sqliteUnflaggedJumps lists %s, which has the jump flag or is not in jumpOpcodes", name)
		}
	}
	return p
}

func sqliteObserve(names []string, flags []byte, facts map[string]sqliteFacts, p *sqliteProblemList) sqliteSeen {
	seen := sqliteSeen{
		called: map[string]bool{}, exposed: map[string]operandMask{}, copies: map[string]operandMask{}, changed: map[string]operandMask{},
	}
	for i, name := range names {
		if slices.Contains(sqliteRangeWriters, name) != sqliteRangeDescribed(name) && name != "ReleaseReg" {
			p.add("block() describes a range of registers for %s: %t", name, sqliteRangeDescribed(name))
		}
		f := facts[name]
		want := slices.Clone(sqliteOtherMoves[name])
		if (flags[i]&1 != 0 || slices.Contains(sqliteUnflaggedJumps, name)) && !slices.Contains(sqliteNoP2Jump, name) {
			want = append(want, sqliteJumpMove)
		}
		if !sqliteSameList(f.moves, want) {
			p.add("%s moves the instruction pointer:\n got %v\nwant %v", name, f.moves, want)
		}
		if slices.Contains(f.moves, "pOp++") {
			seen.skips = append(seen.skips, name)
		}
		for _, function := range f.received {
			seen.called[function] = true
			if !sqliteClassified(function) {
				p.add("%s passes a register to %s, and the source pins do not classify that function", name, function)
			}
		}
		table, pinned := registerWriters[name], sqliteExposedOperands[name]
		var write sqliteBind
		var why []string
		for _, n := range f.notes {
			if strings.HasPrefix(n.context, "undefined ") {
				p.add("%s uses the pointer %s before its definition", name, strings.TrimPrefix(n.context, "undefined "))
			}
			write.unknown = write.unknown || n.bind.unknown
			seen.exposed[name] |= n.bind.mask & pinned
			seen.changed[name] |= n.bind.mask
			if slices.Contains(sqliteValueCopies, n.form) {
				seen.copies[name] |= n.bind.mask &^ pinned
			}
			if n.form == "field u.i" && n.bind.mask&writesP1 != 0 && sqliteAddressWrite.MatchString(n.context) {
				seen.addresses = append(seen.addresses, name)
			}
			if n.bind.unknown || n.bind.mask&^pinned == 0 {
				continue
			}
			write.mask |= n.bind.mask &^ pinned
			write.ranged = write.ranged || n.bind.ranged
			why = append(why, n.context)
		}
		if write.unknown != slices.Contains(sqliteUnattributed, name) {
			p.add("%s writes a register that no operand names: %t%s", name, write.unknown, sqliteWhy(why))
		}
		if table != write.mask {
			p.add("registerWriters lists %s of %s but the interpreter changes %s%s", sqliteOperands(table), name, sqliteOperands(write.mask), sqliteWhy(why))
		}
		if write.ranged {
			seen.ranged = append(seen.ranged, name)
		}
	}
	return seen
}

func sqliteClassified(function string) bool {
	return slices.Contains(sqliteReadFunctions, function) || slices.Contains(sqliteFirstArgumentWrites, function) || slices.Contains(sqliteOtherWrites, function)
}

func (s sqliteSeen) compare(names []string, p *sqliteProblemList) {
	if want := slices.Sorted(maps.Keys(skipsNext)); !sqliteSameList(s.skips, want) {
		p.add("opcodes that skip the next instruction:\n got %v\nwant %v", s.skips, want)
	}
	if want := slices.Sorted(maps.Keys(addressWriters)); !sqliteSameList(s.addresses, want) {
		p.add("opcodes that store an instruction address in P1:\n got %v\nwant %v", s.addresses, want)
	}
	if !sqliteSameList(s.ranged, sqliteRangeWriters) {
		p.add("opcodes that change a range of registers:\n got %v\nwant %v", s.ranged, sqliteRangeWriters)
	}
	for _, list := range [][]string{sqliteReadFunctions, sqliteFirstArgumentWrites, sqliteOtherWrites} {
		for _, function := range list {
			if !s.called[function] {
				p.add("the source pins classify %s, which receives no register", function)
			}
		}
	}
	for name, mask := range sqliteExposedOperands {
		if s.exposed[name] != mask {
			p.add("the source pins expose %s of %s, but the interpreter changes only %s", sqliteOperands(mask), name, sqliteOperands(s.exposed[name]))
		}
	}
}

func sqliteWidthProblems(names []string, s sqliteSeen) []string {
	var p sqliteProblemList
	exempt := map[string]operandMask{}
	for _, pins := range []map[string]operandMask{sqliteAccumulatorOperands, sqliteRecordOperands, sqliteLiteralOperands, sqliteMessageOperands} {
		for name, mask := range pins {
			exempt[name] |= mask
			if s.copies[name]&mask != mask {
				p.add("the source pins exempt %s of %s from largeWriters, but the interpreter copies a value of any size into only %s", sqliteOperands(mask), name, sqliteOperands(s.copies[name]))
			}
		}
	}
	for name, mask := range sqliteCallbackResults {
		if s.changed[name]&mask != mask {
			p.add("the source pins name %s of %s as a callback result, but the interpreter changes only %s", sqliteOperands(mask), name, sqliteOperands(s.changed[name]))
		}
	}
	for _, name := range names {
		if want := s.copies[name]&^exempt[name] | sqliteCallbackResults[name]; largeWriters[name] != want {
			p.add("largeWriters lists %s of %s but the interpreter copies a value of any size into %s", sqliteOperands(largeWriters[name]), name, sqliteOperands(want))
		}
	}
	for _, list := range [][]string{sqliteFirstArgumentWrites, sqliteOtherWrites} {
		for _, function := range list {
			if !slices.Contains(sqliteBoundedWrites, function) && !slices.ContainsFunc(sqliteValueCopies, func(form string) bool { return form == function || strings.HasPrefix(form, function+" ") }) {
				p.add("the source pins do not say whether %s copies a value of any size into a register", function)
			}
		}
	}
	for _, function := range sqliteBoundedWrites {
		if !slices.Contains(sqliteFirstArgumentWrites, function) && !slices.Contains(sqliteOtherWrites, function) {
			p.add("the source pins name %s as a bounded write, but no opcode passes a register to it", function)
		}
	}
	for _, form := range sqliteValueCopies {
		function, _, _ := strings.Cut(form, " ")
		if !slices.Contains(sqliteFirstArgumentWrites, function) && !slices.Contains(sqliteOtherWrites, function) {
			p.add("the source pins name %s as a copy of a value of any size, but no opcode writes a register through it", form)
		}
	}
	return p
}

func sqliteWhy(why []string) string {
	rank := func(context string) int {
		if strings.HasPrefix(context, "? ") {
			return 0
		}
		return 1
	}
	why = slices.Clone(why)
	slices.SortStableFunc(why, func(a, b string) int { return rank(a) - rank(b) })
	shown := slices.Compact(why[:min(len(why), 3)])
	return " [" + strings.Join(shown, "; ") + "]"
}

func sqliteRangeDescribed(name string) bool {
	return (planInstruction{opcode: name, p1: 1, p2: 1, p3: 2}).block().count > 0
}

func sqliteOperands(mask operandMask) string {
	var out []string
	for i, name := range []string{"P1", "P2", "P3"} {
		if mask&(1<<i) != 0 {
			out = append(out, name)
		}
	}
	return strings.Join(out, "|")
}

func sqliteAmalgamation() (string, bool) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		return "", false
	}
	out, err := exec.Command(goTool, "list", "-m", "-f", "{{.Dir}}", "github.com/mattn/go-sqlite3").Output()
	if err != nil {
		return "", false
	}
	source, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "sqlite3-binding.c"))
	if err != nil {
		return "", false
	}
	return string(source), true
}

func sqliteOpcodes(t *testing.T, source string) ([]string, []byte) {
	t.Helper()
	define := sqlitePattern(`(?m)^#define OP_([A-Za-z0-9]+) +(\d+)`)
	var names []string
	for _, m := range define.FindAllStringSubmatch(source, -1) {
		names = append(names, m[1])
	}
	lines := strings.Split(source, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "#define OPFLG_INITIALIZER") })
	row := sqlitePattern(`^/\*\s*(\d+)\s*\*/\s*((?:0x[0-9a-fA-F]{2},\s*)+)`)
	var flags []byte
	for _, l := range lines[start+1:] {
		m := row.FindStringSubmatch(l)
		if m == nil {
			break
		}
		base, _ := strconv.Atoi(m[1])
		for len(flags) < base {
			flags = append(flags, 0)
		}
		for _, h := range strings.Split(strings.TrimRight(m[2], " ,"), ",") {
			v, _ := strconv.ParseUint(strings.TrimSpace(h), 0, 8)
			flags = append(flags, byte(v))
		}
	}
	if len(names) == 0 || len(flags) != len(names) {
		t.Fatalf("the opcode table of the amalgamation is not recognized: %d opcodes, %d flag bytes", len(names), len(flags))
	}
	return names, flags
}

func sqliteInterpreter(t *testing.T, source string) string {
	t.Helper()
	lines := strings.Split(source, "\n")
	start := slices.IndexFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "SQLITE_PRIVATE int sqlite3VdbeExec(") && !strings.HasSuffix(l, ";")
	})
	if start < 0 {
		t.Fatal("sqlite3VdbeExec is not found in the SQLite amalgamation")
	}
	text := strings.Join(lines[start:min(start+20000, len(lines))], "\n")
	for _, pattern := range []string{`(?s)/\*.*?\*/`, `"[^"\n]*"`, `'[^'\n]*'`} {
		text = sqliteBlank(text, sqlitePattern(pattern))
	}
	text = sqliteWithoutDebugRegions(text)
	for _, name := range []string{"assert", "testcase", "DEBUGONLY"} {
		text = sqliteWithoutCall(text, name)
	}
	text = sqliteBlank(text, sqlitePreprocessor)
	text = sqliteBlank(text, sqliteMarker)
	depth, end := 0, -1
	for i := 0; i < len(text) && end < 0; i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
	}
	if end < 0 {
		t.Fatal("the end of sqlite3VdbeExec is not found in the SQLite amalgamation")
	}
	return text[:end]
}

func sqliteBlank(text string, pattern *regexp.Regexp) string {
	out := []byte(text)
	for _, span := range pattern.FindAllIndex(out, -1) {
		for i := span[0]; i < span[1]; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	return string(out)
}

func sqliteWithoutDebugRegions(text string) string {
	var out []string
	depth := 0
	open := sqlitePattern(`^\s*#\s*(ifdef\s+SQLITE_DEBUG|ifndef\s+NDEBUG|if\b.*\b(SQLITE_DEBUG|SQLITE_TEST|VDBE_PROFILE|STMT_SCANSTATUS)\b)`)
	nest := sqlitePattern(`^\s*#\s*(if|ifdef|ifndef)\b`)
	for _, l := range strings.Split(text, "\n") {
		switch {
		case open.MatchString(l):
			depth++
		case nest.MatchString(l):
			if depth > 0 {
				depth++
			}
		case strings.HasPrefix(strings.TrimSpace(l), "#endif"):
			if depth > 0 {
				depth--
			}
		}
		if depth > 0 {
			out = append(out, "")
		} else {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func sqliteWithoutCall(text string, name string) string {
	pattern := sqlitePattern(`\b` + name + `\(`)
	out := []byte(text)
	at := 0
	for at < len(out) {
		loc := pattern.FindIndex(out[at:])
		if loc == nil {
			return string(out)
		}
		end := sqliteCloseParen(string(out), at+loc[1]-1)
		for i := at + loc[0]; i < end; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
		at = end
	}
	return string(out)
}

func sqliteCloseParen(text string, at int) int {
	depth := 1
	for at++; at < len(text); at++ {
		switch text[at] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return at + 1
			}
		}
	}
	return len(text)
}

func sqliteFlowOf(text string) (sqliteFlow, []string) {
	flow := sqliteFlow{chunks: sqliteChunks(text), switchAt: -1, caseAt: map[string]int{}, labelAt: map[string]int{}}
	flow.pointers = sqliteNames(flow.pointers, sqlitePointerDecl, text, func(m []string) []string {
		var out []string
		for _, v := range strings.Split(m[1], ",") {
			if v = strings.TrimPrefix(strings.TrimSpace(v), "*"); v != "aMem" {
				out = append(out, v)
			}
		}
		return out
	})
	flow.pointers = sqliteNames(flow.pointers, sqliteMemberPtr, text, func(m []string) []string { return m[1:2] })
	flow.locals = sqliteNames(nil, sqliteLocalDecl, text, func(m []string) []string { return m[1:2] })
	flow.aliases = sqliteNames(nil, sqliteAliasAssign, text, func(m []string) []string { return m[1:2] })
	slices.Sort(flow.pointers)
	slices.Sort(flow.locals)
	slices.Sort(flow.aliases)
	names := `\b(` + strings.Join(sqliteQuoted(flow.pointers), "|") + `)\b`
	moved := `\b(` + strings.Join(sqliteQuoted(slices.Concat(flow.pointers, flow.aliases)), "|") + `)\b`
	flow.assignTo = sqlitePattern(names + `\s*=[^=]`)
	flow.step = sqlitePattern(moved + `\s*(?:\+\+|--|\+=|-=)`)
	flow.compare = sqlitePattern(names + `\s*(?:==|!=|<=|>=|<|>)|(?:==|!=|<=|>=|<|>)\s*` + names)
	flow.pointerUse = sqlitePattern(names)
	for _, name := range flow.pointers {
		if base, _, found := strings.Cut(name, "."); found {
			flow.structs = append(flow.structs, sqliteStruct{member: name, address: sqlitePattern(`&\s*` + regexp.QuoteMeta(base) + `\b`)})
		}
	}

	var problems []string
	for i := range flow.chunks {
		labels, opcodes, _ := sqliteStripLabels(flow.chunks[i])
		for _, name := range opcodes {
			if _, twice := flow.caseAt[name]; twice {
				problems = append(problems, "the interpreter has two cases for OP_"+name)
			}
			flow.caseAt[name] = i
		}
		for _, label := range labels {
			if _, twice := flow.labelAt[label]; twice {
				problems = append(problems, "the interpreter has two labels "+label)
			}
			flow.labelAt[label] = i
		}
		if flow.switchAt < 0 && sqliteSwitchHeader.MatchString(flow.chunks[i]) {
			flow.switchAt = i
		}
	}
	flow.next = make([][]int, len(flow.chunks))
	for i := range flow.chunks {
		_, _, rest := sqliteStripLabels(flow.chunks[i])
		var next []int
		add := func(j int) {
			if j >= 0 && j < len(flow.chunks) && !slices.Contains(next, j) {
				next = append(next, j)
			}
		}
		switch {
		case strings.HasSuffix(strings.TrimRight(flow.chunks[i], " \t\n"), "{"):
			add(i + 1)
			if sqliteCondition.MatchString(rest) {
				add(flow.after(i))
			}
		case !strings.HasSuffix(strings.TrimRight(flow.chunks[i], " \t\n"), ";") || !sqliteTerminator.MatchString(rest):
			add(i + 1)
		}
		for _, m := range sqliteGoto.FindAllStringSubmatch(flow.chunks[i], -1) {
			j, ok := flow.labelAt[m[1]]
			if !ok {
				problems = append(problems, "the goto target "+m[1]+" is not found")
				continue
			}
			add(j)
		}
		if j := flow.loopStart(i); j >= 0 {
			add(j)
		}
		flow.next[i] = next
	}
	for i := range flow.chunks {
		if !sqliteIndentedCase(flow.chunks[i]) {
			continue
		}
		header := flow.blockStart(i)
		if header < 0 || !sqliteSwitchHeader.MatchString(flow.chunks[header]) {
			problems = append(problems, "the case label "+strings.Join(strings.Fields(flow.chunks[i]), " ")+" is not inside a switch")
			continue
		}
		if !slices.Contains(flow.next[header], i) {
			flow.next[header] = append(flow.next[header], i)
		}
	}
	for _, name := range flow.pointers {
		if slices.Contains(flow.locals, name) {
			problems = append(problems, name+" is a register pointer and a Mem value")
		}
	}
	return flow, problems
}

func sqliteIndentedCase(chunk string) bool {
	for _, line := range strings.Split(chunk, "\n") {
		if strings.TrimSpace(line) != "" {
			return len(line) > len(strings.TrimLeft(line, " \t")) && sqliteCaseLabel.MatchString(chunk)
		}
	}
	return false
}

func (f sqliteFlow) facts(name string) sqliteFacts {
	start, listed := f.caseAt[name]
	if !listed {
		return sqliteFacts{}
	}
	states := f.reach(start)
	facts := sqliteFacts{}
	for c := range states {
		facts.reached = append(facts.reached, c)
	}
	slices.Sort(facts.reached)
	for _, c := range facts.reached {
		chunk := f.chunks[c]
		notes, received := f.evidence(chunk, f.binds(chunk, states[c]))
		facts.moves = append(facts.moves, sqliteMovesIn(chunk)...)
		facts.notes = append(facts.notes, notes...)
		facts.received = append(facts.received, received...)
	}
	return facts
}

func (f sqliteFlow) unreached(names []string, facts map[string]sqliteFacts) []string {
	reached := make([]bool, len(f.chunks))
	for _, name := range names {
		for _, c := range facts[name].reached {
			reached[c] = true
		}
	}
	var out []string
	for i, chunk := range f.chunks {
		_, _, rest := sqliteStripLabels(chunk)
		switch strings.TrimSpace(rest) {
		case "", ";", "{", "}", "break;", "continue;":
			continue
		}
		if i > f.switchAt && !reached[i] {
			out = append(out, fmt.Sprintf("[%d] %s", i, strings.Join(strings.Fields(chunk), " ")))
		}
	}
	return out
}

func sqliteNames(list []string, pattern *regexp.Regexp, text string, of func([]string) []string) []string {
	for _, m := range pattern.FindAllStringSubmatch(text, -1) {
		for _, v := range of(m) {
			if !slices.Contains(list, v) {
				list = append(list, v)
			}
		}
	}
	return list
}

func sqliteChunks(text string) []string {
	var chunks []string
	paren, start := 0, 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '(':
			paren++
		case ')':
			paren--
		case ';':
			if paren > 0 {
				continue
			}
			chunks = append(chunks, text[start:i+1])
			start = i + 1
		case '{', '}':
			chunks = append(chunks, text[start:i+1])
			start = i + 1
		}
	}
	if start < len(text) {
		chunks = append(chunks, text[start:])
	}
	return chunks
}

func sqliteStripLabels(text string) (labels, opcodes []string, rest string) {
	rest = strings.TrimLeft(text, " \t\n")
	for {
		m := sqliteLabelPrefix.FindStringSubmatch(rest)
		if m == nil {
			return
		}
		column := len(text) - len(rest)
		switch {
		case m[1] != "" && (column == 0 || text[column-1] == '\n'):
			opcodes = append(opcodes, m[1])
		case m[1] == "" && m[2] != "" && m[2] != "default":
			labels = append(labels, m[2])
		}
		rest = strings.TrimLeft(rest[len(m[0]):], " \t\n")
	}
}

func (f sqliteFlow) blockStart(closing int) int {
	depth := 1
	for j := closing - 1; j >= 0; j-- {
		switch {
		case sqliteLastByte(f.chunks[j]) == '{':
			depth--
			if depth == 0 {
				return j
			}
		case strings.HasPrefix(strings.TrimSpace(f.chunks[j]), "}"):
			depth++
		}
	}
	return -1
}

func (f sqliteFlow) loopStart(closing int) int {
	closer := strings.TrimSpace(f.chunks[closing])
	if !strings.HasPrefix(closer, "}") {
		return -1
	}
	header := f.blockStart(closing)
	if header < 0 {
		return -1
	}
	if strings.HasPrefix(closer, "}while") || closing+1 < len(f.chunks) && strings.HasPrefix(strings.TrimSpace(f.chunks[closing+1]), "while") {
		return header + 1
	}
	if sqliteLoopHeader.MatchString(strings.TrimSpace(f.chunks[header])) {
		return header
	}
	return -1
}

func (f sqliteFlow) after(i int) int {
	depth := 1
	for j := i + 1; j < len(f.chunks); j++ {
		switch sqliteLastByte(f.chunks[j]) {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth == 0 {
			return j + 1
		}
	}
	return len(f.chunks)
}

func sqliteLastByte(text string) byte {
	if trimmed := strings.TrimRight(text, " \t\n"); trimmed != "" {
		return trimmed[len(trimmed)-1]
	}
	return 0
}

func (f sqliteFlow) join(a, b sqliteBind) sqliteBind {
	if a == (sqliteBind{}) {
		return b
	}
	if b == (sqliteBind{}) {
		return a
	}
	return sqliteBind{mask: a.mask | b.mask, ranged: a.ranged || b.ranged, unknown: a.unknown || b.unknown, external: a.external && b.external}
}

func (f sqliteFlow) reach(start int) map[int]map[string]sqliteBind {
	states := map[int]map[string]sqliteBind{start: {}}
	queue := []int{start}
	queued := map[int]bool{start: true}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		queued[i] = false
		out := f.binds(f.chunks[i], states[i])
		for _, j := range f.next[i] {
			changed := states[j] == nil
			state := states[j]
			if state == nil {
				state = map[string]sqliteBind{}
			} else {
				state = maps.Clone(state)
			}
			for name, b := range out {
				if joined := f.join(state[name], b); state[name] != joined {
					state[name] = joined
					changed = true
				}
			}
			if changed {
				states[j] = state
				if !queued[j] {
					queued[j] = true
					queue = append(queue, j)
				}
			}
		}
	}
	return states
}

func (f sqliteFlow) binds(text string, in map[string]sqliteBind) map[string]sqliteBind {
	out := in
	set := func(name string, b sqliteBind) {
		if maps.Equal(out, in) {
			out = maps.Clone(in)
		}
		out[name] = f.join(out[name], b)
	}
	for _, m := range sqliteAliasAssign.FindAllStringSubmatch(text, -1) {
		set(m[1], sqliteBind{mask: 1 << (m[2][0] - '1')})
	}
	for _, m := range f.assignTo.FindAllStringSubmatchIndex(text, -1) {
		b, _ := f.bindOf(text, m[2], text[m[2]:m[3]], in)
		set(text[m[2]:m[3]], b)
	}
	for _, m := range f.step.FindAllStringSubmatchIndex(text, -1) {
		name := text[m[2]:m[3]]
		set(name, sqliteBind{ranged: true, external: out[name].external})
	}
	return out
}

func sqliteMatchAt(pattern *regexp.Regexp, head, name string) []string {
	m := pattern.FindStringSubmatch(head)
	if m == nil || m[1] != name {
		return nil
	}
	return m
}

func (f sqliteFlow) bindOf(text string, at int, name string, in map[string]sqliteBind) (sqliteBind, bool) {
	head := text[at:]
	if m := sqliteMatchAt(sqliteToRegister, head, name); m != nil {
		return f.operandOf(strings.TrimSpace(m[2]+" "+m[3]), in), true
	}
	if m := sqliteMatchAt(sqliteToElsewhere, head, name); m != nil {
		return sqliteBind{external: true}, false
	}
	if m := sqliteMatchAt(sqliteRelease, head, name); m != nil {
		return sqliteBind{mask: 1 << (m[2][0] - '1')}, true
	}
	if m := sqliteMatchAt(sqliteToElement, head, name); m != nil {
		b, bound := in[m[2]]
		b.ranged = b.ranged || strings.TrimSpace(m[3]) != "0"
		if !bound {
			b.unknown = true
		}
		return b, true
	}
	if m := sqliteMatchAt(sqliteCopy, head, name); m != nil && !strings.HasPrefix(m[3], "->") {
		b, bound := in[m[2]]
		b.ranged = b.ranged || m[3] != ""
		if !bound {
			b.unknown = true
		}
		return b, true
	}
	return sqliteBind{unknown: true}, false
}

func sqliteStatement(text string) string {
	return text[:min(max(strings.IndexByte(text, ';'), 0)+1, len(text))]
}

func (f sqliteFlow) operandOf(index string, state map[string]sqliteBind) sqliteBind {
	index = strings.TrimSpace(index)
	if m := sqliteOperand.FindStringSubmatch(index); m != nil {
		digit := m[1] + m[2]
		return sqliteBind{mask: 1 << (digit[0] - '1'), ranged: len(index) > len(m[0])}
	}
	if m := sqliteVariable.FindStringSubmatch(index); m != nil {
		if b, ok := state[m[1]]; ok && (b.mask != 0 || b.unknown) {
			b.ranged = b.ranged || m[2] != ""
			return b
		}
	}
	return sqliteBind{unknown: true}
}

func (f sqliteFlow) evidence(text string, state map[string]sqliteBind) (notes []sqliteNote, received []string) {
	register, muted, form := false, false, ""
	note := func(b sqliteBind, context string) {
		register = true
		if muted {
			return
		}
		if b.mask == 0 {
			b.unknown = true
			context = "? " + context
		}
		notes = append(notes, sqliteNote{bind: b, form: form, context: context})
	}
	pointer := func(name, context string) {
		switch b := state[name]; {
		case b == (sqliteBind{}):
			if muted {
				register = true
			} else if strings.Contains(name, ">") {
				note(sqliteBind{}, context)
			} else if !sqliteDeclaration.MatchString(text) {
				notes = append(notes, sqliteNote{context: "undefined " + name})
			}
		case !b.external:
			note(b, context)
		}
	}
	indexed := func(index []string, context string) {
		note(f.operandOf(strings.TrimSpace(index[2]+" "+index[3]), state), context)
	}
	foreign := func(body string, at int) bool {
		return strings.HasSuffix(body[:at], "->") && !strings.HasSuffix(body[:at], "p->")
	}
	spans := f.skippedSpans(text, state)
	skipped := func(at int) bool {
		return slices.ContainsFunc(spans, func(s [2]int) bool { return at >= s[0] && at < s[1] })
	}
	for _, m := range f.pointerUse.FindAllStringSubmatchIndex(text, -1) {
		if skipped(m[2]) {
			continue
		}
		name, context := text[m[2]:m[3]], sqliteContext(text, m[0], m[0]+80)
		switch {
		case strings.HasPrefix(text[m[3]:], "->"):
			if form, _ = sqliteAssignsField(text, m[3]); form != "" {
				form = "field " + form
				pointer(name, context)
			}
		case m[2] > 0 && text[m[2]-1] == '&':
			form = "address"
			pointer(name, "address "+context)
		case strings.HasPrefix(text[m[3]:], "["), strings.HasPrefix(text[m[3]:], "]"):
		default:
			form = "use"
			pointer(name, "handout "+context)
		}
	}
	for _, m := range sqliteArrayUse.FindAllStringSubmatchIndex(text, -1) {
		if skipped(m[0]) || foreign(text, m[0]) {
			continue
		}
		context := sqliteContext(text, m[0], m[0]+80)
		index := sqliteArrayIndex.FindStringSubmatch(text[m[0]:])
		switch {
		case index == nil:
			if !sqliteArrayRestored(text, m[0]) {
				form = "array"
				note(sqliteBind{}, "handout "+context)
			}
		case strings.HasPrefix(text[m[0]+len(index[0]):], "."):
			if form, _ = sqliteAssignsField(text, m[0]+len(index[0])); form != "" {
				form = "field " + form
				indexed(index, context)
			}
		case m[0] == 0 || text[m[0]-1] == '&':
			form = "address"
			indexed(index, context)
		default:
			form = "array"
			note(sqliteBind{}, "handout "+context)
		}
	}
	examine := func(kind, args string) bool {
		form, register = kind, false
		context := kind + " " + sqliteContext(args, 0, len(args))
		for _, m := range f.pointerUse.FindAllStringSubmatchIndex(args, -1) {
			name := args[m[2]:m[3]]
			if sqlitePrecededBy(args, m, "->") {
				note(sqliteBind{}, context)
			} else if !strings.HasPrefix(args[m[3]:], "->") || (m[2] > 0 && args[m[2]-1] == '&') {
				pointer(name, context)
			}
		}
		for _, m := range sqliteArrayIndex.FindAllStringSubmatchIndex(args, -1) {
			if !foreign(args, m[0]) {
				indexed(sqliteArrayIndex.FindStringSubmatch(args[m[0]:]), context)
			}
		}
		for _, s := range f.structs {
			if b := state[s.member]; b != (sqliteBind{}) && !b.external && s.address.MatchString(args) {
				b.ranged = true
				note(b, "through "+context)
			}
		}
		if strings.Contains(args, "aMem") {
			if !register {
				note(sqliteBind{}, context)
			}
			register = true
		}
		return register
	}
	var scan func(string)
	scan = func(body string) {
		at := 0
		for {
			loc := sqliteCall.FindStringSubmatchIndex(body[at:])
			if loc == nil {
				return
			}
			called := body[at+loc[2] : at+loc[3]]
			open := at + loc[1] - 1
			end := sqliteCloseParen(body, open)
			at = end - 1
			args := body[open+1 : end-1]
			scan(args)
			if sqliteKeyword[called] {
				continue
			}
			args = sqliteWithoutCalls(args)
			first := args
			if slices.Contains(sqliteFirstArgumentWrites, called) {
				first = sqliteFirstArgument(args)
			}
			kind := strings.TrimSpace(called + " " + f.argumentField(first))
			muted = true
			reaches := examine(kind, args)
			muted = slices.Contains(sqliteReadFunctions, called)
			reaches = examine(kind, first) || reaches
			muted = false
			if reaches {
				received = append(received, called)
			}
		}
	}
	scan(text)
	return notes, received
}

func (f sqliteFlow) argumentField(first string) string {
	m := sqliteFirstField.FindStringSubmatch(first)
	if m == nil || slices.Contains(f.pointers, m[1]+m[2]+strings.SplitN(m[3], ".", 2)[0]) {
		return ""
	}
	return m[3]
}

func sqliteWithoutCalls(body string) string {
	out := []byte(body)
	at := 0
	for {
		loc := sqliteCall.FindStringSubmatchIndex(body[at:])
		if loc == nil {
			return string(out)
		}
		open := at + loc[1] - 1
		end := sqliteCloseParen(body, open)
		at = end - 1
		for i := open + 1; i < end-1; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
}

func (f sqliteFlow) skippedSpans(text string, state map[string]sqliteBind) [][2]int {
	var spans [][2]int
	add := func(from, to int) {
		spans = append(spans, [2]int{from, to})
	}
	for _, pattern := range []*regexp.Regexp{sqlitePointerDecl, f.step, f.compare, sqliteAliasAssign} {
		for _, m := range pattern.FindAllStringSubmatchIndex(text, -1) {
			add(m[0], m[1])
		}
	}
	at := 0
	for {
		loc := sqliteCall.FindStringSubmatchIndex(text[at:])
		if loc == nil {
			break
		}
		end := sqliteCloseParen(text, at+loc[1]-1)
		add(at+loc[1], end-1)
		at = end - 1
	}
	for _, m := range f.assignTo.FindAllStringSubmatchIndex(text, -1) {
		if _, recognized := f.bindOf(text, m[2], text[m[2]:m[3]], state); recognized {
			add(m[2], sqliteStatementEnd(text, m[1]))
		} else {
			add(m[2], m[3])
		}
	}
	return spans
}

func sqliteArrayRestored(text string, at int) bool {
	for _, m := range sqliteArrayRestore.FindAllIndex([]byte(text), -1) {
		if at >= m[0] && at < m[1] {
			return true
		}
	}
	return false
}

func sqliteStatementEnd(text string, at int) int {
	for at < len(text) && text[at] != ';' && text[at] != '\n' {
		at++
	}
	return at
}

func sqlitePrecededBy(text string, m []int, prefix string) bool {
	return m[2] >= len(prefix) && strings.HasSuffix(text[:m[2]], prefix)
}

func sqliteFirstArgument(args string) string {
	depth := 0
	for i, c := range args {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				return args[:i]
			}
		}
	}
	return args
}

func sqliteMovesIn(text string) []string {
	var out []string
	for _, m := range sqliteInstruction.FindAllIndex([]byte(text), -1) {
		at := m[1]
		if text[at] == '=' && at+1 < len(text) && text[at+1] == '=' {
			continue
		}
		end := at
		for end < len(text) && text[end] != ';' && text[end] != '\n' && text[end] != '{' && text[end] != '}' {
			end++
		}
		out = append(out, strings.TrimSuffix(strings.Join(strings.Fields(text[m[0]:end]), " "), ";"))
	}
	return out
}

func sqliteAssignsField(text string, at int) (string, bool) {
	start := at
	for at < len(text) {
		switch text[at] {
		case '[':
			for at < len(text) && text[at] != ']' {
				at++
			}
			at++
		case '.':
			at++
		case '-':
			if at+1 < len(text) && text[at+1] == '>' {
				at += 2
				continue
			}
			return sqliteFieldWrite(text, start, at)
		default:
			if !sqliteNameByte(text[at]) {
				return sqliteFieldWrite(text, start, at)
			}
			for at < len(text) && sqliteNameByte(text[at]) {
				at++
			}
		}
	}
	return "", false
}

func sqliteFieldWrite(text string, start, at int) (string, bool) {
	if !sqliteOperatorAssigns(text, at) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(text[start:at], "->"), ".")), true
}

func sqliteOperatorAssigns(text string, at int) bool {
	for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
		at++
	}
	if strings.HasPrefix(text[at:], "++") || strings.HasPrefix(text[at:], "--") {
		return true
	}
	switch {
	case strings.HasPrefix(text[at:], "<<"), strings.HasPrefix(text[at:], ">>"):
		at += 2
	case at < len(text) && strings.IndexByte("+-|&^*/", text[at]) >= 0:
		at++
	}
	return at < len(text) && text[at] == '=' && (at+1 >= len(text) || text[at+1] != '=')
}

func sqliteContext(text string, from, to int) string {
	from = max(from, 0)
	end := min(to, from+90, len(text))
	line := strings.Join(strings.Fields(text[from:end]), " ")
	if end < len(text) {
		line += "..."
	}
	return line
}

func sqliteNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func sqliteQuoted(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = regexp.QuoteMeta(w)
	}
	return out
}

func sqlitePattern(expression string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(expression, "(name)", "("+sqlitePointerName+")"))
}
