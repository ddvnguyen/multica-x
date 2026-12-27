CREATE INDEX CONCURRENTLY IF NOT EXISTS agent_token_acting_record_token_idx ON agent_token_acting_record (agent_token_id, created_at DESC);
