package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageTaskLogDiagnosticsMigrationAddsBoundedMetadataColumns(t *testing.T) {
	content, err := FS.ReadFile("268_image_task_log_diagnostics.sql")
	require.NoError(t, err)
	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "ALTER TABLE image_task_logs")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS request_body BYTEA")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS request_body_truncated BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS upstream_response_body BYTEA")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS upstream_response_body_truncated BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS upstream_status_code INTEGER NOT NULL DEFAULT 0")
}
