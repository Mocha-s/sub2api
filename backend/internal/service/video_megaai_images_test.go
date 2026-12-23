package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMegaAiInlineImagesRemainUnchanged(t *testing.T) {
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	body := []byte(`{"images":["` + dataURL + `","https://example.com/input.png"],"referenceImages":["` + dataURL + `"],"prompt":"waves"}`)
	adapter := &megaAiVideoAdapter{}
	got, err := adapter.prepareInlineImages(context.Background(), body)
	require.NoError(t, err)
	require.Equal(t, string(body), string(got))
}

func TestMegaAiHTTPImagesNeedNoStorageOrDownload(t *testing.T) {
	adapter := &megaAiVideoAdapter{}
	body := []byte(`{"images":["https://example.com/a.png"],"prompt":"waves"}`)
	got, err := adapter.prepareInlineImages(context.Background(), body)
	require.NoError(t, err)
	require.JSONEq(t, string(body), string(got))
}

func TestMegaAiDispatchPreservesRemoteReferenceURLsBeforeSending(t *testing.T) {
	calls := 0
	adapter := &megaAiVideoAdapter{
		provider: &openAICompatibleVideoProvider{client: &http.Client{Transport: megaAiRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			var body map[string]any
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			require.Equal(t, []any{
				"https://b6e11e85bb1a04cbe005567e6076f313.r2.cloudflarestorage.com/canva/relay/assets/a.jpg",
				"https://b6e11e85bb1a04cbe005567e6076f313.r2.cloudflarestorage.com/canva/relay/assets/b.jpg?sig=abc",
			}, body["referenceImages"])
			require.NotContains(t, body, "images")
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"upstream","status":"queued"}`))}, nil
		})}},
	}
	account := &Account{Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test", "base_url": "https://megaviews.top/v1"}}
	result, err := adapter.Create(context.Background(), account, []byte(`{"prompt":"waves","images":["https://b6e11e85bb1a04cbe005567e6076f313.r2.cloudflarestorage.com/canva/relay/assets/a.jpg","https://b6e11e85bb1a04cbe005567e6076f313.r2.cloudflarestorage.com/canva/relay/assets/b.jpg?sig=abc"]}`), "application/json", "T1-seedance-2.5")
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "upstream", result.ProviderTaskID)
}
