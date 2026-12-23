package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/apikey"
	target "github.com/Wei-Shaw/sub2api/ent/compositegrouptarget"
	"github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func NewCanvasRepository(client *dbent.Client, db *sql.DB) service.CanvasRepository {
	return newAPIKeyRepositoryWithSQL(client, db)
}

func canvasGroupInfo(g *dbent.Group) service.CompositeTargetGroupInfo {
	return service.CompositeTargetGroupInfo{ID: g.ID, Name: g.Name, Platform: g.Platform, Status: g.Status}
}

func canvasManagedGroup(g *dbent.Group) service.ManagedGroup {
	return service.ManagedGroup{CompositeTargetGroupInfo: canvasGroupInfo(g), Description: derefString(g.Description),
		SubscriptionType: g.SubscriptionType, HiddenFromUsers: g.HiddenFromUsers, ManagedBy: g.ManagedBy,
		ExternalKey: g.ExternalKey, DynamicRateBillingEnabled: g.DynamicRateBillingEnabled,
		TargetGroupIDs: []int64{}, Targets: []service.CompositeTargetGroupInfo{}}
}

func addCanvasTarget(g *service.ManagedGroup, t *dbent.Group) {
	g.TargetGroupIDs = append(g.TargetGroupIDs, t.ID)
	g.Targets = append(g.Targets, canvasGroupInfo(t))
	if t.Status == service.StatusActive {
		g.ActiveTargetCount++
	}
}

func (r *apiKeyRepository) CanvasGroups(ctx context.Context, id int64) (*service.CanvasGroups, error) {
	managed := group.Or(group.HiddenFromUsers(true), group.ManagedBy(service.GroupManagedByCanvas))
	concrete := group.And(group.Status(service.StatusActive), group.PlatformNEQ(service.PlatformComposite), group.SubscriptionType(service.SubscriptionTypeStandard))
	query := r.client.Group.Query().Order(dbent.Asc(group.FieldID))
	if id != 0 {
		query.Where(group.ID(id), managed)
	} else {
		query.Where(group.Or(managed, concrete))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return nil, err
	}
	out := &service.CanvasGroups{ManagedGroups: []service.ManagedGroup{}, TargetGroups: []service.CanvasTargetGroup{}}
	ids := []int64{}
	index := map[int64]int{}
	for _, g := range rows {
		if g.HiddenFromUsers || g.ManagedBy == service.GroupManagedByCanvas {
			index[g.ID] = len(ids)
			ids = append(ids, g.ID)
			out.ManagedGroups = append(out.ManagedGroups, canvasManagedGroup(g))
		}
		if id == 0 && g.Platform != service.PlatformComposite && g.Status == service.StatusActive && g.SubscriptionType == service.SubscriptionTypeStandard {
			out.TargetGroups = append(out.TargetGroups, service.CanvasTargetGroup{CompositeTargetGroupInfo: canvasGroupInfo(g), SubscriptionType: g.SubscriptionType, IsExclusive: g.IsExclusive, HiddenFromUsers: g.HiddenFromUsers})
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	links, err := r.client.CompositeGroupTarget.Query().Where(target.CompositeGroupIDIn(ids...), target.Enabled(true)).
		WithTargetGroup().Order(dbent.Asc(target.FieldPriority), dbent.Asc(target.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		if t := link.Edges.TargetGroup; t != nil {
			addCanvasTarget(&out.ManagedGroups[index[link.CompositeGroupID]], t)
		}
	}
	return out, nil
}

func (r *apiKeyRepository) UpsertCanvasGroup(ctx context.Context, in service.CanvasGroupInput) (*service.ManagedGroup, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize first creation as well as concurrent target changes for this external key.
	if _, err = tx.Client().ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 270))", in.ExternalKey); err != nil {
		return nil, err
	}
	t, err := tx.Group.Query().Where(group.ID(in.TargetGroupID)).ForShare().Only(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrCanvasTargetNotFound, nil)
	}
	if t.Status != service.StatusActive || t.Platform == service.PlatformComposite || t.SubscriptionType != service.SubscriptionTypeStandard {
		return nil, service.ErrCanvasInvalidTarget
	}
	g, err := tx.Group.Query().Where(group.ManagedBy(service.GroupManagedByCanvas), group.ExternalKey(in.ExternalKey)).ForUpdate().Only(ctx)
	status := service.StatusActive
	if in.Enabled != nil && !*in.Enabled {
		status = "inactive"
	}
	switch {
	case dbent.IsNotFound(err):
		g, err = tx.Group.Create().SetName(in.Name).SetDescription(in.Description).SetStatus(status).
			SetPlatform(service.PlatformComposite).SetSubscriptionType(service.SubscriptionTypeStandard).
			SetManagedBy(service.GroupManagedByCanvas).SetExternalKey(in.ExternalKey).SetHiddenFromUsers(true).
			SetDynamicRateBillingEnabled(true).SetAllowImageGeneration(t.AllowImageGeneration).SetAllowVideoGeneration(t.AllowVideoGeneration).Save(ctx)
	case err != nil:
		return nil, err
	default:
		if g.ID == t.ID {
			return nil, service.ErrCanvasInvalidTarget
		}
		if in.Enabled == nil {
			status = g.Status
		}
		g, err = tx.Group.UpdateOne(g).SetName(in.Name).SetDescription(in.Description).SetStatus(status).
			SetPlatform(service.PlatformComposite).SetSubscriptionType(service.SubscriptionTypeStandard).
			SetHiddenFromUsers(true).SetDynamicRateBillingEnabled(true).
			SetAllowImageGeneration(t.AllowImageGeneration).SetAllowVideoGeneration(t.AllowVideoGeneration).Save(ctx)
	}
	if err != nil {
		return nil, translatePersistenceError(err, nil, service.ErrCanvasNameConflict)
	}
	if _, err = tx.Client().ExecContext(ctx, `UPDATE composite_group_targets SET enabled=false, updated_at=NOW()
 WHERE composite_group_id=$1 AND target_group_id<>$2 AND enabled AND deleted_at IS NULL`, g.ID, t.ID); err != nil {
		return nil, err
	}
	if _, err = tx.Client().ExecContext(ctx, `INSERT INTO composite_group_targets(composite_group_id,target_group_id,priority,enabled)
 VALUES($1,$2,100,true) ON CONFLICT(composite_group_id,target_group_id) WHERE deleted_at IS NULL
 DO UPDATE SET enabled=true,priority=100,updated_at=NOW()`, g.ID, t.ID); err != nil {
		return nil, err
	}
	if err = enqueueSchedulerOutbox(ctx, tx.Client(), service.SchedulerOutboxEventGroupChanged, nil, &g.ID, nil); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	out := canvasManagedGroup(g)
	addCanvasTarget(&out, t)
	return &out, nil
}

func (r *apiKeyRepository) EnsureCanvasKey(ctx context.Context, k *service.APIKey, regenerate bool, cfg config.CanvasConfig) (*service.APIKey, error) {
	if k.TeamID != nil {
		err := r.withTeamKeyWrite(ctx, *k.TeamID, k.UserID, func(ctx context.Context, tx *dbent.Tx, team *service.Team, role string) error {
			if team.Status != service.TeamStatusActive {
				return service.ErrTeamDisabled
			}
			if !team.TeamPaymentEnabled {
				return service.ErrTeamPaymentDisabled
			}
			return r.ensureCanvasKeyTx(ctx, tx, k, regenerate, cfg)
		})
		if errors.Is(err, service.ErrTeamNotFound) {
			return nil, service.ErrTeamDisabled
		}
		return k, err
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = r.ensureCanvasKeyTx(ctx, tx, k, false, cfg); err != nil {
		return nil, err
	}
	return k, tx.Commit()
}

func (r *apiKeyRepository) ensureCanvasKeyTx(ctx context.Context, tx *dbent.Tx, k *service.APIKey, regenerate bool, cfg config.CanvasConfig) error {
	// The user row serializes personal ensures even when there is no key to lock yet.
	u, err := tx.User.Query().Where(user.ID(k.UserID)).ForUpdate().Only(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrUserNotFound, nil)
	}
	if u.Status != service.StatusActive {
		return service.ErrCanvasUserInactive
	}
	g, err := tx.Group.Query().Where(group.ID(*k.GroupID)).ForShare().Only(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrGroupNotFound, nil)
	}
	if g.Status != service.StatusActive {
		return service.ErrCanvasGroupDisabled
	}
	svcGroup := groupEntityToService(g)
	if !svcGroup.CanvasEligible(cfg) || (k.TeamID != nil && g.SubscriptionType != service.SubscriptionTypeStandard) {
		return service.ErrGroupNotAllowed
	}
	if !svcGroup.IsCanvasManaged() {
		if svcGroup.IsSubscriptionType() {
			subscribed, subErr := tx.UserSubscription.Query().Where(
				usersubscription.UserIDEQ(u.ID),
				usersubscription.GroupIDEQ(g.ID),
				usersubscription.StatusEQ(service.SubscriptionStatusActive),
				usersubscription.ExpiresAtGT(time.Now()),
			).Exist(ctx)
			if subErr != nil {
				return subErr
			}
			if !subscribed {
				return service.ErrGroupNotAllowed
			}
		} else if g.IsExclusive || u.RestrictPublicGroups {
			allowed, allowErr := tx.User.Query().Where(
				user.ID(u.ID),
				user.HasAllowedGroupsWith(group.ID(g.ID)),
			).Exist(ctx)
			if allowErr != nil {
				return allowErr
			}
			if !allowed {
				return service.ErrGroupNotAllowed
			}
		}
	}
	q := tx.APIKey.Query().Where(apikey.UserID(k.UserID), apikey.Source(service.APIKeySourceCanvas), apikey.GroupID(g.ID), apikey.Name(k.Name), apikey.Status(service.StatusActive))
	if k.TeamID == nil {
		q.Where(apikey.TeamIDIsNil())
	} else {
		q.Where(apikey.TeamID(*k.TeamID), apikey.TeamKeyPrefixHasPrefix("sk-team-pay."))
	}
	existing, err := q.ForUpdate().First(ctx)
	if dbent.IsNotFound(err) {
		return r.create(ctx, tx.Client(), k)
	}
	if err != nil {
		return err
	}
	if !regenerate {
		*k = *apiKeyEntityToService(existing)
		return nil
	}
	k.ID = existing.ID
	k.ExpiresAt = existing.ExpiresAt
	return r.Update(ctx, k, service.APIKeyUpdateFields{TeamCredential: true})
}
