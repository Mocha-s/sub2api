-- Route coordinates are historical snapshots; deleting a channel must not rewrite them.
ALTER TABLE video_tasks
    ADD COLUMN IF NOT EXISTS routing_group_id BIGINT,
    ADD COLUMN IF NOT EXISTS routing_channel_id BIGINT;

ALTER TABLE video_task_settlements
    ADD COLUMN IF NOT EXISTS routing_group_id BIGINT,
    ADD COLUMN IF NOT EXISTS routing_channel_id BIGINT;

DO $$
DECLARE tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['video_tasks', 'video_task_settlements'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass(tbl) AND conname = tbl || '_routing_pair_check') THEN
            EXECUTE format('ALTER TABLE %I ADD CONSTRAINT %I CHECK (
                (routing_group_id IS NULL AND routing_channel_id IS NULL) OR
                (routing_group_id IS NOT NULL AND routing_channel_id IS NOT NULL AND channel_id IS NOT NULL
                 AND routing_group_id > 0 AND routing_channel_id > 0 AND channel_id > 0
                 AND routing_group_id <> group_id AND routing_channel_id <> channel_id)
            )', tbl, tbl || '_routing_pair_check');
        END IF;
    END LOOP;
END $$;
