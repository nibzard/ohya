package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/nibzard/ohya/internal/claudecode"
)

func TestCJKBigrams(t *testing.T) {
	cases := map[string]string{
		"認証":                   "認証",
		"認証処理":                 "認証 証処 処理",
		"a認証b":                 "認証",
		"認 x 証":                "認 zz 証",
		"認証 テスト":               "認証 zz テス スト",
		"hello world":          "",
		"데이터베이스":               "",
		"":                     "",
		"\U00020000\U00020001": "\U00020000\U00020001",
	}
	for in, want := range cases {
		if got := CJKBigrams(in); got != want {
			t.Errorf("CJKBigrams(%q) = %q, want %q", in, got, want)
		}
	}
}

func cjkBigramsByRuns(text string) string {
	var out, run []string
	flush := func() {
		switch {
		case len(run) == 1:
			out = append(out, run[0])
		case len(run) > 1:
			var grams []string
			for i := 0; i+1 < len(run); i++ {
				grams = append(grams, run[i]+run[i+1])
			}
			out = append(out, strings.Join(grams, " "))
		}
		run = run[:0]
	}
	for _, r := range text {
		if isCJK(r) {
			run = append(run, string(r))
			continue
		}
		flush()
	}
	flush()
	return strings.Join(out, cjkRunJoin)
}

func FuzzCJKBigramsMatchesRunSplitting(f *testing.F) {
	for _, s := range []string{"認証処理", "a認証b", "認 x 証", "認証 テスト", "\U00020000\U00020001", "x\xff認\xe8", "데이터"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := CJKBigrams(s), cjkBigramsByRuns(s); got != want {
			t.Fatalf("CJKBigrams(%q) = %q, want %q", s, got, want)
		}
	})
}

func BenchmarkCJKBigrams(b *testing.B) {
	inputs := map[string]string{
		"ascii": strings.Repeat("func main() { fmt.Println(\"hello\") } // code and prose ", 64),
		"mixed": strings.Repeat("認証処理を テスト する code 데이터 ", 64),
	}
	for name, in := range inputs {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for range b.N {
				CJKBigrams(in)
			}
		})
	}
}

func cjkMatch(t *testing.T, hub *DB, word string) []int64 {
	t.Helper()
	rows, err := hub.Writer().Query(
		`SELECT rowid FROM events_cjk_fts WHERE events_cjk_fts MATCH '"' || cjk_bigrams(?) || '"' ORDER BY rowid`, word)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids, err := rowIDs(rows)
	if err != nil {
		t.Fatalf("read the matches of %q: %v", word, err)
	}
	return ids
}

func rowIDs(rows *sql.Rows) ([]int64, error) {
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func TestRowIDsReportsAFailedRead(t *testing.T) {
	db := sql.OpenDB(rowsConnector{rows: &rowsFailingAfterTheFirst{}})
	defer db.Close()
	rows, err := db.Query(`SELECT rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids, err := rowIDs(rows)
	if err == nil {
		t.Fatalf("ids = %v and no error; the read of the second row failed", ids)
	}
}

type rowsFailingAfterTheFirst struct {
	returned bool
}

func (r *rowsFailingAfterTheFirst) Columns() []string { return []string{"rowid"} }
func (r *rowsFailingAfterTheFirst) Close() error      { return nil }
func (r *rowsFailingAfterTheFirst) Next(dest []driver.Value) error {
	if r.returned {
		return errors.New("the read of the next match failed")
	}
	r.returned = true
	dest[0] = int64(10)
	return nil
}

type rowsConnector struct{ rows driver.Rows }

func (c rowsConnector) Connect(context.Context) (driver.Conn, error) {
	return rowsConn{c.rows}, nil
}
func (c rowsConnector) Driver() driver.Driver { return rowsDriver{} }

type rowsDriver struct{}

func (rowsDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("the connector makes the connections")
}

type rowsConn struct{ rows driver.Rows }

func (c rowsConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c rowsConn) Close() error                        { return nil }
func (c rowsConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c rowsConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return c.rows, nil
}

func TestCJKIndexFollowsEventInsertAndDelete(t *testing.T) {
	db := setup(t)
	for i, text := range []string{"認証トークンの更新処理を修正しました", "refresh the token", "认证 令牌", "認 証"} {
		if _, err := db.Exec(`INSERT INTO events(id,session_id,source_id,source_offset,kind,raw_json,text) VALUES(?,'s','f',?,'message','{}',?)`, 10+i, 10+i, text); err != nil {
			t.Fatal(err)
		}
	}
	hub := &DB{writer: db}
	if got := cjkMatch(t, hub, "認証"); len(got) != 1 || got[0] != 10 {
		t.Fatalf("two-character word matched %v, want [10]", got)
	}
	if got := cjkMatch(t, hub, "更新処理"); len(got) != 1 || got[0] != 10 {
		t.Fatalf("four-character phrase matched %v, want [10]", got)
	}
	if got := cjkMatch(t, hub, "令牌"); len(got) != 1 || got[0] != 12 {
		t.Fatalf("Chinese word matched %v, want [12]", got)
	}
	if got := cjkMatch(t, hub, "認証処"); len(got) != 0 {
		t.Fatalf("a phrase that crosses runs matched %v, want none", got)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM event_cjk WHERE event_id = 11`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("English-only event has %d CJK rows, %v", n, err)
	}
	if _, err := db.Exec(`DELETE FROM events WHERE id = 10`); err != nil {
		t.Fatal(err)
	}
	if got := cjkMatch(t, hub, "認証"); len(got) != 0 {
		t.Fatalf("deleted event still matches: %v", got)
	}
	if err := db.QueryRow(`SELECT count(*) FROM event_cjk WHERE event_id = 10`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("deleted event keeps %d CJK rows, %v", n, err)
	}
}

func TestReDeriveRebuildsCJKIndex(t *testing.T) {
	hub, _ := ingestFixtureHub(t)
	if got := cjkMatch(t, hub, "認証"); len(got) != 0 {
		t.Fatalf("precondition: fixture matched %v", got)
	}
	_, err := hub.ReDerive(context.Background(), []ParserDeriver{claudeDeriver(claudecode.OutputVersion+1, func(ev *Event) {
		if ev.Text != "" {
			ev.Text += " 認証処理"
		}
	})})
	if err != nil {
		t.Fatal(err)
	}
	var withText int
	if err := hub.Writer().QueryRow(`SELECT count(*) FROM events WHERE text LIKE '%認証処理'`).Scan(&withText); err != nil || withText == 0 {
		t.Fatalf("rewritten events = %d, %v", withText, err)
	}
	if got := cjkMatch(t, hub, "処理"); len(got) != withText {
		t.Fatalf("CJK index holds %d events, want %d", len(got), withText)
	}
}
