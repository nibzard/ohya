package storeanalysis

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/events"
	"github.com/nibzard/ohya/internal/store"
)

func TestFactorOriginal(t *testing.T) {
	l := layout{size: 64 << 10, split: true, factored: true}
	enc, err := l.encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	r, err := newReader(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.decoder.Close()
	text := strings.Repeat("x\n\"<&>\\世界", 20)
	quoted := quotedText(text)
	frame := enc.EncodeAll([]byte(text), nil)
	for _, raw := range []string{quoted, "{ \"msg\" : " + quoted + ", \"again\":" + quoted + " }\r\n"} {
		data := factor(raw, text)
		if data[0] == 0 || len(data) >= len(raw) {
			t.Fatal("expected a smaller record")
		}
		got, err := r.restore(data, frame)
		if err != nil || got != raw {
			t.Fatal("changed original", err)
		}
		for _, wrong := range [][]byte{nil, {0xff}, enc.EncodeAll([]byte(text+"!"), nil)} {
			if _, err := r.restore(data, wrong); err == nil {
				t.Fatal("accepted mismatched text")
			}
		}
	}
	for _, raw := range []string{strings.ReplaceAll(quoted, "<", `\u003c`), `{"text":"short"}`, "\x00"} {
		got, err := r.restore(factor(raw, text), nil)
		if err != nil || got != raw {
			t.Fatal("changed fallback", err)
		}
	}
}

func FuzzFactorOriginal(f *testing.F) {
	f.Add("before", "after", strings.Repeat("abc", 40))
	f.Add("", "", "")
	enc, err := (layout{size: 64 << 10}).encoder()
	if err != nil {
		f.Fatal(err)
	}
	defer enc.Close()
	r, err := newReader(false, nil)
	if err != nil {
		f.Fatal(err)
	}
	defer r.decoder.Close()
	f.Fuzz(func(t *testing.T, prefix, suffix, text string) {
		if len(prefix)+len(suffix)+len(text) > 65536 {
			return
		}
		raw := prefix + quotedText(text) + suffix
		frame := enc.EncodeAll([]byte(text), nil)
		got, err := r.restore(factor(raw, text), frame)
		if err != nil || got != raw {
			t.Fatal("round trip failed", err)
		}
		_, _ = r.restore(prefix, frame)
	})
}

func TestSplitTextRecoveryDifference(t *testing.T) {
	ctx := t.Context()
	records, err := readSample(ctx, benchmarkHub(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	var target sampleEvent
	for _, e := range records {
		if e.text.Valid && factor(e.raw, e.text.String)[0] != 0 {
			target = e
			break
		}
	}
	if target.id == 0 {
		t.Fatal("no factorable Event in sample")
	}
	parsers := map[string]store.ParserDeriver{}
	for _, p := range events.Derivers() {
		parsers[p.Agent] = p
	}
	openScratch := func(l layout) (*sql.DB, func()) {
		r, err := newReader(false, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.factored = l.factored
		db := sql.OpenDB(scratchConnector{driver: &sqlite3.SQLiteDriver{ConnectHook: r.register}})
		db.SetMaxOpenConns(1)
		if err := populate(ctx, db, l, records, &LayoutResult{}); err != nil {
			t.Fatal(err)
		}
		return db, func() {
			db.Close()
			r.decoder.Close()
		}
	}

	plainDB, closePlain := openScratch(layout{name: "split-64KiB-direct", size: 64 << 10, split: true, direct: true})
	defer closePlain()
	for _, stmt := range []string{"UPDATE event_texts SET frame=x'ff' WHERE id=?", "DELETE FROM event_texts WHERE id=?"} {
		if _, err := plainDB.Exec(stmt, target.id); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := plainDB.QueryRow("SELECT raw_json FROM events WHERE id=?", target.id).Scan(&raw); err != nil || raw != target.raw {
			t.Fatalf("plain layout lost raw_json: %v", err)
		}
		native := target.native
		if target.offset == 0 {
			native = ""
		}
		ev, err := parsers[target.agent].Derive(store.DeriveInput{
			Agent: target.agent, SourceID: target.source, SourcePath: target.path,
			SourceOffset: target.offset, RawJSON: raw, FirstNativeID: native,
		})
		if err != nil || ev.Text != target.text.String {
			t.Fatalf("failed to regenerate text from raw_json: %v", err)
		}
	}

	factoredDB, closeFactored := openScratch(layout{name: "split-64KiB-direct-factored", size: 64 << 10, split: true, direct: true, factored: true})
	defer closeFactored()
	for _, stmt := range []string{"UPDATE event_texts SET frame=x'ff' WHERE id=?", "DELETE FROM event_texts WHERE id=?"} {
		if _, err := factoredDB.Exec(stmt, target.id); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := factoredDB.QueryRow("SELECT raw_json FROM events WHERE id=?", target.id).Scan(&raw); err == nil {
			t.Fatalf("factored layout returned raw_json after %s", stmt)
		}
	}
}
