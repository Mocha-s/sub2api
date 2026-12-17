//go:build unit

package handler

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseMidjourneyNativeImagineRequest(t *testing.T) {
	info, err := parseMidjourneyNativeImagineRequest([]byte(`{"botType":"MID_JOURNEY","prompt":"cat","base64Array":["data:image/png;base64,AAAA"]}`))
	require.NoError(t, err)
	require.Equal(t, "midjourney", info.Model)
	require.Equal(t, "cat", info.Prompt)
	require.Equal(t, []string{"data:image/png;base64,AAAA"}, info.InputImageURLs)

	for _, body := range []string{
		`{"botType":"NIJI","prompt":"cat"}`,
		`{"botType":"MID_JOURNEY","prompt":" "}`,
		`{"botType":"MID_JOURNEY","prompt":"cat","base64Array":[1]}`,
		`{"botType":"MID_JOURNEY","prompt":"cat","base64Array":["1","2","3","4","5"]}`,
	} {
		_, err := parseMidjourneyNativeImagineRequest([]byte(body))
		require.Error(t, err, body)
	}
}

func TestValidMidjourneyNativeTaskID(t *testing.T) {
	for _, id := range []string{"1320098173412546", "task_123", "job-abc"} {
		require.True(t, validMidjourneyNativeTaskID(id), id)
	}
	for _, id := range []string{"", "../task", "one/two", "task?query", "task#fragment"} {
		require.False(t, validMidjourneyNativeTaskID(id), id)
	}
}
