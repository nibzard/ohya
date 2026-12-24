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
	for token := range sqlTokens(query) {
		if name, ok := token.name(); ok && schema.tables[name] != nil {
			out[name] = true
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
	expectMatch := false
	for token := range sqlTokens(query) {
		if token.isPunctuation("(") {
			continue
		}
		if expectMatch && token.kind == sqlString {
			out = append(out, token.text)
		}
		expectMatch = token.isKeyword("MATCH")
	}
	return out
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
			_, i = quotedText(lit, i)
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

func isFTSWordByte(c byte) bool {
	return isSQLWordStart(c) || (c >= '0' && c <= '9')
}

func hasFTSOperatorPunct(tok string) bool {
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if !isFTSWordByte(c) && c != '*' {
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
			for end < n && isFTSWordByte(tok[end]) {
				end++
			}
			if end > start && strings.EqualFold(tok[start:end], col) {
				return true
			}
		}
		if tok[i] == ':' {
			end := i
			start := end
			for start > 0 && isFTSWordByte(tok[start-1]) {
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

func queryFiltersRepo(query string, trace *queryTrace) bool {
	if trace == nil || !trace.readColumn("sessions", "repo") && !trace.readColumn("sessions_settled", "repo") {
		return false
	}
	inWhere, afterRepo := false, false
	for token := range sqlTokens(query) {
		if afterRepo && (token.isPunctuation("=") || token.isKeyword("LIKE") || token.isKeyword("IN")) {
			return true
		}
		switch {
		case token.isKeyword("WHERE"):
			inWhere = true
		case token.isKeyword("GROUP"), token.isKeyword("ORDER"), token.isKeyword("LIMIT"):
			inWhere = false
		}
		name, ok := token.name()
		afterRepo = inWhere && ok && name == "repo"
	}
	return false
}

func likeTargetsEvents(query string) bool {
	foundLike := false
	column := ""
	for token := range sqlTokens(query) {
		if token.isKeyword("LIKE") {
			foundLike = true
			if !nonEventLikeColumns[column] {
				return true
			}
		}
		if token.isKeyword("NOT") {
			continue
		}
		if name, ok := token.name(); ok {
			column = name
		} else if token.kind != sqlPunctuation {
			column = ""
		}
	}
	return !foundLike
}
