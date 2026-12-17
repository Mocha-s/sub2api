package service

import (
	"encoding/json"
	"regexp"
	"strings"
)

// TaskLogDetail is the same customer-facing projection on both routes.
type TaskLogDetail struct {
	TaskID  string         `json:"task_id"`
	Request TaskLogRequest `json:"request"`
	Billing TaskLogBilling `json:"billing"`
}

type TaskLogRequest struct {
	AspectRatio string `json:"aspect_ratio,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	Seconds     int    `json:"seconds,omitempty"`
	ImageCount  *int   `json:"image_count,omitempty"`
	VideoCount  *int   `json:"video_count,omitempty"`
	AudioCount  *int   `json:"audio_count,omitempty"`
}

type TaskLogBilling struct {
	BillingMode           BillingMode `json:"billing_mode,omitempty"`
	BillingModel          string      `json:"billing_model,omitempty"`
	BillingSource         string      `json:"billing_source,omitempty"`
	UnitPriceUSD          *float64    `json:"unit_price_usd,omitempty"`
	GeneratedUnitPriceUSD *float64    `json:"generated_unit_price_usd,omitempty"`
	GrossCostUSD          *float64    `json:"gross_cost_usd,omitempty"`
	RateMultiplier        *float64    `json:"rate_multiplier,omitempty"`
	BillingSeconds        int         `json:"billing_seconds,omitempty"`
	ReferenceVideoSeconds int         `json:"reference_video_seconds,omitempty"`
	InitialCostUSD        *float64    `json:"initial_cost_usd,omitempty"`
	FinalCostUSD          *float64    `json:"final_cost_usd,omitempty"`
}

func TaskLogBillingSource(team bool, billingType *int8) string {
	if team {
		return "team"
	}
	if billingType != nil {
		switch *billingType {
		case BillingTypeBalance:
			return "balance"
		case BillingTypeSubscription:
			return "subscription"
		}
	}
	return ""
}

var (
	taskLogRatio      = regexp.MustCompile(`^([1-9][0-9]{0,4}:[1-9][0-9]{0,4}|auto)$`)
	taskLogResolution = regexp.MustCompile(`(?i)^([1-9][0-9]{0,4}x[1-9][0-9]{0,4}|[1-9][0-9]{1,3}p|[1-9]k|sd|hd|fhd|full[-_]hd|uhd|auto)$`)
	taskLogModel      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]*(/[a-zA-Z0-9._+-]+)*$`)
)

func taskLogField(pattern *regexp.Regexp, values ...any) string {
	for _, value := range values {
		s, ok := value.(string)
		if ok && len(s) <= 128 && pattern.MatchString(strings.TrimSpace(s)) {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// Only count explicit reference inputs. The output quantity and effective.video_count
// describe generated media, even for requests without any references.
func taskLogReferenceCount(payload map[string]any, kind string, keys ...string) *int {
	count := 0
	known := false
	for _, key := range keys {
		value, exists := payload[key]
		if !exists {
			continue
		}
		items, array := value.([]any)
		if !array {
			items = []any{value}
		}
		for _, item := range items {
			obj, _ := item.(map[string]any)
			if len(referenceURLValue(item)) == 0 && len(referenceURLValue(obj[kind+"_url"])) == 0 {
				return nil
			}
		}
		known = true
		count += len(items)
	}
	parts, _ := payload["content"].([]any)
	for _, part := range parts {
		obj, _ := part.(map[string]any)
		if len(referenceURLValue(obj[kind+"_url"])) > 0 {
			count++
		}
	}
	if known || count > 0 {
		return &count
	}
	return nil
}

func taskLogVideoCount(payload map[string]any) *int {
	sources, valid := collectReferenceVideoSources(payload)
	if !valid {
		return nil
	}
	if len(sources) > 0 {
		return new(len(sources))
	}
	for _, key := range referenceVideoFields {
		if items, ok := payload[key].([]any); ok && len(items) == 0 {
			return new(0)
		}
	}
	return nil
}

func (d *TaskLogDetail) SetVideoParameters(model string, body, snapshot []byte) {
	if len(body) <= VideoDiagnosticsReadLimit && json.Valid(body) {
		payload, _ := decodeVideoPricingPayload(body)
		d.Request = TaskLogRequest{
			AspectRatio: taskLogField(taskLogRatio, payload["aspect_ratio"], payload["ratio"]),
			Resolution:  taskLogField(taskLogResolution, payload["resolution"], payload["size"]),
			Seconds:     resolveOptionalVideoTaskSeconds(payload),
			ImageCount: taskLogReferenceCount(payload, "image", "images", "referenceImages", "reference_images", "reference_image_urls",
				"image", "image_url", "image_urls", "image_reference", "input_reference", "first_image_url", "last_image_url",
				"first_frame_image", "first_frame", "start_frame", "last_frame_image", "last_frame", "end_frame"),
			VideoCount: taskLogVideoCount(payload),
			AudioCount: taskLogReferenceCount(payload, "audio", "audios", "referenceAudios", "reference_audios", "audio", "audio_url"),
		}
	}

	// Legacy snapshots may contain only a subset of the quote. Preserve explicit
	// zero prices and never unmarshal a snapshot directly into the response.
	var quote struct {
		Mode               BillingMode              `json:"billing_mode"`
		Model              string                   `json:"billing_model"`
		Effective          VideoTaskEffectiveParams `json:"effective"`
		UnitPrice          *float64                 `json:"unit_price_usd"`
		GeneratedUnitPrice *float64                 `json:"generated_unit_price_usd"`
		Multiplier         *float64                 `json:"rate_multiplier"`
		BillingSeconds     int                      `json:"billing_seconds"`
		ReferenceSeconds   int                      `json:"reference_video_seconds"`
	}
	if json.Unmarshal(snapshot, &quote) != nil {
		return
	}
	if seconds := quote.Effective.Seconds; seconds > 0 && seconds <= videoTaskMaxSeconds {
		d.Request.Seconds = seconds
	}
	d.Request.Resolution = taskLogField(taskLogResolution, quote.Effective.Resolution, d.Request.Resolution)
	if !isVideoBillingMode(quote.Mode) && quote.Mode != BillingModePerRequest {
		return
	}
	b := &d.Billing
	b.BillingMode = quote.Mode
	if quote.Model == model {
		b.BillingModel = taskLogField(taskLogModel, model)
	}
	b.RateMultiplier = quote.Multiplier
	b.UnitPriceUSD = quote.UnitPrice
	if isVideoBillingMode(quote.Mode) {
		b.BillingSeconds = quote.BillingSeconds
		if b.BillingSeconds == 0 {
			b.BillingSeconds = quote.Effective.Seconds
		}
	}
	if quote.Mode == BillingModeVideoReference {
		b.GeneratedUnitPriceUSD = quote.GeneratedUnitPrice
		b.ReferenceVideoSeconds = quote.ReferenceSeconds
	}
}

func (d *TaskLogDetail) SetImageParameters(inputSize string, body []byte) {
	if !d.Billing.BillingMode.IsValid() {
		d.Billing.BillingMode = ""
	}
	var payload map[string]any
	if len(body) <= ImageTaskLogDiagnosticsReadLimit {
		payload = decodeImageTaskDiagnosticJSON(body)
	}
	generation, _ := payload["generationConfig"].(map[string]any)
	config, _ := generation["imageConfig"].(map[string]any)
	d.Request = TaskLogRequest{
		AspectRatio: taskLogField(taskLogRatio, payload["aspect_ratio"], payload["ratio"], config["aspectRatio"]),
		Resolution:  taskLogField(taskLogResolution, payload["size"], payload["resolution"], config["imageSize"], inputSize),
		ImageCount:  taskLogReferenceCount(payload, "image", "images", "image"),
	}
}
