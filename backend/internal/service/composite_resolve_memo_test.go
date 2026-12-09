//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

type countingTargetRepo struct {
	compositeTargetRepoStub
	calls int
}

func (r *countingTargetRepo) ListByCompositeGroup(ctx context.Context, groupID int64, includeDisabled bool) ([]CompositeGroupTarget, error) {
	r.calls++
	return r.compositeTargetRepoStub.ListByCompositeGroup(ctx, groupID, includeDisabled)
}

type countingRouteRepo struct {
	compositeRouteRepoStub
	calls int
}

func (r *countingRouteRepo) ListByGroup(ctx context.Context, groupID int64, includeDisabled bool) ([]CompositeModelRoute, error) {
	r.calls++
	return r.compositeRouteRepoStub.ListByGroup(ctx, groupID, includeDisabled)
}

type countingOwnershipRepo struct {
	compositeOwnershipByGroupRepo
	calls int
}

func (r *countingOwnershipRepo) ListModelAvailabilityCandidates(ctx context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]Account, error) {
	r.calls++
	return r.compositeOwnershipByGroupRepo.ListModelAvailabilityCandidates(ctx, groupID, platforms, includeGrouped)
}

// 广场一次构建要逐模型 Resolve：同一调用内目标分组、路由与候选账号只应各加载一次。
func TestCompositeResolveMemoLoadsOncePerCall(t *testing.T) {
	const sourceID, targetID = int64(7), int64(20)
	targetRepo := &countingTargetRepo{compositeTargetRepoStub: compositeTargetRepoStub{targets: []CompositeGroupTarget{
		{ID: 1, CompositeGroupID: sourceID, TargetGroupID: targetID, Priority: 1, Enabled: true, TargetGroup: &Group{ID: targetID, Platform: PlatformOpenAI, Status: StatusActive}},
	}}}
	routeRepo := &countingRouteRepo{}
	mapping := map[string]any{}
	for i := 0; i < 5; i++ {
		mapping[fmt.Sprintf("alias-%d", i)] = "gpt-5"
	}
	accountRepo := &countingOwnershipRepo{compositeOwnershipByGroupRepo: compositeOwnershipByGroupRepo{accounts: map[int64][]Account{
		targetID: {{ID: 1, Platform: PlatformOpenAI, Credentials: map[string]any{"model_mapping": mapping}}},
	}}}
	resolver := NewCompositeRouteResolver(routeRepo)
	resolver.SetTargetRepository(targetRepo)
	svc := &GatewayService{accountRepo: accountRepo, compositeResolver: resolver}
	resolver.SetModelOwnershipResolver(svc.resolveCompositeModelOwnership)

	ctx := withCompositeResolveMemo(context.Background())
	for i := 0; i < 5; i++ {
		d, err := resolver.Resolve(ctx, sourceID, fmt.Sprintf("alias-%d", i), "")
		require.NoError(t, err)
		require.True(t, d.Matched)
		require.Equal(t, targetID, *d.TargetGroupID)
	}
	require.Equal(t, 1, targetRepo.calls)
	require.Equal(t, 1, routeRepo.calls)
	require.Equal(t, 1, accountRepo.calls)

	// 不带 memo 的网关请求路径保持每次实时读取。
	_, err := resolver.Resolve(context.Background(), sourceID, "alias-0", "")
	require.NoError(t, err)
	require.Equal(t, 3, targetRepo.calls)
	require.Equal(t, 2, routeRepo.calls)
	require.Equal(t, 2, accountRepo.calls)
}
