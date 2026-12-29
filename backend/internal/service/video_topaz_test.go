//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const topazBody = `{"model":"topaz-video-upscale","video_url":"https://cdn.example/src.mov"}`

func TestTopazEnvelope(t *testing.T) {
	req, err := ParseVideoTaskCreateEnvelope([]byte(topazBody))
	require.NoError(t, err)
	require.Empty(t, req.Prompt)
	require.Empty(t, req.PromptHash)
	require.Equal(t, topazBody, string(req.RawBody))
	for _, extra := range []string{`"prompt":""`, `"videos":[]`, `"duration":1`, `"measured_source_fps":"30"`, `"upscale_factor":2`, `"target_fps":null`, `"target_fps":"29.97"`, `"upscale_factor":"5"`, `"topaz_model":"nyx"`} {
		_, err := ParseVideoTaskCreateEnvelope([]byte(topazBody[:len(topazBody)-1] + "," + extra + "}"))
		require.Error(t, err, extra)
	}
	for _, url := range []string{"", "data:video/mp4;base64,QQ==", "http://localhost/", "http://10.0.0.1/a", "ftp://cdn.example/a", "https://u:p@cdn.example/a"} {
		_, err := ParseVideoTaskCreateEnvelope([]byte(`{"model":"topaz-video-upscale","video_url":"` + url + `"}`))
		require.Error(t, err, url)
	}
}

func topazMovie(width, height, scale, delta uint32) []byte {
	mvhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mvhd[12:], 1000)
	binary.BigEndian.PutUint32(mvhd[16:], 4001)
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[20:], 4001)
	binary.BigEndian.PutUint32(tkhd[76:], width<<16)
	binary.BigEndian.PutUint32(tkhd[80:], height<<16)
	mdhd := make([]byte, 32)
	mdhd[0] = 1
	binary.BigEndian.PutUint32(mdhd[20:], scale)
	binary.BigEndian.PutUint64(mdhd[24:], uint64(delta)*120)
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:], 1)
	binary.BigEndian.PutUint32(stts[8:], 120)
	binary.BigEndian.PutUint32(stts[12:], delta)
	handler := func(kind string) []byte { return testMP4Box("hdlr", append(make([]byte, 8), kind...)) }
	audio := testMP4Box("trak", testMP4Box("mdia", handler("soun")))
	media := append(handler("vide"), testMP4Box("mdhd", mdhd)...)
	media = append(media, testMP4Box("minf", testMP4Box("stbl", testMP4Box("stts", stts)))...)
	video := testMP4Box("trak", append(testMP4Box("tkhd", tkhd), testMP4Box("mdia", media)...))
	return testMP4Box("moov", bytes.Join([][]byte{testMP4Box("mvhd", mvhd), audio, video}, nil))
}

func topazService(movie []byte) (*VideoTaskService, *Account, *fakeVideoTaskPricingResolver) {
	account := &Account{ID: 99, Platform: PlatformOpenAI, Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterCangyuanReferenceURLs, "api_key": "test"}}
	selector := &fakeVideoTaskSelector{selection: &AccountSelectionResult{Account: account}}
	lookup := &fakeVideoTaskAccountStore{accounts: map[int64]*Account{99: account}}
	svc := newVideoTaskServiceForTest(newFakeVideoTaskRepository(nil), lookup, selector, NewAccountVideoTaskProvider(nil, nil), nil)
	pricing := &ChannelModelPricing{Models: []string{TopazVideoModel}, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(123), VideoDefaultSeconds: testPtrInt(15)}
	for i, label := range []string{"720p", "1080p", "gt1080p", "720p-hf", "1080p-hf", "gt1080p-hf"} {
		pricing.Intervals = append(pricing.Intervals, PricingInterval{TierLabel: label, VideoPricePerSecond: testPtrFloat64(float64(i + 1))})
	}
	resolver := &fakeVideoTaskPricingResolver{selection: VideoTaskPricingSelection{Pricing: pricing, BillingModel: "topaz-video-upscale", RateMultiplier: 0.5, AccountRateMultiplier: 1.25}}
	svc.pricingResolver = resolver
	store := &fakeTopazSourceStore{url: "https://signed.example/source"}
	svc.topazSourceStore = func(context.Context) TopazSourceStore { return store }
	svc.openReferenceVideo = func(context.Context, *Account, string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(movie)), nil
	}
	return svc, account, resolver
}

type fakeTopazSourceStore struct {
	data                []byte
	url                 string
	saveCalls, urlCalls int
	urlErr              error
}

func (s *fakeTopazSourceStore) SaveTopazSource(_ context.Context, body io.ReadSeeker) (string, error) {
	s.saveCalls++
	s.data, _ = io.ReadAll(body)
	return "private-source-ref", nil
}

func (s *fakeTopazSourceStore) TopazSourceURL(_ context.Context, ref string) (string, error) {
	s.urlCalls++
	if ref != "private-source-ref" {
		return "", fmt.Errorf("unexpected source ref %q", ref)
	}
	return fmt.Sprintf("%s?signature=%d", s.url, s.urlCalls), s.urlErr
}

func TestTopazEstimate(t *testing.T) {
	for _, tc := range []struct {
		w, h, scale, delta uint32
		factor, fps, tier  string
		price              float64
	}{
		{640, 360, 30000, 1001, "2", "source", "720p", 1},
		{721, 1280, 60000, 1001, "1", "30", "1080p", 2},
		{1920, 1081, 30, 1, "1", "source", "gt1080p", 3},
		{180, 320, 30, 1, "4", "48", "720p-hf", 4},
		{640, 360, 30001, 1000, "3", "source", "1080p-hf", 5},
		{1920, 1080, 25, 1, "2", "60", "gt1080p-hf", 6},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			svc, _, _ := topazService(topazMovie(tc.w, tc.h, tc.scale, tc.delta))
			body := fmt.Sprintf(`{"model":"topaz-video-upscale","video_url":"https://cdn.example/src.mov","upscale_factor":"%s","target_fps":"%s"}`, tc.factor, tc.fps)
			result, err := svc.Estimate(t.Context(), VideoTaskEstimateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(body)})
			require.NoError(t, err)
			require.LessOrEqual(t, len(tc.tier), 10, "usage_logs.video_resolution")
			require.Equal(t, tc.tier, gjson.GetBytes(result.ResponseBody, "effective.resolution").String())
			require.EqualValues(t, 5, gjson.GetBytes(result.ResponseBody, "effective.seconds").Int())
			require.Equal(t, tc.price, gjson.GetBytes(result.ResponseBody, "unit_price_usd").Float())
			require.Equal(t, tc.price*2.5, gjson.GetBytes(result.ResponseBody, "actual_cost_usd").Float())
			store := svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore)
			require.Zero(t, store.saveCalls)
			require.Zero(t, store.urlCalls)
		})
	}
}

func TestTopazRejectsMissingTierOrInvalidPricing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*VideoTaskPricingSelection)
	}{
		{"no pricing", func(s *VideoTaskPricingSelection) { s.Pricing = nil }},
		{"wildcard", func(s *VideoTaskPricingSelection) { s.Pricing.Models = []string{"*"} }},
		{"default only", func(s *VideoTaskPricingSelection) { s.Pricing.Intervals = nil }},
		{"other tiers only", func(s *VideoTaskPricingSelection) { s.Pricing.Intervals = s.Pricing.Intervals[1:] }},
		{"missing price", func(s *VideoTaskPricingSelection) { s.Pricing.Intervals[0].VideoPricePerSecond = nil }},
		{"zero price", func(s *VideoTaskPricingSelection) { s.Pricing.Intervals[0].VideoPricePerSecond = testPtrFloat64(0) }},
		{"negative price", func(s *VideoTaskPricingSelection) { s.Pricing.Intervals[0].VideoPricePerSecond = testPtrFloat64(-1) }},
		{"billing alias", func(s *VideoTaskPricingSelection) { s.BillingModel = "alias" }},
		{"per request", func(s *VideoTaskPricingSelection) { s.Pricing.BillingMode = BillingModePerRequest }},
		{"reference", func(s *VideoTaskPricingSelection) { s.Pricing.BillingMode = BillingModeVideoReference }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, resolver := topazService(topazMovie(640, 360, 30, 1))
			tc.change(&resolver.selection)
			key := videoTaskTestAPIKey()
			user := &User{ID: 7}
			_, err := svc.Estimate(t.Context(), VideoTaskEstimateParams{APIKey: key, User: user, Body: []byte(topazBody)})
			require.ErrorContains(t, err, "VIDEO_TASK_PRICING_INVALID_CONFIG")
			_, err = svc.Create(t.Context(), VideoTaskCreateParams{APIKey: key, User: user, Body: []byte(topazBody)})
			require.ErrorContains(t, err, "VIDEO_TASK_PRICING_INVALID_CONFIG")
			require.Empty(t, svc.repo.(*fakeVideoTaskRepository).tasks)
			require.Zero(t, svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore).saveCalls)
		})
	}
}

func TestTopazCreateAndRefundFailedTask(t *testing.T) {
	svc, _, resolver := topazService(topazMovie(640, 360, 30, 1))
	resolver.selection.AccountStatsPricing = &ChannelModelPricing{BillingMode: BillingModeVideo, Intervals: []PricingInterval{
		{TierLabel: "720p", VideoPricePerSecond: testPtrFloat64(0.2)},
	}}
	provider := &fakeVideoTaskProvider{
		createResult: &VideoProviderCreateResult{ProviderTaskID: "up", Status: VideoTaskStatusQueued, RawBody: []byte(`{"id":"up","status":"queued"}`)},
		fetchResult:  &VideoProviderFetchResult{Status: VideoTaskStatusFailed, ErrorMessage: "upscaling failed"},
	}
	svc.provider = provider
	charged := &VideoTaskSettlementSnapshot{State: VideoTaskSettlementCharged}
	billing := &videoTaskSettlementRepoStub{
		reserveResult: &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementReserved}},
		captureResult: &VideoTaskSettlementResult{Applied: true, Settlement: charged},
	}
	svc.settlement = &VideoTaskSettlementService{repo: billing, tasks: svc.repo}
	result, err := svc.Create(t.Context(), VideoTaskCreateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody)})
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"topaz-video-upscale","video_url":"https://signed.example/source?signature=1"}`, string(provider.createBody))
	require.Equal(t, []byte(topazBody), result.Task.RequestBody)
	store := svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore)
	require.Equal(t, topazMovie(640, 360, 30, 1), store.data)
	require.Equal(t, 1, store.saveCalls)
	require.Equal(t, 1, store.urlCalls)
	requestMetadata, _ := videoTaskMetadataMap(result.Task.Metadata["request_metadata"])
	require.Equal(t, "private-source-ref", requestMetadata["topaz_source_ref"])
	require.NotContains(t, string(result.Task.RequestBody), "signed.example")
	require.Equal(t, 123.0, *resolver.selection.Pricing.VideoPricePerSecond)
	quote, ok := videoTaskQuoteFromMetadata(result.Task.Metadata)
	require.True(t, ok)
	require.Equal(t, VideoTaskEffectiveParams{Seconds: 5, Resolution: "720p", VideoCount: 1}, quote.Effective)
	require.Equal(t, 2.5, quote.ActualCostUSD)
	require.Equal(t, 1.0, quote.AccountBaseCostUSD)
	require.Equal(t, 1.25, quote.AccountCostUSD)

	charged.PublicTaskID = result.Task.PublicTaskID
	refunds := &reconcileSettlementRepositoryFake{snapshot: charged}
	svc.settlement = &VideoTaskSettlementService{repo: refunds, tasks: svc.repo}
	for range 2 {
		failed, err := svc.Fetch(t.Context(), VideoTaskFetchParams{PublicTaskID: result.Task.PublicTaskID, UserID: 7})
		require.NoError(t, err)
		require.Equal(t, VideoTaskStatusFailed, failed.Task.Status)
	}
	require.Equal(t, VideoTaskSettlementRefunded, charged.State)
	require.Equal(t, 1, refunds.appliedRefunds)
}

func TestTopazRetryUsesStoredQuoteAndOriginalBody(t *testing.T) {
	for _, adapter := range []string{VideoAdapterCangyuanReferenceURLs, VideoAdapterMegaAi} {
		t.Run(adapter, func(t *testing.T) {
			svc, account, _ := topazService(topazMovie(640, 360, 30, 1))
			provider := &fakeVideoTaskProvider{createResult: &VideoProviderCreateResult{ProviderTaskID: "up", Status: VideoTaskStatusQueued, RawBody: []byte(`{"id":"up","status":"queued"}`)}}
			svc.provider = provider
			billing := &videoTaskSettlementRepoStub{reserveErr: context.DeadlineExceeded}
			svc.settlement = &VideoTaskSettlementService{repo: billing, tasks: svc.repo}
			params := VideoTaskCreateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody), IdempotencyKey: "topaz-retry"}
			_, err := svc.Create(t.Context(), params)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			svc.openReferenceVideo = nil
			billing.reserveErr = nil
			billing.getErr = ErrVideoTaskSettlementNotFound
			billing.reserveResult = &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementReserved}}
			billing.captureResult = &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementCharged}}
			account.Credentials[VideoAdapterMetadataKey] = adapter
			result, err := svc.Create(t.Context(), params)
			if adapter != VideoAdapterCangyuanReferenceURLs {
				require.ErrorIs(t, err, ErrVideoTaskAccountUnavailable)
				require.Empty(t, provider.createBody)
				require.NotNil(t, billing.failCommand)
				require.Equal(t, billing.reserveCommand.PublicTaskID, billing.failCommand.PublicTaskID)
				return
			}
			require.NoError(t, err)
			require.Equal(t, VideoTaskStatusQueued, result.Task.Status)
			require.JSONEq(t, fmt.Sprintf(`{"model":"topaz-video-upscale","video_url":"https://signed.example/source?signature=%d"}`, svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore).urlCalls), string(provider.createBody))
			require.Equal(t, 2.5, billing.reserveCommand.ActualCostUSD)
			require.Equal(t, 1, svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore).saveCalls)
			require.Equal(t, 2, svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore).urlCalls)
		})
	}
}

func TestTopazRejectsCreateWithoutStoreAndReleasesWhenSigningRetryFails(t *testing.T) {
	svc, _, _ := topazService(topazMovie(640, 360, 30, 1))
	provider := &fakeVideoTaskProvider{createResult: &VideoProviderCreateResult{ProviderTaskID: "up", Status: VideoTaskStatusQueued, RawBody: []byte(`{"id":"up","status":"queued"}`)}}
	svc.provider = provider
	store := svc.topazSourceStore(t.Context()).(*fakeTopazSourceStore)
	svc.topazSourceStore = nil
	_, err := svc.Create(t.Context(), VideoTaskCreateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody)})
	require.ErrorIs(t, err, ErrVideoTaskAccountUnavailable)
	require.Zero(t, provider.createCalls)
	svc.topazSourceStore = func(context.Context) TopazSourceStore { return store }
	billing := &videoTaskSettlementRepoStub{reserveErr: context.DeadlineExceeded}
	svc.settlement = &VideoTaskSettlementService{repo: billing, tasks: svc.repo}
	params := VideoTaskCreateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody), IdempotencyKey: "topaz-sign-fail"}
	_, err = svc.Create(t.Context(), params)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	store.urlErr = errors.New("signing unavailable")
	billing.reserveErr = nil
	billing.getErr = ErrVideoTaskSettlementNotFound
	billing.reserveResult = &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementReserved}}
	_, err = svc.Create(t.Context(), params)
	require.ErrorContains(t, err, "temporary source link could not be created")
	require.NotNil(t, billing.failCommand)
	require.Zero(t, provider.createCalls)
}

func TestTopazEstimateRejectsInvalidRoutes(t *testing.T) {
	svc, account, resolver := topazService(topazMovie(640, 360, 30, 1))
	params := VideoTaskEstimateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody)}
	offer := &ExclusiveMediaOffer{
		SalesGroup:  &Group{ID: 12, Platform: PlatformOpenAI, IsExclusive: true, AllowVideoGeneration: true},
		SourceGroup: params.APIKey.Group, SalesChannelID: 70, SourceChannelID: 71,
		SourceChannel: &Channel{ID: 71, Status: StatusActive},
		PublicModel:   TopazVideoModel, SourceModel: TopazVideoModel, SourcePricing: resolver.selection.Pricing,
		Pricing: &ChannelModelPricing{Platform: PlatformOpenAI, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(0.01)},
	}
	_, err := svc.Estimate(WithExclusiveMediaOffer(t.Context(), offer), params)
	require.ErrorIs(t, err, ErrExclusiveMediaUnavailable)

	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, PublicModel: "alias"})
	_, err = svc.Estimate(ctx, params)
	require.ErrorContains(t, err, "without a model alias")

	account.Credentials["model_mapping"] = map[string]any{TopazVideoModel: "alias", "alias": TopazVideoModel}
	_, err = svc.Estimate(t.Context(), params)
	require.ErrorContains(t, err, "without a model alias")
	alias := params
	alias.Body = []byte(`{"model":"alias","prompt":"test"}`)
	resolver.selection.BillingModel = "alias"
	_, err = svc.Estimate(t.Context(), alias)
	require.ErrorContains(t, err, "without a model alias")

	delete(account.Credentials, "model_mapping")
	resolver.selection.BillingModel = TopazVideoModel
	account.Credentials[VideoAdapterMetadataKey] = VideoAdapterMegaAi
	_, err = svc.Estimate(t.Context(), params)
	require.ErrorIs(t, err, ErrVideoTaskAccountUnavailable)
}

func TestTopazUnreadableSourceCannotUseDefaultPrice(t *testing.T) {
	svc, _, _ := topazService([]byte("not a movie"))
	_, err := svc.Estimate(t.Context(), VideoTaskEstimateParams{APIKey: videoTaskTestAPIKey(), User: &User{ID: 7}, Body: []byte(topazBody)})
	require.ErrorContains(t, err, "VIDEO_TASK_REFERENCE_DURATION_UNREADABLE")
}

func TestTopazProbePreservesURL(t *testing.T) {
	const src = "https://example.org/clip/"
	up := &openAIDurationHTTPUpstreamSequence{responses: []*http.Response{{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}}}
	svc := &OpenAIGatewayService{httpUpstream: up}
	stream, err := svc.openVideoReferenceURL(t.Context(), &Account{}, src)
	require.NoError(t, err)
	defer stream.Close()
	require.Equal(t, src, up.lastReq.URL.String())
}

func TestTopazRejectsMovieShorterThanPresentation(t *testing.T) {
	data := topazMovie(640, 360, 30, 1)
	i := bytes.Index(data, []byte("mvhd"))
	require.Positive(t, i)
	binary.BigEndian.PutUint32(data[i+4+16:], 1000)
	_, err := readTopazSource(bytes.NewReader(data))
	require.ErrorContains(t, err, "track duration")
}

func TestTopazSourceIsBounded(t *testing.T) {
	reader, writer := &topazRepeatingReader{}, &topazCountingWriter{}
	require.Error(t, copyTopazSource(writer, reader))
	require.EqualValues(t, topazSourceMaxBytes+1, writer.n)
	require.EqualValues(t, topazSourceMaxBytes+1, reader.n)
}

type topazRepeatingReader struct{ n int64 }

func (r *topazRepeatingReader) Read(p []byte) (int, error) {
	r.n += int64(len(p))
	return len(p), nil
}

type topazCountingWriter struct{ n int64 }

func (w *topazCountingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

type testTopazPrivateStore struct {
	recordingStorage
	fakeTopazSourceStore
}

func TestTopazPrivateStorageWiring(t *testing.T) {
	settings, repo, _ := newImageStorageFixture(t, config.ImageStorageConfig{Enabled: true, Bucket: "media", Prefix: "images/", AccessKeyID: "fixture", SecretAccessKey: "fixture"})
	settings.factory = func(context.Context, *config.ImageStorageConfig) (ImageStorage, error) {
		return &testTopazPrivateStore{}, nil
	}
	svc := NewVideoTaskService(nil, nil, &OpenAIGatewayService{}, nil, settings)
	require.NotNil(t, svc.topazSourceStore(t.Context()))
	seedBackupS3(t, repo, BackupS3Config{Bucket: "media", Prefix: "images/backups/"})
	require.Nil(t, svc.topazSourceStore(t.Context()))
	settings.fallback.Bucket = "separate"
	settings.fallback.PublicBaseURL = "https://cdn.example"
	require.Nil(t, svc.topazSourceStore(t.Context()))
	settings.fallback.PublicBaseURL = ""
	settings.fallback.Enabled = false
	require.Nil(t, svc.topazSourceStore(t.Context()))
}
