package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type megaAiRoundTripFunc func(*http.Request) (*http.Response, error)

func (f megaAiRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMegaAiDurationDoesNotExcludeMatchingAccount(t *testing.T) {
	account := &Account{ID: 736, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"base_url": "https://newapi.megabyai.cc", "api_key": "test-key",
		"model_mapping": map[string]any{"T1-seedance-2.5": "T1-seedance-2.5"},
	}}
	body := []byte(`{"model":"T1-seedance-2.5","prompt":"waves","duration":15}`)
	provider := NewAccountVideoTaskProvider(nil, nil).(*accountVideoTaskProvider)
	require.True(t, account.IsModelSupported("T1-seedance-2.5"))
	err := provider.ValidateCreate(context.Background(), account, body, "application/json", "T1-seedance-2.5")
	require.Error(t, err)
	require.True(t, isVideoTaskPreSubmitAdapterMismatch(err))
	account.Credentials[VideoAdapterMetadataKey] = VideoAdapterMegaAi
	require.NoError(t, provider.ValidateCreate(context.Background(), account, body, "application/json", "T1-seedance-2.5"))
	forwarded, err := megaAiCreateBody(body, "T1-seedance-2.5")
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(forwarded, &payload))
	require.Equal(t, float64(15), payload["duration"])
	require.NotContains(t, payload, "seconds")
}

func TestMegaAiAllConfiguredModelsDispatchCanonicalRequests(t *testing.T) {
	models := []string{"T1-seedance-2.5", "T2-seedance-2.5", "T3-seedance-2.0", "video-sd20-10s", "sd2-full-480p-15s", "seedance-2.0-m5", "seedance-2.5-m2", "seedance-2.5-m5", "seedance-2.5-flf-m5", "seedance-2.0-fast-m5", "seedance-2.0-mini-m5"}
	for _, model := range models {
		for _, base := range []string{"https://megaviews.top/v1", "https://www.megaviews.top", "https://newapi.megaviews.top/v1/", "https://newapi.megabyai.cc"} {
			t.Run(model+"/"+base, func(t *testing.T) {
				calls := 0
				client := &http.Client{Transport: megaAiRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, "/v1/videos", req.URL.Path)
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, "Bearer test-key", req.Header.Get("Authorization"))
					var body map[string]json.RawMessage
					require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					require.JSONEq(t, `"`+model+`"`, string(body["model"]))
					require.Equal(t, "15", string(body["duration"]))
					require.JSONEq(t, `"1080p"`, string(body["resolution"]))
					require.JSONEq(t, `"16:9"`, string(body["ratio"]))
					require.JSONEq(t, `["reference.mp4"]`, string(body["referenceVideos"]))
					require.JSONEq(t, `["reference.mp3"]`, string(body["referenceAudios"]))
					require.NotContains(t, body, "generate_audio")
					require.NotContains(t, body, "size")
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"upstream-task","status":"queued"}`))}, nil
				})}
				account := &Account{ID: 736, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": base, "api_key": "test-key", "video_adapter": "megaai", "model_mapping": map[string]any{model: model}}}
				adapter := &megaAiVideoAdapter{provider: &openAICompatibleVideoProvider{client: client}}
				result, err := adapter.Create(context.Background(), account, []byte(`{"model":"client-alias","prompt":"waves","seconds":"15.0","size":"1920x1080","generate_audio":true,"referenceVideos":["reference.mp4"],"referenceAudios":["reference.mp3"]}`), "application/json", account.GetMappedModel(model))
				require.NoError(t, err)
				require.Equal(t, 1, calls)
				require.Equal(t, "upstream-task", result.ProviderTaskID)
			})
		}
	}
}

func TestMegaAiCreateBodyOmitsAudioToggleButPreservesAudioReferences(t *testing.T) {
	body, err := megaAiCreateBody([]byte(`{"model":"client-model","prompt":"waves","seconds":15,"generate_audio":true,"referenceAudios":["https://cdn.example/audio.mp3"],"images":["https://cdn.example/image.jpg"]}`), "new-model-added-by-mapping")

	require.NoError(t, err)
	require.JSONEq(t, `{"model":"new-model-added-by-mapping","prompt":"waves","duration":15,"referenceAudios":["https://cdn.example/audio.mp3"],"referenceImages":["https://cdn.example/image.jpg"]}`, string(body))
}

func TestMegaAiCreateBodyMapsAndMergesReferenceImageAliases(t *testing.T) {
	signed := "https://cdn.example/reference.jpg?X-Amz-Credential=key%2Fscope&X-Amz-Signature=abc123"
	body := []byte(`{"model":"agmg-seedance-2.5-4","prompt":"人物@图片3\u00a0穿上@图片2\u00a0在大街@图片1\u00a0上@图片1\u00a0奔跑","duration":4,"size":"480x854","omni_reference_task_type":"reference","images":["` + signed + `","https://cdn.example/image-2.jpg","https://cdn.example/image-3.jpg"]}`)

	forwarded, err := megaAiCreateBody(body, "T4-seedance-2.5")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"T4-seedance-2.5","prompt":"人物@图片3\u00a0穿上@图片2\u00a0在大街@图片1\u00a0上@图片1\u00a0奔跑","duration":4,"resolution":"480p","ratio":"9:16","referenceImages":["`+signed+`","https://cdn.example/image-2.jpg","https://cdn.example/image-3.jpg"]}`, string(forwarded))

	var payload map[string]any
	require.NoError(t, json.Unmarshal(forwarded, &payload))
	require.NotContains(t, payload, "images")
	require.NotContains(t, payload, "omni_reference_task_type")
}

func TestMegaAiCreateBodyMergesBothReferenceImageAliasesInStableOrder(t *testing.T) {
	body := []byte(`{"referenceImages":["https://cdn.example/canonical.jpg"],"images":["https://cdn.example/canonical.jpg","https://cdn.example/alias.jpg"]}`)

	forwarded, err := megaAiCreateBody(body, "T4-seedance-2.5")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"T4-seedance-2.5","referenceImages":["https://cdn.example/canonical.jpg","https://cdn.example/canonical.jpg","https://cdn.example/alias.jpg"]}`, string(forwarded))
	var payload map[string]any
	require.NoError(t, json.Unmarshal(forwarded, &payload))
	require.NotContains(t, payload, "images")
}

func TestMegaAiCreateBodyKeepsReferenceImagesWhenImagesAbsent(t *testing.T) {
	body, err := megaAiCreateBody([]byte(`{"referenceImages":["https://cdn.example/one.jpg","https://cdn.example/two.jpg"]}`), "T4-seedance-2.5")

	require.NoError(t, err)
	require.JSONEq(t, `{"model":"T4-seedance-2.5","referenceImages":["https://cdn.example/one.jpg","https://cdn.example/two.jpg"]}`, string(body))
}

func TestMegaAiDurationAndSizeNormalization(t *testing.T) {
	for _, duration := range []string{`15`, `15.0`, `1.5e1`, `"15"`, `"15.000"`} {
		body, err := megaAiCreateBody([]byte(`{"duration":`+duration+`,"size":"720x1280"}`), "Seedance-ExactCase")
		require.NoError(t, err)
		require.JSONEq(t, `{"model":"Seedance-ExactCase","duration":15,"resolution":"720p","ratio":"9:16"}`, string(body))
	}
	for _, duration := range []string{`1.5`, `null`, `true`, `"15.000000000000001"`} {
		_, err := megaAiCreateBody([]byte(`{"duration":`+duration+`}`), "video-model")
		require.Error(t, err)
	}
	body, err := megaAiCreateBody([]byte(`{"size":"1920x1080","resolution":"480p","ratio":"1:1","seconds":5,"duration":15}`), "video-model")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"video-model","duration":5,"resolution":"480p","ratio":"1:1"}`, string(body))
}

func TestMegaAi768pSizeNormalization(t *testing.T) {
	body, err := megaAiCreateBody([]byte(`{"size":"1366x768"}`), "minimax-h3-f-quick")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"minimax-h3-f-quick","resolution":"768p","ratio":"16:9"}`, string(body))
}

func TestMegaAiFastModelRejects768p(t *testing.T) {
	_, err := megaAiCreateBody([]byte(`{"resolution":"768p"}`), "minimax-h3-f-fast")
	require.Equal(t, "VIDEO_TASK_INVALID_REQUEST", infraerrors.Reason(err))
	require.Equal(t, "This model does not support 768p. Choose another resolution.", infraerrors.Message(err))
}

func TestMegaAiPortraitSizeMatchesBillingResolution(t *testing.T) {
	seconds := 15
	base, tier := 0.2, 1.2
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideoReference, VideoDefaultSeconds: &seconds, VideoPricePerSecond: &base,
		Intervals: []PricingInterval{{TierLabel: "1080p", VideoPricePerSecond: &tier}}}
	body := []byte(`{"prompt":"waves","size":"1080x1920","duration":15}`)
	quote, err := ResolveVideoTaskQuote(body, "video-model", pricing, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "1080p", quote.Effective.Resolution)
	require.Equal(t, 18.0, quote.GrossCostUSD)
	forwarded, err := megaAiCreateBody(body, "video-model")
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(forwarded, &payload))
	require.Equal(t, quote.Effective.Resolution, payload["resolution"])
	require.Equal(t, "9:16", payload["ratio"])
}
