SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_billing_admissions (
    id UUID PRIMARY KEY,
    team_id BIGINT NOT NULL REFERENCES teams(id),
    user_id BIGINT NOT NULL REFERENCES users(id),
    api_key_id BIGINT NOT NULL,
    member_id BIGINT NOT NULL REFERENCES team_members(id),
    quota_epoch BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    billed_request_id TEXT
);

ALTER TABLE team_wallet_ledger ADD COLUMN IF NOT EXISTS admission_id UUID REFERENCES team_billing_admissions(id);
