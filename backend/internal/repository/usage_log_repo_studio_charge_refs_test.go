package repository

import (
	"context"
	"regexp"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestUsageLogRepositoryFiltersBatchStudioChargeRefsWithWalletProof(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	teamID := int64(9)
	refs := []string{"project.a", "project-b"}

	countQuery := mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM usage_logs WHERE team_id = $1 AND (studio_charge_ref IN ($2,$3)) AND EXISTS ("))
	countQuery.WithArgs(teamID, refs[0], refs[1]).WillReturnRows(mock.NewRows([]string{"count"}).AddRow(int64(2)))
	listQuery := mock.ExpectQuery(regexp.QuoteMeta("SELECT " + usageLogSelectColumns + " FROM usage_logs WHERE team_id = $1 AND (studio_charge_ref IN ($2,$3)) AND EXISTS ("))
	listQuery.WithArgs(teamID, refs[0], refs[1], 20, 0).WillReturnRows(mock.NewRows([]string{"id"}))

	logs, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20, SortBy: "created_at", SortOrder: "desc"}, usagestats.UsageLogFilters{
		TeamID:           &teamID,
		StudioChargeRefs: refs,
	})
	require.NoError(t, err)
	require.Empty(t, logs)
	require.EqualValues(t, 2, page.Total)
	require.NoError(t, mock.ExpectationsWereMet())
}
