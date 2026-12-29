# Topaz 视频增强

通过 `POST /v1/videos` 放大已有视频或补帧。使用有视频权限的 OpenAI 兼容分组和已开放 `topaz-video-upscale` 的沧源账号。可以与普通视频模型共用账号。请直接使用公共名，不设别名。固定价专享渠道不适用。混合账号分组请仅在支持该模型的沧源账号上放行，选中其他适配器会拒单。

## 提交与下载

将 `BASE_URL` 设为本站地址（不含 `/v1`），`KEY` 设为自己的 API 密钥。将示例地址换成网关可直接读取的公网视频地址。支持以 `ftyp` 开头的单视频轨 MP4 或 MOV，最长 1 小时，文件不超过 256 MiB，影片元数据（`moov`）不超过 64 MiB。提交时只发送以下五个字段，省略可选字段即可使用默认值。

```bash
curl -sS "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"topaz-video-upscale","video_url":"https://example.com/clip.mp4","upscale_factor":"2","topaz_model":"Proteus","target_fps":"60"}'
```

| 字段 | 要求 |
|---|---|
| model | 必填，固定为 `topaz-video-upscale` |
| video_url | 必填，公网 HTTP 或 HTTPS 视频地址 |
| upscale_factor | 字符串，`1`、`2`、`3`、`4`，默认 `2` |
| topaz_model | 默认 Proteus。也支持 Artemis HQ、Artemis MQ、Artemis LQ、Gaia HQ、Gaia CG、Nyx、Nyx Fast、Nyx XL、Nyx HF |
| target_fps | 字符串，默认 `source` 跟随源片，也可选 `24`、`25`、`30`、`48`、`50`、`60` |

请勿附加提示词、参考图片、音频、时长或分辨率。要先查价，可用相同请求体调用 `POST /v1/videos/estimate`。估价会读取源片，但不上传副本。实际提交以提交时读取的文件为准。

将提交响应的 `id` 赋给 `TASK_ID`。遇到 `queued` 或 `in_progress` 时稍后再查。`failed` 时查看 `error.message`，失败任务按现有视频流程退回预扣款。

```bash
curl -sS "$BASE_URL/v1/videos/$TASK_ID" -H "Authorization: Bearer $KEY"
```

`completed` 时，`metadata.url` 指向本站的相对下载路径。使用原账号的密钥下载，勿将密钥转发到其他域名。若网关启用了出站白名单，管理员还需放行沧源返回的成片 CDN 域名及其必要的重定向域名。

```bash
curl -fS "$BASE_URL/v1/videos/$TASK_ID/content" -H "Authorization: Bearer $KEY" -o result.mp4
```

## 源片与保留时间

网关提交时下载一次源片，按同一份文件计价并在私有对象存储中保存临时副本。沧源通过临时签名链接读取副本。恢复提交时复用该副本，原地址上的视频被替换也不会改变本次任务。网关不会删除或修改用户原始素材。

管理员需启用现有的私有媒体对象存储，使用上游可访问的 HTTPS 端点，媒体前缀须与备份隔离。网关只在媒体前缀下的 `topaz-source/` 保存专用副本。

签名链接的有效期取后台「预签名链接有效期（小时）」和副本剩余保留时间中的较短值，重新签名不会延长保留期。副本按后端统一的媒体保留规则，存满 72 小时后分批清理。调短链接有效期不会提前删除文件。实际删除时间取决于扫描进度和存储可用性。若存储不可用或副本过期，提交会失败。源片临时副本的保留期不改变任务记录和成片的保留策略。

## 渠道定价

在渠道中为该模型单独配置视频按秒计费（`video`），使用下表的档位名称（`tier_label`），填写每秒美元单价（`video_price_per_second`）。保留表单要求的默认秒数，允许时长列表可留空。系统按实测源片时长向上取整到秒计费。无法确定规格或匹配不到有效单价时拒单，默认单价不会替代缺失档位。

| 成片短边 | 成片每秒不超过 30 帧 | 成片每秒超过 30 帧 |
|---|---|---|
| ≤ 720 像素 | `720p` | `720p-hf` |
| 721 至 1080 像素 | `1080p` | `1080p-hf` |
| > 1080 像素 | `gt1080p` | `gt1080p-hf` |

例如源片为 640×360、时长 8.2 秒，放大 3 倍并补到 60 帧，计费档位为 `1080p-hf`，计费时长为 9 秒。基础费用为 9 乘该档美元单价，再应用渠道对应的倍率。人民币报价仅供参考，系统不自动换汇。
