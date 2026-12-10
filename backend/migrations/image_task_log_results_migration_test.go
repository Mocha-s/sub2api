package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageTaskLogResultsMigrationIsIdempotentAndCascading(t *testing.T) {
	content, err := FS.ReadFile("266_image_task_log_results.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS image_task_log_results")
	require.Contains(t, sql, "task_id TEXT NOT NULL REFERENCES image_task_logs(task_id) ON DELETE CASCADE")
	require.Contains(t, sql, "result_index INTEGER NOT NULL CHECK (result_index >= 0)")
	require.Contains(t, sql, "data BYTEA NOT NULL")
	require.Contains(t, sql, "PRIMARY KEY (task_id, result_index)")
}
