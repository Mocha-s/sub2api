//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func TestGeminiImagesFamilyMatchesAliasesAndCase(t *testing.T) {
	for _, model := range []string{"gemini-nano-banana-2.1", "gemini-nano-banana-3", "nano-banana2-2k", "vendor-BANANA-next", "prefix.GeMiNi.suffix", "[yu]gemini-nano-banana-3"} {
		require.True(t, IsGeminiImagesFamily(model), model)
	}
	require.False(t, IsGeminiImagesFamily("gpt-image-2"))
}

func TestBananaImageModelMatchesBananaFamily(t *testing.T) {
	require.False(t, IsBananaImageModel("gemini-3.1-flash-image"))
	for _, model := range []string{"nano-banana2-2k", "banana2-2k", "nano-banana-pro-4k", "gemini-nano-banana-3", "[Mo]nano-banana3"} {
		require.True(t, IsBananaImageModel(model), model)
	}
}

type geminiReferenceImageUpstream struct {
	publicOnly       bool
	redirectRejected bool
}

func (u *geminiReferenceImageUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.publicOnly = HTTPUpstreamPublicHostsOnly(req.Context())
	redirectTarget, _ := url.Parse("https://user:pass@image.example/redirect.png")
	u.redirectRejected = ValidateHTTPRedirect(req.Context(), redirectTarget) != nil
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/png"}}, Body: io.NopCloser(bytes.NewReader(png))}, nil
}

func (u *geminiReferenceImageUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestFetchGeminiReferenceImageUsesSafeUpstream(t *testing.T) {
	upstream := &geminiReferenceImageUpstream{}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	data, mimeType, err := svc.fetchGeminiReferenceImage(context.Background(), &Account{ID: 7}, "https://image.example/in.png")
	require.NoError(t, err)
	require.Equal(t, "image/png", mimeType)
	require.NotEmpty(t, data)
	require.True(t, upstream.publicOnly)
	require.True(t, upstream.redirectRejected)
}

func TestFetchGeminiReferenceImageRejectsUnsafeURLs(t *testing.T) {
	svc := &OpenAIGatewayService{httpUpstream: &geminiReferenceImageUpstream{}}
	for _, imageURL := range []string{"file:///etc/passwd", "https://user:pass@image.example/a.png", "http://127.0.0.1/a.png"} {
		t.Run(imageURL, func(t *testing.T) {
			_, _, err := svc.fetchGeminiReferenceImage(context.Background(), nil, imageURL)
			require.Error(t, err)
		})
	}
}
