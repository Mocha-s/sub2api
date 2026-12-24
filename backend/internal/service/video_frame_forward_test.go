//go:build unit

package service

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVideoAdaptersPreserveOptionalFrameURLs(t *testing.T) {
	body := []byte(`{"model":"m","prompt":"p","first_frame_url":{"url":"https://first.example/a","meta":[1,true]},"last_frame_url":["https://last.example/b",null]}`)
	tests := map[string]func([]byte) ([]byte, error){
		"openai duration":  func(body []byte) ([]byte, error) { return openAIDurationCreateBody(body, "m") },
		"cangyuan":         func(body []byte) ([]byte, error) { return cangyuanReferenceCreateBody(body, "m") },
		"seedance":         func(body []byte) ([]byte, error) { return seedanceCreateBody(body, "m") },
		"newapi":           func(body []byte) ([]byte, error) { return seedanceCreateBody(body, "m") },
		"auto generations": func(body []byte) ([]byte, error) { return seedanceCreateBody(body, "m") },
		"megaai":           func(body []byte) ([]byte, error) { return megaAiCreateBody(body, "m") },
		"jimeng legacy":    func(body []byte) ([]byte, error) { return adaptJimengVideoGenerationsCompatBody(body, true) },
		"jimeng modern":    func(body []byte) ([]byte, error) { return normalizeJimengModernFrames(body, "m") },
	}
	for name, adapt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := adapt(body)
			require.NoError(t, err)
			assertFrameFieldsEqual(t, body, got)
		})
	}

	for name, adapt := range tests {
		t.Run(name+" absent", func(t *testing.T) {
			got, err := adapt([]byte(`{"model":"m","prompt":"p"}`))
			require.NoError(t, err)
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(got, &payload))
			require.NotContains(t, payload, "first_frame_url")
			require.NotContains(t, payload, "last_frame_url")
		})
	}
}

func normalizeJimengModernFrames(body []byte, model string) ([]byte, error) {
	got, _, err := normalizeJimengOpenAIVideoGenerationsBodyWithShape(body, model, true)
	return got, err
}

func TestNormalizeVideoTaskMultipartPreservesFrameURLs(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	require.NoError(t, w.WriteField("model", "m"))
	require.NoError(t, w.WriteField("prompt", "p"))
	require.NoError(t, w.WriteField("first_frame_url", `{"url":"https://first.example/a"}`))
	require.NoError(t, w.WriteField("last_frame_url", "https://last.example/b"))
	require.NoError(t, w.Close())

	got, _, err := NormalizeVideoTaskRequestBody(body.Bytes(), w.FormDataContentType())
	require.NoError(t, err)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(got, &payload))
	require.JSONEq(t, `"{\"url\":\"https://first.example/a\"}"`, string(payload["first_frame_url"]))
	require.JSONEq(t, `"https://last.example/b"`, string(payload["last_frame_url"]))
}

func assertFrameFieldsEqual(t *testing.T, input, output []byte) {
	t.Helper()
	var in, out map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(input, &in))
	require.NoError(t, json.Unmarshal(output, &out))
	for _, key := range []string{"first_frame_url", "last_frame_url"} {
		require.JSONEq(t, string(in[key]), string(out[key]), key)
	}
}
