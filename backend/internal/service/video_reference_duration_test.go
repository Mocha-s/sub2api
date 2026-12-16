package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func testMP4Box(kind string, payload []byte) []byte {
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:], kind)
	return append(out, payload...)
}

func testMP4(timescale uint32, duration uint64, version byte, moovFirst bool) []byte {
	var mvhd []byte
	if version == 1 {
		mvhd = make([]byte, 4+8+8+4+8)
		mvhd[0] = 1
		binary.BigEndian.PutUint32(mvhd[20:], timescale)
		binary.BigEndian.PutUint64(mvhd[24:], duration)
	} else {
		mvhd = make([]byte, 4+4+4+4+4)
		binary.BigEndian.PutUint32(mvhd[12:], timescale)
		binary.BigEndian.PutUint32(mvhd[16:], uint32(duration))
	}
	ftyp := testMP4Box("ftyp", []byte("isom\x00\x00\x02\x00isomiso2mp41"))
	moov := testMP4Box("moov", append(testMP4Box("udta", []byte("x")), testMP4Box("mvhd", mvhd)...))
	mdat := testMP4Box("mdat", bytes.Repeat([]byte{0xAB}, 4096))
	if moovFirst {
		return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
	}
	return bytes.Join([][]byte{ftyp, mdat, moov}, nil)
}

func testMP4DataURI(timescale uint32, duration uint64) string {
	return "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(testMP4(timescale, duration, 0, false))
}

func TestMP4DurationSecondsReadsMvhd(t *testing.T) {
	for _, tt := range []struct {
		name      string
		data      []byte
		want      float64
		wantError bool
	}{
		{"v0 moov first", testMP4(1000, 8000, 0, true), 8, false},
		{"v0 moov last", testMP4(90000, 315000, 0, false), 3.5, false},
		{"v1", testMP4(600, 4800, 1, false), 8, false},
		{"zero timescale", testMP4(0, 4800, 0, false), 0, true},
		{"zero duration", testMP4(1000, 0, 0, false), 0, true},
		{"no moov", bytes.Join([][]byte{testMP4Box("ftyp", []byte("isom")), testMP4Box("mdat", []byte("abc"))}, nil), 0, true},
		{"garbage", []byte("not a video at all"), 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mp4DurationSeconds(bytes.NewReader(tt.data))
			if tt.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.InDelta(t, tt.want, got, 1e-9)
		})
	}
}

func TestProbeReferenceVideoSecondsSumsAllSources(t *testing.T) {
	opened := []string{}
	open := func(_ context.Context, _ *Account, rawURL string) (io.ReadCloser, error) {
		opened = append(opened, rawURL)
		return io.NopCloser(bytes.NewReader(testMP4(1000, 3500, 0, false))), nil
	}
	payload := map[string]any{
		"videos": []any{testMP4DataURI(1000, 8000), "https://cdn.example.com/a.mp4"},
		"content": []any{
			map[string]any{"type": "text", "text": "hi"},
			map[string]any{"type": "video_url", "video_url": map[string]any{"url": "https://cdn.example.com/b.mp4"}},
		},
	}
	seconds, err := probeReferenceVideoSeconds(context.Background(), &Account{ID: 1}, payload, open)
	require.NoError(t, err)
	require.Equal(t, 15, seconds) // 8 + 3.5 + 3.5 = 15
	require.Equal(t, []string{"https://cdn.example.com/a.mp4", "https://cdn.example.com/b.mp4"}, opened)
}

func TestProbeReferenceVideoSecondsRejectsUnreadableDuration(t *testing.T) {
	failOpen := func(context.Context, *Account, string) (io.ReadCloser, error) { return nil, errors.New("boom") }
	okOpen := func(context.Context, *Account, string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("not mp4"))), nil
	}
	for _, tt := range []struct {
		name    string
		payload map[string]any
		open    videoReferenceOpener
	}{
		{"download failure", map[string]any{"videos": []any{"https://cdn.example.com/a.mp4"}}, failOpen},
		{"not mp4", map[string]any{"videos": []any{"https://cdn.example.com/a.mp4"}}, okOpen},
		{"bad data uri", map[string]any{"videos": []any{"data:video/mp4;base64,%%%"}}, okOpen},
		{"no opener", map[string]any{"videos": []any{"https://cdn.example.com/a.mp4"}}, nil},
		{"object without url", map[string]any{"videos": []any{map[string]any{"id": "asset-1"}}}, okOpen},
		{"content video without url", map[string]any{"content": []any{map[string]any{"type": "video"}}}, okOpen},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := probeReferenceVideoSeconds(context.Background(), &Account{ID: 1}, tt.payload, tt.open)
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			require.Equal(t, "VIDEO_TASK_REFERENCE_DURATION_UNREADABLE", infraerrors.Reason(err))
		})
	}
}

// 生产单 2447：480p 4s + 8s 参考视频，上游按 (4+8)×1.9×0.1 = 2.28 扣费。
func TestVideoReferenceQuoteBillsGeneratedPlusReferenceSeconds(t *testing.T) {
	pricing := &ChannelModelPricing{
		BillingMode: BillingModeVideoReference, VideoDefaultSeconds: testPtrInt(5), VideoExtraSeconds: 2,
		VideoPricePerSecond: testPtrFloat64(1.9), VideoReferencePricePerSecond: testPtrFloat64(1.9),
		Intervals: []PricingInterval{{TierLabel: "480p", VideoPricePerSecond: testPtrFloat64(1.9), VideoReferencePricePerSecond: testPtrFloat64(1.9)}},
	}
	body := []byte(`{"duration":4,"resolution":"480p","videos":["https://cdn.example.com/ref.mp4"]}`)
	quote, err := resolveVideoTaskQuote(body, "video", pricing, 0.151, 0.1, 8)
	require.NoError(t, err)
	require.Equal(t, 4, quote.Effective.Seconds)
	require.Equal(t, 12, quote.BillingSeconds) // 额外计费秒数只用于无参考请求
	require.Equal(t, 12, quote.AccountBillingSeconds)
	require.Equal(t, 8, quote.ReferenceVideoSeconds)
	require.InDelta(t, 22.8, quote.GrossCostUSD, 1e-9)
	require.InDelta(t, 3.4428, quote.ActualCostUSD, 1e-9)
	require.InDelta(t, 2.28, quote.AccountCostUSD, 1e-9)
	require.True(t, ValidVideoTaskQuote(&quote))

	account := &ChannelModelPricing{BillingMode: BillingModeVideoReference, VideoPricePerSecond: testPtrFloat64(0.19), VideoReferencePricePerSecond: testPtrFloat64(0.19), VideoExtraSeconds: 3}
	applyVideoAccountStatsPricing(&quote, account, body)
	require.Equal(t, 12, quote.AccountBillingSeconds)
	require.InDelta(t, 2.28, quote.AccountBaseCostUSD, 1e-9)
	require.True(t, ValidVideoTaskQuote(&quote))

	// 无参考视频仍是 生成秒数 + 额外计费秒数，生成时长不变。
	quote, err = resolveVideoTaskQuote([]byte(`{"duration":4,"resolution":"480p"}`), "video", pricing, 1, 1, 0)
	require.NoError(t, err)
	require.Equal(t, 4, quote.Effective.Seconds)
	require.Equal(t, 6, quote.BillingSeconds)
	require.Zero(t, quote.ReferenceVideoSeconds)
}

func TestVideoReferenceQuoteSplitsGenerationAndReferenceRates(t *testing.T) {
	pricing := &ChannelModelPricing{
		BillingMode: BillingModeVideoReference, VideoDefaultSeconds: testPtrInt(10), VideoExtraSeconds: 2,
		Intervals: []PricingInterval{
			{TierLabel: "480p", VideoPricePerSecond: testPtrFloat64(2.74), VideoReferencePricePerSecond: testPtrFloat64(3.42)},
			{TierLabel: "720p", VideoPricePerSecond: testPtrFloat64(3.24), VideoReferencePricePerSecond: testPtrFloat64(4.56)},
		},
	}
	for _, tc := range []struct {
		tier                   string
		gross, actual, account float64
	}{
		{"480p", 28.06, 4.23706, 2.806},
		{"720p", 35.76, 5.39976, 3.576},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			body := []byte(`{"duration":4,"resolution":"` + tc.tier + `","videos":["` + testMP4DataURI(1000, 5000) + `"]}`)
			svc := &VideoTaskService{pricingResolver: &fakeVideoTaskPricingResolver{selection: VideoTaskPricingSelection{
				Pricing: pricing, BillingModel: "agmg-seedance-2.5-flash-m3", RateMultiplier: 0.15100000000000002, AccountRateMultiplier: 0.1,
			}}}
			_, quote, _, err := svc.quoteVideoTask(t.Context(), body, VideoTaskPricingResolveInput{Account: &Account{ID: 1}})
			require.NoError(t, err)
			require.NotNil(t, quote)
			require.Equal(t, 9, quote.BillingSeconds)
			require.Equal(t, tc.actual, quote.ActualCostUSD)
			require.Equal(t, tc.gross, quote.GrossCostUSD)
			require.Equal(t, tc.account, quote.AccountCostUSD)
			snapshot, err := quoteMap(*quote)
			require.NoError(t, err)
			metadata := map[string]any{"request_metadata": map[string]any{"video_pricing_snapshot": snapshot}}
			_, ok := videoTaskQuoteFromMetadata(metadata)
			require.True(t, ok)
			snapshot["reference_video_seconds"] = 4
			_, ok = videoTaskQuoteFromMetadata(metadata)
			require.False(t, ok)
		})
	}
}

func TestVideoReferenceQuoteIndependentAccountRates(t *testing.T) {
	body := []byte(`{"duration":4,"videos":["ref.mp4"]}`)
	for _, tc := range []struct {
		userMode, accountMode BillingMode
		userCost, accountCost float64
		accountSeconds        int
	}{
		{BillingModeVideo, BillingModeVideoReference, 4, 0.7, 9},
		{BillingModeVideoReference, BillingModeVideo, 14, 0.2, 4},
		{BillingModeVideoReference, BillingModeVideoReference, 14, 0.7, 9},
	} {
		t.Run(string(tc.userMode)+"/"+string(tc.accountMode), func(t *testing.T) {
			q, err := resolveSelectedVideoTaskQuote(t.Context(), body, VideoTaskPricingSelection{
				Pricing:             &ChannelModelPricing{BillingMode: tc.userMode, VideoDefaultSeconds: testPtrInt(4), VideoPricePerSecond: testPtrFloat64(1), VideoReferencePricePerSecond: testPtrFloat64(2)},
				AccountStatsPricing: &ChannelModelPricing{BillingMode: tc.accountMode, VideoPricePerSecond: testPtrFloat64(0.1), VideoReferencePricePerSecond: testPtrFloat64(0.2)},
				RateMultiplier:      1, AccountRateMultiplier: 0.5,
			}, 5)
			require.NoError(t, err)
			require.Equal(t, tc.userCost, q.ActualCostUSD)
			require.Equal(t, tc.accountCost, q.AccountCostUSD)
			require.Equal(t, tc.accountSeconds, q.AccountBillingSeconds)
			require.True(t, ValidVideoTaskQuote(q))
			q.AccountBillingSeconds++
			require.False(t, ValidVideoTaskQuote(q))
		})
	}
}

func TestVideoReferenceLegacyQuoteKeepsFrozenRate(t *testing.T) {
	q := VideoTaskQuote{
		BillingMode: BillingModeVideoReference, Effective: VideoTaskEffectiveParams{Seconds: 4, Resolution: "480p", VideoCount: 1},
		BillingSeconds: 9, AccountBillingSeconds: 9, ReferenceVideoSeconds: 5,
		UnitPriceUSD: 3.42, GrossCostUSD: 30.78, RateMultiplier: 0.151, ActualCostUSD: 4.64778,
		AccountUnitPriceUSD: 3.42, AccountBaseCostUSD: 30.78, AccountRateMultiplier: 0.1, AccountCostUSD: 3.078,
	}
	require.True(t, ValidVideoTaskQuote(&q))
	q.ActualCostUSD = 4.23706
	require.False(t, ValidVideoTaskQuote(&q))
}

func TestQuoteVideoTaskProbesReferenceDurationOnlyForReferencePricing(t *testing.T) {
	pricing := &ChannelModelPricing{BillingMode: BillingModeVideoReference, VideoDefaultSeconds: testPtrInt(5), VideoPricePerSecond: testPtrFloat64(1), VideoReferencePricePerSecond: testPtrFloat64(2)}
	body := []byte(`{"model":"m","seconds":4,"resolution":"720p","videos":["` + testMP4DataURI(1000, 7200) + `"]}`)
	svc := &VideoTaskService{pricingResolver: &fakeVideoTaskPricingResolver{selection: VideoTaskPricingSelection{Pricing: pricing, BillingModel: "m", RateMultiplier: 1, AccountRateMultiplier: 1}}}
	_, quote, forwardBody, err := svc.quoteVideoTask(context.Background(), body, VideoTaskPricingResolveInput{Account: &Account{ID: 1}})
	require.NoError(t, err)
	require.Equal(t, 4, quote.Effective.Seconds)
	require.Equal(t, 12, quote.BillingSeconds) // 4 + ceil(7.2)
	require.Equal(t, 20., quote.GrossCostUSD)  // 生成 4 秒 × 1，参考 8 秒 × 2
	payload, err := decodeVideoPricingPayload(forwardBody)
	require.NoError(t, err)
	require.Equal(t, "4", payload["seconds"])

	bad := []byte(`{"model":"m","seconds":4,"videos":["https://cdn.example.com/ref.mp4"]}`)
	_, _, _, err = svc.quoteVideoTask(context.Background(), bad, VideoTaskPricingResolveInput{Account: &Account{ID: 1}})
	require.Equal(t, "VIDEO_TASK_REFERENCE_DURATION_UNREADABLE", infraerrors.Reason(err))

	// 非参考计费模式不下载参考视频。
	pricing.BillingMode = BillingModeVideo
	_, quote, _, err = svc.quoteVideoTask(context.Background(), bad, VideoTaskPricingResolveInput{Account: &Account{ID: 1}})
	require.NoError(t, err)
	require.Zero(t, quote.BillingSeconds)
}
