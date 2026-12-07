ALTER TABLE video_task_settlements
    ADD COLUMN IF NOT EXISTS team_id BIGINT REFERENCES teams(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS team_member_id BIGINT,
    ADD COLUMN IF NOT EXISTS team_member_quota_epoch BIGINT;

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'video_task_settlements'::regclass AND conname = 'video_task_settlements_team_scope_check') THEN
        ALTER TABLE video_task_settlements ADD CONSTRAINT video_task_settlements_team_scope_check CHECK (
            (team_id IS NULL AND team_member_id IS NULL AND team_member_quota_epoch IS NULL) OR
            (team_id IS NOT NULL AND team_member_id IS NOT NULL AND team_member_id > 0 AND
             team_member_quota_epoch IS NOT NULL AND team_member_quota_epoch >= 0 AND billing_type = 0 AND subscription_id IS NULL)
        );
    END IF;
END $$;
