ALTER TABLE groups ADD COLUMN IF NOT EXISTS audio_model_prices JSONB;

CREATE TABLE IF NOT EXISTS audio_task_billings (
    task_id VARCHAR(200) PRIMARY KEY,
    api_key_id BIGINT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    group_id BIGINT NOT NULL REFERENCES groups(id) ON DELETE RESTRICT,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    model VARCHAR(200) NOT NULL,
    billing_mode VARCHAR(40) NOT NULL,
    billing_tier VARCHAR(80) NOT NULL DEFAULT '',
    billing_type SMALLINT NOT NULL DEFAULT 0,
    subscription_id BIGINT NOT NULL DEFAULT 0,
    quota_platform VARCHAR(80) NOT NULL DEFAULT '',
    units DOUBLE PRECISION NOT NULL,
    unit_price_usd DOUBLE PRECISION NOT NULL,
    request_payload_hash VARCHAR(64) NOT NULL,
    pricing_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    settled_at TIMESTAMPTZ,
    CONSTRAINT audio_task_billings_units_nonnegative CHECK (units >= 0),
    CONSTRAINT audio_task_billings_price_nonnegative CHECK (unit_price_usd >= 0)
);

CREATE INDEX IF NOT EXISTS idx_audio_task_billings_key_created
    ON audio_task_billings(api_key_id, created_at DESC);
