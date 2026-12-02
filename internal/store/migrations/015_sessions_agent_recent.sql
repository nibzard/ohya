CREATE INDEX sessions_agent_recent ON sessions(agent, last_event_at_ms DESC);
