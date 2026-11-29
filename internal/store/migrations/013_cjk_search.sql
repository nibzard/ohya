CREATE TABLE event_cjk (
  event_id INTEGER PRIMARY KEY,
  bigrams  TEXT NOT NULL
) STRICT;

CREATE VIRTUAL TABLE events_cjk_fts USING fts5(
  bigrams, content='event_cjk', content_rowid='event_id', tokenize='unicode61'
);

CREATE TRIGGER event_cjk_fts_insert AFTER INSERT ON event_cjk
BEGIN
  INSERT INTO events_cjk_fts(rowid, bigrams) VALUES (NEW.event_id, NEW.bigrams);
END;

CREATE TRIGGER event_cjk_fts_delete AFTER DELETE ON event_cjk
BEGIN
  INSERT INTO events_cjk_fts(events_cjk_fts, rowid, bigrams)
  VALUES ('delete', OLD.event_id, OLD.bigrams);
END;

CREATE TRIGGER events_cjk_insert AFTER INSERT ON events
WHEN NEW.text IS NOT NULL AND length(NEW.text) > 0
BEGIN
  INSERT INTO event_cjk(event_id, bigrams)
  SELECT NEW.id, b FROM (SELECT cjk_bigrams(NEW.text) AS b) WHERE b <> '';
END;

CREATE TRIGGER events_cjk_delete AFTER DELETE ON events
BEGIN
  DELETE FROM event_cjk WHERE event_id = OLD.id;
END;

INSERT INTO event_cjk(event_id, bigrams)
SELECT id, b FROM (
  SELECT id, cjk_bigrams(text) AS b FROM events
  WHERE text IS NOT NULL AND length(text) > 0)
WHERE b <> '';
