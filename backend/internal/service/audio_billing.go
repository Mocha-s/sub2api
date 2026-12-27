package service

import (
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

const (
	AudioPriceSeedAudioText  = "seed-audio-1.5:text"
	AudioPriceSeedAudioVideo = "seed-audio-1.5:video"
)

var audioVoiceEnginePricesUSDPerMillion = map[string]float64{
	"qwen3":               373.338,
	"chatterbox":          18.662,
	"elevenlabs-v4":       2240,
	"elevenlabs-v4-turbo": 1120,
}

func cloneAudioModelPrices(prices map[string]float64) map[string]float64 {
	if prices == nil {
		return nil
	}
	copy := make(map[string]float64, len(prices))
	for key, value := range prices {
		copy[key] = value
	}
	return copy
}

func NormalizeAudioModelPricesForStorage(prices map[string]float64) map[string]float64 {
	return cloneAudioModelPrices(prices)
}

func NormalizeAudioModelPrices(prices map[string]float64) (map[string]float64, error) {
	if prices == nil {
		return nil, nil
	}
	result := make(map[string]float64, len(prices))
	for rawKey, value := range prices {
		key := strings.TrimSpace(rawKey)
		if key == "" || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return nil, errors.New("audio_model_prices keys must be non-empty and prices must be finite non-negative USD values")
		}
		if _, exists := result[key]; exists {
			return nil, errors.New("audio_model_prices keys must be unique after trimming")
		}
		result[key] = value
	}
	return result, nil
}

func AudioUnitPriceUSD(model, mode, engine string, group *Group) (float64, bool) {
	key, fallback := "", float64(0)
	switch strings.TrimSpace(model) {
	case "seed-audio-1.5":
		if mode == "seed_audio_video" {
			key = AudioPriceSeedAudioVideo
		} else {
			key = AudioPriceSeedAudioText
		}
	case "voice-clone-tts", "elevenlabs-voice-clone", "elevenlabs-v4", "elevenlabs-v4-turbo":
		engine = strings.TrimSpace(engine)
		if engine == "" {
			switch model {
			case "elevenlabs-v4", "elevenlabs-v4-turbo":
				engine = model
			default:
				engine = "qwen3"
			}
		}
		var ok bool
		fallback, ok = audioVoiceEnginePricesUSDPerMillion[engine]
		if !ok {
			return 0, false
		}
		key = "voice-clone-tts:" + engine
	default:
		return 0, false
	}
	if group != nil {
		if price, ok := group.AudioModelPrices[key]; ok {
			return price, true
		}
	}
	if strings.TrimSpace(model) == "seed-audio-1.5" {
		return 0, false
	}
	return fallback, true
}

func AudioUsageFromRequest(model string, body []byte, group *Group) (*AudioUsage, error) {
	return AudioUsageFromRequestWithChannelPrices(model, body, group, nil)
}

func AudioUsageFromRequestWithChannelPrices(model string, body []byte, group *Group, channelPrices map[string]float64) (*AudioUsage, error) {
	model = strings.TrimSpace(model)
	engine := strings.TrimSpace(gjson.GetBytes(body, "engine").String())
	input := gjson.GetBytes(body, "input").String()
	if len(gjson.GetBytes(body, "video_urls").Array()) > 0 {
		if price, ok := audioConfiguredPrice(model+":video", group, channelPrices); ok {
			return &AudioUsage{Mode: "seed_audio_video", UnitPriceUSD: &price}, nil
		}
	} else if price, ok := audioConfiguredPrice(model+":text", group, channelPrices); ok {
		return &AudioUsage{Mode: "seed_audio_text", UnitPriceUSD: &price}, nil
	}
	if engine != "" && input != "" {
		if price, ok := audioConfiguredPrice(model+":"+engine, group, channelPrices); ok {
			units := float64(voiceCloneBillingCharacters(input)) / 1_000_000
			return &AudioUsage{Mode: "voice_clone", DurationOrUnits: units, UnitPriceUSD: &price}, nil
		}
	}
	mode := ""
	units := 0.0
	switch model {
	case "seed-audio-1.5":
		mode = "seed_audio_text"
		if len(gjson.GetBytes(body, "video_urls").Array()) > 0 {
			mode = "seed_audio_video"
		}
	case "seed-tts-3.0":
		return nil, errors.New("Seed TTS billing units are not documented")
	case "voice-clone-tts", "elevenlabs-voice-clone", "elevenlabs-v4", "elevenlabs-v4-turbo":
		mode = "voice_clone"
		input := gjson.GetBytes(body, "input").String()
		if !utf8.ValidString(input) || input == "" {
			return nil, errors.New("audio input is unavailable for billing")
		}
		units = float64(voiceCloneBillingCharacters(input)) / 1_000_000
	default:
		return nil, errors.New("audio model is not billable")
	}
	price, ok := AudioUnitPriceUSD(model, mode, engine, group)
	if key := audioModelPriceKey(model, mode, engine); key != "" {
		if channelPrice, exists := channelPrices[key]; exists {
			price, ok = channelPrice, true
		}
	}
	if !ok {
		return nil, errors.New("audio model price is unavailable")
	}
	return &AudioUsage{Mode: mode, DurationOrUnits: units, UnitPriceUSD: &price}, nil
}

func audioConfiguredPrice(key string, group *Group, channelPrices map[string]float64) (float64, bool) {
	if price, ok := channelPrices[key]; ok {
		return price, true
	}
	if group != nil {
		price, ok := group.AudioModelPrices[key]
		return price, ok
	}
	return 0, false
}

func AudioUsageFromRequestWithChannelPricing(model string, body []byte, group *Group, pricing *ChannelModelPricing) (*AudioUsage, error) {
	if pricing == nil || pricing.BillingMode != BillingModeAudio {
		return AudioUsageFromRequest(model, body, group)
	}
	return AudioUsageFromRequestWithChannelPrices(model, body, group, pricing.AudioModelPrices)
}

func audioModelPriceKey(model, mode, engine string) string {
	switch strings.TrimSpace(model) {
	case "seed-audio-1.5":
		if mode == "seed_audio_video" {
			return AudioPriceSeedAudioVideo
		}
		return AudioPriceSeedAudioText
	case "voice-clone-tts", "elevenlabs-voice-clone", "elevenlabs-v4", "elevenlabs-v4-turbo":
		if strings.TrimSpace(engine) == "" {
			switch strings.TrimSpace(model) {
			case "elevenlabs-v4", "elevenlabs-v4-turbo":
				engine = strings.TrimSpace(model)
			default:
				engine = "qwen3"
			}
		}
		return "voice-clone-tts:" + strings.TrimSpace(engine)
	default:
		return ""
	}
}

func AudioChannelPricingModel(requestedModel string, mapping ChannelMappingResult) string {
	if mapping.BillingModelSource == BillingModelSourceRequested {
		return requestedModel
	}
	if strings.TrimSpace(mapping.MappedModel) != "" {
		return strings.TrimSpace(mapping.MappedModel)
	}
	return requestedModel
}

func AudioBillingTier(model string, body []byte) string {
	if tier := strings.TrimSpace(gjson.GetBytes(body, "engine").String()); tier != "" {
		return tier
	}
	switch strings.TrimSpace(model) {
	case "voice-clone-tts":
		return "qwen3"
	default:
		return ""
	}
}

func voiceCloneBillingCharacters(input string) int {
	count := 0
	for _, r := range input {
		if unicode.Is(unicode.Han, r) {
			count += 2
		} else {
			count++
		}
	}
	return count
}
