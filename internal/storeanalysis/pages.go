package storeanalysis

import (
	"context"
	"database/sql"
)

type PageUsage struct {
	Search, Blocks, Events, Free, Other int64
	Texts                               int64 `json:",omitempty"`
}

func scratchPages(ctx context.Context, db *sql.DB, compressed, texts bool) (PageUsage, error) {
	var p PageUsage
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	var used int64
	if err = tx.QueryRowContext(ctx, "SELECT (page_count-freelist_count)*page_size,freelist_count*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size").Scan(&used, &p.Free); err != nil {
		return p, err
	}
	measure := func(table string, dest *int64) error {
		if _, err := tx.ExecContext(ctx, "DROP TABLE "+table); err != nil {
			return err
		}
		var remaining int64
		if err := tx.QueryRowContext(ctx, "SELECT (page_count-freelist_count)*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size").Scan(&remaining); err != nil {
			return err
		}
		*dest = used - remaining
		used = remaining
		return nil
	}
	if err = measure("events_fts", &p.Search); err != nil {
		return p, err
	}
	events := "events"
	if compressed {
		events = "directory"
		if err = measure("blocks", &p.Blocks); err != nil {
			return p, err
		}
	}
	if texts {
		if err = measure("event_texts", &p.Texts); err != nil {
			return p, err
		}
	}
	if err = measure(events, &p.Events); err != nil {
		return p, err
	}
	p.Other = used
	return p, tx.Rollback()
}
