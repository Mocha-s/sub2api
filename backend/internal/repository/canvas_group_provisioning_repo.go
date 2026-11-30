package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type canvasGroupProvisioningRepository struct{ db *sql.DB }

func NewCanvasGroupProvisioningRepository(db *sql.DB) service.CanvasGroupProvisioningRepository {
	return &canvasGroupProvisioningRepository{db: db}
}

func (r *canvasGroupProvisioningRepository) Ensure(ctx context.Context, userID int64, purpose string) (*service.CanvasGroupProvisioningResult, error) {
	if userID <= 0 || (purpose != service.CanvasGroupPurposeLogin && purpose != service.CanvasGroupPurposeFallback) {
		return nil, service.ErrCanvasGroupProvisioningResult
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var activeUser int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL FOR UPDATE`, userID).Scan(&activeUser); err != nil {
		if err == sql.ErrNoRows {
			return nil, service.ErrUserNotFound
		}
		return nil, err
	}

	name := canvasProvisionedGroupName(userID, purpose)
	var groupID int64
	var groupName string
	if err := tx.QueryRowContext(ctx, `SELECT id,name FROM groups WHERE name=$1 AND status='active' AND deleted_at IS NULL FOR UPDATE`, name).Scan(&groupID, &groupName); err == sql.ErrNoRows {
		err = tx.QueryRowContext(ctx, `INSERT INTO groups (name,description,platform,rate_multiplier,is_exclusive,status,subscription_type,allow_video_generation) VALUES ($1,$2,'openai',1,true,'active','standard',true) ON CONFLICT DO NOTHING RETURNING id,name`, name, "Canvas user provisioning group").Scan(&groupID, &groupName)
		if err == sql.ErrNoRows {
			if err = tx.QueryRowContext(ctx, `SELECT id,name FROM groups WHERE name=$1 AND status='active' AND deleted_at IS NULL FOR UPDATE`, name).Scan(&groupID, &groupName); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else if err := enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventGroupChanged, nil, &groupID, nil); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO user_allowed_groups(user_id,group_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, userID, groupID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &service.CanvasGroupProvisioningResult{UserID: userID, Purpose: purpose, GroupID: groupID, Name: groupName}, nil
}

func canvasProvisionedGroupName(userID int64, purpose string) string {
	label := "login"
	if purpose == service.CanvasGroupPurposeFallback {
		label = "fallback"
	}
	return fmt.Sprintf("canvas-user-%s-%s", strconv.FormatInt(userID, 10), label)
}
