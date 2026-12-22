//go:build unit

package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"testing"

	"github.com/stretchr/testify/require"
)

type teamLeaseTestCache struct{ TeamInflightCache }

func TestTeamUsageBillingKeepsAuthenticatedPayer(t *testing.T) {
	teamID := int64(42)
	p := &postUsageBillingParams{
		APIKey: &APIKey{ID: 3, TeamID: &teamID, UserID: 7}, User: &User{ID: 7},
		Account: &Account{ID: 6}, Cost: &CostBreakdown{ActualCost: 1.5, TotalCost: 1},
	}
	deps := &billingDeps{deferredService: &DeferredService{}}
	for _, requestID := range []string{"", "request-1"} {
		applied, err := applyUsageBilling(context.Background(), requestID, nil, p, deps, nil)
		require.Error(t, err)
		require.False(t, applied)
	}

	repo := &simpleModeUsageBillingRepoStub{}
	usage := &UsageLog{}
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "client-chosen")
	_, err := applyUsageBilling(ctx, "request-1", usage, p, deps, repo)
	require.ErrorIs(t, err, ErrTeamUsageBillingUnavailable)
	ctx = WithInflightReservation(ctx, &InflightReservation{teamCache: teamLeaseTestCache{}, teamKeyID: 3, teamID: teamID, userID: 7, requestID: "server-issued"})
	requestID := resolveUsageBillingRequestID(ctx, "upstream")
	require.Equal(t, "team:server-issued", requestID)
	require.Equal(t, "grok-video:task-1", resolveUsageBillingRequestID(ctx, "grok-video:task-1"))
	applied, err := applyUsageBilling(ctx, requestID, usage, p, deps, repo)
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, &teamID, usage.TeamID)
	require.Equal(t, &teamID, repo.cmds[0].TeamID)
	require.Equal(t, int64(7), repo.cmds[0].UserID)
	require.Equal(t, 1.5, repo.cmds[0].BalanceCost)
	require.Equal(t, "server-issued", repo.cmds[0].TeamAdmissionID)
}

func TestStudioChargeRefTeamUsage(t *testing.T) {
	teamID := int64(42)
	ctx := WithStudioChargeRef(context.Background(), "root.A_B-1")
	ctx = WithInflightReservation(ctx, &InflightReservation{teamCache: teamLeaseTestCache{}, teamKeyID: 3, teamID: teamID, userID: 7, requestID: "admitted"})
	p := &postUsageBillingParams{
		APIKey: &APIKey{ID: 3, UserID: 7, TeamID: &teamID}, User: &User{ID: 7},
		Account: &Account{ID: 6}, Cost: &CostBreakdown{ActualCost: 1.5, TotalCost: 1},
	}
	usage := &UsageLog{RequestID: "team:admitted"}
	applied, err := applyUsageBilling(ctx, usage.RequestID, usage, p, &billingDeps{deferredService: &DeferredService{}}, &simpleModeUsageBillingRepoStub{})
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, "root.A_B-1", usage.StudioChargeRef)
}
