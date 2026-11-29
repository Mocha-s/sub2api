ALTER TABLE channels ADD COLUMN IF NOT EXISTS source_group_id BIGINT REFERENCES groups(id) ON DELETE RESTRICT;
CREATE INDEX IF NOT EXISTS idx_channels_media_source ON channels(source_group_id) WHERE source_group_id IS NOT NULL;

-- 渠道保存会先写主表再替换绑定，跨表约束必须看事务最终状态。
CREATE OR REPLACE FUNCTION check_exclusive_media_bindings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(702501, 1);
    IF NOT EXISTS (SELECT 1 FROM channels WHERE source_group_id IS NOT NULL) THEN RETURN NULL; END IF;
    IF EXISTS (
        SELECT 1 FROM channels c JOIN groups src ON src.id=c.source_group_id
        WHERE c.source_group_id IS NOT NULL AND (
            src.is_exclusive OR src.platform <> 'openai' OR src.deleted_at IS NOT NULL
            OR (SELECT count(*) FROM channel_groups cg WHERE cg.channel_id=c.id) <> 1
            OR NOT EXISTS (
                SELECT 1 FROM channel_groups cg JOIN groups sale ON sale.id=cg.group_id
                WHERE cg.channel_id=c.id AND sale.id<>src.id AND sale.is_exclusive AND sale.deleted_at IS NULL
                  AND sale.platform IN (src.platform,'composite')
                  AND NOT EXISTS (SELECT 1 FROM composite_group_targets t WHERE t.target_group_id=sale.id AND t.enabled AND t.deleted_at IS NULL)
                  AND NOT EXISTS (SELECT 1 FROM composite_model_routes r WHERE r.target_group_id=sale.id AND r.enabled AND r.deleted_at IS NULL)
                  AND (sale.platform<>'composite' OR (
                      (SELECT count(*) FROM composite_group_targets t WHERE t.composite_group_id=sale.id AND t.enabled AND t.deleted_at IS NULL)=1
                      AND EXISTS (SELECT 1 FROM composite_group_targets t WHERE t.composite_group_id=sale.id AND t.target_group_id=src.id AND t.enabled AND t.deleted_at IS NULL)
                      AND NOT EXISTS (SELECT 1 FROM composite_model_routes r WHERE r.group_id=sale.id AND r.enabled AND r.deleted_at IS NULL
                          AND (r.target_platform<>src.platform OR (r.target_group_id IS NOT NULL AND r.target_group_id<>src.id) OR (r.upstream_model<>'' AND r.upstream_model<>r.public_model)))
                  ))
            )
        )
    ) THEN RAISE EXCEPTION 'Invalid exclusive media channel source, sales group or composite route' USING ERRCODE='23514'; END IF;
    RETURN NULL;
END $$;

DO $$ DECLARE tbl text; BEGIN
    FOREACH tbl IN ARRAY ARRAY['channels','channel_groups','groups','composite_group_targets','composite_model_routes'] LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS exclusive_media_relation_check ON %I',tbl);
        IF tbl='groups' THEN
            EXECUTE 'CREATE CONSTRAINT TRIGGER exclusive_media_relation_check AFTER UPDATE OF platform,is_exclusive,deleted_at,status,allow_video_generation,allow_image_generation,subscription_type ON groups DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_exclusive_media_bindings()';
        ELSE
            EXECUTE format('CREATE CONSTRAINT TRIGGER exclusive_media_relation_check AFTER INSERT OR UPDATE OR DELETE ON %I DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_exclusive_media_bindings()',tbl);
        END IF;
    END LOOP;
END $$;

CREATE OR REPLACE FUNCTION prevent_exclusive_media_channel_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.source_group_id IS NOT NULL THEN RAISE EXCEPTION 'Clear the exclusive media source before deleting the sales channel' USING ERRCODE='23514'; END IF;
    RETURN OLD;
END $$;
DROP TRIGGER IF EXISTS exclusive_media_delete_guard ON channels;
CREATE TRIGGER exclusive_media_delete_guard BEFORE DELETE ON channels FOR EACH ROW EXECUTE FUNCTION prevent_exclusive_media_channel_delete();
