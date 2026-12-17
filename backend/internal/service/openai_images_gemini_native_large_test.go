//go:build unit

package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type nativeImageFileResponse struct {
	*os.File
	header       http.Header
	status       int
	largestWrite int
}

func (w *nativeImageFileResponse) Write(b []byte) (int, error) {
	w.largestWrite = max(w.largestWrite, len(b))
	return w.File.Write(b)
}

func (w *nativeImageFileResponse) WriteString(s string) (int, error) {
	w.largestWrite = max(w.largestWrite, len(s))
	return w.File.WriteString(s)
}

func (w *nativeImageFileResponse) Header() http.Header    { return w.header }
func (w *nativeImageFileResponse) WriteHeader(status int) { w.status = status }

func TestForwardGeminiNativeImagesOver128MiB(t *testing.T) {
	// A zero stride lets the PNG encoder reuse one opaque scanline for a real 8K image.
	row := make([]byte, 8192*4)
	for i := 3; i < len(row); i += 4 {
		row[i] = 255
	}
	payload, err := os.Create(filepath.Join(t.TempDir(), "8k.base64"))
	require.NoError(t, err)
	defer payload.Close()
	digest := sha256.New()
	enc := base64.NewEncoder(base64.StdEncoding, io.MultiWriter(payload, digest))
	encodePNG := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encodePNG.Encode(enc, &image.RGBA{Pix: row, Rect: image.Rect(0, 0, 8192, 4096)}))
	require.NoError(t, enc.Close())
	encodedSize, err := payload.Seek(0, io.SeekCurrent)
	require.NoError(t, err)
	require.Greater(t, encodedSize, int64(128<<20))
	t.Logf("8192x4096 PNG base64 payload: %d bytes", encodedSize)

	for _, tc := range []struct{ endpoint, format, inputs, marker string }{
		{openAIImagesGenerationsEndpoint, "b64_json", "", `"b64_json":"`},
		{openAIImagesEditsEndpoint, "url", `,"images":["data:image/png;base64,` + fixtureGeminiPixel + `"]`, `"url":"data:image/png;base64,`},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":"gemini-nano-banana-3","prompt":"draw","size":"16:9","quality":"8k","response_format":%q%s}`, tc.format, tc.inputs))
			out, err := os.Create(filepath.Join(t.TempDir(), "response.json"))
			require.NoError(t, err)
			defer out.Close()
			writer := &nativeImageFileResponse{File: out, header: http.Header{}}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, tc.endpoint, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Request-Id": {"native-large"}}, Body: io.NopCloser(io.MultiReader(
				strings.NewReader(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"`),
				io.NewSectionReader(payload, 0, encodedSize),
				strings.NewReader(`"}}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":23,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":23}]}}`),
			))}}
			svc := newOpenAIImagesTestService(upstream)
			account := newOpenAIImagesAPIKeyAccount()
			account.Platform = PlatformGemini
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(t.Context(), c, account, body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, writer.status)
			require.LessOrEqual(t, writer.largestWrite, 1<<20)
			require.Equal(t, "native-large", writer.header.Get("X-Request-Id"))
			require.Equal(t, 1, result.DeliveredImageCount)
			require.Equal(t, []string{"8192x4096"}, result.ImageOutputSizes)
			require.Equal(t, 23, result.Usage.ImageOutputTokens)

			prefix := make([]byte, 512)
			_, err = out.ReadAt(prefix, 0)
			require.NoError(t, err)
			start := bytes.Index(prefix, []byte(tc.marker))
			require.NotEqual(t, -1, start)
			start += len(tc.marker)
			got := sha256.New()
			n, err := io.Copy(got, io.NewSectionReader(out, int64(start), encodedSize))
			require.NoError(t, err)
			require.Equal(t, encodedSize, n)
			require.Equal(t, digest.Sum(nil), got.Sum(nil))
			var quote [1]byte
			_, err = out.ReadAt(quote[:], int64(start)+encodedSize)
			require.NoError(t, err)
			require.Equal(t, byte('"'), quote[0])
		})
	}
}

func TestNativeImageResponseLimitsAndErrors(t *testing.T) {
	valid := `{"candidates":[{"content":{"parts":[{"inline_data":{"mime_type":"image/jpeg","data":"` + fixtureGeminiPixel[:16] + `\r\n` + fixtureGeminiPixel[16:] + `"}}]}}]}`
	for _, tc := range []struct {
		name, payload, errorCode string
		limit                    int64
	}{
		{"exact image limit", valid, "", int64(len(valid))},
		{"over image limit", valid + " ", "too_large", int64(len(valid))},
		{"invalid second image", strings.Replace(valid, `]}}]}`, `,{"inlineData":{"mimeType":"image/png","data":"%%%"}}]}}]}`, 1), "invalid", 0},
		{"policy after image", strings.Replace(valid, `]}}]}`, `]},"finishReason":"IMAGE_SAFETY"}]}`, 1), "IMAGE_SAFETY", 0},
		{"wrapped error envelope", `[{"response":{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota"}}}]`, "RESOURCE_EXHAUSTED", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newOpenAIImagesTestContext(t, nil)
			svc := newOpenAIImagesTestService(nil)
			svc.cfg.Gateway.ImageResponseReadMaxBytes = tc.limit
			svc.cfg.Gateway.UpstreamResponseReadMaxBytes = 8
			resp := &http.Response{Body: io.NopCloser(strings.NewReader(tc.payload))}
			_, count, sizes, err := svc.writeNativeImagesResponse(c, resp, &OpenAIImagesRequest{ResponseFormat: "url"}, "model")
			switch tc.errorCode {
			case "":
				require.NoError(t, err)
				require.Equal(t, 1, count)
				require.Equal(t, []string{"1x1"}, sizes)
				require.Contains(t, rec.Body.String(), `"url":"data:image/png;base64,`+fixtureGeminiPixel+`"`)
			case "too_large":
				require.ErrorIs(t, err, ErrUpstreamResponseBodyTooLarge)
				require.Equal(t, http.StatusBadGateway, rec.Code)
			case "invalid":
				require.ErrorContains(t, err, "invalid Gemini image output")
				require.Empty(t, rec.Body.Bytes())
				require.Zero(t, count)
			default:
				var upstream *OpenAIImagesUpstreamError
				require.ErrorAs(t, err, &upstream)
				require.Equal(t, tc.errorCode, upstream.Code)
				require.Empty(t, rec.Body.Bytes())
				require.Zero(t, count)
			}
		})
	}
}
