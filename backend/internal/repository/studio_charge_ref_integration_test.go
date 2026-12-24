//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func studioReceipts(t *testing.T, teamID int64, ref string, count int) []service.UsageLog {
	t.Helper()
	logs, page, err := NewUsageLogRepository(testEntClient(t), integrationDB).ListWithFilters(t.Context(), pagination.PaginationParams{Page: 1, PageSize: 10}, UsageLogFilters{TeamID: &teamID, StudioChargeRef: ref})
	require.NoError(t, err)
	require.EqualValues(t, count, page.Total)
	require.Len(t, logs, count)
	for _, row := range logs {
		require.Equal(t, ref, row.StudioChargeRef)
		require.Equal(t, &teamID, row.TeamID)
	}
	return logs
}

type studioWallet struct {
	repo              *usageBillingRepository
	key               *service.APIKey
	teamID, accountID int64
}

func newStudioWallet(t *testing.T) studioWallet {
	t.Helper()
	ctx := t.Context()
	client := testEntClient(t)
	repo := NewUsageBillingRepository(client, integrationDB)
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = integrationDB.Exec("DELETE FROM settings WHERE key=$1", service.SettingKeyTeamsEnabled) })
	f := newVideoSettlementFixture(t, false, false)
	team, _, err := NewTeamRepository(integrationDB).CreateTeamAtomic(ctx, service.TeamCreateInput{OwnerUserID: f.userID, Name: "Studio", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2, TeamPaymentEnabled: true})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET balance=10 WHERE id=$1`, team.ID)
	require.NoError(t, err)
	digest := service.HashUsageRequestPayload([]byte(uuid.NewString()))
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1,team_key_hash=$2,team_key_prefix='team_studio' WHERE id=$3`, team.ID, digest, f.apiKeyID)
	require.NoError(t, err)
	key := &service.APIKey{ID: f.apiKeyID, TeamID: &team.ID, UserID: f.userID, GroupID: &f.groupID, TeamKeyHash: digest}
	return studioWallet{repo: repo, key: key, teamID: team.ID, accountID: f.accountID}
}

func (w studioWallet) charge(t *testing.T, reference string, cost float64, media bool) *service.UsageBillingCommand {
	t.Helper()
	ctx := t.Context()
	key := w.key
	id := uuid.NewString()
	require.NoError(t, w.repo.CheckTeamBillingAdmission(ctx, key, 0, id, nil))
	log := &service.UsageLog{RequestID: id, TeamID: key.TeamID, UserID: key.UserID, APIKeyID: key.ID, AccountID: w.accountID, Model: "gpt-5", TotalCost: cost, ActualCost: cost, StudioChargeRef: reference}
	cmd := &service.UsageBillingCommand{RequestID: id, APIKeyID: key.ID, AccountID: w.accountID, UserID: key.UserID, TeamID: key.TeamID, TeamAdmissionID: id, TeamUsageLog: log, BalanceCost: cost, TeamUsageTotalCost: cost}
	if media {
		cmd.MediaRefundSnapshot = &service.MediaRefundEffectSnapshot{
			RequestID: id, APIKeyID: key.ID, TeamID: key.TeamID, UserID: key.UserID, AccountID: w.accountID, GroupID: key.GroupID,
			Platform: service.PlatformOpenAI, BillingType: service.BillingTypeBalance, TotalCost: cost, ActualCost: cost, BalanceCost: cost,
		}
	}
	result, err := w.repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.True(t, result.Applied)
	result, err = w.repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.False(t, result.Applied)
	return cmd
}

func TestStudioChargeRefWalletReceipts(t *testing.T) {
	ctx := t.Context()
	const ref = "Project_1.A"
	for _, count := range []int{2, 1} {
		w := newStudioWallet(t)
		repo := w.repo
		old := w.charge(t, "", .1, false)
		old.TeamUsageLog.StudioChargeRef = ref
		_, err := repo.Apply(ctx, old)
		require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
		w.charge(t, ref, 0, false)
		var cmd *service.UsageBillingCommand
		for range count {
			cmd = w.charge(t, ref, .25, false)
		}
		_, err = integrationDB.ExecContext(ctx, `UPDATE usage_billing_dedup SET created_at=$1 WHERE request_id=$2`, time.Now().AddDate(0, 0, -400), cmd.RequestID)
		require.NoError(t, err)
		require.NoError(t, newDashboardAggregationRepositoryWithSQL(integrationDB).CleanupUsageBillingDedup(ctx, time.Now().AddDate(0, 0, -365)))
		result, err := repo.Apply(ctx, cmd)
		require.NoError(t, err)
		require.False(t, result.Applied)
		cmd.TeamUsageLog.StudioChargeRef = "other"
		_, err = repo.Apply(ctx, cmd)
		require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
		usageRepo := NewUsageLogRepository(testEntClient(t), integrationDB)
		noProof := *cmd.TeamUsageLog
		noProof.RequestID = uuid.NewString()
		noProof.StudioChargeRef = ref
		inserted, err := usageRepo.Create(ctx, &noProof)
		require.NoError(t, err)
		require.True(t, inserted)
		saved, err := usageRepo.GetByID(ctx, noProof.ID)
		require.NoError(t, err)
		require.Equal(t, ref, saved.StudioChargeRef)
		studioReceipts(t, w.teamID, ref, count)
		studioReceipts(t, w.teamID, "project_1.a", 0)
		studioReceipts(t, w.teamID, "other", 0)
		batchLogs, batchPage, err := NewUsageLogRepository(testEntClient(t), integrationDB).ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 10}, UsageLogFilters{TeamID: &w.teamID, StudioChargeRefs: []string{ref, "project_1.a", "other"}})
		require.NoError(t, err)
		require.EqualValues(t, count, batchPage.Total)
		require.Len(t, batchLogs, count)
		for _, row := range batchLogs {
			require.Equal(t, ref, row.StudioChargeRef)
			require.Equal(t, &w.teamID, row.TeamID)
		}

		// A near match on amount is not proof. The old query rounded this
		// inconsistent row back to the wallet amount.
		_, err = integrationDB.ExecContext(ctx, `UPDATE usage_logs SET actual_cost=actual_cost+0.0000000001
			WHERE request_id=$1 AND api_key_id=$2`, cmd.RequestID, w.key.ID)
		require.NoError(t, err)
		studioReceipts(t, w.teamID, ref, count-1)
	}
}

func TestStudioChargeRefWalletPrecision(t *testing.T) {
	w := newStudioWallet(t)
	// The 10-place usage column must not round an 11-place quote before
	// the 8-place wallet rounds it. Check the actual debit and refund too.
	for _, tc := range []struct {
		name         string
		quote, debit float64
	}{
		{"rounded", .2500000001, .25},
		{"below-half", .10000000496, .1},
		{"half", .100000005, .10000001},
		{"above-half", .10000000501, .10000001},
		{"round-to-zero", .00000000496, 0},
		{"smallest-debit", .000000005, .00000001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			before, err := w.repo.GetTeamBalance(ctx, w.teamID)
			require.NoError(t, err)
			paid := w.charge(t, tc.name, tc.quote, true)
			require.Equal(t, tc.debit, paid.BalanceCost)
			var actual, snapshot, balance float64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT u.actual_cost,s.actual_cost,s.balance_cost
					FROM usage_logs u JOIN media_usage_refund_snapshots s USING(request_id,api_key_id)
					WHERE u.request_id=$1 AND u.api_key_id=$2`, paid.RequestID, w.key.ID).Scan(&actual, &snapshot, &balance))
			t.Logf("quote %.11f debit %.8f stored %.10f snapshot %.10f", tc.quote, tc.debit, actual, snapshot)
			if tc.debit == 0 {
				studioReceipts(t, w.teamID, tc.name, 0)
			} else {
				receipt := studioReceipts(t, w.teamID, tc.name, 1)[0]
				require.Equal(t, tc.debit, receipt.ActualCost)
			}
			require.Equal(t, []float64{tc.debit, tc.debit, tc.debit}, []float64{actual, snapshot, balance})
			refund := &service.MediaUsageRefundCommand{
				RequestID: paid.RequestID, APIKeyID: w.key.ID, Scope: "image", RequestedUnits: 1,
			}
			result, err := w.repo.RefundMediaUsage(ctx, refund)
			require.NoError(t, err)
			require.True(t, result.Applied)
			require.Equal(t, tc.debit, result.RefundedCost)
			replay, err := w.repo.RefundMediaUsage(ctx, refund)
			require.NoError(t, err)
			require.False(t, replay.Applied)
			var refundedGross bool
			err = integrationDB.QueryRowContext(ctx, `SELECT refunded_total_cost=total_cost FROM usage_logs
					WHERE request_id=$1 AND api_key_id=$2`, paid.RequestID, w.key.ID).Scan(&refundedGross)
			require.NoError(t, err)
			require.True(t, refundedGross)
			after, err := w.repo.GetTeamBalance(ctx, w.teamID)
			require.NoError(t, err)
			require.Equal(t, before, after, "a full refund must restore the exact wallet balance")
			if tc.debit == 0 {
				studioReceipts(t, w.teamID, tc.name, 0)
			} else {
				receipt := studioReceipts(t, w.teamID, tc.name, 1)[0]
				require.Equal(t, tc.debit, receipt.RefundedCost)
				require.Equal(t, receipt.RefundedCost, receipt.ActualCost)
			}
		})
	}
}

func TestStudioChargeRefTeamPartialRefund(t *testing.T) {
	w := newStudioWallet(t)
	for _, ref := range []string{"partial", ""} {
		paid := w.charge(t, ref, .30000000496, true)
		partial, err := w.repo.RefundMediaUsage(t.Context(), &service.MediaUsageRefundCommand{
			RequestID: paid.RequestID, APIKeyID: w.key.ID, Scope: "image", RequestedUnits: 3, DeliveredUnits: 2,
		})
		require.NoError(t, err)
		require.Equal(t, .1, partial.RefundedCost)
		if ref != "" {
			receipt := studioReceipts(t, w.teamID, ref, 1)[0]
			require.Equal(t, .3, receipt.ActualCost)
			require.Equal(t, .1, receipt.RefundedCost)
		}
	}
	// A reference must not change the debit or refund.
	balance, err := w.repo.GetTeamBalance(t.Context(), w.teamID)
	require.NoError(t, err)
	require.Equal(t, 9.6, balance)
}

func TestStudioChargeRefPartitionMigration(t *testing.T) {
	db := teamIndexTestDB(t)
	execTeamDDL(t, db, "CREATE TABLE usage_logs (id bigint, team_id bigint, created_at timestamptz) PARTITION BY RANGE (id)")
	execTeamDDL(t, db, "CREATE TABLE logs_default PARTITION OF usage_logs DEFAULT")
	execTeamDDL(t, db, "CREATE TABLE team_wallet_ledger (team_id bigint, api_key_id bigint, request_id text, action varchar(32), payer_user_id bigint)")
	const indexes = "271_studio_charge_ref_indexes_notx.sql"
	require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration, "270_usage_logs_studio_charge_ref.sql", indexes))
	var n int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM pg_partition_tree('idx_usage_logs_team_studio_charge_ref') p JOIN pg_index i ON i.indexrelid=p.relid WHERE i.indisvalid").Scan(&n))
	require.Equal(t, 2, n)
	// A retry after building both indexes must accept their established definitions.
	execTeamDDL(t, db, "DELETE FROM schema_migrations WHERE filename='"+indexes+"'")
	require.NoError(t, runTeamMigration(t, db, indexes))
}
