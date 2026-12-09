package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const canvasAttemptSelect = `SELECT j.id,j.attempt,j.deadline,q.user_id,q.api_key_id,q.sales_group_id,q.channel_id,q.source_group_id,q.source_channel_id,
 q.family,q.model,q.strategy,q.fingerprint,q.candidates->(j.attempt-1),jsonb_array_length(q.candidates),q.policy,COALESCE(a.provider_id,''),COALESCE(a.metadata,'{}'::jsonb),COALESCE(a.status,''),j.deadline<=clock_timestamp(),q.team_id
 FROM canvas_video_jobs j JOIN canvas_video_quotes q ON q.id=j.quote_id LEFT JOIN canvas_video_attempts a ON a.job_id=j.id AND a.attempt=j.attempt WHERE `

type canvasAttempt struct {
	service.CanvasVideoClaim
	total   int
	policy  json.RawMessage
	state   string
	expired bool
}

func canvasRouteForFrozenPolicy(ctx context.Context, tx *sql.Tx, q *service.CanvasVideoQuote) (bool, error) {
	var sub bool
	var current json.RawMessage
	const shape = `CASE WHEN jsonb_typeof(%s->'families')='array' THEN jsonb_set(%s,'{families}',COALESCE((SELECT jsonb_agg(CASE WHEN jsonb_typeof(item->'sales_pricing'->'tiers')='array' THEN jsonb_set(item,'{sales_pricing,tiers}',(SELECT jsonb_agg(tier-'price_usd'-'reference_price_usd' ORDER BY tord) FROM jsonb_array_elements(item->'sales_pricing'->'tiers') WITH ORDINALITY AS tv(tier,tord)),true) ELSE item END ORDER BY ord) FROM jsonb_array_elements(%s->'families') WITH ORDINALITY AS v(item,ord)),'[]'::jsonb),true) ELSE %s END`
	frozen := fmt.Sprintf(shape, "$5::jsonb", "$5::jsonb", "$5::jsonb", "$5::jsonb")
	live := fmt.Sprintf(shape, "c.features_config->'canvas_video'", "c.features_config->'canvas_video'", "c.features_config->'canvas_video'", "c.features_config->'canvas_video'")
	err := tx.QueryRowContext(ctx, `SELECT sale.subscription_type='subscription',c.features_config->'canvas_video' FROM groups sale
	JOIN channel_groups cg ON cg.group_id=sale.id JOIN channels c ON c.id=cg.channel_id
	JOIN groups src ON src.id=c.source_group_id JOIN channel_groups sg ON sg.group_id=src.id JOIN channels sc ON sc.id=sg.channel_id
	WHERE sale.id=$1 AND c.id=$2 AND src.id=$3 AND sc.id=$4 AND (`+frozen+`=`+live+` OR c.features_config->'canvas_video'=$5::jsonb)
	AND sale.status='active' AND src.status='active' AND sale.deleted_at IS NULL AND src.deleted_at IS NULL
	AND sale.is_exclusive AND NOT src.is_exclusive AND sale.allow_video_generation AND src.allow_video_generation
	AND c.status='active' AND sc.status='active' AND sc.source_group_id IS NULL AND src.platform='openai'
	AND (SELECT count(*) FROM channel_groups WHERE channel_id=c.id)=1
	AND (sale.platform=src.platform OR (sale.platform='composite'
	AND (SELECT count(*) FROM composite_group_targets WHERE composite_group_id=sale.id AND enabled AND deleted_at IS NULL)=1
	AND EXISTS (SELECT 1 FROM composite_group_targets WHERE composite_group_id=sale.id AND target_group_id=src.id AND enabled AND deleted_at IS NULL)
	AND NOT EXISTS (SELECT 1 FROM composite_model_routes WHERE group_id=sale.id AND enabled AND deleted_at IS NULL AND (target_platform<>src.platform OR (target_group_id IS NOT NULL AND target_group_id<>src.id) OR (upstream_model<>'' AND upstream_model<>public_model)))))
	FOR SHARE OF sale,cg,c,src,sg,sc`, q.Scope.SalesGroupID, q.Scope.ChannelID, q.SourceGroupID, q.SourceChannelID, []byte(q.Policy)).Scan(&sub, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, service.ErrCanvasVideoUnavailable
	}
	if err != nil {
		return false, err
	}
	q.Policy = current
	if len(q.Candidates) > 0 && q.Candidates[0].Sale != nil {
		c := q.Candidates[0]
		var sourcePricingOK bool
		unit := c.Quote.UnitPriceUSD
		mode := string(c.Quote.BillingMode)
		resolution := c.Quote.Effective.Resolution
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM channel_model_pricing p
			LEFT JOIN channel_pricing_intervals i ON i.pricing_id=p.id
			WHERE p.channel_id=$1 AND p.platform='openai' AND p.models @> jsonb_build_array($2::text)
			AND p.billing_mode=$3 AND (
				($3='per_request' AND COALESCE(i.per_request_price,p.per_request_price)=$4)
				OR ($3='video' AND COALESCE(i.video_price_per_second,p.video_price_per_second)= $4)
				OR ($3='video_reference' AND COALESCE(i.video_reference_price_per_second,p.video_reference_price_per_second)= $4)
			) AND (i.id IS NULL OR lower(i.tier_label)=lower($5))
		)`, q.SourceChannelID, c.Quote.BillingModel, mode, unit, resolution).Scan(&sourcePricingOK)
		if err != nil || !sourcePricingOK {
			return false, service.ErrCanvasVideoUnavailable
		}
	}
	return canvasRoute(ctx, tx, q)
}

func scanCanvasAttempt(row *sql.Row) (*canvasAttempt, error) {
	var a canvasAttempt
	var candidate, metadata, policy []byte
	err := row.Scan(&a.JobID, &a.Attempt, &a.Deadline, &a.Scope.UserID, &a.Scope.APIKeyID, &a.Scope.SalesGroupID, &a.Scope.ChannelID, &a.SourceGroupID, &a.SourceChannelID, &a.Family, &a.Model, &a.Strategy, &a.QuoteFingerprint, &candidate, &a.total, &policy, &a.ProviderID, &metadata, &a.state, &a.expired, &a.Scope.TeamID)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(candidate, &a.Candidate); err != nil {
		return nil, err
	}
	a.CapabilityFingerprint = service.CanvasVideoCapabilityFingerprint(a.Candidate)
	if err = json.Unmarshal(metadata, &a.Metadata); err != nil {
		return nil, err
	}
	a.policy = policy
	return &a, nil
}

func (r *canvasVideoRepository) GetWinner(ctx context.Context, scope service.CanvasVideoScope, id string) (*service.CanvasVideoClaim, error) {
	a, err := scanCanvasAttempt(r.db.QueryRowContext(ctx, canvasAttemptSelect+`j.id=$1 AND `+canvasScopeFilter+` AND j.status='succeeded' AND a.status='succeeded' AND a.updated_at>now()-($7*interval '1 second')`, id, scope.UserID, scope.APIKeyID, scope.SalesGroupID, scope.ChannelID, scope.TeamID, int64(service.MediaRetention/time.Second)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrCanvasVideoNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a.CanvasVideoClaim, nil
}

func (r *canvasVideoRepository) Claim(ctx context.Context, token string, ttl time.Duration) (*service.CanvasVideoClaim, error) {
	if token == "" || ttl < time.Millisecond {
		return nil, service.ErrCanvasVideoClaimLost
	}
	r.refreshCache(ctx, "")
	return canvasTx(ctx, r.db, func(tx *sql.Tx) (*service.CanvasVideoClaim, error) {
		// Small batches keep discarded estimates and expired download URLs from retaining request media indefinitely.
		if _, err := tx.ExecContext(ctx, `DELETE FROM canvas_video_quotes WHERE id IN (SELECT id FROM canvas_video_quotes WHERE NOT consumed AND expires_at<=now() ORDER BY expires_at LIMIT 50 FOR UPDATE SKIP LOCKED)`); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE canvas_video_attempts SET metadata='{}' WHERE (job_id,attempt) IN (SELECT job_id,attempt FROM canvas_video_attempts WHERE status='succeeded' AND metadata<>'{}' AND updated_at<=now()-($1*interval '1 second') ORDER BY updated_at LIMIT 50 FOR UPDATE SKIP LOCKED)`, int64(service.MediaRetention/time.Second)); err != nil {
			return nil, err
		}
		a, err := scanCanvasAttempt(tx.QueryRowContext(ctx, canvasAttemptSelect+`j.status IN ('queued','in_progress','uncertain') AND (j.next_run_at<=clock_timestamp() OR j.deadline<=clock_timestamp()) AND (j.lease_until IS NULL OR j.lease_until<=clock_timestamp()) ORDER BY j.next_run_at,j.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED`))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if a.expired {
			// An unconfirmed attempt keeps its identity and reported cost for operator reconciliation after release.
			if _, err = tx.ExecContext(ctx, `UPDATE canvas_video_attempts SET status='uncertain',error_code='deadline_unknown',metadata='{}',updated_at=now() WHERE job_id=$1 AND attempt=$2`, a.JobID, a.Attempt); err != nil {
				return nil, err
			}
			return nil, finishCanvasJob(ctx, tx, a, false, nil)
		}
		switch a.state {
		case "":
			q := service.CanvasVideoQuote{Scope: a.Scope, SourceGroupID: a.SourceGroupID, SourceChannelID: a.SourceChannelID, Family: a.Family, Model: a.Model, Strategy: a.Strategy, Fingerprint: a.QuoteFingerprint, Policy: a.policy}
			q.Candidates = []service.CanvasVideoCandidate{a.Candidate}
			if _, err = canvasRouteForFrozenPolicy(ctx, tx, &q); errors.Is(err, service.ErrCanvasVideoUnavailable) {
				return nil, finishCanvasJob(ctx, tx, a, false, nil)
			} else if err != nil {
				return nil, err
			}
			// Commit the submit intent before making a network call. A crashed submit has unknown acceptance.
			_, err = tx.ExecContext(ctx, `INSERT INTO canvas_video_attempts(job_id,attempt,account_id,status) VALUES($1,$2,$3,'submitting')`, a.JobID, a.Attempt, a.Candidate.AccountID)
			a.Action = "submit"
		case "submitting":
			if _, err = tx.ExecContext(ctx, `UPDATE canvas_video_attempts SET status='uncertain',error_code='lease_expired',updated_at=now() WHERE job_id=$1 AND attempt=$2`, a.JobID, a.Attempt); err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `UPDATE canvas_video_jobs SET status='uncertain',next_run_at=deadline,lease_token=NULL,lease_until=NULL WHERE id=$1`, a.JobID)
			return nil, err
		case "accepted":
			if a.ProviderID == "" {
				return nil, service.ErrVideoTaskSettlementIntegrity
			}
			a.Action = "poll"
		default:
			return nil, service.ErrVideoTaskSettlementIntegrity
		}
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE canvas_video_jobs SET status='in_progress',lease_token=$2,lease_until=LEAST(deadline,clock_timestamp()+($3*interval '1 millisecond')) WHERE id=$1`, a.JobID, token, ttl.Milliseconds())
		if err != nil {
			return nil, err
		}
		return &a.CanvasVideoClaim, nil
	})
}

func (r *canvasVideoRepository) Advance(ctx context.Context, claim *service.CanvasVideoClaim, token string, out service.CanvasVideoOutcome) error {
	if claim == nil || token == "" {
		return service.ErrCanvasVideoClaimLost
	}
	_, err := canvasTx(ctx, r.db, func(tx *sql.Tx) (int, error) {
		a, err := scanCanvasAttempt(tx.QueryRowContext(ctx, canvasAttemptSelect+`j.id=$1 AND j.attempt=$2 AND j.lease_token=$3 AND j.lease_until>clock_timestamp() AND j.status='in_progress' FOR UPDATE OF j`, claim.JobID, claim.Attempt, token))
		if errors.Is(err, sql.ErrNoRows) {
			return 0, service.ErrCanvasVideoClaimLost
		}
		if err != nil {
			return 0, err
		}
		if a.expired {
			return 0, service.ErrCanvasVideoClaimLost
		}
		// The database supplies the funding identity, candidate and provider. The worker only reports an outcome.
		if (a.state != "submitting" && a.state != "accepted") || (out.ProviderID != "" && a.ProviderID != "" && out.ProviderID != a.ProviderID) {
			return 0, service.ErrVideoTaskSettlementIntegrity
		}
		if out.ProviderID == "" {
			out.ProviderID = a.ProviderID
		}
		if out.Cost != nil {
			v, err := service.NormalizeVideoTaskSettlementAmount(*out.Cost)
			if err != nil {
				return 0, err
			}
			out.Cost = &v
		}
		status, attempt, next := out.State, a.Attempt, out.NextPoll
		if next.IsZero() {
			next = time.Now().UTC()
		}
		jobStatus := "in_progress"
		switch out.State {
		case "uncertain":
			if out.ProviderID != "" {
				status = "accepted"
			} else {
				jobStatus = "uncertain"
				next = a.Deadline
			}
		case "accepted", "retry_poll":
			if out.ProviderID == "" {
				return 0, service.ErrVideoTaskSettlementIntegrity
			}
			status = "accepted"
		case "succeeded":
			if out.ProviderID == "" {
				return 0, service.ErrVideoTaskSettlementIntegrity
			}
			jobStatus = "succeeded"
		case "failed", "final_failed":
			status = "failed"
			jobStatus = "failed"
			if out.State == "failed" && a.Attempt < a.total {
				attempt++
				jobStatus = "queued"
				next = time.Now().UTC()
			}
		default:
			return 0, service.ErrVideoTaskSettlementIntegrity
		}
		// Keep only public progress and fields needed by the winning content proxy.
		metadata := map[string]any{}
		if status == "accepted" || status == "succeeded" {
			if out.Progress != nil {
				metadata["progress"] = *out.Progress
			}
			for _, key := range []string{service.VideoAdapterMetadataKey, "result_url"} {
				if v, ok := out.Metadata[key].(string); ok && v != "" {
					metadata[key] = v
				}
			}
		}
		raw, err := json.Marshal(metadata)
		if err != nil {
			return 0, err
		}
		var cost sql.NullFloat64
		err = tx.QueryRowContext(ctx, `UPDATE canvas_video_attempts SET status=$3,provider_id=$4,error_code=$5,metadata=CASE WHEN $3 IN ('accepted','succeeded') THEN metadata||$6::jsonb ELSE '{}'::jsonb END,cost=COALESCE($7,cost),updated_at=now() WHERE job_id=$1 AND attempt=$2 RETURNING cost`, a.JobID, a.Attempt, status, out.ProviderID, canvasErrorCode(out.ErrorCode), raw, out.Cost).Scan(&cost)
		if err != nil {
			return 0, err
		}
		if jobStatus == "succeeded" || jobStatus == "failed" {
			var actual *float64
			if cost.Valid {
				actual = &cost.Float64
			}
			if err = finishCanvasJob(ctx, tx, a, jobStatus == "succeeded", actual); err != nil {
				return 0, err
			}
		}
		// If any financial write blocked past expiry, roll back the entire outcome and let recovery take ownership.
		res, err := tx.ExecContext(ctx, `UPDATE canvas_video_jobs SET status=$4,attempt=$5,next_run_at=LEAST(deadline,$6),cache_due_at=CASE WHEN $4 IN ('succeeded','failed') THEN clock_timestamp() ELSE cache_due_at END,lease_until=NULL,lease_token=NULL WHERE id=$1 AND attempt=$2 AND lease_token=$3 AND lease_until>clock_timestamp()`, a.JobID, a.Attempt, token, jobStatus, attempt, next)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err == nil && n != 1 {
			return 0, service.ErrCanvasVideoClaimLost
		}
		return 0, err
	})
	if err == nil && (out.State == "succeeded" || out.State == "final_failed" || out.State == "failed") {
		r.refreshCache(ctx, claim.JobID)
	}
	return err
}

func canvasErrorCode(s string) string {
	if len(s) > 64 {
		return "upstream_error"
	}
	for _, b := range s {
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '_' {
			return "upstream_error"
		}
	}
	return s
}

func finishCanvasJob(ctx context.Context, tx *sql.Tx, a *canvasAttempt, success bool, cost *float64) error {
	if err := canvasSettle(ctx, tx, &a.CanvasVideoClaim, success, cost); err != nil {
		return err
	}
	// Keep the frozen roster for accounting, but remove prompts and reference URLs when dispatch ends.
	if _, err := tx.ExecContext(ctx, `UPDATE canvas_video_quotes q SET candidates=(SELECT jsonb_agg(item-'Payload' ORDER BY ord) FROM jsonb_array_elements(q.candidates) WITH ORDINALITY AS v(item,ord)) FROM canvas_video_jobs j WHERE j.id=$1 AND q.id=j.quote_id`, a.JobID); err != nil {
		return err
	}
	if a.expired || a.state == "" {
		_, err := tx.ExecContext(ctx, `UPDATE canvas_video_jobs SET status='failed',cache_due_at=clock_timestamp(),lease_until=NULL,lease_token=NULL WHERE id=$1`, a.JobID)
		return err
	}
	return nil
}
