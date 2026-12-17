//go:build unit

package service

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const mjAIBase = "https://ai.cangyuansuanli.cn"

func forwardCangyuanMJ(t *testing.T, body []byte, contentType, endpoint, base, mapped string, replies ...*http.Response) (*httpUpstreamSequenceRecorder, *gin.Context, *httptest.ResponseRecorder, error) {
	t.Helper()
	old := midjourneyAsyncPollInterval
	t.Cleanup(func() { midjourneyAsyncPollInterval = old })
	midjourneyAsyncPollInterval = time.Millisecond
	if len(replies) == 0 {
		replies = []*http.Response{
			mjResp(200, `{"id":"task_mj","status":"queued"}`),
			mjResp(200, `{"status":"completed","data":[{"url":"https://r/1.png"},{"url":"https://r/2.png"},{"url":"https://r/3.png"},{"url":"https://r/4.png"}]}`),
		}
	}
	up := &httpUpstreamSequenceRecorder{responses: replies}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: up}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	if err != nil {
		writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "invalid_request_error", Message: err.Error()})
		return up, c, rec, err
	}
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": base}}
	before := bytes.Clone(body)
	result, err := svc.ForwardImages(c.Request.Context(), c, account, body, parsed, mapped)
	require.Equal(t, before, body)
	require.Equal(t, base, account.GetOpenAIBaseURL())
	require.NotEmpty(t, parsed.Endpoint)
	if err == nil {
		require.Equal(t, 1, result.ImageCount)
		require.Equal(t, 4, result.DeliveredImageCount)
	}
	return up, c, rec, err
}

func TestCangyuanMidjourneyReferences(t *testing.T) {
	png := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	dataURL := "data:image/png;base64," + png
	const first = "https://example.com/1.jpg?x=1&y=%2B"
	const second = "https://example.com/2.webp"
	for _, tc := range []struct {
		name, endpoint, model, mapped, fields, host, path, prompt string
		images                                                    []string
	}{
		{"mj2_edits", openAIImagesEditsEndpoint, "mj2-midjourney", "", `"images":[{"image_url":"` + first + `"},{"image_url":"` + second + `"}]`, mjAIBase, openAIImagesEditsEndpoint, "draw", []string{first, second}},
		{"mj2_combines_in_order", openAIImagesGenerationsEndpoint, "mj2-midjourney", "", `"images":["` + second + `"],"image":"` + first + `"`, mjAIBase, openAIImagesEditsEndpoint, "draw", []string{first, second}},
		{"mj2_singular", openAIImagesEditsEndpoint, "mj2-midjourney", "", `"image":"` + first + `"`, mjAIBase, openAIImagesEditsEndpoint, "draw", []string{first}},
		{"mj2_without_references", openAIImagesGenerationsEndpoint, "mj2-midjourney", "", ``, mjAIBase, openAIImagesGenerationsEndpoint, "draw", nil},
		{"mj2_edits_without_references", openAIImagesEditsEndpoint, "mj2-midjourney", "", ``, mjAIBase, openAIImagesGenerationsEndpoint, "draw", nil},
		{"mapped_to_mj2", openAIImagesGenerationsEndpoint, "midjourney", "mj2-midjourney", `"images":[{"image_url":"` + first + `"}]`, mjAIBase, openAIImagesEditsEndpoint, "draw", []string{first}},
		{"mj_to_generations", openAIImagesEditsEndpoint, "midjourney", "", `"images":[{"image_url":"` + first + `"},"` + second + `"]`, mjAIBase, openAIImagesGenerationsEndpoint, "draw", []string{first, second}},
		{"mj_inline", openAIImagesGenerationsEndpoint, "midjourney", "", `"images":["` + first + `",{"image_url":"` + dataURL + `"}]`, "https://direct-api.cangyuansuanli.cn", openAIImagesGenerationsEndpoint, "draw", []string{first, dataURL}},
		{"mj_base64", openAIImagesEditsEndpoint, "midjourney", "", `"images":["` + png + `"]`, "https://direct-api.cangyuansuanli.cn", openAIImagesGenerationsEndpoint, "draw", []string{png}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := ""
			if tc.fields != "" {
				fields = "," + tc.fields
			}
			speed := `,"speed":"fast"`
			if tc.model == "mj2-midjourney" {
				speed = ""
			}
			body := []byte(`{"model":"` + tc.model + `","prompt":"draw","size":"9:16"` + speed + `,"response_format":"url","async":false` + fields + `}`)
			up, c, _, err := forwardCangyuanMJ(t, body, "application/json", tc.endpoint, mjAIBase+"/v1", tc.mapped)
			require.NoError(t, err)
			require.Len(t, up.reqs, 2)
			require.Equal(t, tc.path, GetActualOpenAIUpstreamEndpoint(c))
			require.Equal(t, tc.host+tc.path, up.reqs[0].URL.String())
			require.Equal(t, http.MethodGet, up.reqs[1].Method)
			require.Equal(t, tc.host+tc.path+"/task_mj", up.reqs[1].URL.String())
			got := gjson.ParseBytes(up.bodies[0])
			if len(tc.images) > 0 {
				var images []string
				require.NoError(t, json.Unmarshal([]byte(got.Get("images").Raw), &images))
				require.Equal(t, tc.images, images)
			} else {
				require.False(t, got.Get("images").Exists())
			}
			require.False(t, got.Get("image").Exists())
			require.Equal(t, tc.prompt, got.Get("prompt").String())
			require.Equal(t, "url", got.Get("response_format").String())
			require.True(t, got.Get("async").Bool())
			require.Equal(t, int64(1), got.Get("n").Int())
			if tc.model == "mj2-midjourney" || tc.mapped == "mj2-midjourney" {
				require.Equal(t, "mj2-midjourney", got.Get("model").String())
				require.False(t, got.Get("speed").Exists())
				require.Equal(t, "9:16", got.Get("size").String())
			} else {
				require.Equal(t, "9:16", got.Get("size").String())
				require.Equal(t, "fast", got.Get("speed").String())
			}
		})
	}
}

func TestCangyuanMJ2ContractsAreScopedToImagine(t *testing.T) {
	for _, model := range []string{"mj2-midjourney-blend", "mj2-midjourney-describe", "midjourney-v8.1", "midjourney-v8.2", "gpt-image-mj"} {
		require.False(t, isCangyuanMJImagine(mjAIBase, model), model)
	}
	require.Equal(t, "16:9", normalizedMJ2Size("1920x1080"))
	require.Equal(t, "9:16", normalizedMJ2Size("9:16"))
	require.Equal(t, "1:1", normalizedMJ2Size("4x4"))
	require.Empty(t, normalizedMJ2Size("7:8"))
	require.Empty(t, normalizedMJ2Size("auto"))
	require.Empty(t, normalizedMJ2Size("not-a-size"))
}

func TestCangyuanNiji8Contract(t *testing.T) {
	inline := "data:image/png;base64," + base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	body := []byte(`{"model":"midjourney-niji8","prompt":"anime cat","size":"16:9","quality":"hd","n":9,"response_format":"b64_json","images":["` + inline + `"]}`)
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase+"/v1", "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/edits", up.reqs[0].URL.String())
	got := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "midjourney-niji8", got.Get("model").String())
	require.Equal(t, "anime cat", got.Get("prompt").String())
	require.Equal(t, int64(4), got.Get("n").Int())
	require.Equal(t, "16:9", got.Get("size").String())
	require.Equal(t, "hd", got.Get("quality").String())
	require.Equal(t, "b64_json", got.Get("response_format").String())
	require.Equal(t, inline, got.Get("images.0").String())
	// Four returned images remain one fixed-price request.
	require.Equal(t, 1, imageBillingCount(&OpenAIImagesRequest{N: 1}, 4))
}

func TestCangyuanMJ2Base64ReferencesUseDirectNode(t *testing.T) {
	inline := "data:image/png;base64," + base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	body := []byte(`{"model":"mj2-midjourney","prompt":"cinematic portrait","images":["` + inline + `"]}`)
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/edits", up.reqs[0].URL.String())
	require.Equal(t, inline, gjson.GetBytes(up.bodies[0], "images.0").String())
}

func TestCangyuanNiji8RejectsMissingReferenceAndUnsupportedOptionsBeforeUpstream(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, body string
	}{
		{"edit_without_reference", openAIImagesEditsEndpoint, `{"model":"midjourney-niji8","prompt":"anime cat","size":"1:1","quality":"auto"}`},
		{"hd_unsupported_ratio", openAIImagesGenerationsEndpoint, `{"model":"midjourney-niji8","prompt":"anime cat","size":"14:1","quality":"hd"}`},
		{"legacy_ar_suffix", openAIImagesGenerationsEndpoint, `{"model":"midjourney-niji8","prompt":"anime cat --ar 16:9"}`},
		{"legacy_hd_suffix", openAIImagesGenerationsEndpoint, `{"model":"midjourney-niji8","prompt":"anime cat --hd=2k"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up, _, rec, err := forwardCangyuanMJ(t, []byte(tc.body), "application/json", tc.endpoint, mjAIBase, "")
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Empty(t, up.reqs)
		})
	}
}

func TestCangyuanMidjourneyInvalidReferencesNeverSubmitted(t *testing.T) {
	for _, tc := range []struct{ name, model, fields string }{
		{"mj2_data", "mj2-midjourney", `"image":"data:image/png;base64,AAAA"`},
		{"mj2_http", "mj2-midjourney", `"images":[{"image_url":"http://example.com/ref.jpg"}]`},
		{"mj2_limit", "mj2-midjourney", `"image":"https://a.com/1","images":["https://a.com/2","https://a.com/3","https://a.com/4","https://a.com/5","https://a.com/6"]`},
		{"mj_limit", "midjourney", `"images":["https://a.com/1","https://a.com/2","https://a.com/3","https://a.com/4","https://a.com/5"]`},
		{"malformed_item", "midjourney", `"images":["https://a.com/1",{}]`},
		{"private", "midjourney", `"image":"http://127.0.0.1/ref"`},
		{"invalid_data", "midjourney", `"images":["data:image/png;base64,not-valid"]`},
		{"mismatch", "midjourney", `"images":["data:image/jpeg;base64,` + base64.StdEncoding.EncodeToString(b64BackfillPNGBytes) + `"]`},
		{"multi_group", "midjourney", `"n":2`},
		{"mask", "mj2-midjourney", `"mask":"https://a.com/1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"` + tc.model + `","prompt":"cat",` + tc.fields + `}`)
			up, _, rec, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
			require.Error(t, err)
			require.Equal(t, 400, rec.Code)
			require.Empty(t, up.reqs)
			require.NotContains(t, rec.Body.String(), "base64,")
		})
	}
}

func TestCangyuanMidjourneyMultipart(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.SetRGBA(0, 0, color.RGBA{R: 200, A: 255})
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, img))
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "midjourney"))
	require.NoError(t, w.WriteField("prompt", "cat --iw 2 --aspect 3:4"))
	require.NoError(t, w.WriteField("size", "1024x1024"))
	require.NoError(t, w.WriteField("speed", "fast"))
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="image"; filename="input.png"`)
	header.Set("Content-Type", "image/png")
	file, err := w.CreatePart(header)
	require.NoError(t, err)
	_, err = file.Write(pngBytes.Bytes())
	require.NoError(t, err)
	require.NoError(t, w.Close())
	up, _, _, err := forwardCangyuanMJ(t, buf.Bytes(), w.FormDataContentType(), openAIImagesEditsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn/v1/images/generations", up.reqs[0].URL.String())
	require.Equal(t, "application/json", up.reqs[0].Header.Get("Content-Type"))
	got := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "cat --iw 2 --aspect 3:4", got.Get("prompt").String())
	require.Equal(t, "fast", got.Get("speed").String())
	require.Equal(t, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(pngBytes.Bytes()), got.Get("images.0").String())
}

func TestCangyuanMJ2RejectsMultipartImageUploads(t *testing.T) {
	var buf bytes.Buffer
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "mj2-midjourney"))
	require.NoError(t, w.WriteField("prompt", "cat"))
	file, err := w.CreateFormFile("image", "input.png")
	require.NoError(t, err)
	_, err = file.Write(pngBytes.Bytes())
	require.NoError(t, err)
	require.NoError(t, w.Close())
	up, _, rec, err := forwardCangyuanMJ(t, buf.Bytes(), w.FormDataContentType(), openAIImagesEditsEndpoint, mjAIBase, "")
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, up.reqs)
}
