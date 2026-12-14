//go:build integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestTeamRepoWalletAndMembershipTransactions(t *testing.T) {
	ctx := context.Background()
	owner := mustCreateUser(t, integrationEntClient, &service.User{Email: "teams-core-owner@example.test", Balance: 20})
	member := mustCreateUser(t, integrationEntClient, &service.User{Email: "teams-core-member@example.test", Balance: 10})
	repo := NewTeamRepository(integrationDB)
	team, _, err := repo.CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: owner.ID, Name: "Team", MaxMembers: 2, MaxAPIKeys: 3, MaxOwnedTeams: 1,
	})
	require.NoError(t, err)
	_, _, err = repo.CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: owner.ID, Name: "Too many", MaxMembers: 2, MaxAPIKeys: 3, MaxOwnedTeams: 1,
	})
	require.ErrorIs(t, err, service.ErrTeamLimitReached)
	users := NewUserRepository(integrationEntClient, integrationDB)
	require.ErrorIs(t, users.Delete(ctx, owner.ID), service.ErrUserOwnsTeams)
	expires := time.Now().Add(time.Hour)
	_, err = repo.CreateInvitationAtomic(ctx, service.TeamCreateInvitationInput{
		TeamID: team.ID, InviterUserID: owner.ID, InviteType: service.TeamInviteTypeLink,
		Role: service.TeamRoleMember, TokenHash: "a10", TokenPrefix: "a10", MaxUses: 2, ExpiresAt: &expires,
	})
	require.NoError(t, err)
	invites, _, err := repo.ListTeamInvitations(ctx, team.ID, pagination.PaginationParams{})
	require.NoError(t, err)
	require.Len(t, invites, 1)
	_, err = repo.AcceptInvitationByIDAtomic(ctx, invites[0].ID, member.ID)
	require.ErrorIs(t, err, service.ErrTeamInvitationInvalid, "link requires the secret token")
	_, err = repo.AcceptInvitationByTokenHashAtomic(ctx, "a10", member.ID)
	require.NoError(t, err)
	_, err = repo.AcceptInvitationByTokenHashAtomic(ctx, "a10", member.ID)
	require.ErrorIs(t, err, service.ErrTeamAlreadyMember)
	_, err = repo.DepositToTeamAtomic(ctx, team.ID, member.ID, decimal.NewFromInt(5), "denied", "")
	require.ErrorIs(t, err, service.ErrTeamForbidden)

	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET frozen_balance=0.00000001 WHERE id=$1`, owner.ID)
	require.NoError(t, err)
	_, err = repo.DepositToTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(5), "deposit", "")
	require.ErrorIs(t, err, service.ErrTeamUnsettledPersonalBilling)
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET frozen_balance=0 WHERE id=$1`, owner.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO batch_image_jobs(batch_id,user_id,provider,model,item_count) VALUES ('teams-personal-pending',$1,'test','test',1)`, owner.ID)
	require.NoError(t, err)
	_, err = repo.DepositToTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(5), "deposit", "")
	require.ErrorIs(t, err, service.ErrTeamUnsettledPersonalBilling)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM batch_image_jobs WHERE batch_id='teams-personal-pending'`)
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		receipt, err := repo.DepositToTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(5), "deposit", "")
		require.NoError(t, err)
		require.Equal(t, i == 1, receipt.IdempotentReplay)
		require.Equal(t, float64(5), receipt.TeamBalance)
		require.Equal(t, float64(15), receipt.UserBalance)
	}
	_, err = repo.DepositToTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(6), "deposit", "")
	require.ErrorIs(t, err, service.ErrTeamRefIDConflict)
	_, err = repo.TransferOwnershipAtomic(ctx, team.ID, owner.ID, member.ID)
	require.ErrorIs(t, err, service.ErrTeamTransferRequiresZeroBalance)

	_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET frozen_balance=1 WHERE id=$1`, team.ID)
	require.NoError(t, err)
	_, err = repo.WithdrawFromTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(1), "withdraw", "")
	require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)
	_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET frozen_balance=0 WHERE id=$1`, team.ID)
	require.NoError(t, err)

	key := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: member.ID, Key: "teams-core-key"})
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1 WHERE id=$2`, team.ID, key.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO batch_image_jobs(batch_id,user_id,api_key_id,provider,model,item_count) VALUES ('teams-team-pending',$1,$2,'test','test',1)`, member.ID, key.ID)
	require.NoError(t, err)
	_, err = repo.WithdrawFromTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(1), "withdraw", "")
	require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM batch_image_jobs WHERE batch_id='teams-team-pending'`)
	require.NoError(t, err)

	admissionID := uuid.NewString()
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO team_billing_admissions(id,team_id,user_id,api_key_id,member_id,quota_epoch)
		SELECT $1,team_id,user_id,$2,id,quota_epoch FROM team_members WHERE team_id=$3 AND user_id=$4`, admissionID, key.ID, team.ID, member.ID)
	require.NoError(t, err)
	_, err = repo.DissolveTeamAtomic(ctx, team.ID, owner.ID, "pending", nil)
	require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)
	_, err = repo.(service.TeamAdminRepository).AdminAdjustTeamBalanceAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(-1), "pending", "")
	require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM team_billing_admissions WHERE id=$1`, admissionID)
	require.NoError(t, err)

	rollback := errors.New("test abort before commit")
	_, err = repo.DissolveTeamAtomic(ctx, team.ID, owner.ID, "dissolve", func(context.Context, *sql.Tx) error { return rollback })
	require.ErrorIs(t, err, rollback)
	stored, err := repo.GetTeamByID(ctx, team.ID)
	require.NoError(t, err)
	require.Equal(t, float64(5), stored.Balance)
	user, err := repo.GetUserByID(ctx, owner.ID)
	require.NoError(t, err)
	require.Equal(t, "15", user.Balance.String())
	_, err = repo.WithdrawFromTeamAtomic(ctx, team.ID, owner.ID, decimal.NewFromInt(5), "withdraw", "")
	require.NoError(t, err)
	transferred, err := repo.TransferOwnershipAtomic(ctx, team.ID, owner.ID, member.ID)
	require.NoError(t, err)
	require.Equal(t, member.ID, transferred.OwnerUserID)
	_, err = repo.DissolveTeamAtomic(ctx, team.ID, owner.ID, "old-owner", nil)
	require.ErrorIs(t, err, service.ErrTeamForbidden)

	_, err = repo.DepositToTeamAtomic(ctx, team.ID, member.ID, decimal.NewFromInt(1), "usage:reserved", "")
	require.ErrorIs(t, err, service.ErrTeamInvalidInput)
	_, err = repo.DissolveTeamAtomic(ctx, team.ID, member.ID, "new-owner", nil)
	require.NoError(t, err)
	var revoked bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT status='inactive' AND deleted_at IS NOT NULL FROM api_keys WHERE id=$1`, key.ID).Scan(&revoked))
	require.True(t, revoked)
}
