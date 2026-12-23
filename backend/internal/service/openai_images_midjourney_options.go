package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func midjourneyMultipartOptionsJSON(body []byte, contentType string) ([]byte, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		return nil, fmt.Errorf("invalid Midjourney multipart content type")
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return nil, fmt.Errorf("multipart boundary is required")
	}
	fields := map[string]json.RawMessage{}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, readErr := reader.NextPart()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read Midjourney multipart body: %w", readErr)
		}
		name := strings.TrimSpace(part.FormName())
		if name == "" || part.FileName() != "" {
			_ = part.Close()
			continue
		}
		value, readErr := io.ReadAll(part)
		_ = part.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read Midjourney multipart field %s: %w", name, readErr)
		}
		text := strings.TrimSpace(string(value))
		if !isMidjourneyDocumentField(name) {
			continue
		}
		var raw []byte
		switch name {
		case "n", "stylize", "chaos", "seed", "weird", "stop", "iw", "sw", "cw", "ow", "dw", "index", "zoom_ratio":
			if json.Valid([]byte(text)) {
				raw = []byte(text)
			} else {
				raw, _ = json.Marshal(text)
			}
		case "raw", "hd", "tile", "enable_remix", "async":
			if json.Valid([]byte(text)) {
				raw = []byte(text)
			} else {
				raw, _ = json.Marshal(text)
			}
		case "dref", "personalize", "images":
			if json.Valid([]byte(text)) {
				raw = []byte(text)
			} else {
				raw, _ = json.Marshal(text)
			}
		default:
			raw, _ = json.Marshal(text)
		}
		fields[name] = json.RawMessage(raw)
	}
	return json.Marshal(fields)
}

func isMidjourneyDocumentField(name string) bool {
	switch name {
	case "model", "prompt", "version", "niji_version", "operation", "action", "aspect_ratio", "size", "quality", "response_format", "image", "images", "raw", "hd", "tile", "stylize", "chaos", "seed", "weird", "stop", "no", "iw", "sref", "sw", "cref", "cw", "oref", "ow", "dref", "dw", "personalize", "task_id", "custom_id", "index", "zoom_ratio", "enable_remix", "content", "mask", "params", "output_format", "n", "resolution", "speed", "async":
		return true
	default:
		return false
	}
}

var midjourneyPromptOptionFields = map[string]string{
	"v": "version", "version": "version", "niji": "niji_version", "hd": "resolution", "sd": "resolution",
	"ar": "size", "aspect": "size", "s": "stylize", "stylize": "stylize",
	"c": "chaos", "chaos": "chaos", "w": "weird", "weird": "weird",
	"seed": "seed", "no": "no", "raw": "raw", "style": "raw", "tile": "tile",
	"stop": "stop", "iw": "iw", "sref": "sref", "sw": "sw",
	"cref": "cref", "cw": "cw", "oref": "oref", "ow": "ow",
	"dref": "dref", "dw": "dw", "q": "quality", "quality": "quality",
	"p": "personalize", "personalize": "personalize",
}

// normalizeMidjourneyJSONOptions checks prompt commands against their JSON
// counterparts, removes equal duplicates, and returns canonical option values
// for line-specific validation.
func normalizeMidjourneyJSONOptions(body []byte, model string) ([]byte, map[string]string, error) {
	if !gjson.ValidBytes(body) {
		return body, nil, fmt.Errorf("Midjourney options require a JSON request")
	}
	if operation := gjson.GetBytes(body, "operation"); operation.Exists() && operation.Type != gjson.String {
		return body, nil, fmt.Errorf("operation must be a string")
	}
	structured := make(map[string]string)
	for _, field := range []string{"version", "niji_version", "size", "aspect_ratio", "quality", "resolution", "speed", "stylize", "chaos", "weird", "seed", "no", "raw", "tile", "stop", "iw", "sref", "sw", "cref", "cw", "oref", "ow", "dref", "dw", "personalize"} {
		value := gjson.GetBytes(body, field)
		if !value.Exists() {
			continue
		}
		if field == "dref" || field == "personalize" {
			if field == "dref" && value.Type != gjson.String && !value.IsArray() {
				return body, nil, fmt.Errorf("%s must be a string or array", field)
			}
			if field == "personalize" && !validMidjourneyPersonalize(value.Raw) {
				return body, nil, fmt.Errorf("personalize must contain one to four profile or moodboard codes")
			}
			structured[field] = value.Raw
			continue
		}
		if field == "size" || field == "aspect_ratio" || field == "quality" || field == "resolution" || field == "no" || field == "sref" || field == "cref" || field == "oref" || field == "speed" || field == "version" || field == "niji_version" {
			if value.Type != gjson.String {
				return body, nil, fmt.Errorf("%s must be a string", field)
			}
		} else if field == "raw" || field == "tile" {
			if value.Type != gjson.True && value.Type != gjson.False {
				return body, nil, fmt.Errorf("%s must be a boolean", field)
			}
		} else if value.Type != gjson.Number {
			return body, nil, fmt.Errorf("%s must be a number", field)
		}
		canonicalField := field
		if field == "aspect_ratio" {
			canonicalField = "size"
		}
		canonical, err := canonicalMidjourneyOption(canonicalField, value.String())
		if err != nil {
			return body, nil, err
		}
		structured[field] = canonical
	}
	if aspect, ok := structured["aspect_ratio"]; ok {
		if size, hasSize := structured["size"]; hasSize && !midjourneyOptionValuesEqual("size", size, aspect) {
			return body, nil, fmt.Errorf("aspect_ratio conflicts with size")
		}
	}
	if hd := gjson.GetBytes(body, "hd"); hd.Exists() {
		if hd.Type != gjson.True && hd.Type != gjson.False {
			return body, nil, fmt.Errorf("hd must be a boolean")
		}
		hdResolution := "1k"
		if hd.Bool() {
			hdResolution = "2k"
		}
		if resolution, ok := structured["resolution"]; ok && resolution != hdResolution {
			return body, nil, fmt.Errorf("hd conflicts with resolution")
		}
		structured["resolution"] = hdResolution
	}
	if _, hasVersion := structured["version"]; hasVersion {
		if _, hasNiji := structured["niji_version"]; hasNiji {
			return body, nil, fmt.Errorf("version and niji_version are mutually exclusive")
		}
	}

	prompt := gjson.GetBytes(body, "prompt").String()
	tokens := strings.Fields(prompt)
	kept := make([]string, 0, len(tokens))
	effective := make(map[string]string, len(structured))
	for key, value := range structured {
		effective[key] = value
	}
	if aspect, ok := structured["aspect_ratio"]; ok {
		if _, hasSize := effective["size"]; !hasSize {
			effective["size"] = aspect
		}
	}
	if gjson.GetBytes(body, "hd").Exists() {
		effective["hd_field"] = "true"
	}
	seen := make(map[string]string)
	for i := 0; i < len(tokens); i++ {
		if !strings.HasPrefix(tokens[i], "--") {
			kept = append(kept, tokens[i])
			continue
		}
		flag := strings.TrimPrefix(strings.ToLower(tokens[i]), "--")
		key, rawValue, hasInlineValue := strings.Cut(flag, "=")
		field, known := midjourneyPromptOptionFields[key]
		if !known {
			kept = append(kept, tokens[i])
			continue
		}
		start, end := i, i
		value := rawValue
		if !hasInlineValue {
			switch key {
			case "hd":
				value = "2k"
			case "sd":
				field = "resolution"
				value = "1k"
			case "raw", "tile":
				value = "true"
			case "style":
				if i+1 < len(tokens) && strings.EqualFold(tokens[i+1], "raw") {
					value = "true"
					end++
				} else {
					kept = append(kept, tokens[i])
					continue
				}
			default:
				if i+1 >= len(tokens) || strings.HasPrefix(tokens[i+1], "--") {
					return body, nil, fmt.Errorf("--%s requires a value", key)
				}
				value = tokens[i+1]
				end++
				if key == "no" {
					for end+1 < len(tokens) && !strings.HasPrefix(tokens[end+1], "--") {
						end++
					}
					value = strings.Join(tokens[i+1:end+1], " ")
				}
			}
		}
		canonicalField := field
		if field == "aspect_ratio" {
			canonicalField = "size"
		}
		canonical, err := canonicalMidjourneyOption(canonicalField, value)
		if err != nil {
			return body, nil, err
		}
		explicit, explicitExists := structured[field]
		if field == "size" && !explicitExists {
			explicit, explicitExists = structured["aspect_ratio"]
		}
		if explicitExists {
			if !midjourneyOptionValuesEqual(field, explicit, canonical) {
				return body, nil, fmt.Errorf("prompt --%s conflicts with %s", key, field)
			}
		} else if previous, ok := seen[field]; ok {
			if !midjourneyOptionValuesEqual(field, previous, canonical) {
				return body, nil, fmt.Errorf("conflicting Midjourney prompt options for %s", field)
			}
		} else {
			seen[field] = canonical
			effective[field] = canonical
			kept = append(kept, tokens[start:end+1]...)
		}
		i = end
	}
	normalizedPrompt := strings.Join(kept, " ")
	normalizedBody := body
	if normalizedPrompt != prompt {
		var err error
		normalizedBody, err = sjson.SetBytes(normalizedBody, "prompt", normalizedPrompt)
		if err != nil {
			return body, nil, fmt.Errorf("normalize Midjourney prompt: %w", err)
		}
	}
	if size, ok := structured["size"]; ok && size != gjson.GetBytes(body, "size").String() {
		var err error
		normalizedBody, err = sjson.SetBytes(normalizedBody, "size", size)
		if err != nil {
			return body, nil, fmt.Errorf("normalize Midjourney size: %w", err)
		}
	}
	if aspect, ok := structured["aspect_ratio"]; ok && aspect != gjson.GetBytes(body, "aspect_ratio").String() {
		var err error
		normalizedBody, err = sjson.SetBytes(normalizedBody, "aspect_ratio", aspect)
		if err != nil {
			return body, nil, fmt.Errorf("normalize Midjourney aspect_ratio: %w", err)
		}
	}
	for _, field := range []string{"version", "niji_version", "resolution", "speed", "no", "sref", "cref", "oref"} {
		value, supplied := structured[field]
		if !supplied || !gjson.GetBytes(body, field).Exists() || gjson.GetBytes(body, field).String() == value {
			continue
		}
		var err error
		normalizedBody, err = sjson.SetBytes(normalizedBody, field, value)
		if err != nil {
			return body, nil, fmt.Errorf("normalize Midjourney %s: %w", field, err)
		}
	}
	if gjson.GetBytes(body, "hd").Exists() && gjson.GetBytes(body, "resolution").Exists() {
		normalizedBody, _ = sjson.DeleteBytes(normalizedBody, "hd")
	}
	if _, ok := effective["version"]; ok && effective["version"] != "" {
		if _, hasNiji := effective["niji_version"]; hasNiji {
			return body, nil, fmt.Errorf("version and niji_version are mutually exclusive")
		}
	}
	if operation := strings.ToLower(strings.TrimSpace(gjson.GetBytes(normalizedBody, "operation").String())); operation != "" {
		effective["operation"] = operation
	}
	if err := validateMidjourneyOptionCombination(effective, model); err != nil {
		return body, nil, err
	}
	if gjson.GetBytes(body, "quality").Exists() && isMidjourneyDocumentModel(model) {
		version := firstNonEmptyMidjourneyOption(effective["version"], midjourneyDocumentModelVersion(model))
		if version == "" && strings.EqualFold(strings.TrimSpace(model), "midjourney-全系列") {
			version = "8.2"
		}
		quality := strings.TrimSpace(effective["quality"])
		if (version == "8.1" || version == "8.2" || version == "9") && (quality == "auto" || quality == "standard" || quality == "medium" || quality == "1") {
			normalizedBody, _ = sjson.DeleteBytes(normalizedBody, "quality")
		}
	}
	return normalizedBody, effective, nil
}

func canonicalMidjourneyOption(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	switch field {
	case "version", "niji_version":
		version := strings.TrimPrefix(strings.ToLower(value), "v")
		if version == "" {
			return "", fmt.Errorf("%s cannot be empty", field)
		}
		return version, nil
	case "size":
		return normalizeMidjourneyAspectRatio(value)
	case "resolution":
		resolution := strings.ToLower(value)
		if resolution != "1k" && resolution != "2k" && resolution != "4k" {
			return "", fmt.Errorf("resolution must be 1k, 2k, or 4k")
		}
		return resolution, nil
	case "quality":
		quality := strings.ToLower(value)
		supported := map[string]bool{"auto": true, "standard": true, "medium": true, "low": true, "high": true, "hd": true, "0.25": true, "0.5": true, "1": true, "2": true, "4": true}
		if !supported[quality] {
			return "", fmt.Errorf("unsupported Midjourney quality %q", value)
		}
		return quality, nil
	case "speed":
		speed := strings.ToLower(value)
		if speed != "relax" && speed != "fast" {
			return "", fmt.Errorf("speed must be relax or fast")
		}
		return speed, nil
	case "raw", "tile":
		if value != "true" && value != "false" {
			return "", fmt.Errorf("%s must be a boolean", field)
		}
		return value, nil
	case "stylize", "chaos", "weird", "seed", "stop", "iw", "sw", "cw", "ow", "dw":
		number, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return "", fmt.Errorf("%s must be numeric", field)
		}
		minimum, maximum := 0.0, math.MaxFloat64
		switch field {
		case "stylize":
			maximum = 1000
		case "chaos":
			maximum = 100
		case "weird":
			maximum = 3000
		case "seed":
			minimum, maximum = 0, math.MaxUint32
			if math.Trunc(number) != number {
				return "", fmt.Errorf("seed must be an integer")
			}
		case "stop":
			minimum, maximum = 10, 100
		case "iw":
			maximum = 3
		case "sw", "ow", "dw":
			maximum = 1000
		case "cw":
			maximum = 100
		}
		if number < minimum || number > maximum {
			return "", fmt.Errorf("%s is outside the supported range", field)
		}
		return strconv.FormatFloat(number, 'f', -1, 64), nil
	default:
		if value == "" {
			return "", fmt.Errorf("%s cannot be empty", field)
		}
		return value, nil
	}
}

func normalizeMidjourneyAspectRatio(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "auto" {
		return value, nil
	}
	dimensionInput := false
	left, right, ok := strings.Cut(value, ":")
	if !ok {
		left, right, ok = strings.Cut(value, "x")
		dimensionInput = ok
	}
	if !ok {
		return "", fmt.Errorf("size must use WIDTH:HEIGHT format or auto")
	}
	w, errW := strconv.Atoi(strings.TrimSpace(left))
	h, errH := strconv.Atoi(strings.TrimSpace(right))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return "", fmt.Errorf("size must use WIDTH:HEIGHT format or auto")
	}
	if w > 14*h || h > 14*w {
		return "", fmt.Errorf("Midjourney aspect ratio cannot exceed 14:1")
	}
	if dimensionInput {
		descriptor, err := reduceMidjourneyAspectRatio(strconv.Itoa(w) + ":" + strconv.Itoa(h))
		if err != nil {
			return "", err
		}
		if descriptor == "7:3" {
			return "21:9", nil
		}
		return descriptor, nil
	}
	return strconv.Itoa(w) + ":" + strconv.Itoa(h), nil
}

func midjourneyOptionValuesEqual(field, left, right string) bool {
	if field == "personalize" {
		return midjourneyPersonalizeValue(left) == strings.TrimSpace(right) && midjourneyPersonalizeValue(left) != ""
	}
	if field == "dref" {
		return midjourneyDepthReferenceValue(left) == strings.TrimSpace(right) && midjourneyDepthReferenceValue(left) != ""
	}
	if field != "size" {
		return left == right
	}
	leftRatio, leftErr := reduceMidjourneyAspectRatio(left)
	rightRatio, rightErr := reduceMidjourneyAspectRatio(right)
	return leftErr == nil && rightErr == nil && leftRatio == rightRatio
}

func midjourneyPersonalizeValue(raw string) string {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return strings.TrimSpace(raw)
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []any:
		if len(typed) == 1 {
			if item, ok := typed[0].(string); ok {
				return strings.TrimSpace(item)
			}
		}
	case map[string]any:
		if code, ok := typed["code"].(string); ok {
			return strings.TrimSpace(code)
		}
		if profiles, ok := typed["profiles"].([]any); ok && len(profiles) == 1 {
			if item, ok := profiles[0].(string); ok {
				return strings.TrimSpace(item)
			}
		}
	}
	return ""
}

func validMidjourneyPersonalize(raw string) bool {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return false
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		if len(typed) == 0 || len(typed) > 4 {
			return false
		}
		for _, item := range typed {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return false
			}
		}
		return true
	case map[string]any:
		if code, ok := typed["code"].(string); ok {
			return strings.TrimSpace(code) != ""
		}
		profiles, ok := typed["profiles"].([]any)
		if !ok || len(profiles) == 0 || len(profiles) > 4 {
			return false
		}
		for _, item := range profiles {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func midjourneyDepthReferenceValue(raw string) string {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return strings.TrimSpace(raw)
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []any:
		items := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return ""
			}
			items = append(items, strings.TrimSpace(text))
		}
		return strings.Join(items, ",")
	}
	return ""
}

func reduceMidjourneyAspectRatio(value string) (string, error) {
	value, err := normalizeMidjourneyAspectRatio(value)
	if err != nil || value == "auto" {
		return value, err
	}
	left, right, _ := strings.Cut(value, ":")
	w, _ := strconv.Atoi(left)
	h, _ := strconv.Atoi(right)
	divisor := w
	for b := h; b != 0; {
		divisor, b = b, divisor%b
	}
	return strconv.Itoa(w/divisor) + ":" + strconv.Itoa(h/divisor), nil
}

func validateMidjourneyOptionCombination(options map[string]string, model string) error {
	thirdParty := strings.EqualFold(strings.TrimSpace(model), "mj2-midjourney")
	documentModel := isMidjourneyDocumentModel(model)
	fullSeries := strings.EqualFold(strings.TrimSpace(model), "midjourney-全系列")
	version := options["version"]
	nijiVersion := options["niji_version"]
	if version != "" && nijiVersion != "" {
		return fmt.Errorf("version and niji_version are mutually exclusive")
	}
	modelVersion := midjourneyDocumentModelVersion(model)
	if version == "" && nijiVersion == "" {
		version = modelVersion
	}
	if modelVersion != "" && version != "" && version != modelVersion {
		return fmt.Errorf("model %q only supports Midjourney version %s", model, modelVersion)
	}
	if version != "" && fullSeries {
		supported := map[string]bool{"5": true, "5.1": true, "5.2": true, "6": true, "6.1": true, "7": true, "8": true, "8.1": true, "8.2": true, "9": true}
		if !supported[version] {
			return fmt.Errorf("unsupported Midjourney version %q", version)
		}
	}
	if nijiVersion != "" && documentModel {
		if !fullSeries {
			return fmt.Errorf("niji_version is supported only with Midjourney-全系列")
		}
		supported := map[string]bool{"5": true, "6": true, "7": true}
		if !supported[nijiVersion] {
			return fmt.Errorf("unsupported Niji version %q for this line", nijiVersion)
		}
	}
	if nijiVersion != "" && !documentModel {
		supported := map[string]bool{"6": true, "7": true}
		if thirdParty {
			supported["5"] = true
		} else {
			supported["8"] = true
		}
		if !supported[nijiVersion] {
			return fmt.Errorf("unsupported Niji version %q for this line", nijiVersion)
		}
	}
	resolution := strings.ToLower(strings.TrimSpace(options["resolution"]))
	if version == "" && nijiVersion == "" && (fullSeries || !documentModel) {
		version = "8.2"
	}
	if resolution == "4k" && (version != "9" || (!thirdParty && modelVersion != "9")) {
		return fmt.Errorf("4k resolution is available only for Midjourney V9")
	}
	if resolution == "2k" && version != "8.1" && version != "8.2" && version != "9" && documentModel {
		return fmt.Errorf("1k and 2k resolution require Midjourney 8.1, 8.2, or 9")
	}
	if options["hd_field"] == "true" && version != "8.1" && version != "8.2" && version != "9" && documentModel {
		return fmt.Errorf("hd is supported only for Midjourney 8.1, 8.2, and 9")
	}
	if quality := strings.TrimSpace(options["quality"]); quality != "" && documentModel && (version == "8.1" || version == "8.2" || version == "9") {
		if quality != "auto" && quality != "standard" && quality != "medium" && quality != "1" {
			return fmt.Errorf("quality is not supported for Midjourney %s", version)
		}
	}
	speed := options["speed"]
	if speed != "" {
		if thirdParty {
			return fmt.Errorf("speed is not configurable on the third-party native line")
		}
	}
	if size := firstNonEmptyMidjourneyOption(options["size"], options["aspect_ratio"]); size != "" {
		if thirdParty {
			allowed := map[string]bool{"auto": true, "1:1": true, "16:9": true, "9:16": true, "3:2": true, "2:3": true, "4:3": true, "3:4": true, "5:4": true, "4:5": true, "21:9": true}
			if !allowed[size] {
				return fmt.Errorf("size is not supported on the third-party native line")
			}
		} else if resolution == "2k" && aspectRatioExceeds(size, 4) {
			return fmt.Errorf("HD aspect ratio cannot exceed 4:1")
		}
	}
	if strings.TrimSpace(options["cref"]) != "" && version != "6" && version != "6.1" && nijiVersion != "6" {
		return fmt.Errorf("cref is supported only for Midjourney 6, 6.1, and Niji 6")
	}
	if strings.TrimSpace(options["cw"]) != "" && version != "6" && version != "6.1" && nijiVersion != "6" {
		return fmt.Errorf("cw is supported only for Midjourney 6, 6.1, and Niji 6")
	}
	if strings.TrimSpace(options["oref"]) != "" && version != "7" {
		return fmt.Errorf("oref is supported only for Midjourney 7")
	}
	if strings.TrimSpace(options["ow"]) != "" && version != "7" {
		return fmt.Errorf("ow is supported only for Midjourney 7")
	}
	if operation := strings.ToLower(strings.TrimSpace(options["operation"])); operation != "" && documentModel {
		supported := map[string]bool{
			"imagine": true, "blend": true, "describe": true, "upscale": true, "variation": true,
			"reroll": true, "high_variation": true, "low_variation": true, "zoom": true,
			"custom_zoom": true, "pan": true, "inpaint": true, "remix": true, "modal": true,
			"action": true, "change": true, "simple_change": true,
		}
		if !supported[operation] {
			return fmt.Errorf("unsupported Midjourney operation %q", operation)
		}
	}
	if strings.TrimSpace(options["dref"]) != "" && strings.ToLower(strings.TrimSpace(options["operation"])) != "" && strings.ToLower(strings.TrimSpace(options["operation"])) != "imagine" {
		return fmt.Errorf("dref is supported only for imagine")
	}
	return nil
}

func firstNonEmptyMidjourneyOption(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func isMidjourneyDocumentModel(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "midjourney-全系列", "midjourney v6", "midjourney v6.1", "midjourney v7", "midjourney v8.1", "midjourney v8.2", "midjourney v9":
		return true
	default:
		return false
	}
}

func midjourneyDocumentModelVersion(model string) string {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "midjourney v6", "midjourney-v6":
		return "6"
	case "midjourney v6.1", "midjourney-v6.1":
		return "6.1"
	case "midjourney v7", "midjourney-v7":
		return "7"
	case "midjourney v8.1", "midjourney-v8.1":
		return "8.1"
	case "midjourney v8.2", "midjourney-v8.2":
		return "8.2"
	case "midjourney v9", "midjourney-v9":
		return "9"
	default:
		return ""
	}
}

func aspectRatioExceeds(size string, maximum int) bool {
	if size == "" || size == "auto" {
		return false
	}
	left, right, ok := strings.Cut(size, ":")
	if !ok {
		return false
	}
	w, errW := strconv.Atoi(left)
	h, errH := strconv.Atoi(right)
	return errW == nil && errH == nil && (w > maximum*h || h > maximum*w)
}
