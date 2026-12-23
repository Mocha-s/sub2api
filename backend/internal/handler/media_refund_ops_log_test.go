//go:build unit

package handler

import (
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestImageOutputMissingOpsEntry(t *testing.T) {
	gid := int64(7)
	key := &service.APIKey{ID: 3, GroupID: &gid, User: &service.User{ID: 5}, Group: &service.Group{Platform: service.PlatformOpenAI}}
	account := &service.Account{ID: 11, Platform: service.PlatformOpenAI}

	e := imageOutputMissingOpsEntry(t.Context(), "req-1", key, account, "gpt-image", "up-image", 2, 0, &service.MediaUsageRefundResult{Applied: true, RefundedCost: 0.04}, nil)
	require.Equal(t, service.OpsErrorTypeImageOutputMissing, e.ErrorType)
	require.Equal(t, "req-1", e.RequestID)
	require.Equal(t, 200, e.StatusCode)
	require.Equal(t, int64(3), *e.APIKeyID)
	require.Equal(t, int64(5), *e.UserID)
	require.Equal(t, int64(7), *e.GroupID)
	require.Equal(t, int64(11), *e.AccountID)
	require.Equal(t, service.PlatformOpenAI, e.Platform)
	require.Contains(t, e.ErrorMessage, "delivered 0/2, refunded $0.040000")

	failed := imageOutputMissingOpsEntry(t.Context(), "req-2", key, nil, "gpt-image", "", 2, 1, nil, errors.New("db down"))
	require.Contains(t, failed.ErrorMessage, "refund failed: db down")
	require.Nil(t, failed.AccountID)
}
