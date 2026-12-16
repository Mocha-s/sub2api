SET LOCAL lock_timeout = '5s';

ALTER TABLE image_task_logs
    ADD COLUMN IF NOT EXISTS request_body BYTEA,
    ADD COLUMN IF NOT EXISTS request_body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS upstream_response_body BYTEA,
    ADD COLUMN IF NOT EXISTS upstream_response_body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS upstream_status_code INTEGER NOT NULL DEFAULT 0;
