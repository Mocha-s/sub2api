# Canvas 视频适配合同

**合同版本：** v2
**状态：** 本次 Canvas 策略固定销售价改造的目标合同
**适用范围：** Canvas 后端适配 Sub2API 的视频策略接口

> 本合同只描述 Canvas 后端与 Sub2API 的边界。浏览器不能直接持有 Sub2API Key；所有请求由 Canvas 后端发起。

## 1. 核心原则

Canvas 不负责选择供应商、切换上游模型、判断重试、计算供应商报价或重复创建任务。Canvas 只负责：

1. 获取当前授权用户可见的策略目录；
2. 让用户选择策略和生成参数；
3. 先估价，再创建任务；
4. 轮询同一个父任务；
5. 完成后下载最终视频。

Sub2API 负责：

- 根据策略自动发现和筛选来源候选；
- 按 reliable/balanced/economy 排序；
- 校验时长、分辨率、参考素材、seed 和适配器能力；
- 按 Canvas 专属渠道的“系列固定销售价”估价和冻结；
- 在同一个父任务内静默换线；
- 用户只冻结一次、成功只结算一次、全部失败只释放一次。

## 2. 认证和授权

请求使用 Canvas 后端保存的专属 API Key：

```http
Authorization: Bearer <sub2api-api-key>
Content-Type: application/json
```

也兼容项目已支持的 API Key 认证头：

```http
X-Api-Key: <sub2api-api-key>
```

Canvas 后端必须为每个用户使用与其授权绑定的 Key 或等价授权上下文。不能使用一个拥有专属组权限的共享 Key 代替所有用户的权限校验。

普通用户、普通组 Key 和未授权用户：

- 不得从 `/v1/models` 看到 Canvas 策略；
- 直接猜测策略 ID 时，返回与模型不存在一致的 `404`；
- 不返回候选列表、来源模型、报价或内部错误原因；
- 不能读取其他用户的父任务或内容。

## 3. 策略目录

### 请求

```http
GET /v1/models
```

### 目标响应

Canvas 专属授权只返回策略模型，不返回任何 `agcy-*`、`agmg-*` 或其他来源模型 ID：

```json
{
  "object": "list",
  "data": [
    {
      "id": "seedance-2.5-reliable",
      "object": "model",
      "owned_by": "sub2api-canvas"
    },
    {
      "id": "seedance-2.5-balanced",
      "object": "model",
      "owned_by": "sub2api-canvas"
    },
    {
      "id": "seedance-2.5-economy",
      "object": "model",
      "owned_by": "sub2api-canvas"
    }
  ]
}
```

每个配置的 Canvas family 自动生成三个策略：

```text
<family>-reliable
<family>-balanced
<family>-economy
```

同一个策略可以重复请求，不是一次性资源。

Canvas 不应根据 family 名称自行推导来源模型；来源候选由 Sub2API 自动发现。

## 4. 请求参数合同

以下字段在 estimate 和 create 中必须保持一致：

| 字段 | 类型 | 要求 |
|---|---|---|
| `model` | string | Canvas 策略 ID，例如 `seedance-2.5-reliable` |
| `prompt` | string | 必填，非空 |
| `duration` 或 `seconds` | number | 二选一；同一次请求不要同时发送两个字段 |
| `resolution` | string | 推荐使用 `480p`、`720p`、`768p`、`1080p`、`4k` |
| `references` | array | 可选；每项为带 `type`、`url` 的对象 |
| `images` / `videos` / `audios` | array | 可选；与 `references` 二选一 |
| `aspect_ratio` | string | 可选，例如 `16:9`、`9:16`、`1:1`、`adaptive` |
| `generate_audio` | boolean | 可选 |
| `seed` | integer | 可选；只有兼容线路支持时才会进入候选 |
| `fallback_enabled` | boolean | 可选，默认 `true`；只能缩小管理员允许的候选池 |
| `quote_id` | string | 仅 create 必填，来自 estimate |

示例：

```json
{
  "model": "seedance-2.5-reliable",
  "prompt": "港口日出",
  "duration": 5,
  "resolution": "720p",
  "references": [],
  "aspect_ratio": "16:9",
  "generate_audio": false,
  "fallback_enabled": true
}
```

### 分辨率规则

- Canvas 发送的 `resolution` 是用户的目标请求参数；Sub2API 不把 `720p` 改写成 `480p` 或 `1080p`。
- 明确标记为其他分辨率的候选不会进入当前请求。
- 没有分辨率标记的通用候选可以按 Canvas 请求参数发送；上游明确拒绝或明确可重试失败时才换线。
- 提交超时、是否已受理未知时，Sub2API 保持任务为内部 `uncertain` 并对账，不盲目向下一家重复生成。

## 5. 估价

### 请求

```http
POST /v1/videos/estimate
```

请求体使用完整生成参数：

```json
{
  "model": "seedance-2.5-reliable",
  "prompt": "港口日出",
  "duration": 5,
  "resolution": "720p",
  "references": [],
  "fallback_enabled": true
}
```

### 响应

```json
{
  "object": "video.estimate",
  "quote_id": "cq_01J...",
  "expires_at": "2026-11-30T12:05:00Z",
  "currency": "USD",
  "actual_cost_usd": 9.00
}
```

`actual_cost_usd` 是用户本次成功生成要支付的**固定销售整单价**，不是供应商成本，也不是候选报价之和。

固定销售价由 Canvas 专属渠道的以下组合决定：

```text
family + billing_mode + canonical_resolution + reference_video_presence
```

规则：

- `video`：固定 USD/秒 × 实际计费秒数；
- `per_request`：固定 USD/次；
- 没有参考**视频**时使用普通价（仅有参考图片或音频也属于普通价）；有参考视频才使用参考视频价；
- 显式配置售价 `0` 表示免费生成。Canvas 应展示「免费」，不要把金额 `0` 当成缺价、估价失败或跳过确认；仍须持有效 `quote_id` 和幂等键创建任务。缺失价格不会返回免费报价；
- 分辨率没有配置固定价：estimate 返回不可用，不静默使用其他分辨率的价格；
- 候选线路最终换成哪一家，用户价格不变；
- `economy_max_usd` 只用于筛选来源内部线路整单报价，不是用户固定销售价上限。

报价有效期以 `expires_at` 为准，目标有效期为五分钟。Canvas 不应自行缓存并长期复用 quote。

## 6. 创建父任务

### 请求

```http
POST /v1/videos
Idempotency-Key: 5a1b0b3a-4f5e-4b2e-9c4a-9bd9d0f8c7f1
```

请求体必须使用与 estimate 相同的参数，并增加 `quote_id`：

```json
{
  "model": "seedance-2.5-reliable",
  "prompt": "港口日出",
  "duration": 5,
  "resolution": "720p",
  "references": [],
  "fallback_enabled": true,
  "quote_id": "cq_01J..."
}
```

### 成功响应

HTTP `202`：

```json
{
  "id": "task_canvas_01J...",
  "task_id": "task_canvas_01J...",
  "object": "video",
  "model": "seedance-2.5-reliable",
  "status": "queued",
  "created_at": 1795953600
}
```

### 幂等规则

- 同一次用户点击的网络重试必须复用相同的 `Idempotency-Key`、`quote_id` 和完整参数；
- 重试返回同一个父任务 ID，不重复冻结、不重复生成；
- 用户主动重新生成必须生成新的 `Idempotency-Key`，并重新 estimate；
- 修改时长、分辨率、提示词、参考素材、seed 或其他生成参数，必须重新 estimate；
- quote 过期、参数指纹变化或策略配置变化时，不创建任务。

## 7. 内部换线语义

Canvas 永远只看到一个父任务。

内部候选尝试顺序：

### reliable

```text
兼容候选
→ 成功率降序
→ 管理员配置顺序
→ 来源内部整单报价升序
```

### balanced

```text
兼容候选
→ 过滤低于成功率阈值
→ 来源内部整单报价升序
```

### economy

```text
兼容候选
→ 过滤超过 economy_max_usd 的来源内部整单报价
→ 来源内部整单报价升序
```

只有以下情况允许换下一条：

- 明确未受理；
- 明确可重试的上游终态失败；
- 账号或线路在提交前已明确失效。

以下情况不能盲目换线：

- 网络超时且不知道上游是否已受理；
- 已经拿到上游任务 ID；
- 审核拒绝；
- 参数错误；
- 用户取消。

无论哪条线路成功，用户只支付 estimate 锁定的固定销售整单价一次。供应商实际成本只用于内部统计，不改变用户账单。

## 8. 查询父任务

### 请求

```http
GET /v1/videos/{parent_task_id}
```

### 处理中响应

```json
{
  "id": "task_canvas_01J...",
  "object": "video",
  "model": "seedance-2.5-reliable",
  "status": "in_progress",
  "progress": 36,
  "created_at": 1795953600
}
```

`progress` 是当前线路最近上报的整数百分比（0–100）。尚无进度时返回 0，内部换线后从新线路的进度开始，`completed` 固定返回 100。

Canvas 只需要处理：

```text
queued
in_progress
completed
failed
```

内部候选尝试、供应商名称、账号 ID、内部错误和来源成本不向 Canvas 用户暴露。

Canvas 必须持续轮询同一个父任务 ID，不能因为内部换线而创建新任务或切换模型。

## 9. 取件

任务完成后响应包含同源相对路径：

```json
{
  "id": "task_canvas_01J...",
  "status": "completed",
  "result_url": "/v1/videos/task_canvas_01J.../content"
}
```

### 请求

```http
GET /v1/videos/task_canvas_01J.../content
```

可选支持：

```http
HEAD /v1/videos/task_canvas_01J.../content
Range: bytes=0-
```

Canvas 下载后应尽快保存到自己的素材库。Sub2API 的取件窗口为成功后 72 小时；内容可能受供应商自身过期时间影响。

## 10. 错误处理

| HTTP | Canvas 行为 |
|---:|---|
| `400` | 检查字段、分辨率、时长、JSON 和参数组合；不要换供应商重试 |
| `401` | 检查 API Key |
| `403` | 检查用户是否仍获准访问专属组 |
| `404` | 刷新策略目录；也可能是策略不存在、任务不属于当前授权或内容已回收 |
| `409` | 重新 estimate；通常表示 quote/参数/幂等键不一致，或当前没有兼容候选 |
| `410` | quote 或内容过期；quote 重新 estimate，内容提示用户重新生成 |
| `402` | 余额、订阅资金或限额不足；不要换模型重试 |
| `429` | 保留同一父任务和幂等键，按服务端建议稍后查询或重试 |
| `503` | 保留原参数和幂等键；不要创建新的父任务 |

## 11. Canvas 侧验收清单

### 目录

- 专属 Key 可以看到每个 family 的三个策略；
- 普通 Key 看不到策略；
- 猜测策略 ID 的普通请求返回 `404`；
- 来源模型 ID 不出现在 Canvas 目录或用户响应中。

### 价格

- `video`：`1 USD/秒 × 4 秒 = 4 USD`；
- `per_request`：同一请求固定 `1 USD/次`；
- 无参考和有参考分别读取两套固定价；
- 480p、720p、1080p 分别读取对应固定价；
- 用户 estimate 的整单价与最终一次扣费一致；
- 供应商换线不改变用户价格。

### 换线

- 720p 请求不会发送给明确标记为 1080p 的 SKU；
- 无分辨率标记的通用候选仍收到 `resolution: "720p"`；
- 主路明确 429 后，备用线路使用同一父任务；
- 提交超时不会盲发下一家；
- 全部失败只释放一次；
- 同一幂等键重试不会创建第二个父任务。

### 取件

- 用户只能读取自己的父任务；
- 只有最终成功线路的内容可下载；
- 失败或过期后不会继续扣费；
- 内容下载使用同一授权 Key。

## 12. 当前实现状态说明

本文件是本次完整改造的目标合同。当前线上已存在部分 Canvas 策略、报价、父任务、幂等和内部换线能力；但以下目标在本合同全部实现前不得视为已交付：

- 自动候选发现替代手工 `source_models`；
- 系列固定销售价矩阵；
- 普通/参考视频两套专属价格；
- 专属管理端分辨率档位编辑；
- 旧报价换线前的分辨率复验；
- 管理端预览中的基准预览标识与固定销售价展示。
