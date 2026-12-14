package memory

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const hintSnippetColumnIndex = "events_fts has one column; use index 0"

const maxOwnersInHint = 5

type queryableSchema struct {
	tables    map[string]map[string]bool
	tableList []string
	colTables map[string][]string
}

var coreTableRank = map[string]int{
	"sessions":            1,
	"sessions_settled":    2,
	"events":              3,
	"events_settled":      4,
	"sources":             5,
	"workspaces":          6,
	"session_token_usage": 7,
	"event_annotations":   8,
	"events_fts":          9,
	"events_cjk_fts":      10,
}

func tablePriority(name string) int {
	if r, ok := coreTableRank[name]; ok {
		return r
	}
	return 100
}

func sortTables(names []string) {
	sort.Slice(names, func(i, j int) bool {
		ri, rj := tablePriority(names[i]), tablePriority(names[j])
		if ri != rj {
			return ri < rj
		}
		return names[i] < names[j]
	})
}

func loadQueryableSchema(ctx context.Context, conn *sql.Conn, deniedTbls, deniedIdent map[string]bool) (queryableSchema, error) {
	s := queryableSchema{
		tables:    map[string]map[string]bool{},
		colTables: map[string][]string{},
	}
	rows, err := conn.QueryContext(ctx, `PRAGMA table_list`)
	if err != nil {
		return s, err
	}
	var names []string
	for rows.Next() {
		var schemaName, tblName, tblType string
		var ncol, wr, strict int
		if err := rows.Scan(&schemaName, &tblName, &tblType, &ncol, &wr, &strict); err != nil {
			rows.Close()
			return s, err
		}
		if schemaName != "main" {
			continue
		}
		if tblType != "table" && tblType != "view" && tblType != "virtual" {
			continue
		}
		lower := strings.ToLower(tblName)
		if strings.HasPrefix(lower, "sqlite_") || deniedTbls[lower] || deniedIdent[lower] {
			continue
		}
		names = append(names, lower)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()
	sortTables(names)
	s.tableList = names
	for _, tbl := range names {
		cols := map[string]bool{}
		crows, err := conn.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, tbl)
		if err != nil {
			continue
		}
		for crows.Next() {
			var colName string
			if err := crows.Scan(&colName); err != nil {
				break
			}
			colLower := strings.ToLower(colName)
			if colLower == "" {
				continue
			}
			cols[colLower] = true
			s.colTables[colLower] = append(s.colTables[colLower], tbl)
		}
		crows.Close()
		s.tables[tbl] = cols
	}
	for col := range s.colTables {
		sortTables(s.colTables[col])
	}
	return s, nil
}

func snippetColumnHint(errMsg string, trace *queryTrace) string {
	if !strings.Contains(errMsg, "column index out of range") {
		return ""
	}
	if trace != nil && (trace.usedFunction("snippet") || trace.usedFunction("highlight")) {
		return hintSnippetColumnIndex
	}
	return ""
}

func columnErrorHint(query, colRef string, schema queryableSchema) string {
	qualifier, col := "", colRef
	if dot := strings.LastIndexByte(colRef, '.'); dot >= 0 {
		qualifier = strings.TrimSpace(colRef[:dot])
		col = colRef[dot+1:]
	}
	colLower := strings.ToLower(strings.Trim(strings.TrimSpace(col), "\"`[]"))
	if colLower == "" {
		return ""
	}
	mentioned := mentionedSchemaTables(query, schema)

	if qualifier == "" && schema.tables[colLower] != nil {
		return fmt.Sprintf("%s is a table, not a column; include %s in FROM or JOIN", colLower, colLower)
	}

	if owners := schema.colTables[colLower]; len(owners) > 0 {
		if qualifier != "" && len(mentioned) > 0 && allTablesHaveColumn(mentioned, schema, colLower) {
			return ""
		}
		return formatColumnOwnersHint(colLower, owners, mentioned)
	}

	bestTable, bestCol := closestSchemaColumn(colLower, mentioned, schema)
	if bestCol == "" {
		return ""
	}
	return fmt.Sprintf("%s: did you mean %s.%s?", colRef, bestTable, bestCol)
}

func allTablesHaveColumn(mentioned map[string]bool, schema queryableSchema, col string) bool {
	for tbl := range mentioned {
		if !schema.tables[tbl][col] {
			return false
		}
	}
	return true
}

func formatColumnOwnersHint(col string, owners []string, mentioned map[string]bool) string {
	display := owners
	if len(display) > maxOwnersInHint {
		display = display[:maxOwnersInHint]
	}
	base := fmt.Sprintf("%s is a column of %s", col, strings.Join(display, ", "))
	if slices.Contains(owners, "sessions") && (mentioned["events"] || mentioned["events_settled"]) &&
		!mentioned["sessions"] && !mentioned["sessions_settled"] {
		return base + "; join sessions s ON s.id = e.session_id"
	}
	if slices.Contains(owners, "events") && (mentioned["sessions"] || mentioned["sessions_settled"]) &&
		!mentioned["events"] && !mentioned["events_settled"] {
		return base + "; join events_settled e ON e.session_id = s.id"
	}
	return base
}

func maxEditDistance(length int) int {
	switch {
	case length <= 3:
		return 1
	case length <= 6:
		return 2
	default:
		return max(2, length/3)
	}
}

func closestSchemaColumn(target string, mentioned map[string]bool, schema queryableSchema) (string, string) {
	limit := maxEditDistance(len(target))
	bestDist := limit + 1
	bestTable, bestCol := "", ""
	bestMentioned := false

	for _, tbl := range schema.tableList {
		base, settled := strings.CutSuffix(tbl, "_settled")
		if settled && schema.tables[base] != nil {
			continue
		}
		isMentioned := mentioned[tbl] || mentioned[tbl+"_settled"]
		cols := make([]string, 0, len(schema.tables[tbl]))
		for c := range schema.tables[tbl] {
			cols = append(cols, c)
		}
		sort.Strings(cols)
		for _, col := range cols {
			d := levenshtein(target, col)
			if d > limit {
				continue
			}
			better := false
			switch {
			case d < bestDist:
				better = true
			case d == bestDist && isMentioned && !bestMentioned:
				better = true
			}
			if better {
				bestDist = d
				bestTable = tbl
				bestCol = col
				bestMentioned = isMentioned
			}
		}
	}
	if bestCol == "" {
		return "", ""
	}
	if strings.HasSuffix(bestCol, "_at_ms") && bestCol != "started_at_ms" && schema.tables[bestTable]["started_at_ms"] &&
		(strings.Contains(target, "first") || strings.Contains(target, "start") || strings.Contains(target, "begin")) {
		bestCol = "started_at_ms"
	}
	return bestTable, bestCol
}

func levenshtein(a, b string) int {
	na, nb := len(a), len(b)
	if na == 0 {
		return nb
	}
	if nb == 0 {
		return na
	}
	prev := make([]int, nb+1)
	curr := make([]int, nb+1)
	for j := 0; j <= nb; j++ {
		prev[j] = j
	}
	for i := 1; i <= na; i++ {
		curr[0] = i
		for j := 1; j <= nb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			curr[j] = min(del, min(ins, sub))
		}
		prev, curr = curr, prev
	}
	return prev[nb]
}

func mentionedSchemaTables(query string, schema queryableSchema) map[string]bool {
	out := map[string]bool{}
	i, n := 0, len(query)
	for i < n {
		c := query[i]
		switch {
		case isSQLSpace(c):
			i++
		case c == '-' && i+1 < n && query[i+1] == '-':
			i += 2
			for i < n && query[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && query[i+1] == '*':
			if end := strings.Index(query[i+2:], "*/"); end >= 0 {
				i += 2 + end + 2
			} else {
				i = n
			}
		case c == '\'':
			_, i = readSQLQuoted(query, i, '\'')
		case c == '"' || c == '`':
			tok, next := readSQLQuoted(query, i, c)
			i = next
			lower := strings.ToLower(tok)
			if schema.tables[lower] != nil {
				out[lower] = true
			}
		case c == '[':
			start := i + 1
			i++
			for i < n && query[i] != ']' {
				i++
			}
			lower := strings.ToLower(query[start:i])
			if i < n {
				i++
			}
			if schema.tables[lower] != nil {
				out[lower] = true
			}
		case isSQLIdentStart(c):
			start := i
			i++
			for i < n && isSQLIdentPart(query[i]) {
				i++
			}
			lower := strings.ToLower(query[start:i])
			if schema.tables[lower] != nil {
				out[lower] = true
			}
		default:
			i++
		}
	}
	return out
}

func ftsTermHint(query, errMsg string) string {
	literals := extractMatchLiterals(query)
	if len(literals) == 0 {
		return ""
	}
	if near, ok := extractFTSSyntaxNear(errMsg); ok {
		for _, lit := range literals {
			if term := findFTSSyntaxTerm(lit, near); term != "" {
				return fmt.Sprintf("FTS term %s: write MATCH '%s'; FTS5 reads punctuation as operators",
					term, formatFTSQuotedSQL(term))
			}
		}
		return fmt.Sprintf("FTS syntax error near %q: wrap punctuation-bearing terms in double quotes, for example MATCH '\"auth-refresh\"'", near)
	}
	if col, ok := extractMissingColumn(errMsg); ok && !strings.Contains(col, ".") {
		for _, lit := range literals {
			if term := findFTSColumnTerm(lit, col); term != "" {
				return fmt.Sprintf("FTS term %s: write MATCH '%s'; FTS5 reads - and : as operators",
					term, formatFTSQuotedSQL(term))
			}
		}
	}
	return ""
}

func extractFTSSyntaxNear(errMsg string) (string, bool) {
	const prefix = `fts5: syntax error near "`
	at := strings.Index(errMsg, prefix)
	if at < 0 {
		return "", false
	}
	rest := errMsg[at+len(prefix):]
	if end := strings.IndexByte(rest, '"'); end >= 0 {
		return rest[:end], true
	}
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	return rest, true
}

func extractMissingColumn(errMsg string) (string, bool) {
	const prefix = "no such column: "
	at := strings.Index(errMsg, prefix)
	if at < 0 {
		return "", false
	}
	rest := errMsg[at+len(prefix):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	col := strings.TrimSpace(rest)
	return col, col != ""
}

func extractMatchLiterals(query string) []string {
	var out []string
	i, n := 0, len(query)
	expectMatch := false
	for i < n {
		c := query[i]
		switch {
		case isSQLSpace(c):
			i++
		case c == '-' && i+1 < n && query[i+1] == '-':
			i += 2
			for i < n && query[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && query[i+1] == '*':
			if end := strings.Index(query[i+2:], "*/"); end >= 0 {
				i += 2 + end + 2
			} else {
				i = n
			}
		case c == '\'':
			lit, next := readSQLQuoted(query, i, '\'')
			i = next
			if expectMatch {
				out = append(out, lit)
				expectMatch = false
			}
		case c == '"' || c == '`':
			_, i = readSQLQuoted(query, i, c)
			expectMatch = false
		case c == '[':
			i++
			for i < n && query[i] != ']' {
				i++
			}
			if i < n {
				i++
			}
			expectMatch = false
		case c == '(':
			i++
		case isSQLIdentStart(c):
			start := i
			i++
			for i < n && isSQLIdentPart(query[i]) {
				i++
			}
			expectMatch = strings.EqualFold(query[start:i], "MATCH")
		default:
			i++
			expectMatch = false
		}
	}
	return out
}

func readSQLQuoted(s string, start int, quote byte) (string, int) {
	var b strings.Builder
	i, n := start+1, len(s)
	for i < n {
		if s[i] == quote {
			if i+1 < n && s[i+1] == quote {
				b.WriteByte(quote)
				i += 2
				continue
			}
			return b.String(), i + 1
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), n
}

func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isSQLIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isSQLIdentPart(c byte) bool {
	return isSQLIdentStart(c) || (c >= '0' && c <= '9')
}

func ftsUnquotedTokens(lit string) []string {
	var tokens []string
	i, n := 0, len(lit)
	for i < n {
		for i < n && isSQLSpace(lit[i]) {
			i++
		}
		if i >= n {
			break
		}
		if lit[i] == '"' {
			i++
			for i < n {
				if lit[i] == '"' {
					if i+1 < n && lit[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		start := i
		for i < n && !isSQLSpace(lit[i]) && lit[i] != '"' {
			i++
		}
		tok := strings.Trim(lit[start:i], "()")
		if tok != "" {
			tokens = append(tokens, tok)
		}
	}
	return tokens
}

func findFTSSyntaxTerm(lit, near string) string {
	tokens := ftsUnquotedTokens(lit)
	if near != "" {
		for _, tok := range tokens {
			if strings.Contains(tok, near) {
				return tok
			}
		}
	}
	for _, tok := range tokens {
		if hasFTSOperatorPunct(tok) {
			return tok
		}
	}
	return ""
}

func hasFTSOperatorPunct(tok string) bool {
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if !isSQLIdentPart(c) && c != '*' {
			return true
		}
	}
	return false
}

func findFTSColumnTerm(lit, col string) string {
	tokens := ftsUnquotedTokens(lit)
	for idx, tok := range tokens {
		if tokenMatchesFTSColumnOp(tok, col) {
			return tok
		}
		if strings.EqualFold(tok, col) {
			if idx > 0 && strings.HasSuffix(tokens[idx-1], "-") {
				return tokens[idx-1] + " " + tok
			}
			if idx+1 < len(tokens) && strings.HasPrefix(tokens[idx+1], ":") {
				return tok + " " + tokens[idx+1]
			}
		}
	}
	return ""
}

func tokenMatchesFTSColumnOp(tok, col string) bool {
	n := len(tok)
	for i := 0; i < n; i++ {
		if tok[i] == '-' {
			start := i + 1
			end := start
			for end < n && isSQLIdentPart(tok[end]) {
				end++
			}
			if end > start && strings.EqualFold(tok[start:end], col) {
				return true
			}
		}
		if tok[i] == ':' {
			end := i
			start := end
			for start > 0 && isSQLIdentPart(tok[start-1]) {
				start--
			}
			if end > start && strings.EqualFold(tok[start:end], col) {
				return true
			}
		}
	}
	return false
}

func formatFTSQuotedSQL(term string) string {
	escaped := strings.ReplaceAll(term, `"`, `""`)
	quoted := `"` + escaped + `"`
	return strings.ReplaceAll(quoted, `'`, `''`)
}

var nonEventLikeColumns = map[string]bool{
	"agent":           true,
	"branch":          true,
	"cwd":             true,
	"device_id":       true,
	"first_native_id": true,
	"first_prompt":    true,
	"key":             true,
	"model":           true,
	"namespace":       true,
	"native_id":       true,
	"path":            true,
	"repo":            true,
	"workspace_path":  true,
}

func sqlWords(query string) []string {
	var words []string
	i, n := 0, len(query)
	for i < n {
		c := query[i]
		if isSQLSpace(c) {
			i++
			continue
		}
		if c == '-' && i+1 < n && query[i+1] == '-' {
			i += 2
			for i < n && query[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && query[i+1] == '*' {
			i += 2
			for i+1 < n && (query[i] != '*' || query[i+1] != '/') {
				i++
			}
			i = min(i+2, n)
			continue
		}
		if c == '\'' {
			_, next := readSQLQuoted(query, i, '\'')
			words = append(words, "'")
			i = next
			continue
		}
		if c == '"' {
			val, next := readSQLQuoted(query, i, '"')
			if val != "" {
				words = append(words, val)
			}
			i = next
			continue
		}
		if isSQLIdentStart(c) {
			start := i
			i++
			for i < n && isSQLIdentPart(query[i]) {
				i++
			}
			words = append(words, query[start:i])
			continue
		}
		words = append(words, string(c))
		i++
	}
	return words
}

func queryFiltersRepo(query string, trace *queryTrace) bool {
	if trace == nil {
		return false
	}
	if !trace.readColumn("sessions", "repo") && !trace.readColumn("sessions_settled", "repo") {
		return false
	}
	words := sqlWords(query)
	inWhere := false
	for idx, w := range words {
		if strings.EqualFold(w, "where") {
			inWhere = true
			continue
		}
		if inWhere && (strings.EqualFold(w, "group") || strings.EqualFold(w, "order") || strings.EqualFold(w, "limit")) {
			inWhere = false
			continue
		}
		if inWhere && strings.EqualFold(w, "repo") && idx+1 < len(words) {
			next := strings.ToLower(words[idx+1])
			if next == "=" || next == "like" || next == "in" {
				return true
			}
		}
	}
	return false
}

func likeTargetsEvents(query string) bool {
	words := sqlWords(query)
	foundLike := false
	for idx, w := range words {
		if !strings.EqualFold(w, "like") {
			continue
		}
		foundLike = true
		pos := idx - 1
		if pos >= 0 && strings.EqualFold(words[pos], "not") {
			pos--
		}
		depth := 0
		col := ""
		for pos >= 0 {
			tok := words[pos]
			if tok == ")" {
				depth++
				pos--
				continue
			}
			if tok == "(" {
				if depth > 0 {
					depth--
				}
				pos--
				continue
			}
			if tok == "'" {
				break
			}
			if isSQLIdentStart(tok[0]) {
				col = strings.ToLower(tok)
				break
			}
			pos--
		}
		if !nonEventLikeColumns[col] {
			return true
		}
	}
	return !foundLike
}
