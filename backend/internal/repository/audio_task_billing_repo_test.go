//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAudioTaskBillingRepositoryScopesLookupToAPIKey(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	repo := &audioTaskBillingRepository{db: db}
	mock.ExpectQuery("SELECT task_id,api_key_id,user_id,group_id,account_id,model,billing_mode,billing_tier,billing_type,subscription_id,quota_platform,units,unit_price_usd,request_payload_hash,pricing_at,settled_at IS NOT NULL").
		WithArgs("task-1", int64(42)).
		WillReturnRows(sqlmock.NewRows([]string{"task_id", "api_key_id", "user_id", "group_id", "account_id", "model", "billing_mode", "billing_tier", "billing_type", "subscription_id", "quota_platform", "units", "unit_price_usd", "request_payload_hash", "pricing_at", "settled"}).
			AddRow("task-1", 42, 7, 3, 9, "seed-audio-1.5", "seed_audio_text", "", 0, 12, "openai", 0, .0125, "payload-hash", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), false))

	task, err := repo.GetForAPIKey(context.Background(), "task-1", 42)
	require.NoError(t, err)
	require.Equal(t, int64(42), task.APIKeyID)
	require.Equal(t, int64(9), task.AccountID)
	require.Equal(t, int64(12), task.SubscriptionID)
	require.Equal(t, "openai", task.QuotaPlatform)
	require.False(t, task.Settled)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAudioTaskBillingRepositoryRejectsTaskIDCollision(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	repo := &audioTaskBillingRepository{db: db}
	mock.ExpectExec("INSERT INTO audio_task_billings").WillReturnResult(sqlmock.NewResult(0, 0))
	err = repo.Create(context.Background(), service.AudioTaskBilling{TaskID: "task-1", APIKeyID: 7, UserID: 8, GroupID: 3, AccountID: 9, Model: "seed-tts-3.0"})
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
