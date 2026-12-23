package dto

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserFromServiceShallow_MapsDeletedAt(t *testing.T) {
	ts := time.Date(2026, 5, 28, 10, 0, 0, 0, time.UTC)

	deleted := UserFromServiceShallow(&service.User{ID: 1, Email: "d@test.com", DeletedAt: &ts})
	require.NotNil(t, deleted.DeletedAt)
	require.Equal(t, ts, *deleted.DeletedAt)

	active := UserFromServiceShallow(&service.User{ID: 2, Email: "a@test.com"})
	require.Nil(t, active.DeletedAt, "active user must have nil DeletedAt")
}

func TestAPIKeyFromService_HidesHiddenAllowedGroupsFromUserShallow(t *testing.T) {
	u := &service.User{
		ID:                   42,
		Email:                "u@test.com",
		AllowedGroups:        []int64{10, 99},
		VisibleAllowedGroups: []int64{10},
	}
	keyDTO := APIKeyFromService(&service.APIKey{ID: 7, UserID: 42, User: u})
	require.NotNil(t, keyDTO.User)
	require.Equal(t, []int64{10}, keyDTO.User.AllowedGroups)

	adminLog := UsageLogFromServiceAdmin(&service.UsageLog{ID: 8, UserID: 42, User: u})
	require.NotNil(t, adminLog.User)
	require.Equal(t, []int64{10, 99}, adminLog.User.AllowedGroups)

	adminKeyDTO := APIKeyFromServiceAdmin(&service.APIKey{ID: 7, UserID: 42, User: u})
	require.NotNil(t, adminKeyDTO.User)
	require.Equal(t, []int64{10, 99}, adminKeyDTO.User.AllowedGroups)
}
