CREATE TABLE IF NOT EXISTS midjourney_native_task_bindings (
    task_id TEXT NOT NULL,
    group_id BIGINT NOT NULL,
    user_id BIGINT NOT NULL,
    api_key_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (task_id, group_id, user_id, api_key_id)
);
CREATE INDEX IF NOT EXISTS idx_midjourney_native_task_bindings_expiry
    ON midjourney_native_task_bindings(expires_at);
