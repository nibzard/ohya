package workspace

import "strings"

type remote struct {
	name string
	url  string
}

func cutLine(s string) (line, rest string) {
	if end := strings.IndexByte(s, '\n'); end >= 0 {
		return strings.TrimSuffix(s[:end], "\r"), s[end+1:]
	}
	return strings.TrimSuffix(s, "\r"), ""
}

func continued(rest *string) string {
	var b strings.Builder
	for *rest != "" {
		part, remainder := cutLine(*rest)
		*rest = remainder
		if !hasOddTrailingBackslashes(part) || *rest == "" {
			b.WriteString(part)
			break
		}
		b.WriteString(part[:len(part)-1])
	}
	return b.String()
}

func parseRemotes(config string) []remote {
	var remotes []remote
	seen := map[string]bool{}
	eachSetting(config, func(section, subsection, key, value string) {
		if section != "remote" || subsection == "" || key != "url" || value == "" || seen[subsection] {
			return
		}
		seen[subsection] = true
		remotes = append(remotes, remote{name: subsection, url: value})
	})
	return remotes
}

func configValue(config, section, key string) string {
	var found string
	eachSetting(config, func(s, subsection, k, value string) {
		if s == section && subsection == "" && k == key {
			found = value
		}
	})
	return found
}

func eachSetting(config string, setting func(section, subsection, key, value string)) {
	section, subsection := "", ""
	for rest := config; rest != ""; {
		raw, remainder := cutLine(rest)
		rest = remainder
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if hasOddTrailingBackslashes(line) {
			line = strings.TrimSpace(line[:len(line)-1] + continued(&rest))
			if line == "" {
				continue
			}
		}
		if line[0] == '[' {
			var inline string
			section, subsection, inline = parseSection(line)
			if inline == "" || inline[0] == '#' || inline[0] == ';' {
				continue
			}
			line = inline
		}
		name, raw, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" {
			setting(section, subsection, key, parseValue(raw))
		}
	}
}

func hasOddTrailingBackslashes(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func parseSection(line string) (string, string, string) {
	end := -1
	inQuote := false
	for i := 1; i < len(line); i++ {
		c := line[i]
		if inQuote {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == '"' {
				inQuote = false
			}
			continue
		}
		if c == '"' {
			inQuote = true
			continue
		}
		if c == ']' {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", ""
	}
	header := strings.TrimSpace(line[1:end])
	rest := strings.TrimSpace(line[end+1:])
	if sep := strings.IndexAny(header, " \t"); sep >= 0 {
		name := header[:sep]
		quoted := strings.TrimSpace(header[sep+1:])
		if len(quoted) >= 2 && quoted[0] == '"' && quoted[len(quoted)-1] == '"' {
			return strings.ToLower(name), unescape(quoted[1 : len(quoted)-1]), rest
		}
		return "", "", ""
	}
	if name, sub, ok := strings.Cut(header, "."); ok {
		return strings.ToLower(name), strings.ToLower(sub), rest
	}
	return strings.ToLower(header), "", rest
}

func parseValue(raw string) string {
	var b strings.Builder
	quoted := false
	pending := -1
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			flushPending(&b, raw, &pending, i)
			quoted = !quoted
		case !quoted && (c == '#' || c == ';'):
			return b.String()
		case c == '\\' && i+1 < len(raw):
			flushPending(&b, raw, &pending, i)
			i++
			b.WriteByte(escaped(raw[i]))
			continue
		case !quoted && (c == ' ' || c == '\t'):
			if b.Len() > 0 && pending < 0 {
				pending = i
			}
			continue
		default:
			flushPending(&b, raw, &pending, i)
			b.WriteByte(c)
			continue
		}
	}
	return b.String()
}

func flushPending(b *strings.Builder, raw string, pending *int, next int) {
	if *pending >= 0 {
		b.WriteString(raw[*pending:next])
		*pending = -1
	}
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func escaped(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	case 'b':
		return '\b'
	default:
		return c
	}
}
