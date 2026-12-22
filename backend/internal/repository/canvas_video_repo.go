package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
)

type canvasVideoRepository struct {
	db                  *sql.DB
	exposure            teamMediaExposure
	platformWriteBehind bool
	invalidate          func(context.Context, service.VideoTaskCacheInvalidationClaim) error
}

func NewCanvasVideoRepository(db *sql.DB) service.CanvasVideoRepository {
	return &canvasVideoRepository{db: db}
}

func ProvideCanvasVideoRepository(db *sql.DB, settlement *service.VideoTaskSettlementService, cfg *config.Config, billing *service.BillingCacheService) service.CanvasVideoRepository {
	return &canvasVideoRepository{db: db, exposure: billing, invalidate: settlement.ProcessCacheInvalidation, platformWriteBehind: cfg.Database.UserPlatformQuotaFlusherEnabled}
}

func canvasTx[T any](ctx context.Context, db *sql.DB, f func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback() }()
	v, err := f(tx)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return v, nil
}

func (r *canvasVideoRepository) SaveQuote(ctx context.Context, q *service.CanvasVideoQuote) error {
	if q == nil || q.ID == "" || q.Model == "" || q.Strategy == "" || q.Family == "" || q.Fingerprint == "" || len(q.Candidates) == 0 || len(q.Candidates) > service.CanvasVideoMaxCandidates || !json.Valid(q.Policy) {
		return service.ErrCanvasVideoUnavailable
	}
	price, err := service.NormalizeVideoTaskSettlementAmount(q.Price)
	if err != nil || price != q.Price {
		return service.ErrCanvasVideoUnavailable
	}
	var sale *service.CanvasVideoSale
	if len(q.Candidates) > 0 {
		sale = q.Candidates[0].Sale
	}
	if sale == nil && price == 0 {
		return service.ErrCanvasVideoUnavailable
	}
	for _, c := range q.Candidates {
		if (sale == nil) != (c.Sale == nil) {
			return service.ErrCanvasVideoUnavailable
		}
		if c.Sale != nil {
			order, err := c.Sale.OrderPrice()
			if err != nil || order != price {
				return service.ErrCanvasVideoUnavailable
			}
			if sale.BillingMode != c.Sale.BillingMode || sale.Resolution != c.Sale.Resolution || sale.Seconds != c.Sale.Seconds || sale.ReferenceVideo != c.Sale.ReferenceVideo || sale.UnitPriceUSD == nil || c.Sale.UnitPriceUSD == nil || *sale.UnitPriceUSD != *c.Sale.UnitPriceUSD {
				return service.ErrCanvasVideoUnavailable
			}
		}
		if c.AccountID <= 0 || c.Platform != service.PlatformOpenAI || c.Adapter == "" || c.UpstreamModel == "" || c.MappedModel == "" || c.SourceModel == "" || !json.Valid(c.Payload) || !service.ValidVideoTaskQuote(&c.Quote) {
			return service.ErrCanvasVideoUnavailable
		}
	}
	if price == 0 && sale == nil {
		return service.ErrCanvasVideoUnavailable
	}
	candidates, err := json.Marshal(q.Candidates)
	if err != nil {
		return err
	}
	_, err = canvasTx(ctx, r.db, func(tx *sql.Tx) (int, error) {
		if _, err := canvasAdmission(ctx, tx, q); err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO canvas_video_quotes(id,user_id,api_key_id,sales_group_id,channel_id,source_group_id,source_channel_id,family,model,strategy,fingerprint,price,candidates,policy,expires_at,team_id)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,LEAST($15::timestamptz,clock_timestamp()+interval '5 minutes'),$16 WHERE $15::timestamptz>clock_timestamp()`, q.ID, q.Scope.UserID, q.Scope.APIKeyID, q.Scope.SalesGroupID, q.Scope.ChannelID, q.SourceGroupID, q.SourceChannelID, q.Family, q.Model, q.Strategy, q.Fingerprint, q.Price, candidates, []byte(q.Policy), q.ExpiresAt, q.Scope.TeamID)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return 0, service.ErrCanvasVideoQuoteExpired
		}
		return 0, err
	})
	return err
}

// Lock identity and policy rows until the quote or reservation commits. Funding is always the sales group, not the source.
func canvasAdmission(ctx context.Context, tx *sql.Tx, q *service.CanvasVideoQuote) (*settlementTaskRow, error) {
	s := q.Scope
	row := &settlementTaskRow{userID: s.UserID, apiKeyID: s.APIKeyID, groupID: s.SalesGroupID, channelID: sql.NullInt64{Int64: s.ChannelID, Valid: true}, routingGroupID: sql.NullInt64{Int64: q.SourceGroupID, Valid: true}, routingChannelID: sql.NullInt64{Int64: q.SourceChannelID, Valid: true}, teamID: sqlNullInt(s.TeamID), platform: service.PlatformOpenAI}
	sub, err := canvasRoute(ctx, tx, q)
	if err != nil {
		return nil, err
	}
	if s.TeamID != nil {
		if sub {
			return nil, service.ErrCanvasVideoFunding
		}
		if err := lockTeamMediaAdmission(ctx, tx, *s.TeamID); err != nil {
			return nil, err
		}
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL FOR UPDATE`, s.UserID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrCanvasVideoNotFound
	}
	if err != nil {
		return nil, err
	}
	bt := int8(service.BillingTypeBalance)
	if sub {
		bt = service.BillingTypeSubscription
		err = tx.QueryRowContext(ctx, `SELECT id FROM user_subscriptions WHERE group_id=$1 AND user_id=$2 AND status='active' AND starts_at<=now() AND expires_at>now() AND deleted_at IS NULL FOR UPDATE`, s.SalesGroupID, s.UserID).Scan(&row.subscriptionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrCanvasVideoUnavailable
		}
		if err != nil {
			return nil, err
		}
	}
	for _, candidate := range q.Candidates {
		row.accountID = candidate.AccountID
		if err = validateExclusiveVideoRelations(ctx, tx, row, bt); errors.Is(err, service.ErrVideoTaskSettlementRelationInvalid) {
			return nil, service.ErrCanvasVideoUnavailable
		} else if err != nil {
			return nil, err
		}
	}
	return row, nil
}

func canvasRoute(ctx context.Context, tx *sql.Tx, q *service.CanvasVideoQuote) (bool, error) {
	var sub bool
	err := tx.QueryRowContext(ctx, `SELECT sale.subscription_type='subscription' FROM groups sale
 JOIN channel_groups cg ON cg.group_id=sale.id JOIN channels c ON c.id=cg.channel_id
 JOIN groups src ON src.id=c.source_group_id JOIN channel_groups sg ON sg.group_id=src.id JOIN channels sc ON sc.id=sg.channel_id
 WHERE sale.id=$1 AND c.id=$2 AND src.id=$3 AND sc.id=$4 AND c.features_config->'canvas_video'=$5::jsonb
 AND sale.status='active' AND src.status='active' AND sale.deleted_at IS NULL AND src.deleted_at IS NULL
 AND sale.is_exclusive AND NOT src.is_exclusive AND sale.allow_video_generation AND src.allow_video_generation
 AND c.status='active' AND sc.status='active' AND sc.source_group_id IS NULL AND src.platform='openai'
 AND (SELECT count(*) FROM channel_groups WHERE channel_id=c.id)=1
 AND (sale.platform=src.platform OR (sale.platform='composite'
 AND (SELECT count(*) FROM composite_group_targets WHERE composite_group_id=sale.id AND enabled AND deleted_at IS NULL)=1
 AND EXISTS (SELECT 1 FROM composite_group_targets WHERE composite_group_id=sale.id AND target_group_id=src.id AND enabled AND deleted_at IS NULL)
 AND NOT EXISTS (SELECT 1 FROM composite_model_routes WHERE group_id=sale.id AND enabled AND deleted_at IS NULL AND (target_platform<>src.platform OR (target_group_id IS NOT NULL AND target_group_id<>src.id) OR (upstream_model<>'' AND upstream_model<>public_model)))))
 FOR SHARE OF sale,cg,c,src,sg,sc`, q.Scope.SalesGroupID, q.Scope.ChannelID, q.SourceGroupID, q.SourceChannelID, []byte(q.Policy)).Scan(&sub)
	if errors.Is(err, sql.ErrNoRows) {
		return false, service.ErrCanvasVideoUnavailable
	}
	return sub, err
}

const canvasScopeFilter = `q.user_id=$2 AND q.api_key_id=$3 AND q.sales_group_id=$4 AND q.channel_id=$5 AND q.team_id IS NOT DISTINCT FROM $6::bigint`

func canvasQuote(ctx context.Context, db dbExec, scope service.CanvasVideoScope, id string, lock bool) (*service.CanvasVideoQuote, bool, error) {
	var candidates, policy []byte
	var live bool
	q := &service.CanvasVideoQuote{ID: id, Scope: scope}
	query := `SELECT q.source_group_id,q.source_channel_id,q.family,q.model,q.strategy,q.fingerprint,q.price,q.candidates,q.policy,q.expires_at,q.expires_at>clock_timestamp() FROM canvas_video_quotes q WHERE q.id=$1 AND ` + canvasScopeFilter
	if lock {
		query += ` FOR UPDATE`
	}
	err := db.QueryRowContext(ctx, query, id, scope.UserID, scope.APIKeyID, scope.SalesGroupID, scope.ChannelID, scope.TeamID).Scan(&q.SourceGroupID, &q.SourceChannelID, &q.Family, &q.Model, &q.Strategy, &q.Fingerprint, &q.Price, &candidates, &policy, &q.ExpiresAt, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, service.ErrCanvasVideoNotFound
	}
	if err != nil {
		return nil, false, err
	}
	q.Policy = policy
	err = json.Unmarshal(candidates, &q.Candidates)
	if err == nil && len(q.Candidates) > 0 && q.Candidates[0].Sale != nil && q.Candidates[0].Sale.UnitPriceUSD != nil {
		q.SalesUnitPriceUSD = *q.Candidates[0].Sale.UnitPriceUSD
		q.SalesBillingMode = q.Candidates[0].Sale.BillingMode
		q.SalesTierLabel = q.Candidates[0].Sale.Resolution
		q.SalesReference = q.Candidates[0].Sale.ReferenceVideo
		q.SalesPriceUSD = q.Price
	}
	return q, live, err
}

func (r *canvasVideoRepository) GetQuote(ctx context.Context, scope service.CanvasVideoScope, id string) (*service.CanvasVideoQuote, error) {
	q, live, err := canvasQuote(ctx, r.db, scope, id, false)
	if err == nil && !live {
		return nil, service.ErrCanvasVideoQuoteExpired
	}
	return q, err
}

const canvasJobStatus = `CASE j.status WHEN 'succeeded' THEN 'completed' WHEN 'uncertain' THEN 'in_progress' ELSE j.status END`
const canvasJobProgress = `CASE WHEN j.status='succeeded' THEN 100 WHEN jsonb_typeof(a.metadata->'progress')='number'
	THEN trunc(greatest(0,least(100,(a.metadata->>'progress')::numeric)))::int ELSE 0 END`
const canvasJobFrom = `FROM canvas_video_jobs j JOIN canvas_video_quotes q ON q.id=j.quote_id
	LEFT JOIN canvas_video_attempts a ON a.job_id=j.id AND a.attempt=j.attempt`
const canvasJobColumns = `SELECT j.id,q.model,` + canvasJobStatus + `,j.created_at,` + canvasJobProgress
const canvasJobSelect = canvasJobColumns + ` ` + canvasJobFrom + ` WHERE `

func readCanvasJob(row *sql.Row) (*service.CanvasVideoJob, error) {
	var j service.CanvasVideoJob
	err := row.Scan(&j.ID, &j.Model, &j.Status, &j.CreatedAt, &j.Progress)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrCanvasVideoNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}
func (r *canvasVideoRepository) GetJob(ctx context.Context, scope service.CanvasVideoScope, id string) (*service.CanvasVideoJob, error) {
	return readCanvasJob(r.db.QueryRowContext(ctx, canvasJobSelect+`j.id=$1 AND `+canvasScopeFilter, id, scope.UserID, scope.APIKeyID, scope.SalesGroupID, scope.ChannelID, scope.TeamID))
}

func canvasIdempotencyDigest(scope service.CanvasVideoScope, idem string) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%d:%d:%s", scope.UserID, scope.APIKeyID, scope.SalesGroupID, scope.ChannelID, idem)))
	return hex.EncodeToString(digest[:])
}

// 资金不足时只能读回原订单；该路径不持有创建任务或冻结资金的事务。
func (r *canvasVideoRepository) ReplayJob(ctx context.Context, scope service.CanvasVideoScope, id, idem, fp string) (*service.CanvasVideoJob, error) {
	var j service.CanvasVideoJob
	var matches bool
	err := r.db.QueryRowContext(ctx, canvasJobColumns+`, (q.fingerprint=$7 AND j.idempotency_key=$8 AND ($6::bigint IS NULL OR COALESCE(j.hold_effects->>'studio_charge_ref','')=$9)) `+canvasJobFrom+`
		WHERE j.quote_id=$1 AND `+canvasScopeFilter, id, scope.UserID, scope.APIKeyID, scope.SalesGroupID, scope.ChannelID, scope.TeamID, fp, canvasIdempotencyDigest(scope, idem), service.StudioChargeRefFromContext(ctx)).Scan(&j.ID, &j.Model, &j.Status, &j.CreatedAt, &j.Progress, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !matches {
		return nil, service.ErrCanvasVideoConflict
	}
	return &j, nil
}

func (r *canvasVideoRepository) CreateJob(ctx context.Context, scope service.CanvasVideoScope, id, idem, fp string) (*service.CanvasVideoJob, error) {
	job, err := canvasTx(ctx, r.db, func(tx *sql.Tx) (*service.CanvasVideoJob, error) {
		q, live, err := canvasQuote(ctx, tx, scope, id, true)
		if err != nil {
			return nil, err
		}
		if idem == "" || len(idem) > 128 || fp != q.Fingerprint {
			return nil, service.ErrCanvasVideoConflict
		}
		idem = canvasIdempotencyDigest(scope, idem)
		// Serialize even different quotes racing for the same scoped idempotency key.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, idem, scope.APIKeyID); err != nil {
			return nil, err
		}
		var oldQuote, oldKey, oldRef string
		err = tx.QueryRowContext(ctx, `SELECT quote_id,idempotency_key,COALESCE(hold_effects->>'studio_charge_ref','') FROM canvas_video_jobs WHERE quote_id=$1 OR (api_key_id=$2 AND idempotency_key=$3)`, id, scope.APIKeyID, idem).Scan(&oldQuote, &oldKey, &oldRef)
		if err == nil {
			if oldQuote != id || oldKey != idem || scope.TeamID != nil && oldRef != service.StudioChargeRefFromContext(ctx) {
				return nil, service.ErrCanvasVideoConflict
			}
			return readCanvasJob(tx.QueryRowContext(ctx, canvasJobSelect+`j.quote_id=$1`, id))
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if !live {
			return nil, service.ErrCanvasVideoQuoteExpired
		}
		if err := service.ValidateCanvasVideoQuotePolicy(q.Policy); err != nil {
			return nil, err
		}
		if scope.TeamID != nil {
			key := &service.APIKey{ID: scope.APIKeyID, UserID: scope.UserID, TeamID: scope.TeamID, GroupID: &scope.SalesGroupID, TeamKeyHash: scope.TeamKeyHash}
			if err := checkTeamMediaAdmission(ctx, tx, r.exposure, key, q.SourceGroupID, q.Price); err != nil {
				return nil, err
			}
		}
		task, err := canvasAdmission(ctx, tx, q)
		if err != nil {
			return nil, err
		}
		effects, err := r.reserve(ctx, tx, task, q.Price)
		if err != nil {
			return nil, err
		}
		jid := "task_canvas_" + uuid.NewString()
		var inserted string
		err = tx.QueryRowContext(ctx, `WITH reserved AS (UPDATE canvas_video_quotes SET consumed=true WHERE id=$2 AND NOT consumed AND expires_at>clock_timestamp() RETURNING id)
 INSERT INTO canvas_video_jobs(id,quote_id,api_key_id,idempotency_key,subscription_id,hold_effects,deadline) SELECT $1,id,$3,$4,$5,$6,clock_timestamp()+interval '24 hours' FROM reserved RETURNING id`, jid, id, scope.APIKeyID, idem, nullIntArg(task.subscriptionID), effects).Scan(&inserted)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrCanvasVideoQuoteExpired
		}
		if err != nil {
			return nil, err
		}
		return readCanvasJob(tx.QueryRowContext(ctx, canvasJobSelect+`j.id=$1`, jid))
	})
	if err == nil {
		r.refreshCache(ctx, job.ID)
	}
	return job, err
}
