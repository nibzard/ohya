DROP VIEW sessions_settled;
CREATE VIEW sessions_settled AS
SELECT id, agent, device_id, native_id, repo, cwd, branch, model, first_prompt,
       started_at_ms, last_event_at_ms, event_count, metadata
FROM sessions
WHERE (last_event_at_ms > (CAST(strftime('%s', 'now') AS INTEGER) - 600) * 1000) IS NOT 1
  AND native_id NOT GLOB 'ohya-synthetic:*';
