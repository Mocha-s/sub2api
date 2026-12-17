//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type midjourneyNativeTaskBindingRepoStub struct {
	accountIDs map[string]int64
	saveErr    error
	getErr     error
}

func (r *midjourneyNativeTaskBindingRepoStub) SaveMidjourneyNativeTaskBinding(_ context.Context, taskID string, groupID, userID, apiKeyID, accountID int64, _ time.Time) error {
	if r.saveErr != nil {
		return r.saveErr
	}
	if r.accountIDs == nil {
		r.accountIDs = make(map[string]int64)
	}
	key := fmt.Sprintf("%s:%d:%d:%d", taskID, groupID, userID, apiKeyID)
	if existing := r.accountIDs[key]; existing != 0 && existing != accountID {
		return ErrMidjourneyNativeTaskBindingConflict
	}
	r.accountIDs[key] = accountID
	return nil
}

func (r *midjourneyNativeTaskBindingRepoStub) GetMidjourneyNativeTaskAccountID(_ context.Context, taskID string, groupID, userID, apiKeyID int64) (int64, error) {
	if r.getErr != nil {
		return 0, r.getErr
	}
	key := fmt.Sprintf("%s:%d:%d:%d", taskID, groupID, userID, apiKeyID)
	if id := r.accountIDs[key]; id != 0 {
		return id, nil
	}
	return 0, ErrMidjourneyNativeTaskBindingNotFound
}

type midjourneyNativeTaskBindingCacheStub struct {
	stubGatewayCache
	getErr error
	setErr error
}

func (c *midjourneyNativeTaskBindingCacheStub) GetSessionAccountID(ctx context.Context, groupID int64, sessionHash string) (int64, error) {
	if c.getErr != nil {
		return 0, c.getErr
	}
	return c.stubGatewayCache.GetSessionAccountID(ctx, groupID, sessionHash)
}

func (c *midjourneyNativeTaskBindingCacheStub) SetSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64, ttl time.Duration) error {
	if c.setErr != nil {
		return c.setErr
	}
	return c.stubGatewayCache.SetSessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
}

func TestMidjourneyNativeTaskBindingRecoversFromCacheFailure(t *testing.T) {
	ctx := context.Background()
	groupID := int64(2)
	cache := &midjourneyNativeTaskBindingCacheStub{
		getErr: errors.New("redis unavailable"),
		setErr: errors.New("redis unavailable"),
	}
	repo := &midjourneyNativeTaskBindingRepoStub{}
	svc := &OpenAIGatewayService{cache: cache}
	svc.SetMidjourneyNativeTaskBindingRepository(repo)

	require.NoError(t, svc.BindMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9, 73))
	accountID, err := svc.ResolveMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9)
	require.NoError(t, err)
	require.EqualValues(t, 73, accountID)
}

func TestMidjourneyNativeTaskBindingFailsWhenDatabaseWriteFailsEvenIfCacheSucceeds(t *testing.T) {
	ctx := context.Background()
	groupID := int64(2)
	cache := &midjourneyNativeTaskBindingCacheStub{}
	repo := &midjourneyNativeTaskBindingRepoStub{saveErr: errors.New("database unavailable")}
	svc := &OpenAIGatewayService{cache: cache}
	svc.SetMidjourneyNativeTaskBindingRepository(repo)

	require.Error(t, svc.BindMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9, 73))
	accountID, err := svc.ResolveMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9)
	require.NoError(t, err)
	require.EqualValues(t, 73, accountID)
}

func TestMidjourneyNativeTaskBindingFailsWhenNeitherStoreIsAvailable(t *testing.T) {
	ctx := context.Background()
	groupID := int64(2)
	svc := &OpenAIGatewayService{cache: &midjourneyNativeTaskBindingCacheStub{setErr: errors.New("redis unavailable")}}
	svc.SetMidjourneyNativeTaskBindingRepository(&midjourneyNativeTaskBindingRepoStub{saveErr: errors.New("database unavailable")})

	require.Error(t, svc.BindMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9, 73))
}

func TestMidjourneyNativeTaskBindingConflictDoesNotOverwriteCache(t *testing.T) {
	ctx := context.Background()
	groupID := int64(2)
	cache := &midjourneyNativeTaskBindingCacheStub{}
	repo := &midjourneyNativeTaskBindingRepoStub{}
	require.NoError(t, repo.SaveMidjourneyNativeTaskBinding(ctx, "123456", groupID, 7, 9, 88, time.Now().Add(time.Hour)))
	svc := &OpenAIGatewayService{cache: cache}
	svc.SetMidjourneyNativeTaskBindingRepository(repo)

	err := svc.BindMidjourneyNativeTaskAccount(ctx, &groupID, "123456", 7, 9, 73)
	require.ErrorIs(t, err, ErrMidjourneyNativeTaskBindingConflict)
	require.Empty(t, cache.sessionBindings)
}
