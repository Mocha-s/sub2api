package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const TopazVideoModel = "topaz-video-upscale"

const topazSourceMaxBytes = 256 << 20

type TopazSourceStore interface {
	SaveTopazSource(ctx context.Context, body io.ReadSeeker) (ref string, err error)
	TopazSourceURL(ctx context.Context, ref string) (string, error)
}

func topazFields(payload map[string]json.RawMessage) (map[string]string, error) {
	fields := map[string]string{"model": "", "video_url": "", "upscale_factor": "2", "topaz_model": "Proteus", "target_fps": "source"}
	for key, raw := range payload {
		if _, ok := fields[key]; !ok {
			return nil, invalidVideoTaskRequest("Topaz accepts only model, video_url, upscale_factor, topaz_model and target_fps")
		}
		var value string
		if json.Unmarshal(raw, &value) != nil || value == "" {
			return nil, invalidVideoTaskRequest("%s must be a non-empty string", key)
		}
		fields[key] = value
	}
	if fields["model"] != TopazVideoModel {
		return nil, invalidVideoTaskRequest("Use model topaz-video-upscale without a model alias")
	}
	rawURL := fields["video_url"]
	_, err := urlvalidator.ValidateURLFormat(rawURL, true)
	parsed, parseErr := url.Parse(rawURL)
	if err != nil || parseErr != nil || parsed.User != nil || strings.TrimSpace(rawURL) != rawURL || urlvalidator.IsBlockedHost(parsed.Hostname()) {
		return nil, invalidVideoTaskRequest("Provide a public HTTP or HTTPS video_url without embedded credentials")
	}
	switch fields["upscale_factor"] {
	case "1", "2", "3", "4":
	default:
		return nil, invalidVideoTaskRequest("Choose upscale_factor 1, 2, 3 or 4")
	}
	switch fields["topaz_model"] {
	case "Proteus", "Artemis HQ", "Artemis MQ", "Artemis LQ", "Gaia HQ", "Gaia CG", "Nyx", "Nyx Fast", "Nyx XL", "Nyx HF":
	default:
		return nil, invalidVideoTaskRequest("Unsupported topaz_model. Omit it to use Proteus")
	}
	switch fields["target_fps"] {
	case "source", "24", "25", "30", "48", "50", "60":
	default:
		return nil, invalidVideoTaskRequest("Choose target_fps source, 24, 25, 30, 48, 50 or 60")
	}
	return fields, nil
}

func isTopazVideoAccount(account *Account) bool {
	adapter, err := resolveVideoAdapterName(account, nil)
	return err == nil && adapter == VideoAdapterCangyuanReferenceURLs
}

func (s *VideoTaskService) quoteTopazVideo(ctx context.Context, body []byte, input VideoTaskPricingResolveInput, selection VideoTaskPricingSelection, save bool) (*VideoTaskQuote, string, error) {
	if ExclusiveMediaFromContext(ctx) != nil {
		return nil, "", ErrExclusiveMediaUnavailable
	}
	if input.RequestedModel != TopazVideoModel || input.UpstreamModel != TopazVideoModel {
		return nil, "", invalidVideoTaskRequest("Use model topaz-video-upscale without a model alias")
	}
	if !isTopazVideoAccount(input.Account) {
		return nil, "", ErrVideoTaskAccountUnavailable
	}
	if selection.BillingModel != TopazVideoModel || selection.Pricing == nil || selection.Pricing.BillingMode != BillingModeVideo {
		return nil, "", invalidVideoPricingConfig("Configure per-second video tiers for topaz-video-upscale")
	}
	// Generic video wildcards may also contain 720p and 1080p prices.
	if !slices.ContainsFunc(selection.Pricing.Models, func(model string) bool { return strings.EqualFold(model, TopazVideoModel) }) {
		return nil, "", invalidVideoPricingConfig("Configure explicit pricing for topaz-video-upscale")
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, "", invalidVideoTaskRequest("Provide a valid Topaz JSON request")
	}
	fields, err := topazFields(payload)
	if err != nil {
		return nil, "", err
	}
	var store TopazSourceStore
	if save {
		if s.topazSourceStore != nil {
			store = s.topazSourceStore(ctx)
		}
		if store == nil {
			return nil, "", ErrVideoTaskAccountUnavailable
		}
	}
	if s.openReferenceVideo == nil {
		return nil, "", ErrVideoTaskAccountUnavailable
	}
	stream, err := s.openReferenceVideo(ctx, input.Account, fields["video_url"])
	if err != nil {
		return nil, "", referenceDurationUnreadable("provide a publicly accessible video_url")
	}
	defer func() { _ = stream.Close() }()
	file, err := os.CreateTemp("", "sub2api-topaz-*")
	if err != nil {
		return nil, "", referenceDurationUnreadable("temporary source storage is unavailable")
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if err := copyTopazSource(file, stream); err != nil {
		return nil, "", referenceDurationUnreadable("source video must be no larger than 256 MiB")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, "", referenceDurationUnreadable("temporary source storage is unavailable")
	}
	source, err := readTopazSource(file)
	if err != nil {
		return nil, "", referenceDurationUnreadable("provide an MP4 or MOV up to one hour long with one video track and readable dimensions and frame rate")
	}

	factor, _ := strconv.Atoi(fields["upscale_factor"])
	shortEdge := min(source.width, source.height) * factor
	tier := "720p"
	switch {
	case shortEdge > 1080:
		tier = "gt1080p"
	case shortEdge > 720:
		tier = "1080p"
	}
	fps := source.fps
	if fields["target_fps"] != "source" {
		fps, _ = strconv.ParseFloat(fields["target_fps"], 64)
	}
	if fps > 30 {
		tier += "-hf"
	}

	// Only the billing calculation sees the measured duration and output tier.
	pricing := *selection.Pricing
	pricing.VideoPricePerSecond = nil
	selection.Pricing = &pricing
	quoteBody := fmt.Appendf(nil, `{"duration":%d,"resolution":%q}`, int(math.Ceil(source.seconds)), tier)
	quote, err := resolveSelectedVideoTaskQuote(ctx, quoteBody, selection, 0)
	if err != nil {
		return nil, "", err
	}
	if quote.UnitPriceUSD <= 0 {
		return nil, "", invalidVideoPricingConfig("Set a positive Topaz price per second for %s", tier)
	}
	if !save {
		return quote, "", nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, "", referenceDurationUnreadable("temporary source storage is unavailable")
	}
	ref, err := store.SaveTopazSource(ctx, file)
	if err != nil || strings.TrimSpace(ref) == "" {
		return nil, "", referenceDurationUnreadable("the source video could not be saved securely")
	}
	return quote, ref, nil
}

func copyTopazSource(destination io.Writer, source io.Reader) error {
	size, err := io.Copy(destination, io.LimitReader(source, topazSourceMaxBytes+1))
	if err != nil {
		return err
	}
	if size > topazSourceMaxBytes {
		return fmt.Errorf("source video exceeds %d bytes", topazSourceMaxBytes)
	}
	return nil
}

func (s *VideoTaskService) topazBodyWithSignedURL(ctx context.Context, body []byte, ref string) ([]byte, error) {
	if s.topazSourceStore == nil || strings.TrimSpace(ref) == "" {
		return nil, ErrVideoTaskAccountUnavailable
	}
	store := s.topazSourceStore(ctx)
	if store == nil {
		return nil, ErrVideoTaskAccountUnavailable
	}
	rawURL, err := store.TopazSourceURL(ctx, ref)
	if err != nil {
		return nil, referenceDurationUnreadable("a temporary source link could not be created")
	}
	if _, err := urlvalidator.ValidateURLFormat(rawURL, true); err != nil {
		return nil, referenceDurationUnreadable("a temporary source link could not be created")
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalidVideoTaskRequest("Provide a valid Topaz JSON request")
	}
	encodedURL, err := json.Marshal(rawURL)
	if err != nil {
		return nil, err
	}
	payload["video_url"] = encodedURL
	return json.Marshal(payload)
}
