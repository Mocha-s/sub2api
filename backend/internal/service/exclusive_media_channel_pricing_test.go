//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 金额和模型后缀都是本地测试数据。普通渠道持有具体模型 ID，专属渠道只保存系列报价。
func exclusiveMediaChannelFixture(privatePlatform string) (source, private *Group, channels *ChannelService) {
	source = &Group{ID: 10, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, AllowVideoGeneration: true, AllowImageGeneration: true, RateMultiplier: 1}
	private = &Group{ID: 20, Platform: privatePlatform, Status: StatusActive, Hydrated: true, IsExclusive: true, AllowVideoGeneration: true, AllowImageGeneration: true, RateMultiplier: 1}
	seconds := func(pattern string, price float64) ChannelModelPricing {
		return ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{pattern}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}
	}
	perItem := func(pattern string, mode BillingMode, price float64) ChannelModelPricing {
		return ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{pattern}, BillingMode: mode, PerRequestPrice: &price}
	}
	rows := []Channel{
		{ID: 1, Status: StatusActive, GroupIDs: []int64{source.ID}, BillingModelSource: BillingModelSourceRequested, ModelPricing: []ChannelModelPricing{
			seconds("seedance-2.0-fast-sec-a", 0.80), seconds("seedance-2.0-fast-sec-b", 1),
			perItem("seedance-2.0-fast-task-a", BillingModePerRequest, 4), perItem("seedance-2.5-mini-a", BillingModePerRequest, 5),
			perItem("image-pro-a", BillingModeImage, 0.50), seconds("seedance-unknown", 1),
		}},
		{ID: 2, Status: StatusActive, SourceGroupID: &source.ID, GroupIDs: []int64{private.ID}, BillingModelSource: BillingModelSourceRequested, RestrictModels: true, ModelPricing: []ChannelModelPricing{
			seconds("seedance-2.0-fast-sec-*", 0.20), perItem("seedance-2.0-fast-task-*", BillingModePerRequest, 1.50),
			perItem("seedance-2.5-mini-*", BillingModePerRequest, 2), perItem("image-pro-*", BillingModeImage, 0.10),
		}},
	}
	svc := newTestChannelService(&mockChannelRepository{
		listAllFn: func(context.Context) ([]Channel, error) { return rows, nil },
		getChannelIDByGroupIDFn: func(_ context.Context, g int64) (int64, error) {
			for i := range rows {
				if rows[i].GroupIDs[0] == g {
					return rows[i].ID, nil
				}
			}
			return 0, nil
		}, getByIDFn: func(_ context.Context, id int64) (*Channel, error) {
			for i := range rows {
				if rows[i].ID == id {
					return rows[i].Clone(), nil
				}
			}
			return nil, ErrChannelNotFound
		},
		getGroupPlatformsFn: func(context.Context, []int64) (map[int64]string, error) {
			return map[int64]string{source.ID: source.Platform, private.ID: private.Platform}, nil
		},
	})
	svc.groupRepo = &mockGroupRepoForGateway{groups: map[int64]*Group{private.ID: private, source.ID: source}}
	svc.mediaTargets = compositeTargetRepoStub{targets: []CompositeGroupTarget{{CompositeGroupID: private.ID, TargetGroupID: source.ID, Enabled: true, TargetGroup: source}}}
	svc.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {{ID: 99, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}}}
	return source, private, svc
}

// 与 installCompositeRequestTarget 一样保留父组身份，调度和任务归属仍使用源实体组。
func exclusiveMediaRequest(t *testing.T, source, private *Group, channels *ChannelService, model string) (context.Context, *APIKey) {
	t.Helper()
	ctx := context.Background()
	key := &APIKey{ID: 42, UserID: 7, GroupID: &source.ID, Group: source}
	if private == nil {
		return ctx, key
	}
	key.GroupID, key.Group = &private.ID, private
	d := CompositeRouteDecision{Matched: true, PublicModel: model, UpstreamModel: model, TargetPlatform: source.Platform, TargetGroupID: &source.ID, TargetGroup: source}
	catalog, err := channels.ExclusiveMedia(ctx, private)
	require.NoError(t, err)
	require.NotNil(t, catalog)
	offer := catalog.Lookup(model)
	require.NotNil(t, offer)
	ctx = WithExclusiveMediaOffer(WithCompositeRouteDecision(ctx, d), offer)
	effective, ok := EffectiveCompositeAPIKey(key, d)
	require.True(t, ok)
	return WithEffectiveCompositeGroup(ctx, effective.Group), effective
}

func TestExclusiveMediaChannelVideoCustomerQuote(t *testing.T) {
	source, private, channels := exclusiveMediaChannelFixture(PlatformComposite)
	for _, tc := range []struct {
		model               string
		seconds             int
		mode                BillingMode
		ordinary, exclusive float64
	}{
		{"seedance-2.0-fast-sec-a", 5, BillingModeVideo, 4, 1},
		{"seedance-2.0-fast-sec-b", 5, BillingModeVideo, 5, 1},
		{"seedance-2.0-fast-sec-a", 10, BillingModeVideo, 8, 2},
		{"seedance-2.0-fast-task-a", 5, BillingModePerRequest, 4, 1.50},
		{"seedance-2.0-fast-task-a", 10, BillingModePerRequest, 4, 1.50},
		{"seedance-2.5-mini-a", 10, BillingModePerRequest, 5, 2},
	} {
		for _, entry := range []struct {
			name  string
			group *Group
			want  float64
		}{{"ordinary", nil, tc.ordinary}, {"exclusive", private, tc.exclusive}} {
			t.Run(fmt.Sprintf("%s/%s/%ds", entry.name, tc.model, tc.seconds), func(t *testing.T) {
				ctx, key := exclusiveMediaRequest(t, source, entry.group, channels, tc.model)
				svc, _, provider, settlement := pricedVideoTaskServiceFixture(nil)
				svc.provider = &fakeVideoTaskEstimator{fakeVideoTaskProvider: provider}
				svc.pricingResolver = &OpenAIGatewayService{channelService: channels}
				user := &User{ID: key.UserID}
				body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"test","seconds":%d}`, tc.model, tc.seconds))
				estimate, err := svc.Estimate(ctx, VideoTaskEstimateParams{APIKey: key, User: user, Body: body})
				require.NoError(t, err)
				assert.Equal(t, tc.mode, estimate.Metadata["billing_mode"])
				assert.Equal(t, entry.want, estimate.Metadata["actual_cost_usd"], "预估实付 USD")
				created, err := svc.Create(ctx, VideoTaskCreateParams{APIKey: key, User: user, Body: body})
				require.NoError(t, err)
				quote, ok := videoTaskQuoteFromMetadata(created.Task.Metadata)
				require.True(t, ok, "创建成功应留下可重放的报价快照")
				assert.Equal(t, tc.mode, quote.BillingMode)
				assert.Equal(t, entry.want, settlement.reserveInput.Quote.ActualCostUSD, "交给冻结服务的金额 USD")
				assert.Equal(t, entry.want, quote.ActualCostUSD, "任务报价快照 USD")
				assert.Equal(t, tc.ordinary, quote.AccountCostUSD, "本例账号倍率为 1，专属报价不改变来源成本")
			})
		}
	}
}

// 直绑实体组不经过 Composite 路由：验证相同价卡本身有效，区别于父组报价未生效。
func TestExclusiveMediaChannelDirectGroupEstimate(t *testing.T) {
	_, direct, channels := exclusiveMediaChannelFixture(PlatformOpenAI)
	for _, tc := range []struct {
		model string
		want  float64
	}{{"seedance-2.0-fast-sec-a", 1}, {"seedance-2.0-fast-task-a", 1.50}} {
		t.Run(tc.model, func(t *testing.T) {
			ctx, key := exclusiveMediaRequest(t, direct, nil, channels, tc.model)
			svc, _, provider, _ := pricedVideoTaskServiceFixture(nil)
			svc.provider = &fakeVideoTaskEstimator{fakeVideoTaskProvider: provider}
			svc.pricingResolver = &OpenAIGatewayService{channelService: channels}
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"test","seconds":5}`, tc.model))
			estimate, err := svc.Estimate(ctx, VideoTaskEstimateParams{APIKey: key, User: &User{ID: key.UserID}, Body: body})
			require.NoError(t, err)
			require.Equal(t, tc.want, estimate.Metadata["actual_cost_usd"])
		})
	}
}

func TestExclusiveMediaChannelImageCharge(t *testing.T) {
	source, private, channels := exclusiveMediaChannelFixture(PlatformComposite)
	for _, tc := range []struct {
		name  string
		group *Group
		want  float64
	}{{"ordinary", nil, 1}, {"exclusive", private, 0.20}} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "image-pro-a"
			ctx, key := exclusiveMediaRequest(t, source, tc.group, channels, model)
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newOpenAIRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			svc.channelService = channels
			svc.resolver = NewModelPricingResolver(channels, svc.billingService)
			err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{APIKey: key, User: &User{ID: key.UserID}, Account: &Account{ID: 99, Platform: PlatformOpenAI},
				Result: &OpenAIForwardResult{RequestID: "image-test", Model: model, ImageCount: 2, ImageSize: ImageBillingSize2K}})
			require.NoError(t, err)
			require.NotNil(t, logs.lastLog)
			require.Equal(t, 2, logs.lastLog.ImageCount)
			require.Equal(t, tc.want, logs.lastLog.ActualCost, "两张图片的用量日志实付 USD")
		})
	}
}

func TestExclusiveMediaChannelCatalogOnlyOffersPricedSourceModels(t *testing.T) {
	source, private, channels := exclusiveMediaChannelFixture(PlatformComposite)
	const priced = "seedance-2.0-fast-sec-b"
	// unknown 只有普通报价；unpriced 虽命中专属前缀，来源渠道却没有给它定价。
	mapping := map[string]any{priced: priced, "seedance-unknown": "seedance-unknown", "seedance-2.0-fast-sec-unpriced": "seedance-2.0-fast-sec-unpriced"}
	channels.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {{ID: 99, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": mapping}}}}}
	catalog, err := channels.ExclusiveMedia(context.Background(), private)
	require.NoError(t, err)
	require.NotNil(t, catalog)
	require.Len(t, catalog.Offers, 1)
	require.Equal(t, priced, catalog.Offers[0].PublicModel)
}

func TestExclusiveMediaChannelNullSourceKeepsExistingBehavior(t *testing.T) {
	_, g, c := exclusiveMediaChannelFixture(PlatformComposite)
	repo := c.repo.(*mockChannelRepository)
	rows, _ := repo.ListAll(context.Background())
	rows[1].SourceGroupID = nil
	catalog, err := c.ExclusiveMedia(context.Background(), g)
	require.NoError(t, err)
	require.Nil(t, catalog)
}

func TestExclusiveMediaCatalogMappedImageStillRequiresPublicModelCapability(t *testing.T) {
	src, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	repo := cs.repo.(*mockChannelRepository)
	rows, err := repo.ListAll(context.Background())
	require.NoError(t, err)
	price := 0.5
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"flux-private"}, BillingMode: BillingModeImage, PerRequestPrice: &price}}
	rows[0].ModelMapping = map[string]map[string]string{PlatformOpenAI: {"flux-private": "gpt-image-2"}}
	rows[1].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"flux-*"}, BillingMode: BillingModeImage, PerRequestPrice: &price}}
	accounts := codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{src.ID: {{ID: 99, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2"}}}}}}
	cs.mediaAccounts = accounts
	catalog, err := cs.ExclusiveMedia(context.Background(), sale)
	require.NoError(t, err)
	require.Nil(t, catalog.Lookup("flux-private"))
	accounts.byGroup[src.ID][0].Type = AccountTypeAPIKey
	catalog, err = cs.ExclusiveMedia(context.Background(), sale)
	require.NoError(t, err)
	require.NotNil(t, catalog.Lookup("flux-private"))
}
