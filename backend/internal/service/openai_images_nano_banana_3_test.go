//go:build unit

package service

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const banana3Input = "data:image/png;base64," + fixtureGeminiPixel

func TestNanoBanana3RejectsInvalidInput(t *testing.T) {
	svc := newOpenAIImagesTestService(nil)
	otherGemini := []byte(`{"model":"gemini-nano-banana-2.1","prompt":"edit","layer":true}`)
	c, _ := newOpenAIImagesTestContext(t, otherGemini)
	_, err := svc.ParseOpenAIImagesRequest(c, otherGemini)
	require.ErrorContains(t, err, "only with Nano Banana 3")
	for _, tc := range []struct{ options, field string }{
		{`"layer":true`, "image"},
		{`"layer":"true"`, "layer"},
		{`"layer":null`, "layer"},
		{`"layer":true,"layer_max_count":0`, "layer_max_count"},
		{`"layer":true,"layer_max_count":7`, "layer_max_count"},
		{`"layer":true,"layer_max_count":3.5`, "layer_max_count"},
		{`"layer":true,"layer_max_count":"4"`, "layer_max_count"},
		{`"layer":true,"n":2`, "n must be 1"},
		{`"layer":true,"n":1.5`, "n must be 1"},
		{`"n":2`, "n must be 1"},
		{`"n":1.5`, "n must be 1"},
		{`"images":[` + strings.Repeat(`"ref",`, 14) + `"ref"]`, "14"},
	} {
		t.Run(tc.options, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":"[yu]gemini-nano-banana-3","prompt":"edit",%s}`, tc.options))
			c, _ := newOpenAIImagesTestContext(t, body)
			_, err := svc.ParseOpenAIImagesRequest(c, body)
			require.ErrorContains(t, err, tc.field)
		})
	}
}
func TestNanoBanana3AspectRatiosAndResolutionAreForwardedExactly(t *testing.T) {
	ratios := []string{"1:1", "1:4", "1:8", "2:3", "3:2", "3:4", "4:1", "4:3", "4:5", "5:4", "8:1", "9:16", "16:9", "21:9"}
	for _, ratio := range ratios {
		body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"draw","size":%q}`, ratio))
		c, _ := newOpenAIImagesTestContext(t, body)
		parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err, ratio)
		upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
		require.NoError(t, err, ratio)
		require.Equal(t, ratio, gjsonString(upstream, "generationConfig.imageConfig.aspectRatio"), ratio)
	}
	for _, size := range []string{"1K", "2K", "4K", "8K"} {
		body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"draw","size":"16:9","quality":%q}`, strings.ToLower(size)))
		c, _ := newOpenAIImagesTestContext(t, body)
		parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
		require.NoError(t, err)
		require.Equal(t, size, gjsonString(upstream, "generationConfig.imageConfig.imageSize"))
		require.Equal(t, "16:9", gjsonString(upstream, "generationConfig.imageConfig.aspectRatio"))
	}
	body := []byte(`{"model":"gemini-nano-banana-3","prompt":"draw","size":"auto"}`)
	c, _ := newOpenAIImagesTestContext(t, body)
	parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(upstream, "generationConfig.imageConfig.aspectRatio").Exists())
}

func TestNanoBanana3LayerAndTransparentOptionsBuildNativeRequest(t *testing.T) {
	for _, count := range []int{1, 2, 3, 4, 5, 6} {
		for _, background := range []struct {
			value, expected string
		}{{"auto", "AUTO"}, {"opaque", "OPAQUE"}, {"transparent", "TRANSPARENT"}} {
			body := []byte(fmt.Sprintf(`{"model":"nanobanana3","prompt":"keep this wording","layer":true,"layer_max_count":%d,"background":%q,"images":[%q]}`, count, background.value, banana3Input))
			c, _ := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = openAIImagesEditsEndpoint
			parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			require.True(t, parsed.Layer)
			require.Equal(t, count, parsed.LayerMaxCount)
			upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
			require.NoError(t, err)
			require.Equal(t, background.expected, gjsonString(upstream, "generationConfig.imageConfig.background"))
			require.Equal(t, fixtureGeminiPixel, gjsonString(upstream, "contents.0.parts.1.inlineData.data"))
			prompt := gjsonString(upstream, "contents.0.parts.0.text")
			require.Contains(t, prompt, "keep this wording")
			require.Contains(t, prompt, fmt.Sprintf("no more than %d", count))
			if count == 1 {
				require.Contains(t, prompt, "complete composition as one")
			} else {
				require.Contains(t, prompt, "bottom-to-top order")
			}
			require.NotContains(t, string(upstream), "layer_max_count")
		}
	}
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit","layer_max_count":2,"images":[%q]}`, banana3Input))
	c, _ := newOpenAIImagesTestContext(t, body)
	parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.False(t, parsed.Layer)
	require.Equal(t, 2, parsed.LayerMaxCount)
}

func TestNanoBanana3LayerDefaultAndMultipleSourceImages(t *testing.T) {
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"split the scene","layer":true,"images":[%q,%q]}`, banana3Input, banana3Input))
	c, _ := newOpenAIImagesTestContext(t, body)
	parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.True(t, parsed.Layer)
	require.Equal(t, 4, parsed.LayerMaxCount)
	require.Equal(t, 4, parsed.InflightReservationUnits())
	require.Len(t, parsed.InputImageURLs, 2)
}

func TestImageInflightReservationUsesMaximumPossibleLayerCount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request OpenAIImagesRequest
		want    int
	}{
		{name: "ordinary image", request: OpenAIImagesRequest{N: 1}, want: 1},
		{name: "layer maximum", request: OpenAIImagesRequest{N: 1, Layer: true, LayerMaxCount: 4}, want: 4},
		{name: "custom layer maximum", request: OpenAIImagesRequest{N: 1, Layer: true, LayerMaxCount: 6}, want: 6},
		{name: "at least requested count", request: OpenAIImagesRequest{N: 2, Layer: true, LayerMaxCount: 1}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.request.InflightReservationUnits())
		})
	}
}

func TestNanoBanana3AcceptsFourteenReferencesAndRejectsFifteen(t *testing.T) {
	for _, count := range []int{1, 14} {
		refs := make([]string, count)
		for index := range refs {
			refs[index] = fmt.Sprintf("%q", banana3Input)
		}
		body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit","images":[%s]}`, strings.Join(refs, ",")))
		c, _ := newOpenAIImagesTestContext(t, body)
		parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		require.Len(t, parsed.InputImageURLs, count)
		upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
		require.NoError(t, err)
		require.Len(t, gjson.GetBytes(upstream, "contents.0.parts").Array(), count+1)
	}
	refs := make([]string, 15)
	for index := range refs {
		refs[index] = fmt.Sprintf("%q", banana3Input)
	}
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit","images":[%s]}`, strings.Join(refs, ",")))
	c, _ := newOpenAIImagesTestContext(t, body)
	_, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.ErrorContains(t, err, "at most 14")
}

func TestNanoBanana3TransparentPNGValidationRequiresAlphaAndVisiblePixels(t *testing.T) {
	rgba := image.NewRGBA(image.Rect(0, 0, 2, 1))
	rgba.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, rgba))
	transparent, visible, err := nativePNGAlpha(encoded.Bytes())
	require.NoError(t, err)
	require.True(t, transparent)
	require.True(t, visible)

	opaque := image.NewRGBA(image.Rect(0, 0, 1, 1))
	opaque.SetRGBA(0, 0, color.RGBA{G: 200, A: 255})
	encoded.Reset()
	require.NoError(t, png.Encode(&encoded, opaque))
	transparent, visible, err = nativePNGAlpha(encoded.Bytes())
	require.NoError(t, err)
	require.False(t, transparent)
	require.True(t, visible)

	invisible := image.NewRGBA(image.Rect(0, 0, 1, 1))
	encoded.Reset()
	require.NoError(t, png.Encode(&encoded, invisible))
	transparent, visible, err = nativePNGAlpha(encoded.Bytes())
	require.NoError(t, err)
	require.True(t, transparent)
	require.False(t, visible)
}

func TestNanoBanana3BillsOnlyValidatedDeliveredLayersAndPrefersChannel8KTier(t *testing.T) {
	groupID := int64(502)
	model := "gemini-nano-banana-3"
	resolver := newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 0.10)
	pricing := resolver.channelService.cache.Load().(*channelCache).pricingByGroupModel[channelModelKey{groupID: groupID, model: model}]
	price4K, price8K := 0.40, 0.80
	pricing.Intervals = []PricingInterval{
		{TierLabel: "4K", PerRequestPrice: &price4K},
		{TierLabel: "8K", PerRequestPrice: &price8K},
	}
	pricing.BillingMode = BillingModeImage
	apiKey := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID}}
	svc := &OpenAIGatewayService{billingService: resolver.billingService, resolver: resolver}
	count := imageBillingCount(&OpenAIImagesRequest{Layer: true, N: 1}, 3)
	require.Equal(t, 3, count)
	cost := svc.calculateOpenAIImageCost(t.Context(), model, apiKey, &OpenAIForwardResult{
		ImageCount: count, ImageSize: "4K", ImageBillingTierCandidates: []string{"8K"},
	}, 1)
	require.InDelta(t, 2.40, cost.TotalCost, 1e-12)
	require.Equal(t, 1, imageBillingCount(&OpenAIImagesRequest{N: 1}, 3))
	require.Equal(t, 1, imageBillingCount(&OpenAIImagesRequest{N: 1}, 0))
}

func TestNanoBanana3AliasDetection(t *testing.T) {
	for _, model := range []string{"gemini-nano-banana-3", "nanobanana3", "[router]gemini-nano-banana-3", "gemini-nano-banana-3-8K"} {
		require.True(t, isNanoBanana3(model), model)
	}
	for _, model := range []string{"gemini-nano-banana-2.1", "gemini-3.1-flash-image", "banana-30"} {
		require.False(t, isNanoBanana3(model), model)
	}
}
func banana3TestPNG(t *testing.T, pixels ...color.RGBA) []byte {
	t.Helper()
	canvas := image.NewNRGBA(image.Rect(0, 0, len(pixels), 1))
	for index, pixel := range pixels {
		canvas.SetNRGBA(index, 0, color.NRGBA{R: pixel.R, G: pixel.G, B: pixel.B, A: pixel.A})
	}
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, canvas))
	return buffer.Bytes()
}

func TestForwardNanoBanana3DeliversOnlyVerifiedLayersAndBillsDeliveredCount(t *testing.T) {
	base := banana3TestPNG(t, color.RGBA{R: 255, A: 255}, color.RGBA{B: 210, A: 0})
	foreground := banana3TestPNG(t, color.RGBA{G: 255, A: 255}, color.RGBA{})
	top := banana3TestPNG(t, color.RGBA{R: 200, G: 100, A: 255}, color.RGBA{})
	images := []string{
		base64.StdEncoding.EncodeToString(base),
		base64.StdEncoding.EncodeToString(foreground),
		base64.StdEncoding.EncodeToString(top),
	}
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"text":"model notes"},{"inlineData":{"mimeType":"image/png","data":%q}},{"thought":true,"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		images[0], images[0], images[1], images[2])
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)),
	}}
	svc := newOpenAIImagesTestService(upstream)
	account := newOpenAIImagesAPIKeyAccount()
	account.Platform = PlatformGemini
	account.Credentials["base_url"] = "https://generativelanguage.googleapis.com/v1beta"
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"split this scene","size":"8:1","quality":"8k","layer":true,"background":"transparent","images":[%q]}`, banana3Input))
	c, rec := newOpenAIImagesTestContext(t, body)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 200, rec.Code)
	require.Equal(t, 4, parsed.LayerMaxCount)
	require.Equal(t, 3, result.ImageCount)
	require.Equal(t, 3, result.RequestedImageCount)
	require.Equal(t, 3, result.DeliveredImageCount)
	require.Equal(t, []string{"8K"}, result.ImageBillingTierCandidates)
	require.Len(t, gjson.GetBytes(rec.Body.Bytes(), "data").Array(), 3)
	for index, item := range gjson.GetBytes(rec.Body.Bytes(), "data").Array() {
		encoded := item.Get("b64_json").String()
		decoded, decodeErr := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, decodeErr)
		transparent, visible, alphaErr := nativePNGAlpha(decoded)
		require.NoError(t, alphaErr)
		require.True(t, transparent)
		require.True(t, visible)
		require.Equal(t, images[index], encoded)
	}
	outbound := gjson.ParseBytes(upstream.lastBody)
	require.Equal(t, "8K", outbound.Get("generationConfig.imageConfig.imageSize").String())
	require.Equal(t, "TRANSPARENT", outbound.Get("generationConfig.imageConfig.background").String())
	require.Contains(t, outbound.Get("contents.0.parts.0.text").String(), "split this scene")
	require.Contains(t, outbound.Get("contents.0.parts.0.text").String(), "no more than 4")
}

func TestCangyuanNanoBanana3UsesOpenAIImagesEditsForReferences(t *testing.T) {
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"split source","quality":"8k","size":"8:1","layer":true,"layer_max_count":3,"background":"transparent","thinking_level":"high","images":[%q]}`, banana3Input))
	response := fmt.Sprintf(`{"created":1710000000,"data":[{"b64_json":%q},{"b64_json":%q}]}`,
		base64.StdEncoding.EncodeToString(banana3TestPNG(t, color.RGBA{R: 50, A: 255}, color.RGBA{})),
		base64.StdEncoding.EncodeToString(banana3TestPNG(t, color.RGBA{G: 50, A: 255}, color.RGBA{})))
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{mjResp(http.StatusOK, response)}}
	svc := newOpenAIImagesTestService(upstream)
	account := &Account{ID: 41, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "fixture-api-key", "base_url": "https://ai.cangyuansuanli.cn/v1",
	}}
	c, rec := newOpenAIImagesTestContext(t, body)
	c.Request.URL.Path = openAIImagesGenerationsEndpoint
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 2, result.ImageCount)
	require.Equal(t, []string{"8K"}, result.ImageBillingTierCandidates)
	require.Len(t, upstream.reqs, 1)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/edits", upstream.reqs[0].URL.String())
	require.Equal(t, "Bearer fixture-api-key", upstream.reqs[0].Header.Get("Authorization"))
	for _, field := range []string{"quality", "size", "layer", "layer_max_count", "background", "thinking_level"} {
		require.True(t, gjson.GetBytes(upstream.bodies[0], field).Exists(), field)
	}
	require.Equal(t, "8k", gjson.GetBytes(upstream.bodies[0], "quality").String())
	require.Equal(t, "8:1", gjson.GetBytes(upstream.bodies[0], "size").String())
	require.Equal(t, banana3Input, gjson.GetBytes(upstream.bodies[0], "images.0").String())
	require.NotContains(t, string(upstream.bodies[0]), "no more than")
}

func TestCangyuanNanoBanana3TruncatesBeforeValidationAndBilling(t *testing.T) {
	base := banana3TestPNG(t, color.RGBA{R: 80, A: 255}, color.RGBA{B: 40, A: 255})
	foreground := banana3TestPNG(t, color.RGBA{G: 90, A: 255}, color.RGBA{})
	invalidExcess := []byte("not an image")
	body := fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q},{"b64_json":%q}]}`,
		base64.StdEncoding.EncodeToString(base),
		base64.StdEncoding.EncodeToString(foreground),
		base64.StdEncoding.EncodeToString(invalidExcess))
	got, count, _, err := newOpenAIImagesTestService(nil).validateCangyuanNanoBanana3Outputs(
		t.Context(), nil, &OpenAIImagesRequest{Layer: true, LayerMaxCount: 2}, []byte(body))
	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.Len(t, gjson.GetBytes(got, "data").Array(), 2)
	require.Equal(t, 2, extractOpenAIImageCountFromJSONBytes(got))
}

func TestCangyuanNanoBanana3RejectsOpaqueTransparentOutput(t *testing.T) {
	opaque := banana3TestPNG(t, color.RGBA{R: 90, A: 255})
	body := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(opaque))
	_, count, _, err := newOpenAIImagesTestService(nil).validateCangyuanNanoBanana3Outputs(
		t.Context(), nil, &OpenAIImagesRequest{Background: "transparent"}, []byte(body))
	require.Zero(t, count)
	require.Error(t, err)
	require.ErrorContains(t, err, "verified transparent PNG")
}

func TestCangyuanNanoBanana3504PollsOriginalTaskWithoutResubmission(t *testing.T) {
	oldInterval := midjourneyAsyncPollInterval
	midjourneyAsyncPollInterval = time.Millisecond
	t.Cleanup(func() { midjourneyAsyncPollInterval = oldInterval })
	output := banana3TestPNG(t, color.RGBA{R: 20, A: 255})
	initial := mjResp(http.StatusGatewayTimeout, `{"error":{"message":"task continues in background"}}`)
	initial.Header.Set("X-Cangyuan-Task-Id", "task_original")
	completed := mjResp(http.StatusOK, fmt.Sprintf(`{"id":"task_original","status":"completed","data":[{"b64_json":%q}]}`,
		base64.StdEncoding.EncodeToString(output)))
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{initial, completed}}
	svc := newOpenAIImagesTestService(upstream)
	account := &Account{ID: 42, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "fixture-api-key", "base_url": "https://ai.cangyuansuanli.cn/v1beta",
	}}
	body := []byte(`{"model":"gemini-nano-banana-3","prompt":"draw","quality":"2k","async":true}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, 2, upstream.callCount)
	require.Equal(t, http.MethodPost, upstream.reqs[0].Method)
	require.Equal(t, "true", gjson.GetBytes(upstream.bodies[0], "async").String())
	require.Equal(t, http.MethodGet, upstream.reqs[1].Method)
	require.Equal(t, "https://ai.cangyuansuanli.cn/v1/images/generations/task_original", upstream.reqs[1].URL.String())
}

func TestCangyuanNanoEditErrorDoesNotRetryAtOpenAIEndpoint(t *testing.T) {
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		mjResp(http.StatusBadRequest, `{"error":{"message":"Reference image was not delivered correctly"}}`),
		openAIImagesJSONResponse(),
	}}
	svc := newOpenAIImagesTestService(upstream)
	account := &Account{ID: 43, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "fixture-api-key", "base_url": "https://ai.cangyuansuanli.cn/v1beta",
	}}
	body := []byte(`{"model":"gemini-nano-banana-3","prompt":"edit","images":["https://assets.example.test/ref.png"]}`)
	c, _ := newOpenAIImagesTestContext(t, body)
	c.Request.URL.Path = openAIImagesEditsEndpoint
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	_, _ = svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.Equal(t, 1, upstream.callCount)
	require.Equal(t, "https://ai.cangyuansuanli.cn/v1/images/edits", upstream.reqs[0].URL.String())
}

func TestCangyuanNanoBaseURLNormalization(t *testing.T) {
	for _, tc := range []struct{ input, expected string }{
		{"https://ai.cangyuansuanli.cn/v1beta", "https://ai.cangyuansuanli.cn"},
		{"https://ai.cangyuansuanli.cn/v1beta/models", "https://ai.cangyuansuanli.cn"},
		{"https://ai.cangyuansuanli.cn/v1beta/models/gemini-nano-banana-3", "https://ai.cangyuansuanli.cn"},
		{"https://ai.cangyuansuanli.cn/v1", "https://ai.cangyuansuanli.cn/v1"},
	} {
		got, err := normalizeCangyuanImagesBaseURL(tc.input, false)
		require.NoError(t, err)
		require.Equal(t, tc.expected, got)
	}
	direct, err := cangyuanDirectImagesBaseURL("https://ai.cangyuansuanli.cn/v1beta")
	require.NoError(t, err)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn", direct)
}

func TestNanoBanana3QualitySetsChannelTierCandidateForEveryResolution(t *testing.T) {
	for _, quality := range []string{"1k", "2k", "4k", "8k"} {
		body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"draw","quality":%q}`, quality))
		c, _ := newOpenAIImagesTestContext(t, body)
		parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		require.Equal(t, []string{strings.ToUpper(quality)}, parsed.ImageBillingTierCandidates)
	}
}

func TestNanoBanana3PreservesLegacyOpenAIQualityAndPixelSizeCompatibility(t *testing.T) {
	body := []byte(`{"model":"gemini-nano-banana-3","n":1,"prompt":"draw","quality":"medium","size":"4608x8192","metadata":{"ratio":"9:16","resolution":"8k"},"response_format":"url","watermark":false}`)
	c, _ := newOpenAIImagesTestContext(t, body)
	svc := newOpenAIImagesTestService(nil)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.Equal(t, []string{"8K"}, parsed.ImageBillingTierCandidates)

	upstream, err := svc.buildGeminiNativeImagesBody(t.Context(), nil, parsed)
	require.NoError(t, err)
	require.Equal(t, "8K", gjsonString(upstream, "generationConfig.imageConfig.imageSize"))
	require.Equal(t, "9:16", gjsonString(upstream, "generationConfig.imageConfig.aspectRatio"))
}

func TestCangyuanNanoBanana3LeavesLegacyGeminiModelsNative(t *testing.T) {
	account := &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "fixture", "base_url": "https://ai.cangyuansuanli.cn/v1",
	}}
	for _, model := range []string{"gemini-3-pro-image-preview", "gemini-3.1-flash-image-preview", "nano-banana-pro-4k", "nano-banana2-2k", "provider-custom-image-alias"} {
		require.False(t, isCangyuanGeminiImage(account, model))
	}
	require.False(t, isCangyuanGeminiImage(&Account{Platform: PlatformGemini, Type: AccountTypeOAuth, Credentials: map[string]any{
		"base_url": "https://ai.cangyuansuanli.cn/v1",
	}}, "gemini-nano-banana-3"))
	require.True(t, isCangyuanGeminiImage(account, "gemini-nano-banana-3"))
}

func TestNanoBanana3InvalidLayerResponseCannotBecomeBillableSuccess(t *testing.T) {
	base := banana3TestPNG(t, color.RGBA{R: 20, A: 255}, color.RGBA{B: 50, A: 255})
	opaqueForeground := banana3TestPNG(t, color.RGBA{G: 80, A: 255}, color.RGBA{R: 90, A: 255})
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		base64.StdEncoding.EncodeToString(base), base64.StdEncoding.EncodeToString(opaqueForeground))
	_, count, _, err := nativeGeminiImageResults(gjson.Parse(response), &OpenAIImagesRequest{Layer: true, LayerMaxCount: 4})
	require.Zero(t, count)
	require.ErrorContains(t, err, "verified transparent PNG layer")
}

func TestNanoBanana3SingleInvalidLayerCannotBecomeBillableSuccess(t *testing.T) {
	invalidPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("not a decodable PNG")...)
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		base64.StdEncoding.EncodeToString(invalidPNG))
	_, count, _, err := nativeGeminiImageResults(gjson.Parse(response), &OpenAIImagesRequest{Layer: true, LayerMaxCount: 1})
	require.Zero(t, count)
	require.ErrorContains(t, err, "invalid image layer")
}

func TestNanoBanana3AcceptsOneLayerWhenTheConfiguredLimitIsOne(t *testing.T) {
	layer := banana3TestPNG(t, color.RGBA{R: 20, A: 255}, color.RGBA{})
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		base64.StdEncoding.EncodeToString(layer))
	results, sizes, _, err := nativeGeminiImageResults(gjson.Parse(response), &OpenAIImagesRequest{
		Layer: true, LayerMaxCount: 1, Background: "transparent",
	})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, []string{"2x1"}, sizes)
}

func TestNanoBanana3TruncatesExcessLayersBeforeDecodingOrDelivery(t *testing.T) {
	base := banana3TestPNG(t, color.RGBA{R: 20, A: 255}, color.RGBA{B: 50, A: 255})
	foreground := banana3TestPNG(t, color.RGBA{G: 80, A: 255}, color.RGBA{})
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":"%%%%%%"}}]}}]}`,
		base64.StdEncoding.EncodeToString(base), base64.StdEncoding.EncodeToString(foreground))
	c, rec := newOpenAIImagesTestContext(t, nil)
	svc := newOpenAIImagesTestService(nil)
	_, count, sizes, err := svc.writeNativeImagesResponse(c, &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(response)),
	}, &OpenAIImagesRequest{Layer: true, LayerMaxCount: 2, ResponseFormat: "b64_json"}, "gemini-nano-banana-3")
	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.Equal(t, []string{"2x1", "2x1"}, sizes)
	require.Len(t, gjson.GetBytes(rec.Body.Bytes(), "data").Array(), 2)
}
func TestNanoBanana3MultipartLayerOptionsReachNativeConfig(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("model", "gemini-nano-banana-3"))
	require.NoError(t, writer.WriteField("prompt", "keep this"))
	require.NoError(t, writer.WriteField("layer", "true"))
	require.NoError(t, writer.WriteField("layer_max_count", "6"))
	require.NoError(t, writer.WriteField("background", "transparent"))
	file, err := writer.CreateFormFile("image", "source.png")
	require.NoError(t, err)
	imageBytes, err := base64.StdEncoding.DecodeString(fixtureGeminiPixel)
	require.NoError(t, err)
	_, err = file.Write(imageBytes)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	req := httptest.NewRequest(http.MethodPost, openAIImagesEditsEndpoint, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body.Bytes())
	require.NoError(t, err)
	require.True(t, parsed.Layer)
	require.Equal(t, 6, parsed.LayerMaxCount)
	upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
	require.NoError(t, err)
	require.Equal(t, "TRANSPARENT", gjsonString(upstream, "generationConfig.imageConfig.background"))
	require.Contains(t, gjsonString(upstream, "contents.0.parts.0.text"), "no more than 6")
	require.Equal(t, fixtureGeminiPixel, gjsonString(upstream, "contents.0.parts.1.inlineData.data"))
}

func TestNanoBanana3RejectsUnsupportedRatioBeforeUpstream(t *testing.T) {
	body := []byte(`{"model":"gemini-nano-banana-3","prompt":"draw","size":"1:2"}`)
	c, _ := newOpenAIImagesTestContext(t, body)
	_, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.ErrorContains(t, err, "unsupported Nano Banana 3 aspect ratio")
}

func TestNanoBanana3TransparentOutputRejectsOpaquePNG(t *testing.T) {
	opaque := banana3TestPNG(t, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		base64.StdEncoding.EncodeToString(opaque))
	_, _, _, err := nativeGeminiImageResults(gjson.Parse(response), &OpenAIImagesRequest{Background: "transparent"})
	var upstreamErr *OpenAIImagesUpstreamError
	require.ErrorAs(t, err, &upstreamErr)
	require.Equal(t, "invalid_image_output", upstreamErr.Code)
}

func TestNanoBanana3LayerRequestRejectsNonGeminiAccount(t *testing.T) {
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"split","layer":true,"images":[%q]}`, banana3Input))
	c, rec := newOpenAIImagesTestContext(t, body)
	parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
	svc := newOpenAIImagesTestService(upstream)
	_, err = svc.ForwardImages(t.Context(), c, newOpenAIImagesAPIKeyAccount(), body, parsed, "")
	require.ErrorContains(t, err, "require a Gemini API-key account")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, upstream.requests)
}
func TestNanoBanana3LayeredOutputAllowsOpaqueJPEGBaseAndTransparentPNGForeground(t *testing.T) {
	var jpegBytes bytes.Buffer
	base := image.NewRGBA(image.Rect(0, 0, 2, 1))
	base.SetRGBA(0, 0, color.RGBA{R: 20, A: 255})
	base.SetRGBA(1, 0, color.RGBA{B: 90, A: 255})
	require.NoError(t, jpeg.Encode(&jpegBytes, base, nil))
	foreground := banana3TestPNG(t, color.RGBA{G: 200, A: 255}, color.RGBA{})
	top := banana3TestPNG(t, color.RGBA{B: 220, A: 255}, color.RGBA{})
	response := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/jpeg","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		base64.StdEncoding.EncodeToString(jpegBytes.Bytes()),
		base64.StdEncoding.EncodeToString(foreground),
		base64.StdEncoding.EncodeToString(top))
	results, _, _, err := nativeGeminiImageResults(gjson.Parse(response), &OpenAIImagesRequest{Layer: true, LayerMaxCount: 4})
	require.NoError(t, err)
	require.Len(t, results, 3)
	require.Equal(t, "image/jpeg", results[0].ContentType)
	require.Equal(t, "image/png", results[1].ContentType)
	require.Equal(t, "image/png", results[2].ContentType)
}
func TestNanoBanana3ReferencesRespectAggregateBodyLimit(t *testing.T) {
	imageData, err := base64.StdEncoding.DecodeString(fixtureGeminiPixel)
	require.NoError(t, err)
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit","images":[%q]}`, banana3Input))
	c, _ := newOpenAIImagesTestContext(t, body)
	svc := newOpenAIImagesTestService(nil)
	svc.cfg.Gateway.MaxBodySize = int64(len(imageData) - 1)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	_, err = svc.buildGeminiNativeImagesBody(t.Context(), nil, parsed)
	require.ErrorContains(t, err, "reference images exceed size limit")
}

func TestCangyuanNanoBanana3Async8KOffload(t *testing.T) {
	const configuredLimit = 64 << 20
	const sourceURL = "https://tmp.cangyuansuanli.cn/gen-images/fixture/0.png"
	// Reuse one opaque row to encode a real PNG above the production download limit.
	row := make([]byte, 8192*4)
	for i := 3; i < len(row); i += 4 {
		row[i] = 255
	}
	var pngBody bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(&pngBody, &image.RGBA{Pix: row, Rect: image.Rect(0, 0, 8192, 2731)}))
	require.Greater(t, pngBody.Len(), configuredLimit)
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, sourceURL, r.URL.String())
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}},
			Body: io.NopCloser(bytes.NewReader(pngBody.Bytes())), ContentLength: int64(pngBody.Len())}, nil
	})}
	storage := &fakeImageStorage{}
	uploader := NewImageResultUploader(storage, "images/", configuredLimit, client)
	owner := ImageTaskOwner{UserID: 1, APIKeyID: 2}
	for _, tc := range []struct {
		quality string
		limit   int64
		want    string
		wantErr bool
	}{
		{"8k", 0, ImageTaskStatusCompleted, false},
		{"4k", 0, ImageTaskStatusFailed, true},
		{"8K", configuredLimit, ImageTaskStatusFailed, true},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.quality, tc.limit), func(t *testing.T) {
			svc := newOpenAIImagesTestService(nil)
			svc.cfg.Gateway.ImageResponseReadMaxBytes = tc.limit
			body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","quality":%q,"prompt":"vase","async":true,"response_format":"url"}`, tc.quality))
			c, rec := newOpenAIImagesTestContext(t, body)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			capture := NewImageTaskLogCapture()
			defer capture.ReleaseNativeResults()
			SetImageTaskLogCapture(c, capture)
			resp := mjResp(http.StatusOK, fmt.Sprintf(`{"status":"completed","data":[{"url":%q,"b64_json":""}],"id":"task_fixture","usage":{"total_tokens":14}}`, sourceURL))
			_, count, _, err := svc.handleCangyuanNanoBanana3Response(t.Context(), resp, c, nil, parsed)
			require.NoError(t, err)
			require.Equal(t, 1, count)
			tasks := NewImageTaskServiceWithUploader(&imageTaskMemoryStore{}, uploader, time.Hour, time.Minute)
			task, err := tasks.Create(t.Context(), owner)
			require.NoError(t, err)
			err = tasks.CompleteWithCapture(t.Context(), task.ID, rec.Code, rec.Body.Bytes(), capture)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrImageTaskOffloadFailed)
			} else {
				require.NoError(t, err)
			}
			got, err := tasks.Get(t.Context(), owner, task.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Status)
			require.EqualValues(t, configuredLimit, uploader.maxDownloadBytes)
			if tc.want == ImageTaskStatusCompleted {
				require.Equal(t, "https://cdn.test/images/"+task.ID+"-0.png", got.ImageURL)
				require.Equal(t, int64(14), gjson.GetBytes(got.Result, "usage.total_tokens").Int())
				require.NotContains(t, string(got.Result), "b64_json")
				require.Len(t, storage.saved, 1)
				require.True(t, bytes.Equal(pngBody.Bytes(), storage.saved[0].data))
			}
		})
	}
	require.Equal(t, 3, calls)
}
