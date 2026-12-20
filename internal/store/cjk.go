package store

import (
	"database/sql"
	"strings"
	"unicode/utf8"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	ReaderDriverName        = "sqlite3_ohya"
	ReplicaReaderDriverName = "sqlite3_ohya_replica"
	cjkBigramsFunc          = "cjk_bigrams"
	cjkRunSeparator         = "zz"
	cjkRunJoin              = " " + cjkRunSeparator + " "
)

func init() {
	sql.Register(ReaderDriverName, &sqlite3.SQLiteDriver{ConnectHook: configureReader})
	sql.Register(ReplicaReaderDriverName, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
		if err := configureReader(conn); err != nil {
			return err
		}
		_, err := conn.Exec("PRAGMA query_only=ON", nil)
		return err
	}})
}

func configureReader(conn *sqlite3.SQLiteConn) error {
	if err := registerCJKBigrams(conn); err != nil {
		return err
	}
	if err := registerArchiveDecoder(conn); err != nil {
		return err
	}
	return registerEventSizes(conn)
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
	first := firstNonASCII(text)
	if first < 0 {
		return ""
	}
	var b strings.Builder
	var prev rune
	runLen, runs := 0, 0
	for _, r := range text[first:] {
		if !isCJK(r) {
			if runLen == 1 {
				b.WriteRune(prev)
			}
			runLen = 0
			continue
		}
		switch {
		case runLen == 0:
			if runs > 0 {
				b.WriteString(cjkRunJoin)
			}
			runs++
		case runLen > 1:
			b.WriteByte(' ')
			fallthrough
		default:
			b.WriteRune(prev)
			b.WriteRune(r)
		}
		prev = r
		runLen++
	}
	if runLen == 1 {
		b.WriteRune(prev)
	}
	return b.String()
}

func firstNonASCII(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return i
		}
	}
	return -1
}
