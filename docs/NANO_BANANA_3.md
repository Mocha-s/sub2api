# Nano Banana 3 图片接口

Nano Banana 3 可通过 OpenAI 兼容图片接口调用。本文按该模型页约定，分辨率使用 `quality`，画幅使用 `size`。

## 参数

| 字段 | 含义 |
| --- | --- |
| `quality` | 输出分辨率，可为 `1k`、`2k`、`4k` 或 `8k` |
| `size` | 画幅比例或宽高尺寸。固定比例支持 `1:1`、`1:4`、`1:8`、`2:3`、`3:2`、`3:4`、`4:1`、`4:3`、`4:5`、`5:4`、`8:1`、`9:16`、`16:9`、`21:9`，也可传 `auto` |
| `images` | 参考图数组，最多 14 张，按数组顺序作为输入 |
| `layer` | `true` 时请求拆成多个完整画布图层，必须提供至少一张参考图 |
| `layer_max_count` | 仅拆图时使用，范围 1–6，默认 4。超过上限的图层会截断 |
| `background` | `auto`、`opaque` 或 `transparent`。透明底会返回带真实 alpha 的 PNG |
| `n` | 固定为 1。拆图返回的每个图层作为 `data[]` 中一张图片 |

拆图结果按底层到顶层顺序排列。普通拆图的底层可以是不透明 JPEG，前景图层为 RGBA PNG。指定 `background: "transparent"` 时，透明设置也应用于底层。拆图按实际交付的图层数计费，分辨率档位按渠道配置计费。

## 示例

从一张输入图生成 8K 透明图层，最多交付 4 层。

```json
{
  "model": "gemini-nano-banana-3",
  "prompt": "把这张海报拆为背景、主体和标题，保持画布尺寸与相对位置",
  "images": ["https://example.com/poster.png"],
  "size": "16:9",
  "quality": "8k",
  "layer": true,
  "layer_max_count": 4,
  "background": "transparent",
  "n": 1
}
```

发送至 `POST /v1/images/edits`。响应沿用 OpenAI 图片格式，每个已交付图层对应 `data[]` 中一项。
