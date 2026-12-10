package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiChatDeliversImages(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PzWvWQAAAABJRU5ErkJggg=="
	const gif = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="
	const first = `{"inlineData":{"mimeType":"image/png","data":"` + png + `"}}`
	const second = `{"inline_data":{"mime_type":"image/gif","data":"` + gif + `"}}`
	const hidden = `{"thought":true,"inlineData":{"mimeType":"image/gif","data":"` + gif + `"}}`
	const invalid = `{"inlineData":{"mimeType":"image/png","data":"bm90IGFuIGltYWdl"}}`
	event := func(parts string) string {
		return `{"candidates":[{"content":{"parts":[` + parts + `]},"finishReason":"STOP"}]}`
	}
	want := []string{"data:image/png;base64," + png, "data:image/gif;base64," + gif}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			parts := `{"text":"here"},` + hidden + `,` + invalid + `,` + first + `,` + second
			upstreamBody := event(parts)
			if stream {
				upstreamBody = "data: " + event(first) + "\n\ndata: " + event(parts) + "\n\ndata: [DONE]\n\n"
			}
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(upstreamBody))}}}
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: upstream}
			body := []byte(fmt.Sprintf(`{"model":"gemini-2.5-flash-image","modalities":["image","text"],"stream":%t,"messages":[{"role":"user","content":"draw"}]}`, stream))
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
			result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiCompatThinkingTestAccount(), body)
			require.NoError(t, err)
			var urls []string
			var text strings.Builder
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				field := "choices.0.message"
				if stream {
					line, _ = strings.CutPrefix(line, "data: ")
					field = "choices.0.delta"
				}
				message := gjson.Get(line, field)
				text.WriteString(message.Get("content").String())
				for _, img := range message.Get("images").Array() {
					require.Equal(t, "image_url", img.Get("type").String())
					urls = append(urls, img.Get("image_url.url").String())
				}
			}
			require.Equal(t, want, urls)
			require.Equal(t, "here", text.String())
			require.Equal(t, 2, result.ImageCount)
			require.Equal(t, 2, result.DeliveredImageCount)
			require.JSONEq(t, `["TEXT","IMAGE"]`, gjson.GetBytes(upstream.requestBodies[0], "generationConfig.responseModalities").Raw)
		})
	}
}

func TestNanoBananaChatDefaultStreamReturnsDownloadableImage(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a7xkAAAAASUVORK5CYII="
	body := []byte(`{"model":"nano-banana2-4k","stream":true,"messages":[{"role":"user","content":"draw"}]}`)
	c, rec := newAntigravityCompatContext(http.MethodPost, "/chat/completions", body)
	payload := `data: {"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + png + `"}}]},"finishReason":"STOP"}]}` + "\n\n"
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}}}}
	result, err := svc.ForwardAsChatCompletions(t.Context(), c, geminiCompatThinkingTestAccount(), body)
	require.NoError(t, err)
	require.Equal(t, 1, result.ImageCount)
	require.Contains(t, rec.Body.String(), "![image](data:image/png;base64,"+png+")")
	repo := &imageLogMemoryRepo{}
	logs := NewImageTaskLogService(repo, nil)
	defer logs.Stop()
	entry := &ImageTaskLogEntry{UserID: 7}
	logs.Start(t.Context(), entry)
	capture := NewImageTaskLogCapture()
	capture.Write(rec.Body.Bytes(), true)
	out, failed := capture.Result(true)
	logs.Finish(t.Context(), entry, 200, out, failed)
	data, mime, err := logs.Content(t.Context(), 7, entry.TaskID, 0)
	require.NoError(t, err)
	require.Equal(t, "image/png", mime)
	require.Equal(t, png, base64.StdEncoding.EncodeToString(data))
	require.Equal(t, 1, repo.entry.SuccessCount)
}

func TestGeminiChatEmptyImageFails(t *testing.T) {
	for _, stream := range []bool{false, true} {
		body := []byte(fmt.Sprintf(`{"model":"nano-banana2-4k","stream":%t,"messages":[{"role":"user","content":"draw"}]}`, stream))
		c, rec := newAntigravityCompatContext(http.MethodPost, "/chat/completions", body)
		payload := `{"candidates":[{"content":{"parts":[{"text":"unavailable"}]},"finishReason":"STOP"}]}`
		if stream {
			payload = "data: " + payload + "\n\n"
		}
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}}}}
		result, err := svc.ForwardAsChatCompletions(t.Context(), c, geminiCompatThinkingTestAccount(), body)
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, rec.Body.String(), "Gemini returned no image output")
		if !stream {
			require.Equal(t, 502, rec.Code)
		} else {
			require.Contains(t, rec.Body.String(), "[DONE]")
		}
	}
}

func TestGeminiResponseToChatCompletionsPreservesInlineData(t *testing.T) {
	tests := []struct {
		name  string
		parts []any
		want  string
	}{
		{
			name: "image only",
			parts: []any{
				map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "aW1hZ2U="}},
			},
			want: "![image](data:image/png;base64,aW1hZ2U=)",
		},
		{
			name: "text and image",
			parts: []any{
				map[string]any{"text": "rendered image:\n"},
				map[string]any{"inlineData": map[string]any{"mimeType": "image/webp", "data": "d2VicA=="}},
			},
			want: "rendered image:\n![image](data:image/webp;base64,d2VicA==)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			geminiResp := map[string]any{
				"candidates": []any{map[string]any{
					"content":      map[string]any{"parts": tt.parts},
					"finishReason": "STOP",
				}},
			}
			rawData, err := json.Marshal(geminiResp)
			require.NoError(t, err)

			got, _, err := geminiResponseToChatCompletions(geminiResp, "gemini-test", rawData, nil, true)
			require.NoError(t, err)
			require.Len(t, got.Choices, 1)

			var content string
			require.NoError(t, json.Unmarshal(got.Choices[0].Message.Content, &content))
			require.Equal(t, tt.want, content)
			require.Equal(t, "stop", got.Choices[0].FinishReason)
		})
	}
}

func TestGeminiResponseToChatCompletionsOmitsInvalidInlineData(t *testing.T) {
	tests := []struct {
		name       string
		inlineData map[string]any
	}{
		{
			name:       "unsupported MIME type",
			inlineData: map[string]any{"mimeType": "image/svg+xml", "data": "PHN2Zz48L3N2Zz4="},
		},
		{
			name:       "malformed MIME type",
			inlineData: map[string]any{"mimeType": "image/png; charset=utf-8", "data": "aW1hZ2U="},
		},
		{
			name:       "malformed base64",
			inlineData: map[string]any{"mimeType": "image/png", "data": "not-valid-base64!!!"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			geminiResp := map[string]any{
				"candidates": []any{map[string]any{
					"content":      map[string]any{"parts": []any{map[string]any{"text": "before"}, map[string]any{"inlineData": tt.inlineData}, map[string]any{"text": "after"}}},
					"finishReason": "STOP",
				}},
			}
			rawData, err := json.Marshal(geminiResp)
			require.NoError(t, err)

			got, _, err := geminiResponseToChatCompletions(geminiResp, "gemini-test", rawData, nil, true)
			require.NoError(t, err)

			var content string
			require.NoError(t, json.Unmarshal(got.Choices[0].Message.Content, &content))
			require.Equal(t, "beforeafter", content)
		})
	}
}

func TestConvertGeminiToClaudeMessageOmitsInlineDataForAnthropicMessages(t *testing.T) {
	geminiResp := map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"parts": []any{
				map[string]any{"text": "before"},
				map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "aW1hZ2U="}},
				map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "Paris"}}},
				map[string]any{"text": "after"},
			}},
			"finishReason": "STOP",
		}},
	}
	rawData, err := json.Marshal(geminiResp)
	require.NoError(t, err)

	withInlineData, _ := convertGeminiToClaudeMessage(geminiResp, "gemini-test", rawData, true)
	contentWithInlineData, ok := withInlineData["content"].([]any)
	require.True(t, ok)
	require.Len(t, contentWithInlineData, 4)
	require.Equal(t, map[string]any{"type": "text", "text": "before"}, contentWithInlineData[0])
	require.Equal(t, map[string]any{"type": "text", "text": "![image](data:image/png;base64,aW1hZ2U=)"}, contentWithInlineData[1])
	toolUse, ok := contentWithInlineData[2].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_use", toolUse["type"])
	require.Equal(t, "get_weather", toolUse["name"])
	require.Equal(t, map[string]any{"type": "text", "text": "after"}, contentWithInlineData[3])

	withoutInlineData, _ := convertGeminiToClaudeMessage(geminiResp, "gemini-test", rawData, false)
	contentWithoutInlineData, ok := withoutInlineData["content"].([]any)
	require.True(t, ok)
	require.Len(t, contentWithoutInlineData, 3)
	require.Equal(t, map[string]any{"type": "text", "text": "before"}, contentWithoutInlineData[0])
	toolUseWithoutInlineData, ok := contentWithoutInlineData[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_use", toolUseWithoutInlineData["type"])
	require.Equal(t, "get_weather", toolUseWithoutInlineData["name"])
	require.Equal(t, map[string]any{"type": "text", "text": "after"}, contentWithoutInlineData[2])
}

func TestGeminiResponseToChatCompletionsRetainsTextAndToolBehavior(t *testing.T) {
	geminiResp := map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"parts": []any{
				map[string]any{"text": "checking"},
				map[string]any{"functionCall": map[string]any{
					"name": "get_weather",
					"args": map[string]any{"city": "Paris"},
				}},
			}},
			"finishReason": "STOP",
		}},
	}
	rawData, err := json.Marshal(geminiResp)
	require.NoError(t, err)

	got, _, err := geminiResponseToChatCompletions(geminiResp, "gemini-test", rawData, nil, true)
	require.NoError(t, err)
	require.Len(t, got.Choices, 1)

	choice := got.Choices[0]
	var content string
	require.NoError(t, json.Unmarshal(choice.Message.Content, &content))
	require.Equal(t, "checking", content)
	require.Equal(t, "tool_calls", choice.FinishReason)
	require.Len(t, choice.Message.ToolCalls, 1)
	require.Equal(t, "get_weather", choice.Message.ToolCalls[0].Function.Name)
	require.JSONEq(t, `{"city":"Paris"}`, choice.Message.ToolCalls[0].Function.Arguments)
}
