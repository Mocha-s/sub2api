package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type audioTaskBillingRepository struct{ db *sql.DB }

func NewAudioTaskBillingRepository(db *sql.DB) service.AudioTaskBillingRepository {
	return &audioTaskBillingRepository{db: db}
}

func (r *audioTaskBillingRepository) CheckAvailability(ctx context.Context) error {
	if r == nil || r.db == nil {
		return errors.New("audio task billing database is unavailable")
	}
	return r.db.PingContext(ctx)
}

func (r *audioTaskBillingRepository) Create(ctx context.Context, task service.AudioTaskBilling) error {
	result, err := r.db.ExecContext(ctx, `INSERT INTO audio_task_billings
		(task_id,api_key_id,user_id,group_id,account_id,model,billing_mode,billing_tier,billing_type,subscription_id,quota_platform,units,unit_price_usd,request_payload_hash,pricing_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		ON CONFLICT(task_id) DO UPDATE SET task_id=EXCLUDED.task_id
		WHERE audio_task_billings.api_key_id=EXCLUDED.api_key_id
		AND audio_task_billings.account_id=EXCLUDED.account_id
		AND audio_task_billings.group_id=EXCLUDED.group_id
		AND audio_task_billings.request_payload_hash=EXCLUDED.request_payload_hash`, task.TaskID, task.APIKeyID, task.UserID, task.GroupID, task.AccountID,
		task.Model, task.Mode, task.Tier, task.BillingType, task.SubscriptionID, task.QuotaPlatform, task.Units, task.UnitPriceUSD, task.RequestPayloadHash, task.PricingAt)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err == nil && rows == 0 {
		return service.ErrAudioTaskBillingConflict
	}
	return err
}

func (r *audioTaskBillingRepository) GetForAPIKey(ctx context.Context, taskID string, apiKeyID int64) (*service.AudioTaskBilling, error) {
	var task service.AudioTaskBilling
	err := r.db.QueryRowContext(ctx, `SELECT task_id,api_key_id,user_id,group_id,account_id,model,billing_mode,billing_tier,billing_type,subscription_id,quota_platform,units,unit_price_usd,request_payload_hash,pricing_at,settled_at IS NOT NULL
		FROM audio_task_billings WHERE task_id=$1 AND api_key_id=$2`, taskID, apiKeyID).Scan(
		&task.TaskID, &task.APIKeyID, &task.UserID, &task.GroupID, &task.AccountID, &task.Model, &task.Mode, &task.Tier,
		&task.BillingType, &task.SubscriptionID, &task.QuotaPlatform, &task.Units, &task.UnitPriceUSD, &task.RequestPayloadHash,
		&task.PricingAt, &task.Settled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrAudioTaskBillingNotFound
	}
	if err != nil {
		return nil, err
	}
	return &task, nil
}

func (r *audioTaskBillingRepository) MarkSettled(ctx context.Context, taskID string, apiKeyID int64) error {
	result, err := r.db.ExecContext(ctx, `UPDATE audio_task_billings SET settled_at=COALESCE(settled_at,NOW()) WHERE task_id=$1 AND api_key_id=$2`, taskID, apiKeyID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return service.ErrAudioTaskBillingNotFound
	}
	return nil
}
