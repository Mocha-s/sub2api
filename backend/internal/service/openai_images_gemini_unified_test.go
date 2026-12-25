//go:build unit

package service

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/color"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiUnifiedUpscale(t *testing.T) {
	for _, tc := range []struct{ input, quality, tier string }{
		{"", "2k", "2K"}, {",\"quality\":\"2K\"", "2k", "2K"},
		{",\"quality\":\"4k\"", "4k", "4K"}, {",\"quality\":\"8K\"", "8k", "8K"},
	} {
		body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","task":"UPSCALE","image":%q%s}`, banana3Input, tc.input))
		c, rec := newOpenAIImagesTestContext(t, body)
		c.Request.URL.Path = openAIImagesEditsEndpoint
		account := newOpenAIImagesAPIKeyAccount()
		account.Platform = PlatformGemini
		account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
		up := &httpUpstreamRecorder{resp: mjResp(http.StatusOK, `{"data":[{"url":"https://cdn.example.test/upscaled.png"}]}`)}
		svc := newOpenAIImagesTestService(up)
		parsed, err := svc.ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/edits", up.lastReq.URL.String())
		sent := gjson.ParseBytes(up.lastBody)
		require.Equal(t, "UPSCALE", sent.Get("task").String())
		require.Equal(t, tc.quality, sent.Get("quality").String())
		require.Equal(t, banana3Input, sent.Get("images.0").String())
		require.False(t, sent.Get("prompt").Exists())
		require.False(t, sent.Get("size").Exists())
		require.Equal(t, []string{tc.tier}, result.ImageBillingTierCandidates)
		require.Equal(t, 1, result.ImageCount)
	}
}

func TestGeminiUnifiedCangyuanAsyncEdit(t *testing.T) {
	old := midjourneyAsyncPollInterval
	midjourneyAsyncPollInterval = time.Millisecond
	t.Cleanup(func() { midjourneyAsyncPollInterval = old })
	for _, model := range []string{"gemini-nano-banana-3", "gemini-nano-banana-2.1", "gemini-3-pro-image", "gemini-3.1-flash-image"} {
		t.Run(model, func(t *testing.T) {
			ratio := "8:1"
			if model == "gemini-3-pro-image" {
				ratio = "21:9"
			}
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"merge","thinking_level":"high","async":true,"quality":"4K","size":%q,"images":["https://example.org/reference.webp",%q]}`, model, ratio, banana3Input))
			up := &httpUpstreamSequenceRecorder{responses: []*http.Response{
				mjResp(http.StatusAccepted, `{"id":"existing","status":"queued"}`),
				mjResp(http.StatusOK, `{"id":"existing","status":"completed","data":[{"url":"https://example.org/done.png"}]}`),
			}}
			account := newOpenAIImagesAPIKeyAccount()
			account.Platform = PlatformGemini
			account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1beta"
			svc := newOpenAIImagesTestService(up)
			c, rec := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = openAIImagesEditsEndpoint
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, []string{"4K"}, result.ImageBillingTierCandidates)
			require.Equal(t, 1, result.ImageCount)
			require.Equal(t, "https://example.org/done.png", gjson.GetBytes(rec.Body.Bytes(), "data.0.url").String())
			require.Len(t, up.reqs, 2)
			const endpoint = "https://direct-api.cangyuansuanli.cn/v1/images/edits"
			require.Equal(t, http.MethodPost, up.reqs[0].Method)
			require.Equal(t, endpoint, up.reqs[0].URL.String())
			require.Equal(t, http.MethodGet, up.reqs[1].Method)
			require.Equal(t, endpoint+"/existing", up.reqs[1].URL.String())
			sent := gjson.ParseBytes(up.bodies[0])
			require.Equal(t, model, sent.Get("model").String())
			require.Equal(t, ratio, sent.Get("size").String())
			require.Equal(t, "4k", sent.Get("quality").String())
			require.Equal(t, "high", sent.Get("thinking_level").String())
			require.True(t, sent.Get("async").Bool())
			require.Equal(t, "https://example.org/reference.webp", sent.Get("images.0").String())
			require.Equal(t, banana3Input, sent.Get("images.1").String())
		})
	}
}

func TestGeminiUnifiedCangyuanEditConvertsPixelSizeToAspectRatio(t *testing.T) {
	for _, tc := range []struct{ size, ratio, quality string }{
		{"1024x1024", "1:1", "1k"},
		{"1024x1792", "9:16", "2k"},
	} {
		t.Run(tc.size, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit","size":%q,"images":[%q]}`, tc.size, banana3Input))
			up := &httpUpstreamRecorder{resp: mjResp(http.StatusOK, `{"data":[{"url":"https://example.org/done.png"}]}`)}
			account := newOpenAIImagesAPIKeyAccount()
			account.Platform = PlatformGemini
			account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
			svc := newOpenAIImagesTestService(up)
			c, rec := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = openAIImagesEditsEndpoint
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			_, err = svc.ForwardImages(t.Context(), c, account, body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			sent := gjson.ParseBytes(up.lastBody)
			require.Equal(t, tc.ratio, sent.Get("size").String())
			require.Equal(t, tc.quality, sent.Get("quality").String())
		})
	}
}

func TestGeminiUnifiedRejectsUnsupportedCombinations(t *testing.T) {
	for _, tc := range []struct{ model, options, field string }{
		{"gemini-3-pro-image", `"size":"4:1"`, "size"},
		{"gemini-3.1-flash-image", `"quality":"8k"`, "quality"},
		{"gemini-nano-banana-2.1", `"quality":"8k"`, "quality"},
		{"gemini-3-pro-image", `"quality":"8k"`, "quality"},
		{"gemini-nano-banana-3", `"background":"invalid"`, "background"},
		{"gemini-nano-banana-3", `"size":"7680x1000"`, "aspect ratio"},
		{"gemini-nano-banana-3", `"size":"8k"`, "aspect ratio"},
		{"gemini-nano-banana-2.1", `"task":"UPSCALE"`, "UPSCALE"},
		{"gemini-3.1-flash-image", `"background":"transparent"`, "background"},
		{"gemini-3-pro-image", `"thinking_level":"low"`, "thinking_level"},
		{"gemini-nano-banana-3", `"task":"UPSCALE","quality":"1k"`, "quality"},
		{"gemini-nano-banana-3", `"task":"UPSCALE","size":"1:1"`, "size"},
		{"gemini-nano-banana-3", `"task":"UPSCALE","layer":true`, "layer"},
		{"gemini-nano-banana-3", `"task":"UPSCALE","images":["https://cdn.example.test/second.png"]`, "one image"},
		{"gemini-nano-banana-3", `"task":"unknown"`, "task"},
		{"gemini-3.1-flash-image", `"images":[` + strings.Repeat(`"https://example.org/img",`, 13) + `"https://example.org/img"]`, "14"},
		{"gemini-nano-banana-2.1", `"n":2`, "n must be 1"},
		{"gemini-3.1-flash-image", `"async":"true"`, "async"},
	} {
		t.Run(tc.model+"/"+tc.field, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"edit","image":%q,%s}`, tc.model, banana3Input, tc.options))
			c, _ := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = openAIImagesEditsEndpoint
			up := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
			svc := newOpenAIImagesTestService(up)
			account := newOpenAIImagesAPIKeyAccount()
			account.Platform = PlatformGemini
			account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			if err == nil {
				_, err = svc.ForwardImages(t.Context(), c, account, body, parsed, "")
			}
			require.ErrorContains(t, err, tc.field)
			require.Empty(t, up.requests)
		})
	}
}

func TestGeminiUnifiedNativeResolutionAndRatioCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, model, options, wantTier, wantRatio string
		wantErr                                   string
	}{
		{name: "Nano Banana 3 default", model: "gemini-nano-banana-3", options: ``, wantTier: "1K"},
		{name: "Nano Banana 3 8K", model: "gemini-nano-banana-3", options: `,"quality":"8k"`, wantTier: "8K"},
		{name: "Nano Banana 3 pixel dimensions infer quality", model: "gemini-nano-banana-3", options: `,"size":"4608x8192"`, wantTier: "8K", wantRatio: "9:16"},
		{name: "Nano Banana 3 OpenAI portrait size", model: "gemini-nano-banana-3", options: `,"size":"1024x1792"`, wantTier: "2K", wantRatio: "9:16"},
		{name: "Nano Banana 2.1 default", model: "gemini-nano-banana-2.1", options: `,"size":"8:1"`, wantTier: "1K", wantRatio: "8:1"},
		{name: "Flash default", model: "gemini-3.1-flash-image", options: ``, wantTier: "1K"},
		{name: "Pro default", model: "gemini-3-pro-image", options: `,"size":"21:9"`, wantTier: "1K", wantRatio: "21:9"},
		{name: "Pro rejects ultrawide", model: "gemini-3-pro-image", options: `,"size":"8:1"`, wantErr: "standard gemini-3-pro-image aspect ratio"},
		{name: "non-flagship rejects 8K", model: "gemini-3.1-flash-image", options: `,"quality":"8k"`, wantErr: "8k quality requires gemini-nano-banana-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw"%s}`, tc.model, tc.options))
			c, _ := newOpenAIImagesTestContext(t, body)
			parsed, err := newOpenAIImagesTestService(nil).ParseOpenAIImagesRequest(c, body)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{tc.wantTier}, parsed.ImageBillingTierCandidates)
			upstream, err := newOpenAIImagesTestService(nil).buildGeminiNativeImagesBody(t.Context(), nil, parsed)
			require.NoError(t, err)
			require.Equal(t, tc.wantTier, gjson.GetBytes(upstream, "generationConfig.imageConfig.imageSize").String())
			if tc.wantRatio != "" {
				require.Equal(t, tc.wantRatio, gjson.GetBytes(upstream, "generationConfig.imageConfig.aspectRatio").String())
			}
		})
	}
}

func TestGeminiUnifiedNativeUpscaleAndThinking(t *testing.T) {
	for _, tc := range []struct{ model, opts, path, expect string }{
		{"gemini-nano-banana-3", `"task":"UPSCALE"`, "imageConfig.task", "UPSCALE"},
		{"gemini-nano-banana-2.1", `"thinking_level":"medium","prompt":"edit"`, "thinkingConfig.thinkingLevel", "MEDIUM"},
	} {
		body := []byte(fmt.Sprintf(`{"model":%q,"image":%q,%s}`, tc.model, banana3Input, tc.opts))
		c, _ := newOpenAIImagesTestContext(t, body)
		c.Request.URL.Path = openAIImagesEditsEndpoint
		up := &httpUpstreamRecorder{resp: mjResp(200, fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`, fixtureGeminiPixel))}
		svc := newOpenAIImagesTestService(up)
		account := newOpenAIImagesAPIKeyAccount()
		account.Platform = PlatformGemini
		account.Credentials["base_url"] = "https://generativelanguage.googleapis.com"
		parsed, err := svc.ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		_, err = svc.ForwardImages(t.Context(), c, account, body, parsed, "")
		require.NoError(t, err)
		require.Equal(t, "/v1beta/models/"+tc.model+":generateContent", up.lastReq.URL.Path)
		sent := gjson.ParseBytes(up.lastBody)
		require.Equal(t, tc.expect, sent.Get("generationConfig."+tc.path).String())
		if tc.expect == "UPSCALE" {
			require.Equal(t, "2K", sent.Get("generationConfig.imageConfig.imageSize").String())
			require.Equal(t, fixtureGeminiPixel, sent.Get("contents.0.parts.0.inlineData.data").String())
			require.Len(t, sent.Get("contents.0.parts").Array(), 1)
		}
	}
}

func TestGeminiUnifiedAsyncRejectedByUpstreamGroup(t *testing.T) {
	for _, opt := range []string{`"quality":"4k"`, `"thinking_level":"high"`} {
		body := []byte(`{"model":"gemini-3-pro-image","async":true,"prompt":"draw",` + opt + `}`)
		up := &httpUpstreamRecorder{resp: mjResp(http.StatusBadRequest, `{"error":{"type":"invalid_request_error","message":"This option requires the AIStudio group"}}`)}
		svc := newOpenAIImagesTestService(up)
		account := newOpenAIImagesAPIKeyAccount()
		account.Platform = PlatformGemini
		account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
		c, rec := newOpenAIImagesTestContext(t, body)
		parsed, err := svc.ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		res, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
		require.Error(t, err)
		require.Nil(t, res)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "AIStudio")
		require.Len(t, up.requests, 1)
	}
}

func TestGeminiUnifiedDiscountCommonFields(t *testing.T) {
	for _, tc := range []struct{ model, tier string }{
		{"gemini-3-pro-image", "2k"}, {"gemini-3.1-flash-image", "4k"},
		{"gemini-nano-banana-2.1", "4k"}, {"gemini-nano-banana-3", "8k"},
	} {
		body := []byte(fmt.Sprintf(`{"model":%q,"quality":%q,"prompt":"draw","size":"16:9"}`, tc.model, tc.tier))
		up := &httpUpstreamRecorder{resp: mjResp(200, `{"data":[{"url":"https://cdn.example.org/image.png"}]}`)}
		svc := newOpenAIImagesTestService(up)
		account := newOpenAIImagesAPIKeyAccount()
		account.Platform = PlatformGemini
		account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1beta"
		c, _ := newOpenAIImagesTestContext(t, body)
		parsed, err := svc.ParseOpenAIImagesRequest(c, body)
		require.NoError(t, err)
		res, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
		require.NoError(t, err)
		require.Equal(t, []string{strings.ToUpper(tc.tier)}, res.ImageBillingTierCandidates)
		require.Equal(t, "https://ai.cangyuansuanli.cn/v1/images/generations", up.lastReq.URL.String())
		require.JSONEq(t, fmt.Sprintf(`{"model":%q,"prompt":"draw","size":"16:9","quality":%q,"n":1}`, tc.model, tc.tier), string(up.lastBody))
	}
}

func TestGeminiUnifiedMultipartUpscale(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("model", "gemini-nano-banana-3"))
	require.NoError(t, writer.WriteField("task", "UPSCALE"))
	require.NoError(t, writer.WriteField("quality", "4K"))
	part, err := writer.CreateFormFile("image[]", "source.png")
	require.NoError(t, err)
	source, err := base64.StdEncoding.DecodeString(fixtureGeminiPixel)
	require.NoError(t, err)
	_, err = part.Write(source)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	up := &httpUpstreamRecorder{resp: mjResp(http.StatusOK, `{"data":[{"url":"https://cdn.example.org/large.png"}]}`)}
	svc := newOpenAIImagesTestService(up)
	account := newOpenAIImagesAPIKeyAccount()
	account.Platform = PlatformGemini
	account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
	c, rec := newOpenAIImagesTestContext(t, body.Bytes())
	c.Request.URL.Path = openAIImagesEditsEndpoint
	c.Request.Header.Set("Content-Type", writer.FormDataContentType())
	parsed, err := svc.ParseOpenAIImagesRequest(c, body.Bytes())
	require.NoError(t, err)
	result, err := svc.ForwardImages(t.Context(), c, account, body.Bytes(), parsed, "")
	require.NoError(t, err)
	require.Equal(t, 200, rec.Code)
	require.Equal(t, []string{"4K"}, result.ImageBillingTierCandidates)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/edits", up.lastReq.URL.String())
	require.JSONEq(t, fmt.Sprintf(`{"model":"gemini-nano-banana-3","task":"UPSCALE","quality":"4k","n":1,"images":[%q]}`, banana3Input), string(up.lastBody))
}

func TestGeminiUnifiedNativeUpscaleHTTP(t *testing.T) {
	sent := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		sent <- req.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`, fixtureGeminiPixel)
	}))
	defer server.Close()
	svc := newOpenAIImagesTestService(geminiImageHTTPTransport{client: server.Client()})
	svc.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	account := newOpenAIImagesAPIKeyAccount()
	account.Platform = PlatformGemini
	account.Credentials["base_url"] = server.URL
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","task":"UPSCALE","quality":"4k","images":[%q]}`, banana3Input))
	c, rec := newOpenAIImagesTestContext(t, body)
	c.Request.URL.Path = openAIImagesEditsEndpoint
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	res, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, "/v1beta/models/gemini-nano-banana-3:generateContent", <-sent)
	require.Equal(t, []string{"4K"}, res.ImageBillingTierCandidates)
	require.Equal(t, fixtureGeminiPixel, gjson.GetBytes(rec.Body.Bytes(), "data.0.b64_json").String())
}

func TestGeminiUnifiedFailedTaskIsNotBillable(t *testing.T) {
	up := &httpUpstreamRecorder{resp: mjResp(200, `{"status":"failed","error":{"message":"image generation failed"}}`)}
	svc := newOpenAIImagesTestService(up)
	account := newOpenAIImagesAPIKeyAccount()
	account.Platform = PlatformGemini
	account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
	body := []byte(`{"model":"gemini-3.1-flash-image","prompt":"draw","async":true}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	res, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.Error(t, err)
	require.Nil(t, res)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Equal(t, "image_task_failed", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	require.Len(t, up.requests, 1)
}

func TestGeminiUnifiedCangyuanOpenAIAccountLayer(t *testing.T) {
	upper := base64.StdEncoding.EncodeToString(banana3TestPNG(t, color.RGBA{R: 200, A: 255}, color.RGBA{}))
	lower := base64.StdEncoding.EncodeToString(banana3TestPNG(t, color.RGBA{G: 120, A: 255}, color.RGBA{}))
	up := &httpUpstreamRecorder{resp: mjResp(200, fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}]}`, lower, upper))}
	svc := newOpenAIImagesTestService(up)
	account := newOpenAIImagesAPIKeyAccount()
	account.Credentials["base_url"] = "https://ai.cangyuansuanli.cn/v1"
	body := []byte(`{"model":"gemini-nano-banana-3","prompt":"split","layer":true,"background":"transparent","image":"https://example.org/scene.jpg"}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	c.Request.URL.Path = openAIImagesEditsEndpoint
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	res, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 2, res.ImageCount)
	require.Equal(t, 2, res.DeliveredImageCount)
	require.Equal(t, "https://ai.cangyuansuanli.cn/v1/images/edits", up.lastReq.URL.String())
	require.Equal(t, upper, gjson.GetBytes(rec.Body.Bytes(), "data.1.b64_json").String())
}
