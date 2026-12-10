SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS image_task_log_results (
    task_id TEXT NOT NULL REFERENCES image_task_logs(task_id) ON DELETE CASCADE,
    result_index INTEGER NOT NULL CHECK (result_index >= 0),
    data BYTEA NOT NULL,
    PRIMARY KEY (task_id, result_index)
);
