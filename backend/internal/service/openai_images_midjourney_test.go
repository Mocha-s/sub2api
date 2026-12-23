//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMidjourneyModelFamily(t *testing.T) {
	for _, m := range []string{"midjourney", "Midjourney-全系列", "Midjourney v6", "Midjourney v6.1", "Midjourney v7", "Midjourney v8.1", "Midjourney v8.2", "Midjourney v9", "midjourney-v8.1", "mj2-midjourney", "MJ2-midjourney-blend", "gpt-image-mj", " GPT-IMAGE-MJ "} {
		require.True(t, isMidjourneyImageGenerationModel(m), m)
		require.True(t, isOpenAIImageGenerationModel(m), m)
	}
	require.False(t, IsGPTImageGenerationModel("gpt-image-mj"))
	require.True(t, IsGPTImageGenerationModel("gpt-image-2"))
	require.False(t, isMidjourneyImageGenerationModel("mj2"))
	require.False(t, isMidjourneyImageGenerationModel("gpt-image-mjx"))
}

func TestMidjourneyTierCandidates(t *testing.T) {
	cases := []struct {
		body string
		want []string
	}{
		{`{"model":"midjourney","prompt":"cat","speed":"Fast"}`, []string{"fast"}},
		{`{"model":"midjourney","prompt":"cat --turbo"}`, []string{"turbo"}},
		{`{"model":"Midjourney-v8.1","prompt":"cat","hd":false}`, []string{"sd"}},
		{`{"model":"Midjourney-全系列","prompt":"up","operation":"upscale","hd":true}`, []string{"upscale", "hd"}},
		{`{"model":"gpt-image-mj","prompt":"x","mj_operation":"blend","mj":{"hd":true}}`, []string{"blend", "hd"}},
		{`{"model":"midjourney","prompt":"cat","operation":"imagine"}`, nil},
		{`{"model":"midjourney","prompt":"cat --fastlane"}`, nil},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, midjourneyTierCandidatesFromJSON([]byte(tc.body)), tc.body)
	}
}

func TestMidjourneyNativeSubmitAndFetchUseBoundProtocolPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{ID: 73, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "secret", "base_url": "https://mj.example.test/v1"}}
	createBody := []byte(`{"botType":"MID_JOURNEY","prompt":"cat","speed":"fast"}`)
	var boundTask string
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{mjResp(200, `{"code":1,"description":"提交成功","properties":{},"result":1320098173412546}`)}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/mj/submit/imagine", bytes.NewReader(createBody))
	c.Request.Header.Set("Content-Type", "application/json")
	ctx := WithMidjourneyNativeTaskBinder(context.Background(), func(id string) error {
		boundTask = id
		return nil
	})
	result, err := svc.ForwardGrokMedia(ctx, c, account, GrokMediaEndpointMJImagine, "", createBody, "application/json")
	require.NoError(t, err)
	require.Equal(t, "1320098173412546", boundTask)
	require.Equal(t, boundTask, result.ResponseID)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, []string{"fast"}, result.ImageBillingTierCandidates)
	require.Equal(t, http.MethodPost, upstream.reqs[0].Method)
	require.Equal(t, "https://mj.example.test/mj/submit/imagine", upstream.reqs[0].URL.String())
	require.Equal(t, "Bearer secret", upstream.reqs[0].Header.Get("Authorization"))
	require.Equal(t, createBody, upstream.bodies[0])

	fetchUpstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{mjResp(200, `{"id":"1320098173412546","status":"IN_PROGRESS","isCompleted":false,"progress":"45%"}`)}}
	svc.httpUpstream = fetchUpstream
	fetchRec := httptest.NewRecorder()
	fetchContext, _ := gin.CreateTestContext(fetchRec)
	fetchContext.Request = httptest.NewRequest(http.MethodGet, "/mj/task/1320098173412546/fetch", nil)
	_, err = svc.ForwardGrokMedia(context.Background(), fetchContext, account, GrokMediaEndpointMJTaskFetch, boundTask, nil, "")
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, fetchUpstream.reqs[0].Method)
	require.Equal(t, "https://mj.example.test/mj/task/1320098173412546/fetch", fetchUpstream.reqs[0].URL.String())
	require.Empty(t, fetchUpstream.bodies[0])
}

func TestMidjourneyNativeSubmitFailsClosedWhenTaskBindingFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{ID: 73, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "secret", "base_url": "https://mj.example.test/v1"}}
	body := []byte(`{"botType":"MID_JOURNEY","prompt":"cat"}`)
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		mjResp(200, `{"code":1,"description":"提交成功","properties":{},"result":1320098173412546}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/mj/submit/imagine", bytes.NewReader(body))
	bindAttempts := 0
	ctx := WithMidjourneyNativeTaskBinder(context.Background(), func(string) error {
		bindAttempts++
		return errors.New("cache unavailable")
	})
	result, err := svc.ForwardGrokMedia(ctx, c, account, GrokMediaEndpointMJImagine, "", body, "application/json")
	require.Nil(t, result)
	var bindingErr *MidjourneyNativeTaskBindingError
	require.ErrorAs(t, err, &bindingErr)
	require.Equal(t, "1320098173412546", bindingErr.TaskID)
	require.Equal(t, 2, bindAttempts)
	require.Len(t, upstream.reqs, 1, "accepted upstream work must not be retried on another account")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "midjourney_task_binding_failed", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	require.NotContains(t, rec.Body.String(), bindingErr.TaskID)
	events, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	require.Equal(t, "midjourney_native_task_binding_failed", events.([]*OpsUpstreamErrorEvent)[0].Kind)
	require.Contains(t, events.([]*OpsUpstreamErrorEvent)[0].Message, bindingErr.TaskID)
}

func TestParseMidjourneyRequestSetsTiers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"midjourney","prompt":"cat","speed":"fast","async":true}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.Equal(t, []string{"fast"}, parsed.MidjourneyTierCandidates)
	stripped, err := stripMidjourneyClientAsync(body, "application/json")
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(stripped, "async").Exists())

	gpt := []byte(`{"model":"gpt-image-2","prompt":"cat","async":true}`)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(gpt))
	c.Request.Header.Set("Content-Type", "application/json")
	parsed, err = (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, gpt)
	require.NoError(t, err)
	require.Nil(t, parsed.MidjourneyTierCandidates)
}

func TestIsAsyncMidjourneyImageRequest(t *testing.T) {
	require.True(t, IsAsyncMidjourneyImageRequest("application/json", []byte(`{"model":"midjourney","prompt":"cat","async":true}`)))
	require.True(t, IsAsyncMidjourneyImageRequest("application/json", []byte(`{"model":"midjourney-niji8","prompt":"cat","async":true}`)))
	require.False(t, IsAsyncMidjourneyImageRequest("application/json", []byte(`{"model":"midjourney","prompt":"cat","async":false}`)))
	require.False(t, IsAsyncMidjourneyImageRequest("multipart/form-data; boundary=x", []byte(`{"model":"midjourney","async":true}`)))
	require.False(t, IsAsyncMidjourneyImageRequest("application/json", []byte(`{"model":"gpt-image-2","async":true}`)))
}

func TestResolveImageChannelTier(t *testing.T) {
	price := func(v float64) *float64 { return &v }
	resolved := &ResolvedPricing{RequestTiers: []PricingInterval{
		{TierLabel: "fast", PerRequestPrice: price(0.49)},
		{TierLabel: "Turbo", PerRequestPrice: price(0.59)},
		{TierLabel: "upscale"}, // 无价格的档位不算匹配
	}}
	require.Equal(t, "turbo", resolveImageChannelTier(resolved, "2K", []string{"turbo"}))
	require.Equal(t, "fast", resolveImageChannelTier(resolved, "2K", []string{"upscale", "fast"}))
	require.Equal(t, "2K", resolveImageChannelTier(resolved, "2K", []string{"relax"}))
	require.Equal(t, "2K", resolveImageChannelTier(resolved, "2K", nil))
	require.Equal(t, "2K", resolveImageChannelTier(nil, "2K", []string{"fast"}))
}

func TestMidjourneyAsyncPollEnabled(t *testing.T) {
	cy := &Account{Credentials: map[string]any{"base_url": "https://direct-api.cangyuansuanli.cn"}}
	require.True(t, midjourneyAsyncPollEnabled(cy, "mj2-midjourney"))
	require.False(t, midjourneyAsyncPollEnabled(cy, "gpt-image-2"))
	cy.Credentials["image_task_mode"] = "sync"
	require.False(t, midjourneyAsyncPollEnabled(cy, "midjourney"))
	other := &Account{Credentials: map[string]any{"base_url": "https://www.aicost.me", "image_task_mode": "async_poll"}}
	require.True(t, midjourneyAsyncPollEnabled(other, "midjourney"))
	require.False(t, midjourneyAsyncPollEnabled(&Account{Credentials: map[string]any{"base_url": "https://www.aicost.me"}}, "midjourney"))
}

func TestForwardMidjourneyCangyuanAsyncPolls(t *testing.T) {
	gin.SetMode(gin.TestMode)
	defer func(i, d time.Duration) { midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout = i, d }(midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout)
	midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout = time.Millisecond, time.Second

	jsonResp := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		jsonResp(`{"id":"task_1","object":"image.generation","status":"queued"}`),
		jsonResp(`{"id":"task_1","status":"in_progress","progress":"40%"}`),
		jsonResp(`{"id":"task_1","status":"completed","data":[{"url":"https://r/1.png"},{"url":"https://r/2.png"},{"url":"https://r/3.png"},{"url":"https://r/4.png"}]}`),
	}}
	body := []byte(`{"model":"midjourney","prompt":"cat","speed":"fast"}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k", "base_url": "https://ai.cangyuansuanli.cn"}}

	clientBody := []byte(`{"model":"midjourney","prompt":"cat","speed":"fast","async":false}`)
	result, err := svc.ForwardImages(c.Request.Context(), c, account, clientBody, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, 4, result.DeliveredImageCount)
	require.True(t, gjson.GetBytes(upstream.bodies[0], "async").Bool())
	require.Equal(t, http.MethodGet, upstream.reqs[1].Method)
	require.Equal(t, "https://ai.cangyuansuanli.cn/v1/images/generations/task_1", upstream.reqs[1].URL.String())
	require.Equal(t, "Bearer k", upstream.reqs[1].Header.Get("Authorization"))
	require.Equal(t, 4, len(gjson.GetBytes(rec.Body.Bytes(), "data").Array()))
}

func TestForwardMidjourneyCangyuanAsyncFailedIsNotFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	defer func(i time.Duration) { midjourneyAsyncPollInterval = i }(midjourneyAsyncPollInterval)
	midjourneyAsyncPollInterval = time.Millisecond
	jsonResp := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		jsonResp(`{"id":"task_2","status":"queued"}`),
		jsonResp(`{"id":"task_2","status":"failed","error":{"message":"banned prompt"}}`),
	}}
	body := []byte(`{"model":"mj2-midjourney","prompt":"cat"}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k", "base_url": "https://ai.cangyuansuanli.cn"}}

	result, err := svc.ForwardImages(c.Request.Context(), c, account, parsed.Body, parsed, "")
	require.Nil(t, result) // 上游明确失败会退款，本站不计费
	var upstreamErr *OpenAIImagesUpstreamError
	require.ErrorAs(t, err, &upstreamErr)
	require.Contains(t, upstreamErr.Message, "banned prompt")
	require.Equal(t, "midjourney_task_failed", upstreamErr.Code)
	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
}

// runMidjourneyAsync 用给定的上游响应序列跑一次苍元 MJ 生成请求。
func runMidjourneyAsync(t *testing.T, timeout time.Duration, responses ...*http.Response) (*OpenAIForwardResult, error, *gin.Context, *httptest.ResponseRecorder, *httpUpstreamSequenceRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	oldInterval, oldTimeout := midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout
	t.Cleanup(func() { midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout = oldInterval, oldTimeout })
	midjourneyAsyncPollInterval, midjourneyAsyncPollTimeout = time.Millisecond, timeout
	upstream := &httpUpstreamSequenceRecorder{responses: responses}
	body := []byte(`{"model":"midjourney","prompt":"cat"}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k", "base_url": "https://ai.cangyuansuanli.cn", "user_agent": "mj-test-ua"}}
	result, err := svc.ForwardImages(c.Request.Context(), c, account, body, parsed, "")
	return result, err, c, rec, upstream
}

// requireMidjourneyUnresolved 检查"结局未知"的统一口径：不计费、不进健康熔断、留对账记录。
func requireMidjourneyUnresolved(t *testing.T, result *OpenAIForwardResult, err error, c *gin.Context, taskID string) {
	t.Helper()
	require.Nil(t, result)
	var unresolved *midjourneyTaskUnresolvedError
	require.ErrorAs(t, err, &unresolved)
	if taskID == "unknown" {
		require.Empty(t, unresolved.TaskID)
	} else {
		require.Equal(t, taskID, unresolved.TaskID)
	}
	var imageErr *OpenAIImagesUpstreamError
	require.False(t, errors.As(err, &imageErr), "must not reach the API-key health breaker")
	v, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events := v.([]*OpsUpstreamErrorEvent)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.Equal(t, "midjourney_task_unresolved", last.Kind)
	require.Contains(t, last.Message, taskID)
}

func mjResp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestForwardMidjourneyAsyncSafetyCapIsUnresolved(t *testing.T) {
	// 序列最后一个响应会被重复返回，每次都要新 Body
	upstream := []*http.Response{mjResp(200, `{"id":"task_t","status":"queued"}`)}
	for i := 0; i < 200; i++ {
		upstream = append(upstream, mjResp(200, `{"id":"task_t","status":"in_progress"}`))
	}
	result, err, c, rec, _ := runMidjourneyAsync(t, 30*time.Millisecond, upstream...)
	requireMidjourneyUnresolved(t, result, err, c, "task_t")
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.NotContains(t, rec.Body.String(), "task_t") // 任务号不对客户端暴露
}

func TestForwardMidjourneyAsyncPoll429IsTransient(t *testing.T) {
	result, err, _, _, upstream := runMidjourneyAsync(t, time.Second,
		mjResp(200, `{"id":"task_r","status":"queued"}`),
		mjResp(http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`),
		mjResp(200, `{"id":"task_r","status":"completed","data":[{"url":"https://r/1.png"}]}`),
	)
	require.NoError(t, err)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, 1, result.DeliveredImageCount)
	require.Equal(t, "mj-test-ua", upstream.reqs[1].Header.Get("User-Agent"))
}

func TestForwardMidjourneyAsyncPoll401IsUnresolved(t *testing.T) {
	result, err, c, rec, _ := runMidjourneyAsync(t, time.Second,
		mjResp(200, `{"id":"task_u","status":"queued"}`),
		mjResp(http.StatusUnauthorized, `{"error":{"message":"bad token"}}`),
	)
	requireMidjourneyUnresolved(t, result, err, c, "task_u")
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestForwardMidjourneyAsyncReceiptWithoutTaskIDIsNotBilled(t *testing.T) {
	result, err, c, rec, _ := runMidjourneyAsync(t, time.Second, mjResp(200, `{"status":"queued"}`))
	requireMidjourneyUnresolved(t, result, err, c, "unknown")
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestForwardMidjourneyTextOnlyResultCountsAsDelivered(t *testing.T) {
	result, err, _, _, _ := runMidjourneyAsync(t, time.Second,
		mjResp(200, `{"id":"task_d","status":"queued"}`),
		mjResp(200, `{"id":"task_d","status":"completed","data":[{"url":"","revised_prompt":"a cat"}]}`),
	)
	require.NoError(t, err)
	require.Equal(t, 1, result.ImageCount)
	require.GreaterOrEqual(t, result.DeliveredImageCount, 1)
}

func TestForwardMidjourneyStreamOnBridgedAccountIsRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamSequenceRecorder{}
	body := []byte(`{"model":"midjourney","prompt":"cat","stream":true}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k", "base_url": "https://ai.cangyuansuanli.cn"}}
	result, err := svc.ForwardImages(c.Request.Context(), c, account, body, parsed, "")
	require.Nil(t, result)
	var upstreamErr *OpenAIImagesUpstreamError
	require.ErrorAs(t, err, &upstreamErr)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "midjourney_stream_unsupported", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	require.Empty(t, upstream.reqs)
}

func TestCalculateOpenAIImageCostUsesMidjourneyTier(t *testing.T) {
	groupID := int64(77)
	model := "midjourney"
	resolver := newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 0.10)
	cache := resolver.channelService.cache.Load().(*channelCache)
	pricing := cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}]
	pricing.BillingMode = BillingModePerRequest
	fast, hd := 0.30, 0.50
	pricing.Intervals = []PricingInterval{{TierLabel: "fast", PerRequestPrice: &fast}, {TierLabel: "hd", PerRequestPrice: &hd}}
	apiKey := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID}}
	svc := &OpenAIGatewayService{billingService: resolver.billingService, resolver: resolver}
	cost := func(candidates []string) float64 {
		c := svc.calculateOpenAIImageCost(context.Background(), model, apiKey,
			&OpenAIForwardResult{ImageCount: 1, ImageSize: "2K", ImageBillingTierCandidates: candidates}, 1)
		require.NotNil(t, c)
		return c.TotalCost
	}
	require.InDelta(t, 0.30, cost([]string{"fast"}), 1e-12)
	require.InDelta(t, 0.50, cost([]string{"hd"}), 1e-12)
	require.InDelta(t, 0.10, cost(nil), 1e-12)
}

// Cangyuan Midjourney references are sent on generations using its native images string array.
func TestForwardMidjourneyReferencesUseCangyuanImagineContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	defer func(i time.Duration) { midjourneyAsyncPollInterval = i }(midjourneyAsyncPollInterval)
	midjourneyAsyncPollInterval = time.Millisecond
	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBuf.Bytes())
	body := []byte(`{"model":"midjourney","prompt":"blend","async":false,"images":[{"image_url":"` + dataURL + `"}]}`)
	resp := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		resp(http.StatusOK, `{"id":"task_3","status":"queued"}`),
		resp(http.StatusOK, `{"id":"task_3","status":"completed","data":[{"url":"https://r/1.png"}]}`),
	}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesEditsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k", "base_url": "https://ai.cangyuansuanli.cn"}}

	result, err := svc.ForwardImages(c.Request.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.DeliveredImageCount)
	require.Len(t, upstream.reqs, 2)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/generations", upstream.reqs[0].URL.String())
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/generations/task_3", upstream.reqs[1].URL.String())
	require.Equal(t, "application/json", upstream.reqs[0].Header.Get("Content-Type"))
	require.True(t, gjson.GetBytes(upstream.bodies[0], "async").Bool())
	require.Equal(t, dataURL, gjson.GetBytes(upstream.bodies[0], "images.0").String())
	require.Equal(t, "midjourney", gjson.GetBytes(upstream.bodies[0], "model").String())
}
