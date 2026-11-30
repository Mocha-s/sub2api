package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

// 保留专属画布 ID 的命名空间，不把内部线路名加入普通模型目录。
var canvasFamilyName = regexp.MustCompile(`^seedance-[0-9]{1,3}\.[0-9]{1,3}(-[a-z0-9]{1,16}){0,3}$`)

func ValidCanvasVideoFamily(family string) bool {
	if !canvasFamilyName.MatchString(family) {
		return false
	}
	for _, suffix := range []string{"-reliable", "-balanced", "-economy"} {
		if strings.HasSuffix(family, suffix) {
			return false
		}
	}
	return true
}
func IsCanvasVideoStrategyID(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, suffix := range []string{"-reliable", "-balanced", "-economy"} {
		if family, ok := strings.CutSuffix(s, suffix); ok {
			return ValidCanvasVideoFamily(family)
		}
	}
	return false
}

func normalizeCanvasVideoTier(value string) string {
	switch tier := NormalizeVideoResolutionTier(value); tier {
	case "480p", "720p", "768p", "1080p", "4k":
		return tier
	case "480", "720", "1080":
		return tier + "p"
	}
	return ""
}

var errCanvasRequest = infraerrors.BadRequest("INVALID_CANVAS_VIDEO_REQUEST", "Invalid canvas video request")

type canvasVideoRequest struct {
	model, quoteID, hash string
	fallback             bool
	payload              []byte
}

// 在发送到各适配器之前只接受已定义的策略协议字段；引用顺序参与请求指纹。
func parseCanvasVideoRequest(body []byte, create bool) (*canvasVideoRequest, error) {
	if len(body) > 1<<20 || !utf8.Valid(body) || !json.Valid(body) {
		return nil, errCanvasRequest
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() || hasDuplicateJSONObjectKeys(root) {
		return nil, errCanvasRequest
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errCanvasRequest
	}
	for k := range in {
		switch k {
		case "model", "prompt", "duration", "seconds", "resolution", "references", "images", "videos", "audios", "aspect_ratio", "generate_audio", "seed", "fallback_enabled", "quote_id":
		default:
			return nil, infraerrors.BadRequest("INVALID_CANVAS_FIELD", "Unsupported field for canvas video")
		}
	}
	var model, prompt, res string
	if json.Unmarshal(in["model"], &model) != nil || !IsCanvasVideoStrategyID(model) || model != strings.ToLower(strings.TrimSpace(model)) || json.Unmarshal(in["prompt"], &prompt) != nil || strings.TrimSpace(prompt) == "" || json.Unmarshal(in["resolution"], &res) != nil {
		return nil, errCanvasRequest
	}
	res = normalizeCanvasVideoTier(res)
	if res == "" {
		return nil, errCanvasRequest
	}
	d, ok := in["duration"]
	if s, has := in["seconds"]; has {
		if ok {
			return nil, errCanvasRequest
		}
		d = s
	}
	var n any
	dec := json.NewDecoder(bytes.NewReader(d))
	dec.UseNumber()
	if dec.Decode(&n) != nil {
		return nil, errCanvasRequest
	}
	seconds, err := parseVideoTaskSeconds(n)
	if err != nil {
		return nil, errCanvasRequest
	}
	r := &canvasVideoRequest{model: model, fallback: true}
	if raw, ok := in["fallback_enabled"]; ok {
		if string(raw) != "true" && string(raw) != "false" {
			return nil, errCanvasRequest
		}
		r.fallback = string(raw) == "true"
	}
	if raw, ok := in["quote_id"]; ok {
		if !create || json.Unmarshal(raw, &r.quoteID) != nil || r.quoteID == "" || len(r.quoteID) > 80 {
			return nil, errCanvasRequest
		}
	} else if create {
		return nil, infraerrors.BadRequest("CANVAS_QUOTE_REQUIRED", "quote_id is required")
	}
	out := map[string]any{"model": model, "prompt": prompt, "seconds": seconds, "resolution": res}
	if raw, ok := in["aspect_ratio"]; ok {
		var ar string
		if json.Unmarshal(raw, &ar) != nil {
			return nil, errCanvasRequest
		}
		switch ar {
		case "16:9", "9:16", "1:1", "4:3", "3:4", "21:9", "adaptive":
			out["aspect_ratio"] = ar
		default:
			return nil, errCanvasRequest
		}
	}
	if raw, ok := in["generate_audio"]; ok {
		if string(raw) != "true" && string(raw) != "false" {
			return nil, errCanvasRequest
		}
		out["generate_audio"] = string(raw) == "true"
	}
	if raw, ok := in["seed"]; ok {
		var seed int64
		if string(raw) == "null" || json.Unmarshal(raw, &seed) != nil {
			return nil, errCanvasRequest
		}
		out["seed"] = seed
	}
	refs := map[string][]string{}
	count := 0
	var referenceOrder strings.Builder
	add := func(kind, s string) bool {
		u, e := url.Parse(s)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(s) > 8192 || s != strings.TrimSpace(s) || count >= 32 {
			return false
		}
		refs[kind] = append(refs[kind], s)
		count++
		referenceOrder.WriteByte(kind[0])
		return true
	}
	if raw, ok := in["references"]; ok {
		list := gjson.ParseBytes(raw)
		if !list.IsArray() {
			return nil, errCanvasRequest
		}
		for _, ref := range list.Array() {
			fields := ref.Map()
			if !ref.IsObject() || hasDuplicateJSONObjectKeys(ref) || len(fields) != 2 || fields["type"].Type != gjson.String || fields["url"].Type != gjson.String {
				return nil, errCanvasRequest
			}
			kind := fields["type"].Str
			switch kind {
			case "image", "video", "audio":
				if !add(kind+"s", fields["url"].Str) {
					return nil, errCanvasRequest
				}
			default:
				return nil, errCanvasRequest
			}
		}
	}
	for _, kind := range []string{"images", "videos", "audios"} {
		if raw, ok := in[kind]; ok {
			if _, mixed := in["references"]; mixed {
				return nil, errCanvasRequest
			}
			var urls []string
			if json.Unmarshal(raw, &urls) != nil || urls == nil {
				return nil, errCanvasRequest
			}
			for _, s := range urls {
				if !add(kind, s) {
					return nil, errCanvasRequest
				}
			}
		}
	}
	for k, v := range refs {
		out[k] = v
	}
	r.payload, err = json.Marshal(out)
	if err != nil {
		return nil, errCanvasRequest
	}
	digest := sha256.Sum256(append([]byte(fmt.Sprintf("canvas-v1:%t:%s:", r.fallback, referenceOrder.String())), r.payload...))
	r.hash = hex.EncodeToString(digest[:])
	return r, nil
}
