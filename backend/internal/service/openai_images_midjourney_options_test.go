//go:build unit

package service

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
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

func TestNormalizeMidjourneyAspectRatioConflictsAndPromptAliases(t *testing.T) {
	_, _, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat","size":"16:9","aspect_ratio":"9:16"}`), "Midjourney v7")
	require.ErrorContains(t, err, "aspect_ratio conflicts with size")

	normalized, _, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat --ar 16:9","aspect_ratio":"16:9"}`), "Midjourney v7")
	require.NoError(t, err)
	require.Equal(t, "cat", gjson.GetBytes(normalized, "prompt").String())

	normalized, options, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat --q 2 --p profile-code --ar 16:9"}`), "Midjourney v7")
	require.NoError(t, err)
	require.Equal(t, "2", options["quality"])
	require.Equal(t, "profile-code", options["personalize"])
	require.Contains(t, gjson.GetBytes(normalized, "prompt").String(), "--q 2")
	require.Contains(t, gjson.GetBytes(normalized, "prompt").String(), "--p profile-code")
}

func TestNormalizeMidjourneyRejectsNonStringOperation(t *testing.T) {
	for _, raw := range []string{`{"operation":{"name":"modal"}}`, `{"operation":["modal"]}`} {
		_, _, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat",`+raw[1:]), "Midjourney v7")
		require.ErrorContains(t, err, "operation must be a string")
	}
}

func TestNormalizeMidjourneyVersionSpecificResolutionOptions(t *testing.T) {
	_, _, err := normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v6","prompt":"cat","resolution":"1k"}`), "Midjourney v6")
	require.NoError(t, err)

	_, _, err = normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat","niji_version":"6"}`), "Midjourney v7")
	require.ErrorContains(t, err, "only with Midjourney-全系列")

	_, _, err = normalizeMidjourneyJSONOptions([]byte(`{"model":"Midjourney v7","prompt":"cat","version":"7","cw":50}`), "Midjourney v7")
	require.ErrorContains(t, err, "cw is supported only")
}

func TestNormalizeMidjourneyRejectsConflictsAndUnsupportedCombinations(t *testing.T) {
	for _, tc := range []struct {
		name, model, body, message string
	}{
		{"size_conflict", "midjourney", `{"model":"midjourney","prompt":"cat --ar 16:9","size":"9:16"}`, "conflicts"},
		{"version_conflict", "midjourney", `{"model":"midjourney","prompt":"cat","version":"7","niji_version":"6"}`, "mutually exclusive"},
		{"fixed_model_version_mismatch", "Midjourney v7", `{"model":"Midjourney v7","prompt":"cat","version":"9"}`, "only supports Midjourney version 7"},
		{"third_party_speed", "mj2-midjourney", `{"model":"mj2-midjourney","prompt":"cat","speed":"fast"}`, "speed is not configurable"},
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

func TestMidjourneyForwardRemovesUnsupportedWatermark(t *testing.T) {
	body := []byte(`{"model":"Midjourney-v7","prompt":"cat","watermark":false}`)
	responses := []*http.Response{mjResp(200, `{"data":[{"url":"https://r/1.png"},{"url":"https://r/2.png"},{"url":"https://r/3.png"},{"url":"https://r/4.png"}]}`)}
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, "https://mj.example.test/v1", "", responses...)
	require.NoError(t, err)
	require.Len(t, up.reqs, 1)
	forwarded := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "Midjourney-v7", forwarded.Get("model").String())
	require.False(t, forwarded.Get("watermark").Exists())
	require.Equal(t, "cat", forwarded.Get("prompt").String())
}

func TestParseDocumentedMidjourneyModelIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, model := range []string{"Midjourney v6", "Midjourney v6.1", "Midjourney v7", "Midjourney v8.1", "Midjourney v8.2", "Midjourney v9", "Midjourney-全系列"} {
		t.Run(model, func(t *testing.T) {
			body := []byte(`{"model":"` + model + `","prompt":"cat","operation":"imagine","size":"1:1"}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, openAIImagesGenerationsEndpoint, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			parsed, err := (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			require.Equal(t, model, parsed.Model)
			require.Equal(t, "1:1", parsed.Size)
		})
	}
}

func TestDocumentedMidjourneyParameterMatrixSurvivesCangyuanAdapter(t *testing.T) {
	models := []struct {
		id, version, quality, versionReference string
	}{
		{"Midjourney v6", "", "2", `,"cref":"https://example.com/character.png","cw":75`},
		{"Midjourney v6.1", "", "2", `,"cref":"https://example.com/character.png","cw":75`},
		{"Midjourney v7", "", "2", `,"oref":"https://example.com/object.png","ow":200`},
		{"Midjourney v8.1", "", "auto", `,"hd":true`},
		{"Midjourney v8.2", "", "auto", `,"hd":true`},
		{"Midjourney v9", "", "auto", `,"hd":true`},
		{"Midjourney-全系列", `,"version":"7"`, "2", `,"oref":"https://example.com/object.png","ow":200`},
	}
	for _, tc := range models {
		t.Run(tc.id, func(t *testing.T) {
			body := []byte(`{"model":"` + tc.id + `","prompt":"draw","operation":"imagine"` + tc.version + `,"aspect_ratio":"16:9","quality":"` + tc.quality + `","raw":true,"tile":true,"stylize":150,"chaos":8,"seed":421,"weird":30,"stop":90,"no":"text","iw":1.5,"sref":"https://example.com/style.png","sw":180,"dref":["https://example.com/depth-a.png","https://example.com/depth-b.png"],"dw":120,"personalize":{"profiles":["profile-code"]},"task_id":"task-1","custom_id":"button-1","index":2,"zoom_ratio":1.5,"enable_remix":true,"content":"task-1 U2","action":"UPSCALE","n":1` + tc.versionReference + `}`)
			up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
			require.NoError(t, err)
			got := gjson.ParseBytes(up.bodies[0])
			for _, field := range []string{"model", "prompt", "operation", "aspect_ratio", "raw", "tile", "stylize", "chaos", "seed", "weird", "stop", "no", "iw", "sref", "sw", "dref", "dw", "personalize", "task_id", "custom_id", "index", "zoom_ratio", "enable_remix", "content", "action", "n"} {
				require.True(t, got.Get(field).Exists(), field)
			}
			require.False(t, got.Get("size").Exists())
			require.Equal(t, "16:9", got.Get("aspect_ratio").String())
			if tc.id == "Midjourney v8.1" || tc.id == "Midjourney v8.2" || tc.id == "Midjourney v9" {
				require.False(t, got.Get("quality").Exists(), "compatibility quality must be omitted")
			} else {
				require.Equal(t, tc.quality, got.Get("quality").String())
			}
			if strings.Contains(tc.versionReference, `"cref"`) {
				require.Equal(t, "https://example.com/character.png", got.Get("cref").String())
				require.Equal(t, int64(75), got.Get("cw").Int())
			} else if strings.Contains(tc.versionReference, `"oref"`) {
				require.Equal(t, "https://example.com/object.png", got.Get("oref").String())
				require.Equal(t, int64(200), got.Get("ow").Int())
			}
		})
	}
}

func TestStripMidjourneyWatermarkFromJSONAndMultipart(t *testing.T) {
	jsonBody := []byte(`{"model":"midjourney-v8.2","prompt":"cat","watermark":true}`)
	jsonStripped, jsonType, err := stripMidjourneyWatermark(jsonBody, "application/json")
	require.NoError(t, err)
	require.Equal(t, "application/json", jsonType)
	require.False(t, gjson.GetBytes(jsonStripped, "watermark").Exists())
	require.Equal(t, "cat", gjson.GetBytes(jsonStripped, "prompt").String())

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	require.NoError(t, writer.WriteField("model", "midjourney-v7"))
	require.NoError(t, writer.WriteField("prompt", "cat"))
	require.NoError(t, writer.WriteField("watermark", "false"))
	require.NoError(t, writer.Close())

	multipartBody, multipartType, err := stripMidjourneyWatermark(buffer.Bytes(), writer.FormDataContentType())
	require.NoError(t, err)
	_, params, err := mime.ParseMediaType(multipartType)
	require.NoError(t, err)
	reader := multipart.NewReader(bytes.NewReader(multipartBody), params["boundary"])
	fields := map[string]string{}
	for {
		part, readErr := reader.NextPart()
		if readErr == io.EOF {
			break
		}
		require.NoError(t, readErr)
		value, readErr := io.ReadAll(part)
		require.NoError(t, readErr)
		fields[part.FormName()] = string(value)
		_ = part.Close()
	}
	require.Equal(t, "midjourney-v7", fields["model"])
	require.Equal(t, "cat", fields["prompt"])
	require.NotContains(t, fields, "watermark")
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

func TestCangyuanMidjourneyForwardsDocumentedExtensionFields(t *testing.T) {
	body := []byte(`{"model":"midjourney","prompt":"cinematic city","version":"7","operation":"imagine","aspect_ratio":"16:9","quality":"2","dref":["https://example.com/depth-a.png","https://example.com/depth-b.png"],"dw":120,"personalize":{"profiles":["profile-code"]},"task_id":"task-1","custom_id":"button-1","index":2,"zoom_ratio":1.5,"enable_remix":true,"content":"task-1 U2","action":"UPSCALE"}`)
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	got := gjson.ParseBytes(up.bodies[0])
	for _, field := range []string{"operation", "aspect_ratio", "quality", "dref", "dw", "personalize", "task_id", "custom_id", "index", "zoom_ratio", "enable_remix", "content", "action"} {
		require.True(t, got.Get(field).Exists(), field)
	}
	require.Equal(t, "16:9", got.Get("aspect_ratio").String())
	require.False(t, got.Get("size").Exists(), "aspect_ratio must not be duplicated as size")
	require.Equal(t, "2", got.Get("quality").String())
	require.Equal(t, "https://example.com/depth-a.png", got.Get("dref.0").String())
	require.Equal(t, "profile-code", got.Get("personalize.profiles.0").String())
}

func TestCangyuanMidjourneyForwardsModalMask(t *testing.T) {
	body := []byte(`{"model":"Midjourney v7","prompt":"change the masked area","operation":"modal","task_id":"task-1","mask":"cG5nLW1hc2s="}`)
	up, _, _, err := forwardCangyuanMJ(t, body, "application/json", openAIImagesGenerationsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	got := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "modal", got.Get("operation").String())
	require.Equal(t, "task-1", got.Get("task_id").String())
	require.Equal(t, "cG5nLW1hc2s=", got.Get("mask").String())
}

func TestCangyuanMidjourneyV9MultipartMaskEditForwardsMask(t *testing.T) {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	require.NoError(t, writer.WriteField("model", "Midjourney v9"))
	require.NoError(t, writer.WriteField("prompt", "edit the masked area"))
	require.NoError(t, writer.WriteField("n", "1"))
	require.NoError(t, writer.WriteField("response_format", "url"))
	for field, filename := range map[string]string{"image": "source.png", "mask": "mask.png"} {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", `form-data; name="`+field+`"; filename="`+filename+`"`)
		header.Set("Content-Type", "image/png")
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write(b64BackfillPNGBytes)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())

	up, _, _, err := forwardCangyuanMJ(t, buffer.Bytes(), writer.FormDataContentType(), openAIImagesEditsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	require.Len(t, up.reqs, 2)
	require.Equal(t, "https://direct-api.cangyuansuanli.cn"+openAIImagesEditsEndpoint, up.reqs[0].URL.String())
	got := gjson.ParseBytes(up.bodies[0])
	require.Equal(t, "Midjourney v9", got.Get("model").String())
	require.Equal(t, "edit the masked area", got.Get("prompt").String())
	require.Equal(t, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(b64BackfillPNGBytes), got.Get("mask").String())
	require.Equal(t, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(b64BackfillPNGBytes), got.Get("images.0").String())
}

func TestCangyuanMidjourneyMultipartPreservesDocumentedOptions(t *testing.T) {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	fields := map[string]string{
		"model": "Midjourney v7", "prompt": "draw", "operation": "imagine", "aspect_ratio": "16:9", "quality": "2",
		"raw": "true", "tile": "false", "stylize": "150", "chaos": "8", "seed": "421", "weird": "30", "stop": "90",
		"no": "text", "iw": "1.5", "sref": "https://example.com/style.png", "sw": "180", "oref": "https://example.com/object.png", "ow": "200",
		"dref": `["https://example.com/depth-a.png","https://example.com/depth-b.png"]`, "dw": "120", "personalize": `{"profiles":["profile-code"]}`,
		"task_id": "task-1", "custom_id": "button-1", "index": "2", "zoom_ratio": "1.5", "enable_remix": "true", "content": "task-1 U2", "action": "UPSCALE",
	}
	for key, value := range fields {
		require.NoError(t, writer.WriteField(key, value))
	}
	require.NoError(t, writer.Close())
	up, _, _, err := forwardCangyuanMJ(t, buffer.Bytes(), writer.FormDataContentType(), openAIImagesGenerationsEndpoint, mjAIBase, "")
	require.NoError(t, err)
	got := gjson.ParseBytes(up.bodies[0])
	for field := range fields {
		if field != "model" && field != "prompt" && field != "size" && field != "quality" {
			require.True(t, got.Get(field).Exists(), field)
		}
	}
	require.Equal(t, "16:9", got.Get("aspect_ratio").String())
	require.False(t, got.Get("size").Exists())
	require.Equal(t, "2", got.Get("quality").String())
	require.Equal(t, int64(421), got.Get("seed").Int())
	require.Equal(t, "https://example.com/depth-b.png", got.Get("dref.1").String())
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
