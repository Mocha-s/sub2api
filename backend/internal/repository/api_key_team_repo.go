package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/apikey"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.TeamAPIKeyRepository = (*apiKeyRepository)(nil)

// Membership changes and wallet operations lock the team row first. Read permissions
// in a separate statement after acquiring it so a waiting writer sees the committed role.
func (r *apiKeyRepository) withTeamKeyWrite(ctx context.Context, teamID, callerID int64, fn func(context.Context, *dbent.Tx, *service.Team, string) error) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	team := &service.Team{ID: teamID}
	err = scanSingleRow(ctx, tx.Client(), `SELECT status, max_api_keys, allow_member_key_creation, team_payment_enabled FROM teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, []any{teamID}, &team.Status, &team.MaxAPIKeys, &team.AllowMemberKeyCreation, &team.TeamPaymentEnabled)
	if err != nil {
		return translatePersistenceError(err, service.ErrTeamNotFound, nil)
	}
	role, err := activeKeyMemberRole(ctx, tx, teamID, callerID)
	if err != nil {
		return err
	}
	if role != service.TeamRoleOwner && role != service.TeamRoleAdmin && role != service.TeamRoleMember {
		return service.ErrTeamForbidden
	}
	if err := fn(dbent.NewTxContext(ctx, tx), tx, team, role); err != nil {
		return err
	}
	return tx.Commit()
}

func activeKeyMemberRole(ctx context.Context, tx *dbent.Tx, teamID, userID int64) (string, error) {
	var role string
	err := scanSingleRow(ctx, tx.Client(), `SELECT role FROM team_members WHERE team_id=$1 AND user_id=$2 AND status='active' AND deleted_at IS NULL`, []any{teamID, userID}, &role)
	return role, translatePersistenceError(err, service.ErrTeamNotMember, nil)
}

func validateTeamKeyGroup(ctx context.Context, tx *dbent.Tx, k *service.APIKey) error {
	if k.GroupID == nil {
		return service.ErrGroupNotAllowed
	}
	var allowed bool
	err := scanSingleRow(ctx, tx.Client(), `SELECT EXISTS (
		SELECT 1 FROM users u CROSS JOIN groups g WHERE u.id=$1 AND g.id=$2
		AND u.deleted_at IS NULL AND u.status='active' AND g.deleted_at IS NULL AND g.status='active' AND NOT g.hidden_from_users AND g.subscription_type=$3
		AND ((NOT g.is_exclusive AND NOT u.restrict_public_groups) OR EXISTS (SELECT 1 FROM user_allowed_groups a WHERE a.user_id=u.id AND a.group_id=g.id))
	)`, []any{k.UserID, *k.GroupID, service.SubscriptionTypeStandard}, &allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return service.ErrGroupNotAllowed
	}
	return nil
}

func (r *apiKeyRepository) CreateTeamKey(ctx context.Context, k *service.APIKey) error {
	if k == nil || k.TeamID == nil || len(k.TeamKeyHash) != 64 || k.TeamKeyPrefix == "" {
		return service.ErrTeamInvalidInput
	}
	return r.withTeamKeyWrite(ctx, *k.TeamID, k.UserID, func(ctx context.Context, tx *dbent.Tx, team *service.Team, role string) error {
		if team.Status != service.TeamStatusActive {
			return service.ErrTeamDisabled
		}
		if k.TeamKeyPurpose == service.TeamKeyPurposePayment && !team.TeamPaymentEnabled {
			return service.ErrTeamPaymentDisabled
		}
		if k.TeamKeyPurpose != service.TeamKeyPurposePayment && role == service.TeamRoleMember && !team.AllowMemberKeyCreation {
			return service.ErrTeamForbidden
		}
		if err := validateTeamKeyGroup(ctx, tx, k); err != nil {
			return err
		}
		count, err := tx.APIKey.Query().Where(apikey.TeamIDEQ(team.ID), apikey.SourceNEQ(service.APIKeySourceCanvas), apikey.DeletedAtIsNil()).Count(ctx)
		if err != nil {
			return err
		}
		if count >= team.MaxAPIKeys {
			return service.ErrTeamAPIKeyLimitReached
		}
		return r.create(ctx, tx.Client(), k)
	})
}

func (r *apiKeyRepository) MutateTeamKey(ctx context.Context, teamID, keyID, callerID int64, remove bool, edit func(*service.APIKey) (service.APIKeyUpdateFields, error)) error {
	return r.withTeamKeyWrite(ctx, teamID, callerID, func(ctx context.Context, tx *dbent.Tx, team *service.Team, role string) error {
		entity, err := tx.APIKey.Query().Where(apikey.IDEQ(keyID), apikey.TeamIDEQ(teamID), apikey.SourceNEQ(service.APIKeySourceCanvas), apikey.DeletedAtIsNil()).ForUpdate().Only(ctx)
		if err != nil {
			return translatePersistenceError(err, service.ErrAPIKeyNotFound, nil)
		}
		paymentKey := service.IsTeamPaymentKeyPrefix(derefString(entity.TeamKeyPrefix))
		if role == service.TeamRoleMember && !paymentKey && !team.AllowMemberKeyCreation {
			return service.ErrTeamForbidden
		}
		if paymentKey && !team.TeamPaymentEnabled && !remove {
			return service.ErrTeamPaymentDisabled
		}
		if entity.UserID != callerID {
			if role == service.TeamRoleMember {
				return service.ErrTeamForbidden
			}
			ownerRole, err := activeKeyMemberRole(ctx, tx, teamID, entity.UserID)
			if err != nil && !(remove && role == service.TeamRoleOwner && errors.Is(err, service.ErrTeamNotMember)) {
				return err
			}
			if role == service.TeamRoleAdmin && ownerRole != service.TeamRoleMember {
				return service.ErrTeamForbidden
			}
		}
		if remove {
			_, err := tx.Client().ExecContext(ctx, `UPDATE api_keys SET team_key_hash=NULL, team_key_prefix=NULL, key='__deleted__team__'||id, deleted_at=NOW(), updated_at=NOW() WHERE id=$1 AND team_id=$2`, keyID, teamID)
			return err
		}
		k := apiKeyEntityToService(entity)
		if paymentKey {
			k.TeamKeyPurpose = service.TeamKeyPurposePayment
		}
		fields, err := edit(k)
		if err != nil {
			return err
		}
		if team.Status != service.TeamStatusActive && (fields.TeamCredential || fields.Status && k.IsActive()) {
			return service.ErrTeamDisabled
		}
		if fields.GroupID {
			if err := validateTeamKeyGroup(ctx, tx, k); err != nil {
				return err
			}
		}
		return r.Update(ctx, k, fields)
	})
}
