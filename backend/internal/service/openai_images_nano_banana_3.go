package service

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

func nanoBanana3OutputError(message string) error {
	return &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadGateway,
		ErrorType:  "upstream_error",
		Code:       "invalid_image_output",
		Message:    message,
	}
}

// Allow provider prefixes, routing tags and resolution suffixes without matching 3.1 or 30.
var nanoBanana3Model = regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:nano[-_ ]?)?banana[-_ ]?3($|[-_ /:@])`)

var nanoBanana3AspectRatios = map[string]bool{
	"1:1": true, "1:4": true, "1:8": true, "2:3": true, "3:2": true, "3:4": true, "4:1": true,
	"4:3": true, "4:5": true, "5:4": true, "8:1": true, "9:16": true, "16:9": true, "21:9": true,
}

func nanoBanana3LayerInstruction(maxCount int) string {
	instruction := "\n\nSplit the image generated from the supplied reference images into no more than " + strconv.Itoa(maxCount) +
		" separate full-canvas raster image layers. Keep every layer at the exact original canvas dimensions, pixel coordinates, and scale without cropping, enlarging, or recentering. "
	if maxCount == 1 {
		return instruction + "Return the complete composition as one full-canvas image layer."
	}
	return instruction +
		"Layer 0 must be the clean inpainted background. Put each foreground subject or graphic on its own transparent layer. " +
		"Return the layers as separate images in bottom-to-top order."
}

func isNanoBanana3(model string) bool {
	return nanoBanana3Model.MatchString(model)
}

// InflightReservationUnits returns a conservative image count for balance holds.
// Layer requests may deliver any count up to LayerMaxCount, so reserving only N
// could allow a successful response to exceed the available balance.
func (req *OpenAIImagesRequest) InflightReservationUnits() int {
	if req == nil {
		return 1
	}
	units := req.N
	if units < 1 {
		units = 1
	}
	if req.Layer && req.LayerMaxCount > units {
		units = req.LayerMaxCount
	}
	return units
}

func parseNanoBanana3Options(req *OpenAIImagesRequest, fields map[string]string) error {
	if !isNanoBanana3(req.Model) {
		if IsGeminiImagesFamily(req.Model) {
			if _, layer := fields["layer"]; layer {
				return errors.New("layer is supported only with Nano Banana 3")
			}
			if _, maxLayers := fields["layer_max_count"]; maxLayers {
				return errors.New("layer_max_count is supported only with Nano Banana 3")
			}
		}
		return nil
	}
	if req.truncatedUpload {
		return errors.New("one or more uploaded images exceed 20 MiB. Resize the images or choose smaller files and retry.")
	}
	refs := len(req.Uploads) + len(req.InputImageURLs)
	if refs > 14 {
		return errors.New("Nano Banana 3 accepts at most 14 reference images")
	}
	if layer, ok := fields["layer"]; ok {
		value := gjson.Parse(layer)
		if value.Type != gjson.True && value.Type != gjson.False {
			return errors.New("layer must be true or false")
		}
		req.Layer = value.Bool()
	}
	if limit, ok := fields["layer_max_count"]; ok {
		value := gjson.Parse(limit)
		count, err := strconv.Atoi(limit)
		if req.Multipart && value.Type == gjson.String {
			err = nil
		} else if value.Type != gjson.Number {
			err = errors.New("invalid integer type")
		}
		if strings.ContainsAny(limit, ".eE") {
			err = errors.New("invalid integer")
		}
		if err != nil || count < 1 || count > 6 {
			return errors.New("layer_max_count must be an integer from 1 to 6")
		}
		req.LayerMaxCount = count
	}
	if req.N != 1 || (!req.Multipart && gjson.GetBytes(req.Body, "n").Exists() && gjson.GetBytes(req.Body, "n").Float() != 1) {
		return errors.New("n must be 1 for Nano Banana 3")
	}
	if req.Layer {
		if refs == 0 {
			return errors.New("provide a source image to use layer=true")
		}
		if req.LayerMaxCount == 0 {
			req.LayerMaxCount = 4
		}
	}
	if strings.EqualFold(req.Background, "transparent") {
		req.Background = "transparent"
	}
	if req.Background != "" {
		req.Background = strings.ToLower(req.Background)
		switch req.Background {
		case "auto", "opaque", "transparent":
		default:
			req.Background = ""
		}
	}
	if req.Layer && req.Stream {
		return errors.New("streaming is not supported when splitting an image into layers")
	}
	geometry, _ := geminiImagesGeometry(req.Size, req.Quality)
	if geometry["imageSize"] == "8K" {
		req.MidjourneyTierCandidates = append(req.MidjourneyTierCandidates, "8K")
	}
	return nil
}
