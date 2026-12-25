package memory

import (
	"fmt"
	"iter"
	"strings"
)

type sqlTokenKind uint8

const (
	sqlPunctuation sqlTokenKind = iota
	sqlWord
	sqlQuotedName
	sqlString
	sqlBlob
)

type sqlToken struct {
	kind sqlTokenKind
	text string
}

func (t sqlToken) isKeyword(word string) bool {
	return t.kind == sqlWord && strings.EqualFold(t.text, word)
}

func (t sqlToken) isPunctuation(text string) bool {
	return t.kind == sqlPunctuation && t.text == text
}

func (t sqlToken) name() (string, bool) {
	return strings.ToLower(t.text), t.kind == sqlWord || t.kind == sqlQuotedName
}

func sqlTokens(query string) iter.Seq[sqlToken] {
	return func(yield func(sqlToken) bool) {
		for i := 0; i < len(query); {
			rest := query[i:]
			var token sqlToken
			switch c := query[i]; {
			case isSQLSpace(c):
				i++
				continue
			case strings.HasPrefix(rest, "--"):
				i = endAfter(query, i, "\n")
				continue
			case strings.HasPrefix(rest, "/*"):
				i = endAfter(query, i+len("/*"), "*/")
				continue
			case c == '\'':
				token.kind = sqlString
				token.text, i = quotedText(query, i)
			case c == '"' || c == '`':
				token.kind = sqlQuotedName
				token.text, i = quotedText(query, i)
			case c == '[':
				start := i + 1
				i = endAfter(query, start, "]")
				token = sqlToken{sqlQuotedName, strings.TrimSuffix(query[start:i], "]")}
			case len(rest) > 1 && (c == 'x' || c == 'X') && rest[1] == '\'':
				token.kind = sqlBlob
				token.text, i = quotedText(query, i+1)
			case isSQLWordStart(c):
				start := i
				for i < len(query) && isSQLWordByte(query[i]) {
					i++
				}
				token = sqlToken{sqlWord, query[start:i]}
			default:
				token = sqlToken{sqlPunctuation, query[i : i+1]}
				i++
			}
			if !yield(token) {
				return
			}
		}
	}
}

func endAfter(query string, from int, terminator string) int {
	if end := strings.Index(query[from:], terminator); end >= 0 {
		return from + end + len(terminator)
	}
	return len(query)
}

func quotedText(query string, start int) (text string, next int) {
	quote := query[start]
	unescape := func(end int) string {
		pair := string([]byte{quote, quote})
		return strings.ReplaceAll(query[start+1:end], pair, pair[:1])
	}
	for i := start + 1; i < len(query); i++ {
		if query[i] != quote {
			continue
		}
		if i+1 < len(query) && query[i+1] == quote {
			i++
			continue
		}
		return unescape(i), i + 1
	}
	return unescape(len(query)), len(query)
}

func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isSQLWordStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80
}

func isSQLWordByte(c byte) bool {
	return isSQLWordStart(c) || (c >= '0' && c <= '9') || c == '$'
}

func CheckStatement(query string) error {
	if strings.IndexByte(query, 0) >= 0 {
		return fmt.Errorf("%w: NUL byte is not allowed", ErrDenied)
	}
	var sawStatement, terminated bool
	for token := range sqlTokens(query) {
		switch {
		case terminated:
			return fmt.Errorf("%w: input holds more than one", ErrMultipleStatements)
		case token.isPunctuation(";"):
			terminated = true
		default:
			sawStatement = true
		}
	}
	if !sawStatement {
		return fmt.Errorf("%w: the input holds no statement", ErrEmptyQuery)
	}
	return nil
}

func CheckDeniedIdentifiers(query string, denied map[string]bool) error {
	if len(denied) == 0 {
		return nil
	}
	for token := range sqlTokens(query) {
		if name, ok := token.name(); ok && denied[name] {
			return fmt.Errorf("%w: internal identifier %q is not accessible", ErrDenied, name)
		}
	}
	return nil
}
