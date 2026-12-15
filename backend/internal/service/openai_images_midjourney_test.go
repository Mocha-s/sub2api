//go:build unit

package service

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMidjourneyModelFamily(t *testing.T) {
	for _, m := range []string{"midjourney", "Midjourney-全系列", "midjourney-v8.1", "mj2-midjourney", "MJ2-midjourney-blend", "gpt-image-mj", " GPT-IMAGE-MJ "} {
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

func TestParseMidjourneyRequestSetsTiers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"midjourney","prompt":"cat","speed":"turbo","async":true}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.Equal(t, []string{"turbo"}, parsed.MidjourneyTierCandidates)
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
