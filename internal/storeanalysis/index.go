package storeanalysis

import (
	"database/sql"
	"errors"
	"fmt"

	_ "github.com/mattn/go-sqlite3"
)

type location struct{ Session, Agent, Device int }
type occurrence struct {
	location
	ID int64
}
type search struct {
	Documents, TextBytes, Tokens                         int
	Repeated, RepeatedBytes, RepeatedTokens              int
	OtherSessionBytes, OtherAgentBytes, OtherDeviceBytes int
	AllIndexBytes, UniqueIndexBytes, ReferenceBytes      int
}
type index struct {
	db             *sql.DB
	seen           map[digest]occurrence
	refs           [][2]int64
	Search         search
	DirectoryBytes int
}

func newIndex() (*index, error) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA temp_store=MEMORY;
 PRAGMA max_page_count=196608;
 CREATE TABLE directory(id INTEGER PRIMARY KEY, session INTEGER, source INTEGER, offset INTEGER, stamp INTEGER, kind INTEGER, role INTEGER, tool INTEGER, ordinal INTEGER, duplicate INTEGER, block INTEGER, slot INTEGER, version INTEGER, UNIQUE(source,offset));
 CREATE INDEX timeline ON directory(session,stamp,id);
 CREATE INDEX replay ON directory(session,ordinal) WHERE ordinal IS NOT NULL AND duplicate IS NULL;
 CREATE INDEX duplicates ON directory(duplicate) WHERE duplicate IS NOT NULL;
 CREATE VIRTUAL TABLE fulltext USING fts5(body,content='',tokenize='porter unicode61');
 CREATE VIRTUAL TABLE distincttext USING fts5(body,content='',tokenize='porter unicode61');`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &index{db: db, seen: map[digest]occurrence{}}, nil
}

func (ix *index) addText(id int64, loc location, text []byte) error {
	if len(text) == 0 {
		return nil
	}
	s := &ix.Search
	s.Documents++
	s.TextBytes += len(text)
	if _, err := ix.db.Exec("INSERT INTO fulltext(rowid,body) VALUES(?,?)", id, string(text)); err != nil {
		return err
	}
	h := hash(string(text))
	first, ok := ix.seen[h]
	if !ok {
		ix.seen[h] = occurrence{loc, id}
		_, err := ix.db.Exec("INSERT INTO distincttext(rowid,body) VALUES(?,?)", id, string(text))
		return err
	}
	ix.refs = append(ix.refs, [2]int64{first.ID, id})
	s.Repeated++
	s.RepeatedBytes += len(text)
	if loc.Session != first.Session {
		s.OtherSessionBytes += len(text)
	}
	if loc.Agent != first.Agent {
		s.OtherAgentBytes += len(text)
	}
	if loc.Device != first.Device {
		s.OtherDeviceBytes += len(text)
	}
	return nil
}

func (ix *index) finish() error {
	for _, table := range []string{"fulltext", "distincttext"} {
		if _, err := ix.db.Exec(fmt.Sprintf("INSERT INTO %s(%s) VALUES('optimize')", table, table)); err != nil {
			return err
		}
	}
	pages := func() (int, error) {
		var n int
		err := ix.db.QueryRow("SELECT (page_count-freelist_count)*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size").Scan(&n)
		return n, err
	}
	prev, err := pages()
	if err != nil {
		return err
	}
	for _, table := range []string{"fulltext", "distincttext", "directory"} {
		if table != "directory" {
			rows, err := ix.db.Query("SELECT sz FROM " + table + "_docsize")
			if err != nil {
				return err
			}
			count := 0
			for rows.Next() {
				var v []byte
				if err := rows.Scan(&v); err != nil {
					rows.Close()
					return err
				}
				n := 0
				for _, b := range v {
					n = n*128 + int(b&127)
				}
				if len(v) == 0 || len(v) > 5 || v[len(v)-1] >= 128 {
					rows.Close()
					return errors.New("invalid FTS document size")
				}
				count += n
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if table == "fulltext" {
				ix.Search.Tokens = count
			} else {
				ix.Search.RepeatedTokens = ix.Search.Tokens - count
			}
		}
		if _, err := ix.db.Exec("DROP TABLE " + table); err != nil {
			return err
		}
		next, err := pages()
		if err != nil {
			return err
		}
		switch table {
		case "fulltext":
			ix.Search.AllIndexBytes = prev - next
		case "distincttext":
			ix.Search.UniqueIndexBytes = prev - next
		case "directory":
			ix.DirectoryBytes = prev - next
		}
		prev = next
	}
	if len(ix.refs) == 0 {
		return nil
	}
	if _, err := ix.db.Exec("CREATE TABLE refs(original INTEGER,event INTEGER,PRIMARY KEY(original,event)) WITHOUT ROWID"); err != nil {
		return err
	}
	for _, pair := range ix.refs {
		if _, err := ix.db.Exec("INSERT INTO refs VALUES(?,?)", pair[0], pair[1]); err != nil {
			return err
		}
	}
	next, err := pages()
	ix.Search.ReferenceBytes = next - prev
	if err != nil {
		return err
	}
	_, err = ix.db.Exec("DROP TABLE refs")
	return err
}
