//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTaskLogDetailVideoReferencesAndPublicPricing(t *testing.T) {
	detail := TaskLogDetail{TaskID: "task_test"}
	detail.SetVideoParameters("public", []byte(`{
		"aspect_ratio":"9:16","duration":"8","referenceImages":["one","two"],"referenceAudios":[],
		"content":[{"type":"video_url","video_url":{"url":"https://private.invalid/a"},"role":"reference_video"}],
		"prompt":"private","account_id":20}`), []byte(`{
		"billing_mode":"video","billing_model":"provider-only","rate_multiplier":0,"unit_price_usd":0,
		"effective":{"resolution":"720p","seconds":8,"video_count":5},"reference_video_seconds":12,
		"initial_cost_usd":200,"final_cost_usd":200,"account_cost_usd":7,"account_rate_multiplier":42}`))
	body, err := json.Marshal(detail)
	require.NoError(t, err)
	require.JSONEq(t, `{"task_id":"task_test",
		"request":{"aspect_ratio":"9:16","resolution":"720p","seconds":8,"image_count":2,"video_count":1,"audio_count":0},
		"billing":{"billing_mode":"video","unit_price_usd":0,"rate_multiplier":0,"billing_seconds":8}}`, string(body))
}

func TestTaskLogDetailInvalidOrMissingParameters(t *testing.T) {
	for _, raw := range []string{
		`{"ratio":"16:9","images":[`,
		`{"ratio":"https://private.invalid","resolution":"private","images":null,"videos":[{}],"referenceVideos":"not an array","duration_ms":5500}`,
		`{"ratio":"16:9","image":"` + strings.Repeat("a", VideoDiagnosticsReadLimit) + `"}`,
	} {
		detail := TaskLogDetail{}
		detail.SetVideoParameters("model", []byte(raw), []byte(`{"billing_mode":"private","billing_model":"private","effective":{"video_count":1}}`))
		require.Equal(t, TaskLogDetail{}, detail)
	}
	detail := TaskLogDetail{}
	detail.SetVideoParameters("demo", []byte(`{"seconds":7,"audios":[]}`), []byte(`{"billing_mode":"per_request","effective":{"seconds":7}}`))
	require.Equal(t, 7, detail.Request.Seconds)
	require.Equal(t, new(0), detail.Request.AudioCount)
	require.Equal(t, TaskLogBilling{BillingMode: BillingModePerRequest}, detail.Billing)
}

func TestTaskLogDetailImageReferenceInputs(t *testing.T) {
	detail := TaskLogDetail{}
	body, truncated := SanitizeImageTaskLogRequestBody([]byte(`{"image":{"image_url":{"url":"data:image/png;base64,private"}},"n":4,
		"generationConfig":{"imageConfig":{"imageSize":"2K","aspectRatio":"4:3"}}}`))
	require.False(t, truncated)
	detail.SetImageParameters("", body)
	require.Equal(t, TaskLogRequest{ImageCount: new(1), Resolution: "2K", AspectRatio: "4:3"}, detail.Request)
}
