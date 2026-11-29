-- Canvas dispatch must never be picked up by the standard video poller or reconciler.
CREATE TABLE IF NOT EXISTS canvas_video_quotes (
    id text PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id),
    api_key_id bigint NOT NULL REFERENCES api_keys(id),
    sales_group_id bigint NOT NULL REFERENCES groups(id),
    channel_id bigint NOT NULL REFERENCES channels(id),
    source_group_id bigint NOT NULL REFERENCES groups(id),
    source_channel_id bigint NOT NULL REFERENCES channels(id),
    family text NOT NULL, model text NOT NULL, strategy text NOT NULL, fingerprint text NOT NULL,
    price numeric(20,8) NOT NULL CHECK (price > 0),
    candidates jsonb NOT NULL CHECK (jsonb_typeof(candidates)='array' AND jsonb_array_length(candidates) BETWEEN 1 AND 8),
    policy jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed boolean NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS canvas_video_quotes_expiry_idx ON canvas_video_quotes(expires_at) WHERE NOT consumed;

CREATE TABLE IF NOT EXISTS canvas_video_jobs (
    id text PRIMARY KEY,
    quote_id text NOT NULL UNIQUE REFERENCES canvas_video_quotes(id),
    api_key_id bigint NOT NULL REFERENCES api_keys(id),
    idempotency_key text NOT NULL,
    subscription_id bigint REFERENCES user_subscriptions(id),
    hold_effects jsonb NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','in_progress','succeeded','failed','uncertain')),
    attempt int NOT NULL DEFAULT 1 CHECK (attempt BETWEEN 1 AND 8),
    lease_token text, lease_until timestamptz,
    CHECK ((lease_token IS NULL)=(lease_until IS NULL)),
    next_run_at timestamptz NOT NULL DEFAULT NOW(),
    deadline timestamptz NOT NULL, created_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (api_key_id,idempotency_key)
);
-- A committed reserve/release remains retryable if the process or Redis is unavailable.
ALTER TABLE canvas_video_jobs ADD COLUMN IF NOT EXISTS cache_due_at timestamptz DEFAULT now();
CREATE INDEX IF NOT EXISTS canvas_video_jobs_cache_due_idx ON canvas_video_jobs(cache_due_at) WHERE cache_due_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS canvas_video_jobs_due_idx ON canvas_video_jobs(next_run_at) WHERE status IN ('queued','in_progress','uncertain');

CREATE TABLE IF NOT EXISTS canvas_video_attempts (
    job_id text NOT NULL REFERENCES canvas_video_jobs(id),
    attempt int NOT NULL CHECK (attempt BETWEEN 1 AND 8),
    account_id bigint NOT NULL REFERENCES accounts(id),
    status text NOT NULL CHECK (status IN ('submitting','accepted','uncertain','failed','succeeded')),
    provider_id text NOT NULL DEFAULT '', metadata jsonb NOT NULL DEFAULT '{}', error_code text NOT NULL DEFAULT '',
    cost numeric(20,8) CHECK (cost>=0),
    created_at timestamptz NOT NULL DEFAULT NOW(), updated_at timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY(job_id,attempt)
);
