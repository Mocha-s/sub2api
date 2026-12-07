-- Requires team wallet tables (256) and team API key / usage scope (257).
ALTER TABLE media_usage_refund_snapshots
    ADD COLUMN IF NOT EXISTS team_id BIGINT REFERENCES teams(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS payer_user_id BIGINT REFERENCES users(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS team_member_id BIGINT,
    ADD COLUMN IF NOT EXISTS team_member_quota_epoch BIGINT;

ALTER TABLE canvas_video_quotes
    ADD COLUMN IF NOT EXISTS team_id BIGINT REFERENCES teams(id) ON DELETE RESTRICT;

ALTER TABLE batch_image_jobs
    ADD COLUMN IF NOT EXISTS team_id BIGINT REFERENCES teams(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS group_id BIGINT,
    ADD COLUMN IF NOT EXISTS team_hold JSONB;
