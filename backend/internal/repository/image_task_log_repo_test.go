package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestImageTaskLogInlineResults(t *testing.T) {
	data := make([]byte, (1<<20)+1)
	items := []service.ImageTaskLogResult{
		{Data: data[:1<<20], ContentType: "image/png"},
		{Data: data, ContentType: "image/gif"},
	}
	inline := imageTaskLogInlineResults(items)
	require.Len(t, inline[0].Data, 1<<20)
	require.Nil(t, inline[1].Data)
	require.Equal(t, "image/gif", inline[1].ContentType)
	require.Len(t, items[1].Data, (1<<20)+1)

	// Reuse one buffer: 49 individually inline items would exceed the 65 MiB JSONB constraint.
	batch := make([]service.ImageTaskLogResult, 49)
	for i := range batch {
		batch[i] = items[0]
	}
	for _, metadata := range imageTaskLogInlineResults(batch) {
		require.Nil(t, metadata.Data)
		require.Equal(t, "image/png", metadata.ContentType)
	}
}
