-- 单独校验历史结算行；此步骤的锁与旧版结算写事务兼容。
SET LOCAL lock_timeout = '1s';
ALTER TABLE video_task_settlements VALIDATE CONSTRAINT video_task_settlements_team_scope_check;
