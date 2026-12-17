package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type midjourneyNativeTaskBindingRepository struct {
	db *sql.DB
}

func NewMidjourneyNativeTaskBindingRepository(db *sql.DB) service.MidjourneyNativeTaskBindingRepository {
	return &midjourneyNativeTaskBindingRepository{db: db}
}

func (r *midjourneyNativeTaskBindingRepository) SaveMidjourneyNativeTaskBinding(
	ctx context.Context,
	taskID string,
	groupID, userID, apiKeyID, accountID int64,
	expiresAt time.Time,
) error {
	var storedAccountID int64
	err := r.db.QueryRowContext(ctx, `
INSERT INTO midjourney_native_task_bindings(task_id,group_id,user_id,api_key_id,account_id,expires_at)
VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT(task_id,group_id,user_id,api_key_id) DO UPDATE
SET account_id=EXCLUDED.account_id,expires_at=EXCLUDED.expires_at
WHERE midjourney_native_task_bindings.account_id=EXCLUDED.account_id OR midjourney_native_task_bindings.expires_at<=NOW()
RETURNING account_id`, taskID, groupID, userID, apiKeyID, accountID, expiresAt).Scan(&storedAccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrMidjourneyNativeTaskBindingConflict
	}
	if err != nil {
		return err
	}
	if storedAccountID != accountID {
		return service.ErrMidjourneyNativeTaskBindingConflict
	}
	return nil
}

func (r *midjourneyNativeTaskBindingRepository) GetMidjourneyNativeTaskAccountID(
	ctx context.Context,
	taskID string,
	groupID, userID, apiKeyID int64,
) (int64, error) {
	var accountID int64
	err := r.db.QueryRowContext(ctx, `
SELECT account_id FROM midjourney_native_task_bindings
WHERE task_id=$1 AND group_id=$2 AND user_id=$3 AND api_key_id=$4 AND expires_at>NOW()`,
		taskID, groupID, userID, apiKeyID).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrMidjourneyNativeTaskBindingNotFound
	}
	return accountID, err
}
