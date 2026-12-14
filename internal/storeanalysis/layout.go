package storeanalysis

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
	"github.com/mattn/go-sqlite3"
)

type sampleEvent struct {
	id, offset, version                        int64
	session, source, kind, agent, native, path string
	stamp, ordinal, duplicate                  sql.NullInt64
	role, tool                                 sql.NullString
	payload
}

const readEvents = `SELECT e.id,e.session_id,e.source_id,e.source_offset,e.time_ms,e.kind,e.role,e.tool_name,
 e.ordinal,e.duplicate_of,e.parser_version,s.agent,s.native_id,f.path,
 CASE WHEN length(CAST(e.raw_json AS BLOB))<=16777216 THEN e.raw_json END,e.text,e.metadata
 FROM events e JOIN sessions s ON s.id=e.session_id JOIN sources f ON f.id=e.source_id
 WHERE e.id>=? AND e.id<? ORDER BY e.id`

func readSample(ctx context.Context, hub *sql.DB, ranges int) ([]sampleEvent, error) {
	if ranges < 1 || ranges > 40 {
		return nil, errors.New("benchmark requires 1 to 40 ranges")
	}
	var maxID int64
	if err := hub.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM events").Scan(&maxID); err != nil {
		return nil, err
	}
	var records []sampleEvent
	total := 0
	for i := range ranges {
		start, end := sampleBounds(maxID, i, ranges)
		rows, err := hub.QueryContext(ctx, readEvents, start, end)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var e sampleEvent
			if err := rows.Scan(&e.id, &e.session, &e.source, &e.offset, &e.stamp, &e.kind, &e.role, &e.tool, &e.ordinal, &e.duplicate, &e.version, &e.agent, &e.native, &e.path, &e.raw, &e.text, &e.meta); err != nil {
				rows.Close()
				return nil, errors.New("cannot read sampled Event or record exceeds 16 MiB")
			}
			total += len(e.raw) + len(e.text.String) + len(e.meta) + len(e.path) + len(e.session) + len(e.source) + len(e.native)
			if total > 128<<20 {
				rows.Close()
				return nil, errors.New("benchmark sample exceeds 128 MiB, reduce --ranges")
			}
			records = append(records, e)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(records) == 0 {
		return nil, errors.New("no Events in benchmark sample")
	}
	return records, nil
}

type scratchConnector struct {
	driver *sqlite3.SQLiteDriver
	dsn    string
}

func (c scratchConnector) Driver() driver.Driver { return c.driver }
func (c scratchConnector) Connect(context.Context) (driver.Conn, error) {
	if c.dsn == "" {
		return c.driver.Open(":memory:")
	}
	return c.driver.Open(c.dsn)
}

type layout struct {
	name     string
	size     int
	joint    bool
	split    bool
	factored bool
	direct   bool
	inline   bool
	dict     []byte
}

const catalog = `PRAGMA temp_store=MEMORY;
PRAGMA max_page_count=131072;
CREATE TABLE sessions(key INTEGER PRIMARY KEY,id TEXT UNIQUE,agent TEXT,native TEXT,last_event_at_ms INTEGER);
CREATE INDEX sessions_recent ON sessions(last_event_at_ms DESC,id);
CREATE TABLE markers(event_id INTEGER PRIMARY KEY);
CREATE TABLE sources(key INTEGER PRIMARY KEY,id TEXT UNIQUE,path TEXT);
CREATE VIRTUAL TABLE events_fts USING fts5(text,content='events',content_rowid='id',tokenize='porter unicode61');`

func createTables(ctx context.Context, db *sql.DB, l layout) error {
	table, kind, fields := "events", "TEXT", "text TEXT,raw_json TEXT,metadata TEXT"
	if l.size > 0 {
		table, kind, fields = "directory", "INTEGER", "block INTEGER,slot INTEGER,has_text INTEGER"
		if l.direct {
			kind = "TEXT"
		}
		if l.split && (!l.direct || l.inline) {
			fields = "block INTEGER,slot INTEGER,packed BLOB"
		}
	}
	schema := fmt.Sprintf(`CREATE TABLE %[1]s(id INTEGER PRIMARY KEY, session_id %[2]s,source_id %[2]s,source_offset INTEGER,
 time_ms INTEGER,kind TEXT,role TEXT,tool_name TEXT,ordinal INTEGER,duplicate_of INTEGER,parser_version INTEGER,
 %[3]s, UNIQUE(source_id,source_offset));
 CREATE INDEX timeline ON %[1]s(session_id,time_ms,id);
 CREATE INDEX replay ON %[1]s(session_id,ordinal) WHERE ordinal IS NOT NULL AND duplicate_of IS NULL;
 CREATE INDEX duplicates ON %[1]s(duplicate_of) WHERE duplicate_of IS NOT NULL;`, table, kind, fields)
	if l.size > 0 {
		schema += "CREATE TABLE blocks(id INTEGER PRIMARY KEY,frame BLOB,checksum BLOB);"
		if l.direct {
			outOfLineTexts := l.split && !l.inline
			if outOfLineTexts {
				schema += "CREATE TABLE event_texts(id INTEGER PRIMARY KEY,frame BLOB);"
			}
			packed := "x''"
			if l.factored {
				if l.inline {
					packed = "coalesce(d.packed,x'')"
				} else {
					packed = "coalesce((SELECT t.frame FROM event_texts t WHERE t.id=d.id),x'')"
				}
			}
			rawExpr := fmt.Sprintf("CAST(bench_field(d.block,d.slot,0,d.source_offset,d.duplicate_of IS NOT NULL,d.parser_version,'','',d.source_id,'',%s) AS TEXT)", packed)
			metaExpr := "CAST(bench_field(d.block,d.slot,2,d.source_offset,d.duplicate_of IS NOT NULL,d.parser_version,'','',d.source_id,'',x'') AS TEXT)"
			if !l.joint {
				metaExpr = fmt.Sprintf("CAST(bench_field(d.block,d.slot,2,d.source_offset,d.duplicate_of IS NOT NULL,d.parser_version,(SELECT s.agent FROM sessions s WHERE s.id=d.session_id),(SELECT s.native FROM sessions s WHERE s.id=d.session_id),d.source_id,(SELECT f.path FROM sources f WHERE f.id=d.source_id),%s) AS TEXT)", packed)
			}
			textExpr := "CASE WHEN d.has_text THEN CAST(bench_field(d.block,d.slot,1,d.source_offset,d.duplicate_of IS NOT NULL,d.parser_version,'','',d.source_id,'',x'') AS TEXT) END"
			if l.split && l.inline {
				textExpr = "CASE WHEN d.packed IS NOT NULL THEN bench_text(d.id,d.packed) END"
			} else if l.split {
				textExpr = "CASE WHEN d.has_text THEN (SELECT bench_text(d.id,t.frame) FROM event_texts t WHERE t.id=d.id) END"
			}
			schema += fmt.Sprintf(`CREATE VIEW events AS SELECT d.id,d.session_id,d.source_id,d.source_offset,d.time_ms,d.kind,d.role,d.tool_name,
 d.ordinal,d.duplicate_of,d.parser_version,%s AS text,%s AS raw_json,%s AS metadata
 FROM directory d;`, textExpr, rawExpr, metaExpr)
		} else {
			packed := "x''"
			if l.factored {
				packed = "coalesce(d.packed,x'')"
			}
			col := func(n int) string {
				return fmt.Sprintf("CAST(bench_field(d.block,d.slot,%d,d.source_offset,d.duplicate_of IS NOT NULL,d.parser_version,s.agent,s.native,f.id,f.path,%s) AS TEXT)", n, packed)
			}
			text := "CASE WHEN d.has_text THEN " + col(1) + " END"
			if l.split {
				text = "CASE WHEN d.packed IS NOT NULL THEN bench_text(d.id,d.packed) END"
			}
			schema += fmt.Sprintf(`CREATE VIEW events AS SELECT d.id,s.id AS session_id,f.id AS source_id,d.source_offset,d.time_ms,d.kind,d.role,d.tool_name,
 d.ordinal,d.duplicate_of,d.parser_version,%s AS text,%s AS raw_json,%s AS metadata
 FROM directory d JOIN sessions s ON s.key=d.session_id JOIN sources f ON f.key=d.source_id;`, text, col(0), col(2))
		}
	}
	if _, err := db.ExecContext(ctx, schema+catalog); err != nil {
		return err
	}
	if len(l.dict) > 0 {
		if _, err := db.ExecContext(ctx, "CREATE TABLE dictionaries(id INTEGER PRIMARY KEY,data BLOB)"); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, "INSERT INTO dictionaries VALUES(1,?)", l.dict)
		return err
	}
	return nil
}

func (l layout) encoder() (*zstd.Encoder, error) {
	if l.size == 0 {
		return nil, nil
	}
	opts := []zstd.EOption{zstd.WithZeroFrames(true), zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedBetterCompression)}
	if len(l.dict) > 0 {
		opts = append(opts, zstd.WithEncoderDictRaw(1, l.dict))
	}
	return zstd.NewWriter(nil, opts...)
}

func populate(ctx context.Context, db *sql.DB, l layout, records []sampleEvent, result *LayoutResult) error {
	if err := createTables(ctx, db, l); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	enc, err := l.encoder()
	if err != nil {
		return err
	}
	if enc != nil {
		defer enc.Close()
	}
	if err = newBatchCatalog().insertBatch(ctx, tx, l, records, enc, 0); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "SELECT freelist_count*page_size FROM pragma_freelist_count,pragma_page_size").Scan(&result.FreeBeforeOptimizeBytes); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO events_fts(events_fts) VALUES('optimize')"); err != nil {
		return err
	}
	return tx.Commit()
}

type batchCatalog struct {
	sessions, sources map[string]int
	lastEvent         map[string]sql.NullInt64
}

func newBatchCatalog() batchCatalog {
	return batchCatalog{map[string]int{}, map[string]int{}, map[string]sql.NullInt64{}}
}

func (catalog batchCatalog) insertBatch(ctx context.Context, tx *sql.Tx, l layout, records []sampleEvent, enc *zstd.Encoder, base int) error {
	var err error
	sessions, sources := catalog.sessions, catalog.sources
	dirty := map[string]bool{}
	block, slot := base+1, 0
	var data []byte
	flush := func() error {
		if slot == 0 {
			return nil
		}
		h := sha256.Sum256(data)
		if _, err := tx.ExecContext(ctx, "INSERT INTO blocks VALUES(?,?,?)", block, enc.EncodeAll(data, nil), h[:]); err != nil {
			return err
		}
		block++
		slot = 0
		data = nil
		return nil
	}
	for i, e := range records {
		if sessions[e.session] == 0 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO markers VALUES(?)", e.id); err != nil {
				return err
			}
			sessions[e.session] = base + len(sessions) + 1
			catalog.lastEvent[e.session] = e.stamp
			if _, err = tx.ExecContext(ctx, "INSERT INTO sessions VALUES(?,?,?,?,?)", sessions[e.session], e.session, e.agent, e.native, e.stamp); err != nil {
				return err
			}
		} else if e.stamp.Valid && (!catalog.lastEvent[e.session].Valid || e.stamp.Int64 > catalog.lastEvent[e.session].Int64) {
			catalog.lastEvent[e.session] = e.stamp
			dirty[e.session] = true
		}
		if sources[e.source] == 0 {
			sources[e.source] = base + len(sources) + 1
			if _, err = tx.ExecContext(ctx, "INSERT INTO sources VALUES(?,?,?)", sources[e.source], e.source, e.path); err != nil {
				return err
			}
		}
		if l.size == 0 {
			_, err = tx.ExecContext(ctx, "INSERT INTO events VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)", e.id, e.session, e.source, e.offset, e.stamp, e.kind, e.role, e.tool, e.ordinal, e.duplicate, e.version, e.text, e.raw, e.meta)
		} else {
			if l.factored {
				e.raw = factor(e.raw, e.text.String)
			}
			encoded := e.appendTo(nil, l.joint)
			if slot > 0 && (len(data)+len(encoded) > l.size || slot >= 500 || records[i-1].session != e.session || records[i-1].source != e.source || records[i-1].id+1 != e.id) {
				if err := flush(); err != nil {
					return err
				}
			}
			var sessionRef, sourceRef any = sessions[e.session], sources[e.source]
			if l.direct {
				sessionRef, sourceRef = e.session, e.source
			}
			var text any = e.text.Valid
			if l.split && (!l.direct || l.inline) {
				text = nil
				if e.text.Valid {
					text = enc.EncodeAll([]byte(e.text.String), nil)
				}
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO directory VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)", e.id, sessionRef, sourceRef, e.offset, e.stamp, e.kind, e.role, e.tool, e.ordinal, e.duplicate, e.version, block, slot, text)
			if err == nil && l.direct && l.split && !l.inline && e.text.Valid {
				_, err = tx.ExecContext(ctx, "INSERT INTO event_texts VALUES(?,?)", e.id, enc.EncodeAll([]byte(e.text.String), nil))
			}
			data = append(data, encoded...)
			slot++
		}
		if err != nil {
			return err
		}
		if e.text.Valid && e.text.String != "" {
			if _, err = tx.ExecContext(ctx, "INSERT INTO events_fts(rowid,text) VALUES(?,?)", e.id, e.text.String); err != nil {
				return err
			}
		}
	}
	for session := range dirty {
		if _, err = tx.ExecContext(ctx, "UPDATE sessions SET last_event_at_ms=? WHERE key=?", catalog.lastEvent[session], sessions[session]); err != nil {
			return err
		}
	}
	if err = flush(); err != nil {
		return err
	}
	return nil
}
