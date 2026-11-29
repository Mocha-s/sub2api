//go:build unit

package service

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestCanvasVideoFingerprintBindsOrderAndFallback(t *testing.T) {
	estimate := `{"model":"seedance-2.0-balanced","prompt":"a","duration":5,"resolution":"720p","references":[],"fallback_enabled":true}`
	create := `{"resolution":"720p","quote_id":"cq_abc","prompt":"a","model":"seedance-2.0-balanced","duration":5,"fallback_enabled":true,"references":[]}`
	a, err := parseCanvasVideoRequest([]byte(estimate), false)
	require.NoError(t, err)
	b, err := parseCanvasVideoRequest([]byte(create), true)
	require.NoError(t, err)
	require.Equal(t, a.hash, b.hash)
	for _, body := range []string{`{"model":"seedance-2.0-balanced","prompt":"b","duration":5,"resolution":"720p"}`, `{"model":"seedance-2.0-balanced","prompt":"a","duration":10,"resolution":"720p"}`, `{"model":"seedance-2.0-balanced","prompt":"a","duration":5,"resolution":"1080p"}`, `{"model":"seedance-2.0-balanced","prompt":"a","duration":5,"resolution":"720p","fallback_enabled":false}`} {
		x, err := parseCanvasVideoRequest([]byte(body), false)
		require.NoError(t, err)
		require.NotEqual(t, a.hash, x.hash)
	}
}
func TestCanvasVideoFingerprintPreservesMixedReferenceOrder(t *testing.T) {
	base := `{"model":"seedance-2.0-balanced","prompt":"p","seconds":5,"resolution":"720p","references":[`
	image, video := `{"type":"image","url":"https://example.invalid/i"}`, `{"type":"video","url":"https://example.invalid/v"}`
	a, err := parseCanvasVideoRequest([]byte(base+image+","+video+"]}"), false)
	require.NoError(t, err)
	b, err := parseCanvasVideoRequest([]byte(base+video+","+image+"]}"), false)
	require.NoError(t, err)
	require.NotEqual(t, a.hash, b.hash)
}

func TestCanvasVideoReservedNames(t *testing.T) {
	for _, id := range []string{"seedance-2.0-reliable", "Seedance-2.5-FAST-balanced", "seedance-2.0-mini-economy"} {
		require.True(t, IsCanvasVideoStrategyID(id))
	}
	for _, id := range []string{"seedance-2.0", "agcy-seedance-2.5", "other-reliable"} {
		require.False(t, IsCanvasVideoStrategyID(id))
	}
}
func TestCanvasVideoRejectsAmbiguousInputs(t *testing.T) {
	base := `{"model":"seedance-2.0-reliable","prompt":"a","duration":5,"resolution":"720p"`
	for _, suffix := range []string{`,"duration":6}`, `,"seconds":6}`, `,"Model":"other"}`, `,"fallback_enabled":"true"}`, `,"references":42}`, `,"references":[{"type":"image","url":"https://a.test/1","url":"https://a.test/2"}]}`, `,"references":[{"type":"image","URL":"https://a.test/1"}]}`, `,"price_usd":0}`, `,"prompt":"b"}`, `} {}`} {
		_, err := parseCanvasVideoRequest([]byte(base+suffix), false)
		require.Error(t, err, suffix)
	}
}
