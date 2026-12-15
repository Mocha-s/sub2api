//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMidjourneyModelFamily(t *testing.T) {
	for _, m := range []string{"midjourney", "Midjourney-全系列", "midjourney-v8.1", "mj2-midjourney", "MJ2-midjourney-blend", "gpt-image-mj", " GPT-IMAGE-MJ "} {
		require.True(t, isMidjourneyImageGenerationModel(m), m)
		require.True(t, isOpenAIImageGenerationModel(m), m)
	}
	require.False(t, IsGPTImageGenerationModel("gpt-image-mj"))
	require.True(t, IsGPTImageGenerationModel("gpt-image-2"))
	require.False(t, isMidjourneyImageGenerationModel("mj2"))
	require.False(t, isMidjourneyImageGenerationModel("gpt-image-mjx"))
}
