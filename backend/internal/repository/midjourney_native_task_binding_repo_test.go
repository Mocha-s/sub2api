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

func TestMidjourneyNativeTaskBindingRepositorySaveIsIdempotentAndOwnerScoped(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	repo := NewMidjourneyNativeTaskBindingRepository(db)
	query := `INSERT INTO midjourney_native_task_bindings\(task_id,group_id,user_id,api_key_id,account_id,expires_at\)`
	expiresAt := time.Now().Add(time.Hour)
	mock.ExpectQuery(query).WithArgs("123456", int64(2), int64(7), int64(9), int64(73), expiresAt).
		WillReturnRows(sqlmock.NewRows([]string{"account_id"}).AddRow(int64(73)))
	require.NoError(t, repo.SaveMidjourneyNativeTaskBinding(context.Background(), "123456", 2, 7, 9, 73, expiresAt))

	mock.ExpectQuery(query).WithArgs("123456", int64(2), int64(7), int64(9), int64(73), expiresAt).
		WillReturnRows(sqlmock.NewRows([]string{"account_id"}))
	require.ErrorIs(t, repo.SaveMidjourneyNativeTaskBinding(context.Background(), "123456", 2, 7, 9, 73, expiresAt), service.ErrMidjourneyNativeTaskBindingConflict)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMidjourneyNativeTaskBindingRepositoryGetRequiresOwnerAndUnexpiredRow(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	repo := NewMidjourneyNativeTaskBindingRepository(db)
	mock.ExpectQuery(`SELECT account_id FROM midjourney_native_task_bindings`).
		WithArgs("123456", int64(2), int64(7), int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"account_id"}).AddRow(int64(73)))
	accountID, err := repo.GetMidjourneyNativeTaskAccountID(context.Background(), "123456", 2, 7, 9)
	require.NoError(t, err)
	require.EqualValues(t, 73, accountID)

	mock.ExpectQuery(`SELECT account_id FROM midjourney_native_task_bindings`).
		WithArgs("123456", int64(3), int64(7), int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"account_id"}))
	_, err = repo.GetMidjourneyNativeTaskAccountID(context.Background(), "123456", 3, 7, 9)
	require.ErrorIs(t, err, service.ErrMidjourneyNativeTaskBindingNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}
