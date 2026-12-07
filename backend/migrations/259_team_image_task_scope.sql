SET LOCAL lock_timeout = '5s';

ALTER TABLE image_task_logs
    ADD COLUMN IF NOT EXISTS team_id BIGINT REFERENCES teams(id) ON DELETE RESTRICT;
