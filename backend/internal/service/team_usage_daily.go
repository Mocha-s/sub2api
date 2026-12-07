package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

// TeamUsageDailyDelta describes one atomic consumption increment for team_usage_daily.
type TeamUsageDailyDelta struct {
	TeamID       int64
	UserID       int64
	BucketDate   string
	Requests     int64
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalCost    float64
	ActualCost   float64
}

// TeamUsageDailyRecorder persists incremental daily team usage rollups.
type TeamUsageDailyRecorder interface {
	UpsertTeamUsageDaily(ctx context.Context, delta TeamUsageDailyDelta) error
}

func teamUsageBucketDate(occurredAt time.Time) string {
	if occurredAt.IsZero() {
		occurredAt = timezone.Now()
	} else if loc := timezone.Location(); loc != nil {
		occurredAt = occurredAt.In(loc)
	}
	return occurredAt.Format("2006-01-02")
}
