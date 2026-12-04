package mcpserver

import (
	"fmt"
	"strings"
)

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
