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

func TestNormalizeMidjourneyStructuredOptionsAndPromptCommands(t *testing.T) {
	body := []byte(`{"model":"midjourney","prompt":"cat --ar 16:09 --version V9 --s 250 --no watermark","size":"016:009","version":"V9","stylize":250,"no":"watermark","speed":"FAST"}`)
	normalized, options, err := normalizeMidjourneyJSONOptions(body, "midjourney")
	require.NoError(t, err)
	require.Equal(t, "cat", gjson.GetBytes(normalized, "prompt").String())
	require.Equal(t, "16:9", gjson.GetBytes(normalized, "size").String())
	require.Equal(t, "9", gjson.GetBytes(normalized, "version").String())
	require.Equal(t, "fast", gjson.GetBytes(normalized, "speed").String())
	require.Equal(t, "9", options["version"])
	require.Equal(t, "16:9", options["size"])
	require.Equal(t, "250", options["stylize"])
	require.Equal(t, "watermark", options["no"])
	require.Equal(t, "V9", gjson.GetBytes(body, "version").String(), "the caller's buffer is not modified")
}

func TestNormalizeMidjourneyDimensionsToAspectRatio(t *testing.T) {
	normalized, options, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"midjourney","prompt":"square poster","size":"1024x1024"}`), "midjourney")
	require.NoError(t, err)
	require.Equal(t, "1:1", options["size"])
	require.Equal(t, "1:1", gjson.GetBytes(normalized, "size").String())
}

func TestNormalizeMidjourneyRejectsConflictsAndUnsupportedCombinations(t *testing.T) {
	for _, tc := range []struct {
		name, model, body, message string
	}{
		{"size_conflict", "midjourney", `{"model":"midjourney","prompt":"cat --ar 16:9","size":"9:16"}`, "conflicts"},
		{"version_conflict", "midjourney", `{"model":"midjourney","prompt":"cat","version":"7","niji_version":"6"}`, "mutually exclusive"},
		{"official_4k", "midjourney", `{"model":"midjourney","prompt":"cat","version":"9","resolution":"4k","speed":"fast"}`, "third-party native V9"},
		{"third_party_speed", "mj2-midjourney", `{"model":"mj2-midjourney","prompt":"cat","speed":"fast"}`, "speed is not configurable"},
		{"wrong_third_party_niji_version", "mj2-midjourney", `{"model":"mj2-midjourney","prompt":"cat","niji_version":"8"}`, "unsupported Niji version"},
		{"wrong_official_niji_version", "midjourney", `{"model":"midjourney","prompt":"cat","niji_version":"5"}`, "unsupported Niji version"},
		{"hd_ratio", "midjourney", `{"model":"midjourney","prompt":"cat","size":"5:1","hd":true}`, "cannot exceed 4:1"},
		{"niji_cref", "midjourney", `{"model":"midjourney","prompt":"cat","niji_version":"7","cref":"https://example.com/ref.png"}`, "cref is supported only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := normalizeMidjourneyJSONOptions([]byte(tc.body), tc.model)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

func TestMidjourney4KTierCandidate(t *testing.T) {
	require.Equal(t, []string{"4k", "fast"}, midjourneyTierCandidatesFromJSON([]byte(`{"model":"mj2-midjourney","resolution":"4k","speed":"fast"}`)))
	require.Equal(t, []string{"fast", "hd"}, midjourneyTierCandidatesFromJSON([]byte(`{"model":"midjourney","resolution":"2k","speed":"fast"}`)))
}

func TestCangyuanMidjourneyForwardsStructuredOptionsAndAspectRatio(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"midjourney","prompt":"cinematic city --ar 21:9 --v 9 --s 250","size":"21:9","version":"9","resolution":"2k","speed":"fast","stylize":250,"chaos":10,"weird":30,"seed":123,"no":"text","raw":true,"tile":false,"stop":50,"iw":1.5,"sref":"https://example.com/style.jpg","sw":30}`)
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	got := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "cinematic city", got.Get("prompt").String())
	require.Equal(t, "21:9", got.Get("size").String())
	require.Equal(t, "9", got.Get("version").String())
	require.Equal(t, "2k", got.Get("resolution").String())
	require.Equal(t, "fast", got.Get("speed").String())
	require.Equal(t, int64(250), got.Get("stylize").Int())
	require.Equal(t, int64(10), got.Get("chaos").Int())
	require.Equal(t, int64(30), got.Get("weird").Int())
	require.Equal(t, int64(123), got.Get("seed").Int())
	require.Equal(t, "text", got.Get("no").String())
	require.True(t, got.Get("raw").Bool())
	require.False(t, got.Get("tile").Bool())
	require.Equal(t, int64(50), got.Get("stop").Int())
	require.Equal(t, 1.5, got.Get("iw").Float())
	require.Equal(t, "https://example.com/style.jpg", got.Get("sref").String())
	require.Equal(t, int64(30), got.Get("sw").Int())
}

func TestParseMidjourneyStoresNormalizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"midjourney","prompt":"cat --ar 16:09","size":"16:9"}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	require.Equal(t, "cat", gjson.GetBytes(parsed.Body, "prompt").String())
	require.Equal(t, "16:9", parsed.Size)
}

func TestParseMidjourneyRequiresSingleGrid(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"midjourney","prompt":"cat","n":4}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	_, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
	require.ErrorContains(t, err, "n=1")
}
