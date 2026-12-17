package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMidjourneyNativeTaskBindingMigrationIsDurableAndExpiring(t *testing.T) {
	content, err := FS.ReadFile("269_midjourney_native_task_bindings.sql")
	require.NoError(t, err)
	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS midjourney_native_task_bindings")
	require.Contains(t, sql, "PRIMARY KEY (task_id, group_id, user_id, api_key_id)")
	require.Contains(t, sql, "account_id BIGINT NOT NULL")
	require.Contains(t, sql, "expires_at TIMESTAMPTZ NOT NULL")
	require.Contains(t, sql, "idx_midjourney_native_task_bindings_expiry")
}
