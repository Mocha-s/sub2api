package service

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var midjourneyPromptOptionFields = map[string]string{
	"v": "version", "version": "version", "niji": "niji_version", "hd": "resolution", "sd": "resolution",
	"ar": "size", "aspect": "size", "s": "stylize", "stylize": "stylize",
	"c": "chaos", "chaos": "chaos", "w": "weird", "weird": "weird",
	"seed": "seed", "no": "no", "raw": "raw", "style": "raw", "tile": "tile",
	"stop": "stop", "iw": "iw", "sref": "sref", "sw": "sw",
	"cref": "cref", "cw": "cw", "oref": "oref", "ow": "ow",
}

// normalizeMidjourneyJSONOptions checks prompt commands against their JSON
// counterparts, removes equal duplicates, and returns canonical option values
// for line-specific validation.
func normalizeMidjourneyJSONOptions(body []byte, model string) ([]byte, map[string]string, error) {
	if !gjson.ValidBytes(body) {
		return body, nil, fmt.Errorf("Midjourney options require a JSON request")
	}
	structured := make(map[string]string)
	for _, field := range []string{"version", "niji_version", "size", "resolution", "speed", "stylize", "chaos", "weird", "seed", "no", "raw", "tile", "stop", "iw", "sref", "sw", "cref", "cw", "oref", "ow"} {
		value := gjson.GetBytes(body, field)
		if !value.Exists() {
			continue
		}
		if field == "size" || field == "resolution" || field == "no" || field == "sref" || field == "cref" || field == "oref" || field == "speed" || field == "version" || field == "niji_version" {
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
		canonical, err := canonicalMidjourneyOption(field, value.String())
		if err != nil {
			return body, nil, err
		}
		structured[field] = canonical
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
		canonical, err := canonicalMidjourneyOption(field, value)
		if err != nil {
			return body, nil, err
		}
		if explicit, ok := structured[field]; ok {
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
	if err := validateMidjourneyOptionCombination(effective, model); err != nil {
		return body, nil, err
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
	case "stylize", "chaos", "weird", "seed", "stop", "iw", "sw", "cw", "ow":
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
			minimum, maximum = 0, math.MaxInt32
			if math.Trunc(number) != number {
				return "", fmt.Errorf("seed must be an integer")
			}
		case "stop":
			minimum, maximum = 10, 100
		case "iw":
			maximum = 3
		case "sw", "ow":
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
	if field != "size" {
		return left == right
	}
	leftRatio, leftErr := reduceMidjourneyAspectRatio(left)
	rightRatio, rightErr := reduceMidjourneyAspectRatio(right)
	return leftErr == nil && rightErr == nil && leftRatio == rightRatio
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
	version := options["version"]
	nijiVersion := options["niji_version"]
	if version != "" && nijiVersion != "" {
		return fmt.Errorf("version and niji_version are mutually exclusive")
	}
	if version != "" {
		supported := map[string]bool{"6": true, "6.1": true, "7": true, "8.1": true, "8.2": true, "9": true}
		if !supported[version] {
			return fmt.Errorf("unsupported Midjourney version %q", version)
		}
	}
	if nijiVersion != "" {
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
	resolution := options["resolution"]
	if version == "" {
		version = "8.2"
	}
	if resolution == "4k" && (!thirdParty || version != "9") {
		return fmt.Errorf("4k resolution is available only for the third-party native V9 line")
	}
	if (resolution == "1k" || resolution == "2k") && version != "8.1" && version != "8.2" && version != "9" {
		return fmt.Errorf("1k and 2k resolution require Midjourney 8.1, 8.2, or 9")
	}
	if options["hd_field"] == "true" && version != "8.1" && version != "8.2" {
		return fmt.Errorf("hd is supported only for Midjourney 8.1 and 8.2")
	}
	speed := options["speed"]
	if version == "9" && !thirdParty && speed != "fast" {
		return fmt.Errorf("Midjourney V9 on the official line requires speed=fast")
	}
	if speed != "" {
		if thirdParty {
			return fmt.Errorf("speed is not configurable on the third-party native line")
		}
		if version == "9" && speed != "fast" {
			return fmt.Errorf("Midjourney V9 on the official line requires speed=fast")
		}
	}
	if size := options["size"]; size != "" {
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
	if strings.TrimSpace(options["oref"]) != "" && version != "7" {
		return fmt.Errorf("oref is supported only for Midjourney 7")
	}
	return nil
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
