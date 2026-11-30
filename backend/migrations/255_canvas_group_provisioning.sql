CREATE TABLE IF NOT EXISTS canvas_group_provisionings (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purpose VARCHAR(32) NOT NULL,
    group_id BIGINT NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, purpose)
);
CREATE INDEX IF NOT EXISTS canvas_group_provisionings_group_id_idx ON canvas_group_provisionings(group_id);
