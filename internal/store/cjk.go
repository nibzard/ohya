package store

import (
	"database/sql"
	"strings"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	driverName      = "sqlite3_ohya"
	cjkBigramsFunc  = "cjk_bigrams"
	cjkRunSeparator = "zz"
	cjkRunJoin      = " " + cjkRunSeparator + " "
)

func init() {
	sql.Register(driverName, &sqlite3.SQLiteDriver{ConnectHook: registerCJKBigrams})
}

func registerCJKBigrams(conn *sqlite3.SQLiteConn) error {
	return conn.RegisterFunc(cjkBigramsFunc, CJKBigrams, true)
}

func isCJK(r rune) bool {
	switch {
	case r >= 0x3040 && r <= 0x30FF,
		r >= 0x3400 && r <= 0x4DBF,
		r >= 0x4E00 && r <= 0x9FFF,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0x20000 && r <= 0x2FA1F:
		return true
	}
	return false
}

func IsCJKWord(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if !isCJK(r) {
			return false
		}
	}
	return true
}

func CJKBigrams(text string) string {
	var out []string
	var run []rune
	flush := func() {
		switch {
		case len(run) == 1:
			out = append(out, string(run))
		case len(run) > 1:
			grams := make([]string, 0, len(run)-1)
			for i := 0; i+1 < len(run); i++ {
				grams = append(grams, string(run[i:i+2]))
			}
			out = append(out, strings.Join(grams, " "))
		}
		run = run[:0]
	}
	for _, r := range text {
		if isCJK(r) {
			run = append(run, r)
			continue
		}
		flush()
	}
	flush()
	return strings.Join(out, cjkRunJoin)
}
