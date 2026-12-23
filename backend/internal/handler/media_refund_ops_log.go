package handler

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// recordImageOutputMissing 把「上游 200 但图片缺失」的自动退款写入 ops_error_logs，
// 否则运维错误页看不到这类失败。状态码记客户端实际收到的 200，列表按 error_type 豁免展示，
// 不计入按 status>=400 统计的错误率。
func recordImageOutputMissing(ctx context.Context, ops *service.OpsService, requestID string, apiKey *service.APIKey, account *service.Account, model, upstreamModel string, requested, delivered int, refund *service.MediaUsageRefundResult, refundErr error) {
	if ops == nil || apiKey == nil {
		return
	}
	enqueueOpsErrorLog(ops, imageOutputMissingOpsEntry(ctx, requestID, apiKey, account, model, upstreamModel, requested, delivered, refund, refundErr))
}

func imageOutputMissingOpsEntry(ctx context.Context, requestID string, apiKey *service.APIKey, account *service.Account, model, upstreamModel string, requested, delivered int, refund *service.MediaUsageRefundResult, refundErr error) *service.OpsInsertErrorLogInput {
	outcome := "refund applied"
	switch {
	case refundErr != nil:
		outcome = "refund failed: " + refundErr.Error()
	case refund == nil || !refund.Applied:
		outcome = "refund not applied"
	case refund.RefundedCost > 0:
		outcome = fmt.Sprintf("refunded $%.6f", refund.RefundedCost)
	}
	status := 200
	entry := &service.OpsInsertErrorLogInput{
		RequestID:          requestID,
		Model:              model,
		RequestedModel:     model,
		UpstreamModel:      upstreamModel,
		ErrorPhase:         "upstream",
		ErrorType:          service.OpsErrorTypeImageOutputMissing,
		Severity:           "P3",
		StatusCode:         status,
		UpstreamStatusCode: &status,
		ErrorMessage:       fmt.Sprintf("image output missing after successful upstream response: delivered %d/%d, %s", delivered, requested, outcome),
		ErrorSource:        "upstream_http",
		ErrorOwner:         "provider",
		CreatedAt:          time.Now(),
		APIKeyID:           &apiKey.ID,
		GroupID:            service.UsageLogGroupID(ctx, apiKey.GroupID),
	}
	if apiKey.User != nil {
		entry.UserID = &apiKey.User.ID
	}
	if apiKey.Group != nil {
		entry.Platform = apiKey.Group.Platform
	}
	if account != nil {
		entry.AccountID = &account.ID
		if entry.Platform == "" {
			entry.Platform = account.Platform
		}
	}
	return entry
}
