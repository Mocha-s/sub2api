//go:build unit

package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestTeamCompositeFundingUsesWalletGroup(t *testing.T) {
	teamID := int64(19)
	for _, tc := range []struct {
		kind    string
		allowed bool
	}{{service.SubscriptionTypeStandard, true}, {service.SubscriptionTypeSubscription, false}, {"unsupported", false}} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		key := &service.APIKey{TeamID: &teamID, User: &service.User{Balance: 0}, Group: &service.Group{Status: service.StatusActive, SubscriptionType: tc.kind}}
		require.Equal(t, tc.allowed, installCompositeTargetSubscription(c, key), tc.kind)
	}
}
