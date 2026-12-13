package memory

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	statementMemoryBudget = 96 << 20
	minStatementLimit     = 64 << 10
	valueOverhead         = 2
	accumulatorOverhead   = 2
	documentOverhead      = 12
	mergeOverhead         = 28
	maxSpillers           = 3
	maxPlanRegisters      = 1 << 20

	sorterCacheKiB  = 8192
	defaultCacheKiB = 2000
	sorterRunBytes  = sorterCacheKiB << 10

	temporaryReserve = defaultCacheKiB << 10
	maxReserve       = statementMemoryBudget * 2 / 3

	maxMatchPatternBytes = 1 << 10
	highlightLimit       = 64 << 10
	compareBudget        = 32 << 30
	unhexBudget          = 1 << 31
	scanBudget           = 1 << 29
	walkBudget           = 1 << 29
	jsonPatchBudget      = 1 << 31
	charBytes            = 4
)

var (
	ErrTooManyTemporaries  = errors.New("query opens more temporary tables and sorters than fit in the memory budget of one statement; split it into simpler statements")
	ErrTooManyValues       = errors.New("query keeps too many wide values in memory at once; select fewer columns, or compute wide values in the last step of the statement")
	ErrRowSet              = errors.New("query has OR terms that each use an index, and SQLite then keeps the rowid of every visited row in memory; write each OR term as a UNION branch, or use IN when all terms test one column")
	ErrTriggerProgram      = errors.New("query runs a trigger program")
	ErrUnknownOpcode       = errors.New("query uses an SQLite opcode that this ohya version does not classify")
	ErrMatchPatternTooLong = errors.New("query has a full-text pattern that is longer than the accepted maximum; use fewer terms")
)

const (
	wideValuesReason     = ", because it keeps about %d wide values in memory at once (columns, JSON documents, or sorted rows); to sort by a wide value, sort a subquery that selects only id and the sort key, then read the wide columns"
	computedMatchReason  = ", because the full-text pattern of this statement is computed from values, and SQLite needs time that grows with the square of the length of such a pattern. Write the pattern as one string literal, or join string literals and cjk_bigrams() with ||"
	needleReasonTemplate = ", because %s() in this statement compares its first two arguments character by character, and the time grows with the product of their lengths. Pass shorter arguments, for example with substr()"
	walkReasonTemplate   = ", because %s() in this statement walks the JSON document once for each path argument, and the time grows with the number of paths times the size of the document. Pass fewer path arguments in one call"
	patchReasonTemplate  = ", because %s() in this statement searches the target object once for each member of the patch, and the time grows with the product of their sizes. Pass smaller arguments, for example with substr()"
	patternCostReason    = ", because SQLite needs time that grows with the square of the number of terms of a full-text pattern"
	highlightReason      = ", because highlight() returns the whole event text with marks, and SQLite builds that text one match at a time. Use snippet() or substr(text, 1, 4000) for events over 64 KiB"
)

func needleReason(function string) string {
	return fmt.Sprintf(needleReasonTemplate, function)
}

func walkReason(function string) string {
	return fmt.Sprintf(walkReasonTemplate, function)
}

type statementPlan struct {
	values       int
	accumulators int
	documents    int
	sorted       int
	spillers     int
	temporaries  int
	caps         []valueCap
	highlight    bool
}

type valueCap struct {
	bytes  int
	reason string
}

func (p *statementPlan) cap(bytes int, reason string) {
	p.caps = append(p.caps, valueCap{bytes: bytes, reason: reason})
}

type statementLimit struct {
	bytes     int
	reason    string
	highlight bool
}

func (p statementPlan) sortsWideRecords() bool { return p.sorted > 0 }

func (p statementPlan) costPerByte() int {
	return p.values*valueOverhead + p.accumulators*accumulatorOverhead +
		p.documents*documentOverhead + p.sorted*mergeOverhead
}

func (p statementPlan) dataBudget() int {
	if p.sortsWideRecords() {
		return sorterDataBudget
	}
	return temporaryDataBudget
}

func (p statementPlan) reserveBytes() int {
	reserve := p.temporaries * temporaryReserve
	if p.sortsWideRecords() {
		reserve += p.spillers*(sorterRunBytes-temporaryReserve) + (sorterCacheKiB-defaultCacheKiB)<<10
	}
	return reserve
}

func (p statementPlan) limit(ceiling int) (statementLimit, error) {
	if p.spillers > maxSpillers || p.reserveBytes() > maxReserve {
		return statementLimit{}, ErrTooManyTemporaries
	}
	result := statementLimit{bytes: ceiling}
	if cost := p.costPerByte(); cost > 0 {
		memory := (statementMemoryBudget - p.reserveBytes()) / cost
		if memory < minStatementLimit {
			return statementLimit{}, ErrTooManyValues
		}
		if memory < result.bytes {
			result = statementLimit{bytes: memory, reason: fmt.Sprintf(wideValuesReason, cost/valueOverhead)}
		}
	}
	for _, c := range p.caps {
		if c.bytes < result.bytes {
			result = statementLimit{bytes: c.bytes, reason: c.reason}
		}
	}
	if p.highlight && highlightLimit < result.bytes {
		result = statementLimit{bytes: highlightLimit, reason: highlightReason}
	}
	result.highlight = p.highlight
	return result, nil
}

func statementNeedsPlan(query string) bool {
	switch firstKeyword(query) {
	case "EXPLAIN", "PRAGMA":
		return false
	default:
		return true
	}
}

func firstKeyword(query string) string {
	for i := 0; i < len(query); {
		switch c := query[i]; {
		case strings.IndexByte(" \t\n\r\v\f", c) >= 0:
			i++
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			i = lineCommentEnd(query, i)
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			i = blockCommentEnd(query, i)
		default:
			start := i
			for i < len(query) && keywordByte(query[i]) {
				i++
			}
			return strings.ToUpper(query[start:i])
		}
	}
	return ""
}

func keywordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func readStatementPlan(ctx context.Context, conn *sqlite3.SQLiteConn, query string) (statementPlan, error) {
	rows, err := conn.QueryContext(ctx, "EXPLAIN "+query, nil)
	if err != nil {
		return statementPlan{}, err
	}
	defer rows.Close()
	var instructions []planInstruction
	columns := make([]driver.Value, 6)
	for {
		err := rows.Next(columns)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return statementPlan{}, err
		}
		instruction, err := planInstructionFrom(columns)
		if err != nil {
			return statementPlan{}, err
		}
		if reason, refused := refusedOpcodes[instruction.opcode]; refused {
			return statementPlan{}, reason
		}
		if !slices.Contains(knownOpcodes, instruction.opcode) {
			return statementPlan{}, fmt.Errorf("%w: %s", ErrUnknownOpcode, instruction.opcode)
		}
		instructions = append(instructions, instruction)
	}
	return measureStatement(instructions)
}

type planInstruction struct {
	opcode     string
	p1, p2, p3 int
	p4         string
}

func planInstructionFrom(columns []driver.Value) (planInstruction, error) {
	in := planInstruction{}
	opcode, ok := columns[1].(string)
	if !ok {
		return in, fmt.Errorf("statement plan: opcode is %T, want string", columns[1])
	}
	in.opcode = opcode
	var err error
	if in.p1, err = planOperand(columns, 2, opcode); err != nil {
		return in, err
	}
	if in.p2, err = planOperand(columns, 3, opcode); err != nil {
		return in, err
	}
	if in.p3, err = planOperand(columns, 4, opcode); err != nil {
		return in, err
	}
	switch p4 := columns[5].(type) {
	case nil:
	case string:
		in.p4 = p4
	case []byte:
		in.p4 = string(p4)
	default:
		return in, fmt.Errorf("statement plan: operand 4 of %s is %T, want text or binary", opcode, p4)
	}
	return in, nil
}

func planOperand(columns []driver.Value, column int, opcode string) (int, error) {
	value, ok := columns[column].(int64)
	if !ok {
		return 0, fmt.Errorf("statement plan: operand in column %d of %s is %T, want int64", column, opcode, columns[column])
	}
	return int(value), nil
}

type operandMask uint8

const (
	writesP1 operandMask = 1 << iota
	writesP2
	writesP3
)

var largeWriters = map[string]operandMask{
	"AggFinal": writesP3, "AggValue": writesP3, "Blob": writesP2, "Column": writesP3, "Concat": writesP3, "Copy": writesP2,
	"Function": writesP3, "Move": writesP2, "Param": writesP2, "PureFunc": writesP3,
	"RowData": writesP2, "SCopy": writesP2, "SorterData": writesP2, "VColumn": writesP3, "Variable": writesP2,
}

var registerWriters = map[string]operandMask{
	"Add": writesP3, "AddImm": writesP1, "Affinity": writesP1, "AggFinal": writesP1 | writesP3, "AggInverse": writesP3,
	"AggStep": writesP3, "AggStep1": writesP3, "AggValue": writesP1 | writesP3, "And": writesP3, "BeginSubrtn": writesP2, "BitAnd": writesP3,
	"BitNot": writesP2, "BitOr": writesP3, "Blob": writesP2, "Cast": writesP1, "Checkpoint": writesP3, "Clear": writesP3,
	"ClrSubtype": writesP1, "CollSeq": writesP1, "Column": writesP3, "Concat": writesP3, "Copy": writesP2, "Count": writesP2,
	"CreateBtree": writesP2, "DecrJumpZero": writesP1, "Destroy": writesP2, "Divide": writesP3, "EndCoroutine": writesP1,
	"FilterAdd": writesP1, "Function": writesP3, "GetSubtype": writesP2, "Gosub": writesP1, "IdxDelete": writesP3,
	"IdxRowid": writesP2, "IfNotZero": writesP1, "IfNullRow": writesP3, "IfPos": writesP1, "InitCoroutine": writesP1,
	"Int64": writesP2, "IntCopy": writesP2, "Integer": writesP2, "IntegrityCk": writesP1 | writesP3, "IsTrue": writesP2,
	"JournalMode": writesP2, "MakeRecord": writesP1 | writesP3, "MaxPgcnt": writesP2, "MemMax": writesP1 | writesP2, "Move": writesP2,
	"Multiply": writesP3, "MustBeInt": writesP1, "NewRowid": writesP2 | writesP3, "Not": writesP2, "Null": writesP2,
	"Offset": writesP3, "OffsetLimit": writesP2, "OpenAutoindex": writesP3, "OpenEphemeral": writesP3,
	"Or": writesP3, "Pagecount": writesP2, "Param": writesP2, "Program": writesP3, "PureFunc": writesP3, "ReadCookie": writesP2,
	"Real": writesP2, "RealAffinity": writesP1, "Remainder": writesP3, "RowData": writesP2, "RowSetAdd": writesP1,
	"RowSetRead": writesP1 | writesP3, "RowSetTest": writesP1, "Rowid": writesP2, "SCopy": writesP2, "Sequence": writesP2,
	"SetSubtype": writesP2, "ShiftLeft": writesP3, "ShiftRight": writesP3, "SoftNull": writesP1, "SorterData": writesP2,
	"String": writesP2, "String8": writesP2, "Subtract": writesP3, "TypeCheck": writesP1, "VCheck": writesP2, "VColumn": writesP3,
	"VInitIn": writesP2 | writesP3, "VRename": writesP1, "Variable": writesP2, "Yield": writesP1, "ZeroOrNull": writesP2,
}

var refusedOpcodes = map[string]error{
	"Program":    ErrTriggerProgram,
	"RowSetAdd":  ErrRowSet,
	"RowSetRead": ErrRowSet,
	"RowSetTest": ErrRowSet,
}

var compareBudgets = map[string]int64{
	"instr": compareBudget, "replace": compareBudget, "unhex": unhexBudget,
	"ltrim": scanBudget, "rtrim": scanBudget, "trim": scanBudget,
	"json_patch": jsonPatchBudget, "jsonb_patch": jsonPatchBudget,
}

var walkBudgets = map[string]int64{
	"json_extract": walkBudget, "json_set": walkBudget, "json_insert": walkBudget,
	"json_replace": walkBudget, "json_remove": walkBudget,
	"jsonb_extract": walkBudget, "jsonb_set": walkBudget, "jsonb_insert": walkBudget,
	"jsonb_replace": walkBudget, "jsonb_remove": walkBudget,
}

var knownOpcodes = []string{
	"Abortable", "Add", "AddImm", "Affinity", "AggFinal", "AggInverse", "AggStep", "AggStep1", "AggValue", "And", "AutoCommit", "BeginSubrtn",
	"BitAnd", "BitNot", "BitOr", "Blob", "Cast", "Checkpoint", "Clear", "Close", "ClrSubtype", "CollSeq", "Column", "ColumnsUsed",
	"Compare", "Concat", "Copy", "Count", "CreateBtree", "CursorHint", "CursorLock", "CursorUnlock", "DecrJumpZero", "DeferredSeek", "Delete", "Destroy",
	"Divide", "DropIndex", "DropTable", "DropTrigger", "ElseEq", "EndCoroutine", "Eq", "Expire", "Explain", "Filter", "FilterAdd", "FinishSeek",
	"FkCheck", "FkCounter", "FkIfZero", "Found", "Function", "Ge", "GetSubtype", "Gosub", "Goto", "Gt", "Halt", "HaltIfNull",
	"IFindKey", "IdxDelete", "IdxGE", "IdxGT", "IdxInsert", "IdxLE", "IdxLT", "IdxRowid", "If", "IfEmpty", "IfNoHope", "IfNot",
	"IfNotZero", "IfNullRow", "IfPos", "IfSizeBetween", "IncrVacuum", "Init", "InitCoroutine", "Insert", "Int64", "IntCopy", "Integer", "IntegrityCk",
	"IsNull", "IsTrue", "IsType", "JournalMode", "Jump", "Last", "Le", "LoadAnalysis", "Lt", "MakeRecord", "MaxPgcnt", "MemMax",
	"Move", "Multiply", "MustBeInt", "Ne", "NewRowid", "Next", "NoConflict", "Noop", "Not", "NotExists", "NotFound", "NotNull",
	"Null", "NullRow", "Offset", "OffsetLimit", "Once", "OpenAutoindex", "OpenDup", "OpenEphemeral", "OpenPseudo", "OpenRead", "OpenWrite", "Or",
	"Pagecount", "Param", "ParseSchema", "Permutation", "Prev", "Program", "PureFunc", "ReadCookie", "Real", "RealAffinity", "ReleaseReg", "Remainder",
	"ReopenIdx", "ResetCount", "ResetSorter", "ResultRow", "Return", "Rewind", "RowCell", "RowData", "RowSetAdd", "RowSetRead", "RowSetTest", "Rowid",
	"SCopy", "Savepoint", "SeekEnd", "SeekGE", "SeekGT", "SeekHit", "SeekLE", "SeekLT", "SeekRowid", "SeekScan", "Sequence", "SequenceTest",
	"SetCookie", "SetSubtype", "ShiftLeft", "ShiftRight", "SoftNull", "Sort", "SorterCompare", "SorterData", "SorterInsert", "SorterNext", "SorterOpen", "SorterSort",
	"SqlExec", "String", "String8", "Subtract", "TableLock", "Trace", "Transaction", "TypeCheck", "VBegin", "VCheck", "VColumn", "VCreate",
	"VDestroy", "VFilter", "VInitIn", "VNext", "VOpen", "VRename", "VUpdate", "Vacuum", "Variable", "Yield", "ZeroOrNull",
}

type planRegisters struct {
	large   []bool
	literal []int
	charArg []int
	valid   bool
}

func newPlanRegisters(count int) *planRegisters {
	return &planRegisters{
		large:   make([]bool, count),
		literal: make([]int, count),
		charArg: make([]int, count),
		valid:   true,
	}
}

func (m *planRegisters) inRange(r int) bool { return r >= 0 && r < len(m.large) }

func (m *planRegisters) noteLiteral(r, bytes int) {
	if !m.inRange(r) {
		m.valid = false
		return
	}
	m.literal[r] = max(m.literal[r], bytes)
}

func (m *planRegisters) markLarge(r, charArg int) bool {
	if !m.inRange(r) {
		m.valid = false
		return false
	}
	if !m.large[r] {
		m.large[r], m.charArg[r] = true, charArg
		return true
	}
	if m.charArg[r] == 0 {
		return false
	}
	if charArg <= 0 {
		m.charArg[r] = 0
		return true
	}
	if charArg <= m.charArg[r] {
		return false
	}
	m.charArg[r] = charArg
	return true
}

func (m *planRegisters) transfer(dst, src int) (bool, bool) {
	if !m.inRange(dst) || src < 0 || src >= len(m.large) {
		m.valid = false
		return false, false
	}
	moved := m.literal[dst] < m.literal[src]
	m.literal[dst] = max(m.literal[dst], m.literal[src])
	return moved, m.large[src] && m.markLarge(dst, m.charArg[src])
}

func (m *planRegisters) needleBound(r int) (int, bool) {
	if !m.inRange(r) {
		m.valid = false
		return 1, true
	}
	switch {
	case !m.large[r]:
		return max(m.literal[r], 1), true
	case m.charArg[r] > 0:
		return charBytes * m.charArg[r], true
	default:
		return 0, false
	}
}

type registerTransfer struct {
	destination, source int
}

type recordLayout struct {
	start, columns int
}

func (l recordLayout) valid() bool { return l.start > 0 && l.columns > 0 }

func registerTransfers(instructions []planInstruction, counts []int) ([][]registerTransfer, []bool) {
	rows := cursorRows(instructions)
	transfers := make([][]registerTransfer, len(instructions))
	followed := make([]bool, len(instructions))
	for at, in := range instructions {
		switch in.opcode {
		case "Copy", "Move", "SCopy":
			block := in.block()
			if in.opcode == "SCopy" {
				block = registerBlock{in.p2, 1}
			}
			followed[at] = in.p1 > 0 && block.count > 0
			for r := max(block.first, 1); followed[at] && r < block.first+block.count; r++ {
				transfers[at] = append(transfers[at], registerTransfer{r, in.p1 + r - block.first})
			}
		case "Function", "PureFunc":
			name, _, ok := functionCall(in.p4)
			least := argumentResults[name]
			switch {
			case !ok || in.p3 <= 0:
			case narrowResults[name]:
				followed[at] = true
			case least > 0 && counts[at] >= least:
				followed[at] = true
				for i := 0; i < counts[at]; i++ {
					transfers[at] = append(transfers[at], registerTransfer{in.p3, in.p2 + i})
				}
			}
		case "Column":
			layoutRows := rows[in.p1]
			followed[at] = in.p3 > 0 && len(layoutRows) > 0
			for _, layout := range layoutRows {
				followed[at] = followed[at] && layout.valid()
			}
			if !followed[at] {
				break
			}
			for _, layout := range layoutRows {
				if in.p2 < layout.columns {
					transfers[at] = append(transfers[at], registerTransfer{in.p3, layout.start + in.p2})
				}
			}
		}
	}
	return transfers, followed
}

var narrowResults = map[string]bool{
	"abs": true, "changes": true, "date": true, "datetime": true, "glob": true, "instr": true,
	"julianday": true, "json_array_length": true, "json_error_position": true, "json_type": true,
	"json_valid": true, "last_insert_rowid": true, "length": true, "like": true, "match": true,
	"octet_length": true, "random": true, "sign": true, "sqlite_compileoption_used": true,
	"sqlite_offset": true, "sqlite_source_id": true, "sqlite_version": true, "threadsafe": true,
	"time": true, "total_changes": true, "typeof": true, "unicode": true, "unixepoch": true,
}

var argumentResults = map[string]int{
	"coalesce": 2, "if": 3, "ifnull": 2, "iif": 3, "likelihood": 2, "likely": 1,
	"max": 2, "min": 2, "nullif": 2, "unlikely": 1,
}

const recordGap = 32

var controlTransfers = map[string]bool{
	"BeginSubrtn": true, "EndCoroutine": true, "Gosub": true, "Goto": true, "Init": true,
	"InitCoroutine": true, "Jump": true, "Return": true, "Yield": true,
}

func cursorRows(instructions []planInstruction) map[int][]recordLayout {
	targets := make([]bool, len(instructions))
	stored := map[int]bool{}
	for _, in := range instructions {
		if slices.Contains(jumpOpcodes, in.opcode) || controlTransfers[in.opcode] {
			if in.p2 >= 0 && in.p2 < len(instructions) {
				targets[in.p2] = true
			}
		}
		switch in.opcode {
		case "CreateBtree", "OpenAutoindex", "OpenRead", "OpenWrite", "ReopenIdx", "VOpen":
			stored[in.p1] = true
		}
	}
	for pass := 0; pass < 2; pass++ {
		for _, in := range instructions {
			if in.opcode == "OpenDup" && stored[in.p2] {
				stored[in.p1] = true
			}
		}
	}
	rows, recordRows := map[int][]recordLayout{}, map[int][]recordLayout{}
	for pass := 0; pass < 2; pass++ {
		for at, in := range instructions {
			if in.p1 <= 0 || stored[in.p1] {
				continue
			}
			switch in.opcode {
			case "Insert", "IdxInsert", "SorterInsert":
				rows[in.p1] = append(rows[in.p1], recordBefore(instructions, targets, at, in.p2))
			case "RowData", "SorterData":
				recordRows[in.p2] = append(recordRows[in.p2], rows[in.p1]...)
			case "OpenPseudo":
				rows[in.p1] = append(rows[in.p1], recordRows[in.p2]...)
			case "OpenDup":
				rows[in.p1] = append(rows[in.p1], rows[in.p2]...)
			}
		}
	}
	return rows
}

func recordBefore(instructions []planInstruction, targets []bool, at, record int) recordLayout {
	for back := at - 1; back >= 0 && at-back <= recordGap; back-- {
		in := instructions[back]
		if in.opcode == "MakeRecord" && in.p3 == record {
			return recordLayout{in.p1, in.p2}
		}
		if targets[back] || slices.Contains(jumpOpcodes, in.opcode) || controlTransfers[in.opcode] {
			break
		}
	}
	return recordLayout{}
}

func measureStatement(instructions []planInstruction) (statementPlan, error) {
	integers := integerConstants(instructions)
	counts := argumentCounts(instructions)
	registers := planRegisterCount(instructions, integers, counts)
	m := newPlanRegisters(registers)
	transfers, followed := registerTransfers(instructions, counts)
	plan := statementPlan{}
	for _, in := range instructions {
		switch in.opcode {
		case "AggFinal", "AggValue":
			m.markLarge(in.p1, 0)
			plan.accumulators++
		case "AggInverse", "AggStep", "AggStep1":
			m.markLarge(in.p3, 0)
			plan.accumulators++
		case "String":
			m.noteLiteral(in.p2, in.p1)
		case "String8":
			m.noteLiteral(in.p2, len(in.p4))
		}
	}
	for changed := true; changed; {
		changed = false
		for at, in := range instructions {
			if followed[at] {
				for _, t := range transfers[at] {
					moved, widened := m.transfer(t.destination, t.source)
					changed = changed || moved || widened
				}
				continue
			}
			charArg := 0
			if in.opcode == "Function" || in.opcode == "PureFunc" {
				if name, _, ok := functionCall(in.p4); ok && name == "char" {
					charArg = counts[at]
				}
			}
			targets := [3]int{in.p1, in.p2, in.p3}
			wide := in.opcode == "MakeRecord" && anyLarge(m.large, in.p1, in.p1+in.p2)
			for i, r := range targets {
				if r <= 0 || !(largeWriters[in.opcode]&(1<<i) != 0 || wide && i == 2) {
					continue
				}
				if !m.inRange(r) {
					m.valid = false
					continue
				}
				changed = m.markLarge(r, charArg) || changed
			}
			if in.opcode == "Copy" || in.opcode == "Move" {
				block := in.block()
				for r := max(block.first, 1); r < block.first+block.count; r++ {
					if !m.inRange(r) {
						m.valid = false
						break
					}
					changed = m.markLarge(r, 0) || changed
				}
			}
		}
	}
	for r, large := range m.large {
		if large && m.charArg[r] == 0 {
			plan.values++
		}
	}
	var patterns []patternUse
	for a, in := range instructions {
		switch in.opcode {
		case "OpenAutoindex", "OpenEphemeral", "SorterOpen":
			plan.temporaries++
			if in.opcode == "SorterOpen" {
				plan.spillers++
			}
		case "SorterInsert":
			if wideColumns(instructions, m.large, in.p2) > 0 {
				plan.sorted++
			}
		case "Function", "PureFunc":
			name, _, ok := functionCall(in.p4)
			if !ok {
				return statementPlan{}, fmt.Errorf("%w: %s lists no argument count", ErrUnknownOpcode, in.p4)
			}
			argc := counts[a]
			if isDocumentFunction(name) {
				if m.inRange(in.p2) && m.large[in.p2] {
					plan.documents++
				}
			}
			if name == "highlight" {
				plan.highlight = true
			}
			if argc >= 2 && compareBudgets[name] > 0 {
				bound, known := m.needleBound(in.p2 + 1)
				plan.capNeedle(name, bound, known)
			}
			if argc > 2 && walkBudgets[name] > 0 {
				plan.cap(int(walkBudgets[name]/int64(argc-1)), walkReason(name))
			}
		case "VFilter":
			patterns = append(patterns, matchPatterns(a, in, registers, integers[in.p3+1])...)
			if !isFullTextFilter(in.p4) && anyLarge(m.large, in.p3+2, in.p3+2+integers[in.p3+1]) {
				plan.documents++
			}
		}
	}
	if !m.valid {
		return statementPlan{}, fmt.Errorf("%w: a register operand is out of range", ErrUnknownOpcode)
	}
	for _, bound := range tracePatterns(instructions, patterns) {
		if bound > maxMatchPatternBytes {
			return statementPlan{}, fmt.Errorf("%w: more than %d bytes, at most %d bytes%s", ErrMatchPatternTooLong, maxMatchPatternBytes, maxMatchPatternBytes, patternCostReason)
		}
		if bound == opaquePattern {
			plan.cap(maxMatchPatternBytes, computedMatchReason)
		}
	}
	return plan, nil
}

const (
	opaquePattern    = -1
	unknownPattern   = -2
	patternCeiling   = maxMatchPatternBytes + 1
	patternWalkSteps = 4 << 20
)

var patternExpansions = map[string]int{
	"cjk_bigrams": 3,
}

var addressWriters = map[string]bool{
	"EndCoroutine": true, "Gosub": true, "InitCoroutine": true, "Yield": true,
}

var skipsNext = map[string]bool{"SeekGE": true, "SeekGT": true, "SeekLE": true, "SeekLT": true, "SeekScan": true}

var jumpOpcodes = []string{
	"DecrJumpZero", "ElseEq", "Eq", "FkIfZero", "Filter", "Found", "Ge", "Gosub", "Gt", "IFindKey", "If",
	"IfEmpty", "IfNoHope", "IfNot", "IfNotZero", "IfNullRow", "IfPos", "IfSizeBetween", "IncrVacuum", "IdxGE",
	"IdxGT", "IdxLE", "IdxLT", "Init", "InitCoroutine", "IsType", "IsNull", "Last", "Le", "Lt", "MustBeInt",
	"Ne", "Next", "NoConflict", "NotExists", "NotFound", "NotNull", "Once", "Prev", "Program", "Rewind",
	"RowSetRead", "RowSetTest", "SeekEnd", "SeekGE", "SeekGT", "SeekLE", "SeekLT", "SeekRowid", "SeekScan",
	"Sort", "SorterCompare", "SorterNext", "SorterSort", "Trace", "SequenceTest", "VFilter", "VNext", "Yield",
}

type patternUse struct {
	statement int
	register  int
}

type patternDefinition struct {
	literal int
	factor  int
	sources []int
}

type registerBlock struct {
	first, count int
}

type registerControl struct {
	ends      []int
	opaque    bool
	nullStart bool
	resumed   bool
}

type patternFlow struct {
	instructions []planInstruction
	predecessors [][]int
	reached      [][]int
	transfers    map[int][]int
	controls     map[int]*registerControl
	unbounded    []int
	writers      map[int][]int
	spread       map[int]int
	origins      map[patternUse][]int
	values       map[patternUse]int
	walks        int
	steps        int
	exhausted    bool
}

func tracePatterns(instructions []planInstruction, uses []patternUse) []int {
	if len(uses) == 0 {
		return nil
	}
	f := newPatternFlow(instructions)
	bounds := make([]int, len(uses))
	for i, use := range uses {
		bounds[i] = f.evaluate(use)
	}
	return bounds
}

func newPatternFlow(instructions []planInstruction) *patternFlow {
	f := &patternFlow{
		instructions: instructions,
		predecessors: make([][]int, len(instructions)),
		reached:      make([][]int, len(instructions)),
		transfers:    map[int][]int{},
		controls:     map[int]*registerControl{},
		writers:      map[int][]int{},
		spread:       map[int]int{},
		origins:      map[patternUse][]int{},
		values:       map[patternUse]int{},
	}
	for a, in := range instructions {
		in.writtenRegisters(func(r int) { f.writers[r] = append(f.writers[r], a) })
	}
	for a, in := range instructions {
		switch in.opcode {
		case "Halt":
		case "Init", "Goto", "Gosub":
			f.link(a, in.p2)
		case "Jump", "Yield", "EndCoroutine":
			f.transfer(a, in)
		default:
			f.link(a, a+1)
			if slices.Contains(jumpOpcodes, in.opcode) {
				f.link(a, in.p2)
			}
			if skipsNext[in.opcode] {
				f.link(a, a+2)
			}
			if in.opcode == "Column" {
				f.link(a, instructions[0].p3)
			}
			if in.opcode == "Return" {
				f.transfer(a, in)
			}
		}
	}
	return f
}

func (f *patternFlow) link(from, to int) {
	if to > 0 && to < len(f.instructions) {
		f.predecessors[to] = append(f.predecessors[to], from)
	}
}

func (f *patternFlow) transfer(a int, in planInstruction) {
	if in.opcode == "Jump" {
		f.unbounded = append(f.unbounded, a)
		return
	}
	control, listed := f.controls[in.p1]
	if !listed {
		control = f.controlOf(in.p1)
		f.controls[in.p1] = control
	}
	if control != nil && in.opcode == "EndCoroutine" && !control.resumed {
		control.resumed = true
		for _, w := range f.writers[in.p1] {
			if f.instructions[w].opcode == "Yield" {
				f.reach(f.instructions[w].p2, in.p1)
			}
		}
	}
	switch {
	case control == nil, in.opcode == "EndCoroutine", control.opaque, control.nullStart && in.opcode != "Return":
		f.unbounded = append(f.unbounded, a)
	default:
		f.transfers[in.p1] = append(f.transfers[in.p1], a)
		for _, w := range control.ends {
			f.link(a, w)
		}
	}
}

func (f *patternFlow) controlOf(register int) *registerControl {
	writers := f.writers[register]
	if len(writers) == 0 {
		return nil
	}
	control := &registerControl{}
	for _, w := range writers {
		writer := f.instructions[w]
		switch {
		case writer.opcode == "Null", writer.opcode == "BeginSubrtn":
			control.nullStart = true
		case !addressWriters[writer.opcode]:
			control.opaque = true
		case writer.opcode == "EndCoroutine":
			control.ends = append(control.ends, w)
		case writer.opcode == "InitCoroutine":
			f.reach(writer.p3, register)
		default:
			f.reach(w+1, register)
		}
	}
	return control
}

func (f *patternFlow) reach(target, register int) {
	if target <= 0 || target >= len(f.instructions) || slices.Contains(f.reached[target], register) {
		return
	}
	f.reached[target] = append(f.reached[target], register)
}

func writesRegister(in planInstruction, r int) bool {
	if mask := registerWriters[in.opcode]; mask != 0 {
		for i, operand := range [3]int{in.p1, in.p2, in.p3} {
			if mask&(1<<i) != 0 && operand == r {
				return true
			}
		}
	}
	block := in.block()
	return block.count > 0 && r >= block.first && r < block.first+block.count
}

func (f *patternFlow) origin(use patternUse) []int {
	if definitions, done := f.origins[use]; done {
		return definitions
	}
	definitions := f.walk(use)
	f.origins[use] = definitions
	return definitions
}

func (f *patternFlow) walk(use patternUse) []int {
	if f.exhausted || use.register < 0 {
		return nil
	}
	f.walks++
	seen := make([]bool, len(f.instructions))
	queue := append([]int{use.statement}, f.unbounded...)
	var definitions []int
	for len(queue) > 0 {
		last := len(queue) - 1
		a := queue[last]
		queue = queue[:last]
		if seen[a] {
			if a != use.statement || slices.Contains(definitions, a) || !writesRegister(f.instructions[a], use.register) {
				continue
			}
			definitions = append(definitions, a)
			continue
		}
		seen[a] = true
		f.steps++
		if f.steps > patternWalkSteps {
			f.exhausted = true
			return nil
		}
		if a != use.statement && writesRegister(f.instructions[a], use.register) {
			if !slices.Contains(definitions, a) {
				definitions = append(definitions, a)
			}
			continue
		}
		queue = append(queue, f.predecessors[a]...)
		for _, register := range f.reached[a] {
			if f.spread[register] != f.walks {
				f.spread[register] = f.walks
				queue = append(queue, f.transfers[register]...)
			}
		}
	}
	return definitions
}

func (f *patternFlow) evaluate(use patternUse) int {
	if f.exhausted {
		return opaquePattern
	}
	if value, done := f.values[use]; done {
		return max(value, opaquePattern)
	}
	f.values[use] = unknownPattern
	value := f.compute(use)
	f.values[use] = value
	return value
}

func (f *patternFlow) compute(use patternUse) int {
	definitions := f.origin(use)
	if len(definitions) == 0 {
		return opaquePattern
	}
	result := 0
	for _, a := range definitions {
		result = joinPattern(result, f.definitionValue(patternUse{statement: a, register: use.register}))
	}
	return result
}

func joinPattern(first, second int) int {
	if first == opaquePattern || second == opaquePattern {
		return opaquePattern
	}
	return max(first, second)
}

func (f *patternFlow) definitionValue(def patternUse) int {
	d, ok := f.definition(def)
	if !ok {
		return opaquePattern
	}
	if len(d.sources) == 0 {
		return min(d.literal, patternCeiling)
	}
	total := 0
	for _, r := range d.sources {
		value := f.evaluate(patternUse{statement: def.statement, register: r})
		if value == opaquePattern {
			return opaquePattern
		}
		total = min(total+value, patternCeiling)
	}
	return min(d.factor*total, patternCeiling)
}

func (f *patternFlow) definition(def patternUse) (patternDefinition, bool) {
	in := f.instructions[def.statement]
	r := def.register
	d := patternDefinition{factor: 1}
	switch in.opcode {
	case "String":
		if r != in.p2 {
			return d, false
		}
		d.literal = max(in.p1, 0)
	case "String8":
		if r != in.p2 {
			return d, false
		}
		d.literal = len(in.p4)
	case "Concat":
		if r != in.p3 {
			return d, false
		}
		d.sources = []int{in.p1, in.p2}
	case "Copy", "Move":
		block := in.block()
		if r < block.first || r >= block.first+block.count {
			return d, false
		}
		d.sources = []int{in.p1 + r - block.first}
	case "SCopy":
		if r != in.p2 {
			return d, false
		}
		d.sources = []int{in.p1}
	case "Function", "PureFunc":
		name, declared, counted := functionCall(in.p4)
		factor, known := patternExpansions[name]
		if r != in.p3 || !counted || !known || declared < 1 {
			return d, false
		}
		d.factor = factor
		for i := 0; i < declared; i++ {
			d.sources = append(d.sources, in.p2+i)
		}
	default:
		return d, false
	}
	return d, true
}

func integerConstants(instructions []planInstruction) map[int]int {
	constants := map[int]int{}
	for _, in := range instructions {
		if in.opcode == "Integer" {
			constants[in.p2] = in.p1
		}
	}
	return constants
}

func planRegisterCount(instructions []planInstruction, integers map[int]int, counts []int) int {
	count := 1
	see := func(registers ...int) {
		for _, r := range registers {
			count = max(count, r+1)
		}
	}
	for i, in := range instructions {
		if mask := largeWriters[in.opcode]; mask != 0 {
			for operand, r := range [3]int{in.p1, in.p2, in.p3} {
				if mask&(1<<operand) != 0 {
					see(r)
				}
			}
		}
		switch in.opcode {
		case "AggFinal", "AggValue":
			see(in.p1)
		case "String", "String8":
			see(in.p2)
		case "Copy", "Move":
			if block := in.block(); block.count > 0 {
				see(block.first+block.count-1, in.p1+block.count-1)
			}
		case "SCopy":
			see(in.p1, in.p2)
		case "MakeRecord":
			see(in.p1+in.p2-1, in.p3)
		case "Function", "PureFunc":
			if _, _, ok := functionCall(in.p4); ok {
				see(in.p2 + counts[i] - 1)
			}
		case "VFilter":
			see(in.p3 + 1 + integers[in.p3+1])
		}
	}
	return min(count, maxPlanRegisters)
}

func (in planInstruction) block() registerBlock {
	switch in.opcode {
	case "Copy":
		return registerBlock{in.p2, in.p3 + 1}
	case "Move":
		return registerBlock{in.p2, in.p3}
	case "Null", "BeginSubrtn":
		if in.p3 > in.p2 {
			return registerBlock{in.p2, in.p3 - in.p2 + 1}
		}
	case "Affinity":
		return registerBlock{in.p1, max(in.p2, len(in.p4), 1)}
	case "TypeCheck":
		return registerBlock{in.p1, max(in.p2, 1)}
	case "MakeRecord", "ReleaseReg":
		return registerBlock{in.p1, in.p2}
	case "Checkpoint":
		return registerBlock{in.p3, 3}
	case "IntegrityCk":
		return registerBlock{in.p1, 2}
	}
	return registerBlock{}
}

func (p *statementPlan) capNeedle(function string, bound int, known bool) {
	budget := compareBudgets[function]
	var cap int64
	if known {
		cap = budget / int64(bound)
	} else {
		cap = int64(math.Sqrt(float64(budget)))
	}
	p.cap(int(cap), productReason(function))
}

func productReason(function string) string {
	if function == "json_patch" || function == "jsonb_patch" {
		return fmt.Sprintf(patchReasonTemplate, function)
	}
	return needleReason(function)
}

func anyLarge(large []bool, from, to int) bool {
	for r := from; r < min(to, len(large)); r++ {
		if r >= 0 && large[r] {
			return true
		}
	}
	return false
}

func wideColumns(instructions []planInstruction, large []bool, record int) int {
	for _, in := range instructions {
		if in.opcode != "MakeRecord" || in.p3 != record {
			continue
		}
		n := 0
		for r := in.p1; r < min(in.p1+in.p2, len(large)); r++ {
			if large[r] {
				n++
			}
		}
		return n
	}
	return 1
}

func matchPatterns(statement int, in planInstruction, registers, arguments int) []patternUse {
	var uses []patternUse
	pattern := func(argument int) patternUse {
		register := in.p3 + 2 + argument
		if register >= registers {
			register = -1
		}
		return patternUse{statement: statement, register: register}
	}
	known := true
	argument := 0
	for i := 0; i < len(in.p4); i++ {
		marker := in.p4[i]
		for i+1 < len(in.p4) && in.p4[i+1] >= '0' && in.p4[i+1] <= '9' {
			i++
		}
		switch marker {
		case 'M':
			uses = append(uses, pattern(argument))
		case 'r', 'L', 'G', '=', '<', '>':
		default:
			known = false
		}
		argument++
	}
	if !known {
		uses = uses[:0]
		for i := 0; i < arguments; i++ {
			uses = append(uses, pattern(i))
		}
	}
	return uses
}

func isFullTextFilter(idxStr string) bool {
	return idxStr != "" && strings.ContainsAny(idxStr[:1], "MRLG=<>")
}

func isDocumentFunction(name string) bool {
	return strings.HasPrefix(name, "json") || name == "->" || name == "->>"
}

func functionCall(p4 string) (name string, declared int, ok bool) {
	open := strings.LastIndexByte(p4, '(')
	if open < 0 || !strings.HasSuffix(p4, ")") {
		return p4, 0, false
	}
	count, err := strconv.Atoi(p4[open+1 : len(p4)-1])
	if err != nil {
		return p4[:open], 0, false
	}
	return p4[:open], count, true
}

const writeBlockBits = 6

type registerWrites struct {
	last   []int
	blocks []int
}

func argumentCounts(instructions []planInstruction) []int {
	counts := make([]int, len(instructions))
	if len(instructions) == 0 {
		return counts
	}
	setup, first := len(instructions), 0
	if instructions[0].opcode == "Init" {
		setup, first = instructions[0].p2, 1
	}
	w := newRegisterWrites(instructions)
	constants := w.sweep(instructions, setup, len(instructions), 0, counts)
	w.sweep(instructions, first, setup, constants, counts)
	return counts
}

func newRegisterWrites(instructions []planInstruction) *registerWrites {
	registers := 1
	for _, in := range instructions {
		in.writtenRegisters(func(r int) { registers = max(registers, r+1) })
	}
	registers = min(registers, maxPlanRegisters)
	return &registerWrites{
		last:   make([]int, registers),
		blocks: make([]int, (registers-1>>writeBlockBits)+1),
	}
}

func (in planInstruction) writtenRegisters(visit func(r int)) {
	if mask := registerWriters[in.opcode]; mask != 0 {
		for operand, r := range [3]int{in.p1, in.p2, in.p3} {
			if mask&(1<<operand) != 0 {
				visit(r)
			}
		}
	}
	if block := in.block(); block.count > 0 {
		for r := block.first; r < block.first+block.count; r++ {
			visit(r)
		}
	}
}

func (w *registerWrites) sweep(instructions []planInstruction, from, to, constants int, counts []int) int {
	clear(w.last)
	clear(w.blocks)
	top := 0
	for at := from; at < to; at++ {
		in := instructions[at]
		if in.opcode == "Function" || in.opcode == "PureFunc" {
			counts[at] = w.count(in, constants)
		}
		in.writtenRegisters(func(r int) {
			top = max(top, r)
			if r <= 0 || r >= len(w.last) {
				return
			}
			w.last[r] = at + 1
			w.blocks[r>>writeBlockBits] = max(w.blocks[r>>writeBlockBits], at+1)
		})
	}
	return top
}

func (w *registerWrites) count(call planInstruction, constants int) int {
	if _, declared, ok := functionCall(call.p4); ok && declared >= 0 {
		return declared
	}
	if call.p2 == 0 {
		return 0
	}
	top := w.argumentTop(call.p2, call.p3)
	for index := 0; index < 32; index++ {
		if call.p1&(1<<index) != 0 {
			top = max(top, call.p2+index)
		}
	}
	if top-call.p2+1 >= 32 {
		top = max(top, constants)
	}
	return top - call.p2 + 1
}

func (w *registerWrites) argumentTop(from, excluded int) int {
	top, cursor := from-1, 0
	for b := from >> writeBlockBits; b < len(w.blocks); b++ {
		if w.blocks[b] == 0 {
			continue
		}
		for r := max(from, b<<writeBlockBits); r < min(len(w.last), (b+1)<<writeBlockBits); r++ {
			if w.last[r] == 0 || r == excluded {
				continue
			}
			if w.last[r] < cursor {
				return top
			}
			top, cursor = r, w.last[r]
		}
	}
	return top
}
