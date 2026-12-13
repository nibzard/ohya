package memory

import (
	"fmt"
	"strings"
)

func CheckStatement(query string) error {
	if strings.IndexByte(query, 0) >= 0 {
		return fmt.Errorf("%w: NUL byte is not allowed", ErrDenied)
	}
	var sawStatement, terminated, sawAfterTerminator bool
	i, n := 0, len(query)
	for i < n {
		switch c := query[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f':
			i++
		case c == '-' && i+1 < n && query[i+1] == '-':
			i = lineCommentEnd(query, i)
		case c == '/' && i+1 < n && query[i+1] == '*':
			i = blockCommentEnd(query, i)
		case c == '\'' || c == '"' || c == '`':
			quote := c
			i++
			for i < n {
				if query[i] == quote {
					if i+1 < n && query[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			sawStatement, sawAfterTerminator = mark(sawStatement, terminated, sawAfterTerminator)
		case c == '[':
			i++
			for i < n && query[i] != ']' {
				i++
			}
			if i < n {
				i++
			}
			sawStatement, sawAfterTerminator = mark(sawStatement, terminated, sawAfterTerminator)
		case c == ';':
			if terminated {
				sawAfterTerminator = true
			} else {
				terminated = true
			}
			i++
		default:
			sawStatement, sawAfterTerminator = mark(sawStatement, terminated, sawAfterTerminator)
			i++
		}
	}
	switch {
	case sawAfterTerminator:
		return fmt.Errorf("%w: input holds more than one", ErrMultipleStatements)
	case !sawStatement:
		return fmt.Errorf("%w: the input holds no statement", ErrEmptyQuery)
	default:
		return nil
	}
}

func mark(sawStatement, terminated, sawAfterTerminator bool) (bool, bool) {
	if terminated {
		return sawStatement, true
	}
	return true, sawAfterTerminator
}

func lineCommentEnd(query string, i int) int {
	i += 2
	for i < len(query) && query[i] != '\n' {
		i++
	}
	return i
}

func blockCommentEnd(query string, i int) int {
	if end := strings.Index(query[i+2:], "*/"); end >= 0 {
		return i + 2 + end + 2
	}
	return len(query)
}
