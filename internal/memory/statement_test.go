package memory

import (
	"errors"
	"testing"
)

func TestSingleStatement(t *testing.T) {
	single := []string{
		`SELECT 1`,
		`SELECT 1;`,
		"SELECT 1;\n",
		`select 1; -- trailing comment`,
		`select 1 -- ; in comment`,
		`/* ; */ select 1`,
		`select ';'`,
		`select 'a'';b'`,
		`select "col;x"`,
		`select [col;x]`,
		"select `col;x`",
		`select x'de;ad'`,
		`select 1 /* ; /* nested-looking ; */ */`,
		`with cte as (select 1) select * from cte`,
		`select 1 ;
		 -- done
		`,
		"-- lead\nselect 1;\n-- tail",
	}
	for _, q := range single {
		if err := CheckStatement(q); err != nil {
			t.Errorf("CheckStatement(%q) = %v, want nil", q, err)
		}
	}

	multiple := []string{
		`select 1; select 2`,
		`select 1;;
		`,
		`;select 1`,
		`select 1; select 2; select 3`,
		`select ';' ; select 2`,
		`select 1; -- c
		select 2`,
		`insert into t values(1); drop table t`,
		`select 1
		; select 2`,
		`;;;`,
	}
	for _, q := range multiple {
		if err := CheckStatement(q); !errors.Is(err, ErrMultipleStatements) {
			t.Errorf("CheckStatement(%q) = %v, want ErrMultipleStatements", q, err)
		}
	}

	empty := []string{
		``,
		`   `,
		"\n\t ",
		`;`,
		`-- comment only`,
		`/* comment only */`,
		`/* comment */ ; /* another */`,
	}
	for _, q := range empty {
		if err := CheckStatement(q); !errors.Is(err, ErrEmptyQuery) {
			t.Errorf("CheckStatement(%q) = %v, want ErrEmptyQuery", q, err)
		}
	}
}

func FuzzSingleStatement(f *testing.F) {
	for _, seed := range []string{
		`select 1`, `select 1; select 2`, `';'`, `"a""b"`, `/* ; */ x`, `-- ;`,
		`[a;b]`, "`x;`", `x'00;'`, `;;`, `; select 1`, `select 1;`,
	} {
		f.Add(seed)
	}
	classify := func(err error) string {
		switch {
		case err == nil:
			return "single"
		case errors.Is(err, ErrMultipleStatements):
			return "multiple"
		case errors.Is(err, ErrEmptyQuery):
			return "empty"
		default:
			return "other"
		}
	}
	f.Fuzz(func(t *testing.T, query string) {
		base := classify(CheckStatement(query))
		for _, suffix := range []string{"", " ", "\n", " -- tail", " /* ; */"} {
			if got := classify(CheckStatement(query + suffix)); got != base {
				t.Fatalf("trailing %q changed the verdict on %q: %s vs %s", suffix, query, got, base)
			}
		}
	})
}

func TestDeniedIdentifiers(t *testing.T) {
	denied := map[string]bool{
		"blocks":      true,
		"directory":   true,
		"bench_field": true,
		`weird"name`:  true,
		"weird`name":  true,
	}
	blocked := []string{
		`SELECT * FROM blocks`,
		`SELECT * FROM BLOCKS`,
		`SELECT * FROM "blocks"`,
		"SELECT * FROM `blocks`",
		`SELECT * FROM [blocks]`,
		`SELECT * FROM main.blocks`,
		`SELECT * FROM "weird""name"`,
		"SELECT * FROM `weird``name`",
		`SELECT bench_field(1)`,
		`SELECT "directory".id FROM directory`,
	}
	for _, q := range blocked {
		if err := CheckDeniedIdentifiers(q, denied); !errors.Is(err, ErrDenied) {
			t.Errorf("CheckDeniedIdentifiers(%q) = %v, want ErrDenied", q, err)
		}
	}
	allowed := []string{
		`SELECT * FROM events`,
		`SELECT 'blocks', 'bench_field' FROM events`,
		`SELECT json_extract(metadata, '$.blocks') FROM events`,
		`SELECT id FROM events WHERE text LIKE '%bench_field%'`,
		`SELECT '''; blocks' FROM events`,
		"SELECT id FROM events -- blocks\n",
		`SELECT /* directory bench_field */ id FROM events`,
		`SELECT x'dead' FROM events`,
		`SELECT X'beef' FROM events`,
	}
	for _, q := range allowed {
		if err := CheckDeniedIdentifiers(q, denied); err != nil {
			t.Errorf("CheckDeniedIdentifiers(%q) = %v, want nil", q, err)
		}
	}
}
