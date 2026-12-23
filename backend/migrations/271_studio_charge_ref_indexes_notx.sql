CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_team_studio_charge_ref
    ON usage_logs (team_id, studio_charge_ref) WHERE studio_charge_ref IS NOT NULL;

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_team_wallet_usage_charge
    ON team_wallet_ledger (team_id, api_key_id, request_id)
    WHERE action::text = 'usage_charge'::text AND payer_user_id IS NULL;
