//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type audioTaskBillingRepoStub struct{ fail bool }

func (r audioTaskBillingRepoStub) CheckAvailability(context.Context) error {
	if r.fail {
		return errors.New("database unavailable")
	}
	return nil
}
func (r audioTaskBillingRepoStub) Create(context.Context, AudioTaskBilling) error {
	if r.fail {
		return errors.New("database unavailable")
	}
	return nil
}
func (audioTaskBillingRepoStub) GetForAPIKey(context.Context, string, int64) (*AudioTaskBilling, error) {
	return nil, ErrAudioTaskBillingNotFound
}
func (audioTaskBillingRepoStub) MarkSettled(context.Context, string, int64) error {
	return ErrAudioTaskBillingNotFound
}

type audioTaskBillingCacheStub struct {
	GatewayCache
	values map[string][]byte
	err    error
}

func (c *audioTaskBillingCacheStub) SetGrokVideoPendingBilling(_ context.Context, key string, payload []byte, _ time.Duration) error {
	c.values[key] = append([]byte(nil), payload...)
	return nil
}
func (c *audioTaskBillingCacheStub) GetGrokVideoPendingBilling(_ context.Context, key string) ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	return append([]byte(nil), c.values[key]...), nil
}

func TestAudioUsageFromRequestUsesDocumentedUSDPricesAndUnits(t *testing.T) {
	tests := []struct {
		name, model, body, mode string
		units, price            float64
	}{
		{"seed audio text", "seed-audio-1.5", `{"input":"hi","scenario":"text-reading"}`, "seed_audio_text", 0, 0.0125},
		{"seed audio video", "seed-audio-1.5", `{"input":"dub","video_urls":["https://media.invalid/a.mp4"]}`, "seed_audio_video", 0, 0.075},
		{"voice clone weighted characters", "voice-clone-tts", `{"input":"中a","engine":"chatterbox"}`, "voice_clone", 0.000003, 18.662},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			group := (*Group)(nil)
			if tc.model == "seed-audio-1.5" {
				key := AudioPriceSeedAudioText
				if tc.mode == "seed_audio_video" {
					key = AudioPriceSeedAudioVideo
				}
				group = &Group{AudioModelPrices: map[string]float64{key: tc.price}}
			}
			usage, err := AudioUsageFromRequest(tc.model, []byte(tc.body), group)
			require.NoError(t, err)
			require.Equal(t, tc.mode, usage.Mode)
			require.InDelta(t, tc.units, usage.DurationOrUnits, 1e-12)
			require.InDelta(t, tc.price, *usage.UnitPriceUSD, 1e-9)
		})
	}
}

func TestSeedTTSDoesNotBillWithoutDocumentedUsageUnits(t *testing.T) {
	_, err := AudioUsageFromRequest("seed-tts-3.0", []byte(`{"model":"seed-tts-3.0","input":"hello"}`), nil)
	require.ErrorContains(t, err, "billing units are not documented")
}

func TestAudioBillingTierUsesDocumentedDefaultVoiceEngine(t *testing.T) {
	require.Equal(t, "qwen3", AudioBillingTier("voice-clone-tts", []byte(`{"input":"hello"}`)))
	require.Equal(t, "chatterbox", AudioBillingTier("voice-clone-tts", []byte(`{"engine":"chatterbox"}`)))
}

func TestAudioModelPriceGroupOverrideAndZero(t *testing.T) {
	group := &Group{AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0}}
	price, ok := AudioUnitPriceUSD("seed-audio-1.5", "seed_audio_text", "", group)
	require.True(t, ok)
	require.Zero(t, price)
}

func TestNormalizeAudioModelPricesRejectsTrimmedKeyCollisions(t *testing.T) {
	_, err := NormalizeAudioModelPrices(map[string]float64{
		AudioPriceSeedAudioText:       0.01,
		" " + AudioPriceSeedAudioText: 100,
	})
	require.ErrorContains(t, err, "unique after trimming")
}

func TestSeedAudioRequiresExplicitGroupUSDPrice(t *testing.T) {
	_, err := AudioUsageFromRequest("seed-audio-1.5", []byte(`{"scenario":"text-reading"}`), nil)
	require.ErrorContains(t, err, "price is unavailable")

	group := &Group{AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0.02}}
	usage, err := AudioUsageFromRequest("seed-audio-1.5", []byte(`{"scenario":"text-reading"}`), group)
	require.NoError(t, err)
	require.Equal(t, 0.02, *usage.UnitPriceUSD)
}

func TestChannelAudioPriceOverridesGroupPriceAndDoesNotUseRMBDefaults(t *testing.T) {
	body := []byte(`{"scenario":"text-reading"}`)
	group := &Group{AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0.02}}
	channel := map[string]float64{AudioPriceSeedAudioText: 0.035}
	usage, err := AudioUsageFromRequestWithChannelPrices("seed-audio-1.5", body, group, channel)
	require.NoError(t, err)
	require.Equal(t, 0.035, *usage.UnitPriceUSD)

	_, err = AudioUsageFromRequestWithChannelPrices("seed-audio-1.5", body, nil, nil)
	require.ErrorContains(t, err, "price is unavailable")
}

func TestChannelAudioPricesApplyOnlyToAudioBillingMode(t *testing.T) {
	group := &Group{AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0.02}}
	pricing := &ChannelModelPricing{
		BillingMode:      BillingModeToken,
		AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0.035},
	}
	usage, err := AudioUsageFromRequestWithChannelPricing("seed-audio-1.5", []byte(`{"scenario":"text-reading"}`), group, pricing)
	require.NoError(t, err)
	require.Equal(t, 0.02, *usage.UnitPriceUSD)

	pricing.BillingMode = BillingModeAudio
	usage, err = AudioUsageFromRequestWithChannelPricing("seed-audio-1.5", []byte(`{"scenario":"text-reading"}`), group, pricing)
	require.NoError(t, err)
	require.Equal(t, 0.035, *usage.UnitPriceUSD)
}

func TestChannelVoiceCloneAudioPriceUsesEngineKey(t *testing.T) {
	usage, err := AudioUsageFromRequestWithChannelPrices(
		"voice-clone-tts", []byte(`{"input":"hello","engine":"chatterbox"}`), nil,
		map[string]float64{"voice-clone-tts:chatterbox": 7.25},
	)
	require.NoError(t, err)
	require.Equal(t, 7.25, *usage.UnitPriceUSD)
}

func TestChannelAudioPricesSupportUnlistedModels(t *testing.T) {
	prices := map[string]float64{
		"custom-seed:text":       0.04,
		"custom-seed:video":      0.12,
		"custom-voice:my-engine": 9.5,
	}
	group := &Group{AudioModelPrices: prices}
	textUsage, err := AudioUsageFromRequestWithChannelPrices("custom-seed", []byte(`{"scenario":"text-reading"}`), group, nil)
	require.NoError(t, err)
	require.Equal(t, "seed_audio_text", textUsage.Mode)
	require.Equal(t, 0.04, *textUsage.UnitPriceUSD)

	videoUsage, err := AudioUsageFromRequestWithChannelPrices("custom-seed", []byte(`{"video_urls":["https://example.invalid/video"]}`), group, nil)
	require.NoError(t, err)
	require.Equal(t, "seed_audio_video", videoUsage.Mode)
	require.Equal(t, 0.12, *videoUsage.UnitPriceUSD)

	voiceUsage, err := AudioUsageFromRequestWithChannelPrices("custom-voice", []byte(`{"input":"中a","engine":"my-engine"}`), group, nil)
	require.NoError(t, err)
	require.Equal(t, "voice_clone", voiceUsage.Mode)
	require.InDelta(t, 0.000003, voiceUsage.DurationOrUnits, 1e-12)
	require.Equal(t, 9.5, *voiceUsage.UnitPriceUSD)

	channelOverride, err := AudioUsageFromRequestWithChannelPrices("custom-voice", []byte(`{"input":"hello","engine":"my-engine"}`), group, map[string]float64{"custom-voice:my-engine": 12})
	require.NoError(t, err)
	require.Equal(t, 12.0, *channelOverride.UnitPriceUSD)
}

func TestAudioChannelPricingModelRespectsBillingModelSource(t *testing.T) {
	requested := "seed-audio-1.5"
	mapping := ChannelMappingResult{Mapped: true, MappedModel: "seed-audio-provider-model", BillingModelSource: BillingModelSourceChannelMapped}
	require.Equal(t, "seed-audio-provider-model", AudioChannelPricingModel(requested, mapping))
	mapping.BillingModelSource = BillingModelSourceRequested
	require.Equal(t, requested, AudioChannelPricingModel(requested, mapping))
	mapping.BillingModelSource = BillingModelSourceUpstream
	require.Equal(t, "seed-audio-provider-model", AudioChannelPricingModel(requested, mapping))
}

func TestChannelAudioBillingModeRequiresAudioPrices(t *testing.T) {
	require.ErrorContains(t, validatePricingEntries([]ChannelModelPricing{{BillingMode: BillingModeAudio}}), "audio_model_prices is required")
	require.NoError(t, validatePricingEntries([]ChannelModelPricing{{
		BillingMode:      BillingModeAudio,
		AudioModelPrices: map[string]float64{AudioPriceSeedAudioText: 0.02},
	}}))
}

func TestAudioUsageFromRequestRejectsUnknownVoiceCloneEngine(t *testing.T) {
	_, err := AudioUsageFromRequest("voice-clone-tts", []byte(`{"input":"hello","engine":"made-up"}`), nil)
	require.Error(t, err)
}

func TestAudioTaskBillingRecoveryCacheKeepsOwnerBindingAndSettledState(t *testing.T) {
	cache := &audioTaskBillingCacheStub{values: map[string][]byte{}}
	billing := NewAudioTaskBillingService(audioTaskBillingRepoStub{fail: true}, cache)
	task := AudioTaskBilling{TaskID: "task-a", APIKeyID: 10, UserID: 7, GroupID: 3, AccountID: 4, Model: "seed-audio-1.5", Mode: "seed_audio_text", Units: 2, UnitPriceUSD: 0.02, PricingAt: time.Now()}
	require.NoError(t, billing.Create(context.Background(), task))

	recovered, err := billing.GetForAPIKey(context.Background(), "task-a", 10)
	require.NoError(t, err)
	require.Equal(t, task.UserID, recovered.UserID)
	_, err = billing.GetForAPIKey(context.Background(), "task-a", 11)
	require.ErrorIs(t, err, ErrAudioTaskBillingNotFound)

	require.NoError(t, billing.MarkSettled(context.Background(), "task-a", 10))
	recovered, err = billing.GetForAPIKey(context.Background(), "task-a", 10)
	require.NoError(t, err)
	require.True(t, recovered.Settled)
}

func TestAudioTaskBillingRejectsCreationWhenBothRecoveryStoresAreUnavailable(t *testing.T) {
	cache := &audioTaskBillingCacheStub{values: map[string][]byte{}, err: errors.New("redis unavailable")}
	billing := NewAudioTaskBillingService(audioTaskBillingRepoStub{fail: true}, cache)
	require.Error(t, billing.CheckRecoveryAvailability(context.Background()))
}

func TestAudioTaskBillingAllowsCreationWhenEitherRecoveryStoreIsAvailable(t *testing.T) {
	cacheDown := &audioTaskBillingCacheStub{values: map[string][]byte{}, err: errors.New("redis unavailable")}
	require.NoError(t, NewAudioTaskBillingService(audioTaskBillingRepoStub{}, cacheDown).CheckRecoveryAvailability(context.Background()))

	dbDownCacheUp := &audioTaskBillingCacheStub{values: map[string][]byte{}}
	require.NoError(t, NewAudioTaskBillingService(audioTaskBillingRepoStub{fail: true}, dbDownCacheUp).CheckRecoveryAvailability(context.Background()))
}

type audioTaskBillingLookupRepoStub struct{ err error }

func (audioTaskBillingLookupRepoStub) CheckAvailability(context.Context) error        { return nil }
func (audioTaskBillingLookupRepoStub) Create(context.Context, AudioTaskBilling) error { return nil }
func (r audioTaskBillingLookupRepoStub) GetForAPIKey(context.Context, string, int64) (*AudioTaskBilling, error) {
	return nil, r.err
}
func (audioTaskBillingLookupRepoStub) MarkSettled(context.Context, string, int64) error { return nil }

func TestAudioTaskBillingDoesNotTurnStorageFailureIntoNotFound(t *testing.T) {
	dbDown := errors.New("database unavailable")
	cacheDown := errors.New("redis unavailable")
	for _, tc := range []struct {
		name            string
		dbErr, cacheErr error
	}{
		{"database down and cache miss", dbDown, nil},
		{"database miss and cache down", ErrAudioTaskBillingNotFound, cacheDown},
		{"both down", dbDown, cacheDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			billing := NewAudioTaskBillingService(audioTaskBillingLookupRepoStub{err: tc.dbErr}, &audioTaskBillingCacheStub{err: tc.cacheErr})
			_, err := billing.GetForAPIKey(context.Background(), "task-a", 10)
			require.ErrorIs(t, err, ErrAudioTaskBillingStorage)
			require.NotErrorIs(t, err, ErrAudioTaskBillingNotFound)
		})
	}
}
