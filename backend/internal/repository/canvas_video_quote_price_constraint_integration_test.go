//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 用真实报价行验证迁移约束；缺价不能因为支持免费而变成 0。
func TestCanvasVideoQuotePriceConstraint(t *testing.T) {
	q := canvasQuoteFixture(t, false)
	require.NoError(t, NewCanvasVideoRepository(integrationDB).SaveQuote(context.Background(), q))
	for _, tc := range []struct {
		name     string
		value    any
		sqlState string
	}{
		{"paid", 1.25, ""},
		{"explicit zero", 0, ""},
		{"negative", -1, "23514"},
		{"not a number", "NaN", "23514"},
		{"missing", nil, "23502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := integrationDB.Begin()
			require.NoError(t, err)
			defer tx.Rollback()
			var stored float64
			err = tx.QueryRow(`UPDATE canvas_video_quotes SET price=$1 WHERE id=$2 RETURNING price`, tc.value, q.ID).Scan(&stored)
			if tc.sqlState == "" {
				require.NoError(t, err)
				require.EqualValues(t, tc.value, stored)
				return
			}
			var dbErr interface{ SQLState() string }
			require.ErrorAs(t, err, &dbErr)
			require.Equal(t, tc.sqlState, dbErr.SQLState())
		})
	}
}
