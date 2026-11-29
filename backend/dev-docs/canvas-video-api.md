# 画布视频策略接入

画布后端使用项目用户获准的 Sub2API Key 访问以下接口。所有请求都带 `Authorization: Bearer <key>`。前端只接收画布后端返回的目录、父任务和视频内容。目录缓存按授权用户与 Key 隔离，目录为空或鉴权失败时展示空状态。

## 选择策略并估价

从 `GET /v1/models` 读取本次允许使用的 `id`。例如，`seedance-2.0-reliable` 按可归属的新鲜成功率优先，未知排在已知之后。`balanced` 先满足成功率门槛，再按整单价升序排列。`economy` 先满足整单价格上限，再优先低价。目录中的策略能否用于当前素材、时长和分辨率，以估价结果为准。

向 `POST /v1/videos/estimate` 发送 `Content-Type: application/json`。

```json
{"model":"seedance-2.0-reliable","prompt":"港口日出","duration":5,"resolution":"720p","references":[],"fallback_enabled":true}
```

`duration` 与 `seconds` 二选一。`references` 中的每项形如 `{"type":"image","url":"https://cdn.example.com/input.png"}`，类型可选 `image`、`video`、`audio`。也可使用 `images`、`videos`、`audios` 三个 URL 数组。两种写法互斥。可选参数还有 `aspect_ratio`、`generate_audio` 和 `seed`，具体组合需要有兼容线路。

```json
{"object":"video.estimate","model":"seedance-2.0-reliable","quote_id":"cq_…","expires_at":"2026-11-29T12:05:00Z","currency":"USD","actual_cost_usd":2}
```

向用户展示 `actual_cost_usd` 作为本次成功生成的整单价格。它是本次兼容候选中最高的整单报价，已包含适用倍率。`fallback_enabled` 默认为 `true`，最多冻结八条线路。设为 `false` 时只按首选线路报价和派单。报价有效期五分钟，以响应中的 `expires_at` 为准。

## 创建与重试

用户确认后，画布为这次点击生成并持久化一个幂等键。向 `POST /v1/videos` 发送 `Idempotency-Key: <本次点击的 UUID>`，请求体使用原估价参数并增加 `quote_id`。

```json
{"model":"seedance-2.0-reliable","prompt":"港口日出","duration":5,"resolution":"720p","references":[],"fallback_enabled":true,"quote_id":"cq_…"}
```

```json
{"id":"task_canvas_…","task_id":"task_canvas_…","object":"video","model":"seedance-2.0-reliable","status":"queued","created_at":1795953600}
```

首次受理返回 `202`。如果连接断开或响应丢失，使用**同一把 Key、同一报价、同一组参数、同一幂等键**重发，取回原父任务 ID。用户修改生成参数或素材顺序时，重新估价并确认新订单。一次报价只能创建一个父任务。

## 轮询与取件

以 `GET /v1/videos/{id}` 查询父任务。`queued`、`in_progress` 均可在画布展示为“排队中”，定时轮询。收到 `completed` 后，用原 Key 访问响应中的同源相对路径 `result_url`，即 `GET /v1/videos/{id}/content`。可使用 `Range` 或 `HEAD`。成功后尽快保存视频到画布自己的素材库。Sub2API 的取件窗口为成功后 72 小时，供应商内容本身也可能到期。

遇到明确可换线的失败时，网关在同一个父任务内重试。上游是否已受理无法确认时保留原单等待，画布继续查该父任务。当前整单最长等待 24 小时。全部失败或到期时网关释放用户冻结，画布收到 `failed` 后结束轮询。用户额度或余额刚好用尽时，原 Key 仍可取回该笔已受理的任务；撤权、停用、到期或更换 Key 后无法取件。

| HTTP 状态 | 画布动作 |
| --- | --- |
| `400` / `415` | 检查字段、必填值和 JSON Content-Type。 |
| `401` / `403` | 检查 Key、专属组授权和账户余额。 |
| `402` / `429` | 检查订阅资金、Key 或平台限额。 |
| `404` | 刷新该用户的目录，或核对该订单归属、结果是否已就绪及取件时间。回收后的未使用报价也会返回此状态。 |
| `409` | 核对同次点击的参数与幂等键。若策略配置已变、当前没有兼容候选或价格条件无法满足，提示用户重新选策略或估价。 |
| `410` | 报价已过期，重新估价并展示价格。 |
| `503` | 服务暂不可用。创建请求重试时保留原订单的参数和幂等键。 |

## 本地联调基线

`TestCanvasVideoHTTP` 通过真实网关、PostgreSQL、Redis 和两个本地 HTTP 上游，模拟了五秒订单。两条线路分别报价 2 和 1 美元，第一条返回 `429`，第二条返回成功及 0.75 美元实际供应商成本。画布收到一个父任务和胜出视频，用户只有一条 2 美元账单。

管理端在专属渠道的来源分组下启用画布策略。此模式将该渠道的新生成入口切换为视频策略，已有固定价媒体配置保留。启用 `database.user_platform_quota_flusher_enabled` 且使用带平台限额的钱包时，画布新单返回 `503`，避免覆盖 Redis 中等待写库的其他平台用量。订阅以及未设置平台限额的钱包可正常创建。
