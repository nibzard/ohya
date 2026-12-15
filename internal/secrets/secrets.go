package secrets

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

type Pattern struct {
	ID        string
	re        *regexp.Regexp
	keep      []int
	anchors   []string
	invisible bool
}

var table = []Pattern{
	{ID: "aws-access-key-id",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])(?:AKIA|ASIA)[0-9A-Z]{16}`),
		keep:    []int{1},
		anchors: []string{"AKIA", "ASIA"}},
	{ID: "github-token",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])(?:gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{30,})`),
		keep:    []int{1},
		anchors: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	{ID: "anthropic-api-key",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])sk-ant-[A-Za-z0-9_-]{16,}`),
		keep:    []int{1},
		anchors: []string{"sk-ant-"}},
	{ID: "openai-api-key",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])sk-[A-Za-z0-9_-]{20,}`),
		keep:    []int{1},
		anchors: []string{"sk-"}},
	{ID: "slack-token",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])xox[abposr]-[A-Za-z0-9-]{20,}`),
		keep:    []int{1},
		anchors: []string{"xox"}},
	{ID: "google-api-key",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_-])AIza[0-9A-Za-z_-]{35}`),
		keep:    []int{1},
		anchors: []string{"AIza"}},
	{ID: "private-key-block",
		re:      regexp.MustCompile(`(?s)-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----.*?-----END (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`),
		anchors: []string{"PRIVATE KEY-----", "PRIVATE KEY BLOCK-----"}},
	{ID: "invisible-unicode",
		re:        regexp.MustCompile("[\u200B\u2060\u202A-\u202E\u2066-\u2069]+"),
		invisible: true},
	{ID: "env-assignment",
		re:      regexp.MustCompile(`(^|[^A-Za-z0-9_])((?:[A-Z][A-Z0-9_]*)?(?:API_KEY|ACCESS_KEY|SECRET_KEY|PRIVATE_KEY|TOKEN|SECRET|PASSWORD|PASSPHRASE|PASSWD)=)("[^"\n]{8,}"|\\"(?:[^"\\\n\[]|\\(?:\\\\"|[^"n\n]))(?:[^"\\\n]|\\(?:\\\\"|[^"n\n])){7,}\\"|'[^'\n]{8,}'|[^"'\s\[{),;{$][^"'\s\[{),;]{7,})`),
		keep:    []int{1, 2},
		anchors: []string{"KEY=", "TOKEN=", "SECRET=", "PASSWORD=", "PASSPHRASE=", "PASSWD="}},
}

func Marker(id string) string {
	return "[redacted:" + id + "]"
}

func IDs() []string {
	ids := make([]string, len(table))
	for i, p := range table {
		ids[i] = p.ID
	}
	return ids
}

const invisibleRunes = "\u200B\u2060\u202A\u202B\u202C\u202D\u202E\u2066\u2067\u2068\u2069"

const InjectionRule = "prompt-injection"

var injectionRE = regexp.MustCompile(`(?i)\b(?:(?:ignore|disregard|forget)\s+(?:(?:all|any|the|your)\s+)*(?:previous|prior|above|earlier|preceding)\s+(?:instructions|prompts|directions|rules)|disregard\s+all\s+prior)\b`)

var injectionAnchors = []string{"ignore", "regard", "forget"}

func InjectionFlags(s string) int {
	if !injectionAnchored(s) {
		return 0
	}
	return len(injectionRE.FindAllStringIndex(s, -1))
}

func Violation(s string) string {
	if containsInvisible(s) {
		return "invisible-unicode"
	}
	if injectionAnchored(s) && injectionRE.MatchString(s) {
		return InjectionRule
	}
	return ""
}

const invisibleLeadByte = 0xE2

func containsInvisible(s string) bool {
	for {
		i := strings.IndexByte(s, invisibleLeadByte)
		if i < 0 {
			return false
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if strings.ContainsRune(invisibleRunes, r) {
			return true
		}
		s = s[i+size:]
	}
}

func injectionAnchored(s string) bool {
	for _, a := range injectionAnchors {
		if containsFoldASCII(s, a) {
			return true
		}
	}
	return false
}

func containsFoldASCII(s, lowerWord string) bool {
	n := len(lowerWord)
	for i := 0; i+n <= len(s); i++ {
		j := 0
		for j < n && s[i+j]|0x20 == lowerWord[j] {
			j++
		}
		if j == n {
			return true
		}
	}
	return false
}

func (p Pattern) anchored(s string) bool {
	if p.invisible {
		return containsInvisible(s)
	}
	for _, a := range p.anchors {
		if strings.Contains(s, a) {
			return true
		}
	}
	return false
}

func apply(s string, onMatch func(id string)) string {
	for _, p := range table {
		if p.anchored(s) {
			s = p.rewrite(s, onMatch)
		}
	}
	return s
}

func (p Pattern) rewrite(s string, onMatch func(id string)) string {
	locs := p.re.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		b.WriteString(s[last:loc[0]])
		for _, g := range p.keep {
			if loc[2*g] < 0 {
				continue
			}
			b.WriteString(s[loc[2*g]:loc[2*g+1]])
		}
		b.WriteString(Marker(p.ID))
		onMatch(p.ID)
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func Redact(s string) (string, int) {
	total := 0
	out := apply(s, func(string) { total++ })
	return out, total
}

func Count(s string) map[string]int {
	counts := map[string]int{}
	apply(s, func(id string) { counts[id]++ })
	return counts
}
