SET LOCAL lock_timeout = '5s';

ALTER TABLE team_invitations
    ALTER COLUMN expires_at DROP NOT NULL;

ALTER TABLE teams
    ADD COLUMN IF NOT EXISTS team_payment_enabled BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE teams t
SET team_payment_enabled = TRUE,
    updated_at = NOW()
WHERE EXISTS (
    SELECT 1
    FROM api_keys k
    WHERE k.team_id = t.id
      AND k.deleted_at IS NULL
      AND k.status = 'active'
);
