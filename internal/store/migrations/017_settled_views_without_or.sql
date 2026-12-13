DROP VIEW events_settled;
CREATE VIEW events_settled AS
SELECT e.id, e.session_id, e.source_id, e.source_offset, e.time_ms, e.kind,
       e.role, e.tool_name, e.text, e.raw_json, e.metadata, e.ordinal,
       e.duplicate_of
FROM events e
JOIN sessions s ON s.id = e.session_id
WHERE (s.last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1;

DROP VIEW sessions_settled;
CREATE VIEW sessions_settled AS
SELECT id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
       started_at_ms, last_event_at_ms, event_count, metadata
FROM sessions
WHERE (last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1
  AND native_id NOT LIKE 'ohya-synthetic:%';
