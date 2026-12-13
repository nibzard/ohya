-- The id of a deleted event names no later event.
--
-- events.id is the rowid, and SQLite gives the rowid of the newest deleted
-- row to the next insert. After a purge, an annotate operation that carried
-- an id read before the purge marked an unrelated record. Ingest takes each
-- new id from this table. The trigger keeps the value above the id of every
-- row that a write stores, so the table also follows a write that names an
-- id of its own.

CREATE TABLE event_ids (
  next_id INTEGER NOT NULL
) STRICT;

INSERT INTO event_ids (next_id) VALUES ((SELECT COALESCE(max(id), 0) + 1 FROM events));

CREATE TRIGGER events_id_insert AFTER INSERT ON events BEGIN
  UPDATE event_ids SET next_id = max(next_id, NEW.id + 1);
END;
