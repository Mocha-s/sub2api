ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS hidden_from_users BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS managed_by VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS external_key VARCHAR(128);

CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_managed_external_key_active
    ON groups (managed_by, external_key)
    WHERE external_key IS NOT NULL AND deleted_at IS NULL;

ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS source VARCHAR(32) NOT NULL DEFAULT 'user';

CREATE INDEX IF NOT EXISTS idx_api_keys_user_group_source_active
    ON api_keys (user_id, group_id, source)
    WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_api_keys_team_user_group_source_active
    ON api_keys (team_id, user_id, group_id, source)
    WHERE deleted_at IS NULL AND team_id IS NOT NULL;
