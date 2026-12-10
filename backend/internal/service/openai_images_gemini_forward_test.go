//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const fixtureGeminiPixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PzWvWQAAAABJRU5ErkJggg=="

func TestBuildGeminiNativeImagesBodyPreserves8KAndReferenceImage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"edit this","size":"7680x4320","images":["data:image/png;base64,%s"]}`, fixtureGeminiPixel))
	c, _ := newOpenAIImagesTestContext(t, body)
	c.Request.URL.Path = "/v1/images/edits"
	parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	out, err := (&OpenAIGatewayService{}).buildGeminiNativeImagesBody(context.Background(), nil, parsed)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "model").Exists())
	require.Equal(t, "8K", gjsonString(out, "generationConfig.imageConfig.imageSize"))
	require.Equal(t, "16:9", gjsonString(out, "generationConfig.imageConfig.aspectRatio"))
	require.Equal(t, "edit this", gjsonString(out, "contents.0.parts.0.text"))
	require.Equal(t, "image/png", gjsonString(out, "contents.0.parts.1.inlineData.mimeType"))
	require.Equal(t, fixtureGeminiPixel, gjsonString(out, "contents.0.parts.1.inlineData.data"))
}

func TestBuildGeminiNativeImagesBodyReadsMultipartReferenceImage(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "gemini-nano-banana-2.1"))
	require.NoError(t, w.WriteField("prompt", "edit"))
	require.NoError(t, w.WriteField("size", "8K"))
	part, err := w.CreateFormFile("image", "ref.png")
	require.NoError(t, err)
	data, err := base64.StdEncoding.DecodeString(fixtureGeminiPixel)
	require.NoError(t, err)
	_, err = part.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, buf.Bytes())
	require.NoError(t, err)
	out, err := (&OpenAIGatewayService{}).buildGeminiNativeImagesBody(context.Background(), nil, parsed)
	require.NoError(t, err)
	require.Equal(t, fixtureGeminiPixel, gjsonString(out, "contents.0.parts.1.inlineData.data"))
}

func gjsonString(body []byte, path string) string { return gjson.GetBytes(body, path).String() }

// 模拟仅在原生端点接受编辑的供应商，用真实 HTTP 请求核对路由和图片字节。
type geminiImageHTTPTransport struct {
	HTTPUpstream
	client *http.Client
}

func (u geminiImageHTTPTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

func TestForwardImagesGeminiFamilyNativeHTTP(t *testing.T) {
	const upstreamModel = "vendor-BANANA-next"
	for _, alias := range []string{"gemini-nano-banana-3", "gemini-nano-banana-2.1", "vendor-GeMiNi-next"} {
		t.Run(alias, func(t *testing.T) {
			received := make(chan []byte, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/models":
					_, _ = io.WriteString(w, `{"data":[{"id":"vendor-BANANA-next","supported_endpoints":["gemini"]}]}`)
				case "/v1beta/models/" + upstreamModel + ":generateContent":
					if r.Method != "POST" || r.Header.Get("x-goog-api-key") != "fixture-key" {
						t.Error("incorrect native request method or authentication")
					}
					b, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					received <- b
					_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}}]}}],"usageMetadata":{"candidatesTokenCount":12,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":12}]}}`, fixtureGeminiPixel)
				default:
					http.Error(w, `{"error":{"message":"only imagen models are supported"}}`, 500)
				}
			}))
			defer server.Close()
			svc := newOpenAIImagesTestService(geminiImageHTTPTransport{client: server.Client()})
			svc.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "base_url": server.URL + "/v1", "model_mapping": map[string]any{"channel-image": upstreamModel}}}
			const second = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"edit both","size":"9:16","quality":"8k","images":["data:image/png;base64,%s","data:image/gif;base64,%s"]}`, alias, fixtureGeminiPixel, second))
			c, rec := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = openAIImagesEditsEndpoint
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "channel-image")
			require.NoError(t, err)
			require.Equal(t, 200, rec.Code)
			require.Equal(t, fixtureGeminiPixel, gjson.Get(rec.Body.String(), "data.0.b64_json").String())
			require.Equal(t, 1, result.DeliveredImageCount)
			require.Equal(t, 12, result.Usage.ImageOutputTokens)
			require.Equal(t, []string{"1x1"}, result.ImageOutputSizes)
			select {
			case sent := <-received:
				require.Equal(t, "8K", gjsonString(sent, "generationConfig.imageConfig.imageSize"))
				require.Equal(t, "9:16", gjsonString(sent, "generationConfig.imageConfig.aspectRatio"))
				require.Equal(t, fixtureGeminiPixel, gjsonString(sent, "contents.0.parts.1.inlineData.data"))
				require.Equal(t, second, gjsonString(sent, "contents.0.parts.2.inlineData.data"))
			default:
				t.Fatal("missing native HTTP request")
			}
			require.Empty(t, received)
		})
	}
}

func TestGeminiImagesGeometry(t *testing.T) {
	for _, tc := range []struct {
		size, quality, tier, ratio string
		invalid                    bool
	}{
		{"4320x7680", "", "8K", "9:16", false}, {"8K", "auto", "8K", "", false}, {"16:9", "8k", "8K", "16:9", false}, {"7680x4320", "4k", "", "", true}, {"wrong", "8k", "", "", true},
		// OpenAI quality values (standard/hd/high/...) have no Gemini equivalent and must be ignored.
		{"2K", "high", "2K", "", false}, {"1024x1024", "standard", "1K", "1:1", false}, {"", "hd", "", "", false}, {"", "low", "", "", false}, {"1536x1024", "high", "2K", "3:2", false},
	} {
		t.Run(tc.size+tc.quality, func(t *testing.T) {
			cfg, err := geminiImagesGeometry(tc.size, tc.quality)
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.tier, cfg["imageSize"])
			require.Equal(t, tc.ratio, cfg["aspectRatio"])
		})
	}
}

func TestGeminiImageRequestDistinguishesOutputFromVisionInput(t *testing.T) {
	const model = "vendor-GeMiNi-next"
	require.False(t, IsGeminiImageGenerationRequest(model, []byte(`{"contents":[{"parts":[{"text":"describe"},{"inlineData":{"mimeType":"image/png","data":"abc"}}]}]}`)))
	require.True(t, IsGeminiImageGenerationRequest(model, []byte(`{"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`)))
	require.True(t, IsGeminiImageGenerationRequest("vendor-Banana-next", []byte(`{}`)))
}

func TestParseOpenAIImagesRequestExtractsSizeFromModelSuffix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		model    string
		wantSize string
	}{
		{"model with -8K suffix", "gemini-nano-banana-3-8K", "8K"},
		{"model with -4k suffix", "nano-banana2-4k", "4K"},
		{"model with -2K suffix", "nano-banana-pro-2K", "2K"},
		{"model without suffix", "gemini-nano-banana-3", ""},
		{"model with prefix", "[yu]gemini-nano-banana-3-8K", "8K"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"a cat"}`, tc.model))
			c, _ := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = "/v1/images/generations"
			parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			require.Equal(t, tc.wantSize, parsed.Size, "parsed.Size mismatch")
		})
	}
}
