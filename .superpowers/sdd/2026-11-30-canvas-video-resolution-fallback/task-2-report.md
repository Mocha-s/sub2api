# Task 2 report

## 修改摘要

- 基于 controller HEAD `b25a7a882`，仅补充 `backend/internal/service/canvas_video_policy_test.go`。
- 增加候选级 PerRequest 覆盖：720p interval 命中，并且缺少 720p interval 时拒绝候选。
- 增加候选级 VideoReference 覆盖：非参考请求使用普通视频 tier 价，带参考视频请求使用参考 tier 价。
- 保留 Task 2 报告；本次不携带旧重复测试，也不修改生产代码。

## Commit

测试与报告提交：本 commit。

## 测试

1. `go -C backend test -tags=unit ./internal/service -run 'TestCanvasVideoCandidatePerRequestResolutionTier|TestCanvasVideoCandidateReferencePricingKeepsBothPricePaths|TestCanvasVideoQuoteFallbackStaysOnRequestedResolution|TestCanvasVideo.*Resolution' -count=1`
   - PASS
   - 输出：`ok github.com/Wei-Shaw/sub2api/internal/service 0.227s`
2. `go -C backend test -tags=unit ./internal/service -run 'CanvasVideo|ExclusiveMedia|VideoTaskPricing' -count=1`
   - PASS
   - 输出：`ok github.com/Wei-Shaw/sub2api/internal/service 0.096s`

## Concerns

- 未运行完整 backend 单测套件；focused 和 related 两组均通过，完整 CI 仍应执行。
