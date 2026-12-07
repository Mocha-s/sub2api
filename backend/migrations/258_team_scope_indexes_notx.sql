CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS api_keys_team_key_hash_unique
    ON api_keys (team_key_hash) WHERE team_key_hash IS NOT NULL;

CREATE INDEX CONCURRENTLY IF NOT EXISTS api_keys_team_id_idx
    ON api_keys (team_id, id) WHERE team_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX CONCURRENTLY IF NOT EXISTS usage_logs_team_created_idx
    ON usage_logs (team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL;
