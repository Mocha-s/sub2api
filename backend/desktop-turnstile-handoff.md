# 桌面端 Turnstile 交接契约

桌面端从 `file://` 加载时使用服务端挑战页。服务端只保存短时会话状态，最终的 Turnstile 校验仍由现有登录接口完成。

## 流程

1. `POST /api/v1/auth/desktop-turnstile/sessions`，请求体为 `{}`。
2. 服务端返回 `201`：
   ```json
   {
     "session_id": "<session_id>",
     "credential": "<credential>",
     "challenge_url": "/api/v1/auth/desktop-turnstile/<session_id>",
     "expires_in": 300
   }
   ```
3. 用 API origin 拼接 `challenge_url`，并把 `credential` 原样放入 URL fragment：`<challenge_url>#<credential>`。fragment 只在本地浏览器上下文使用，不发送给服务端；挑战页加载后会立即清除地址栏中的 fragment。
4. 在桌面端打开挑战页。用户完成 Turnstile 后，页面向 `POST /api/v1/auth/desktop-turnstile/<session_id>/complete` 提交：
   ```json
   {"credential":"<credential>","token":"<turnstile_token>"}
   ```
   `204` 表示已暂存，页面不会把 token 写入磁盘或地址栏。
5. 桌面端轮询 `POST /api/v1/auth/desktop-turnstile/<session_id>/token`，请求体为 `{"credential":"<credential>"}`：
   - `202 {"status":"pending"}`：继续轮询；
   - `200 {"turnstile_token":"<token>"}`：成功取回一次；
   - `410`：会话过期、已取回或凭据无效，重新创建会话。
6. 将取得的 `turnstile_token` 放入现有 `POST /api/v1/auth/login` 请求字段。登录接口继续负责真实 Turnstile 校验、JWT 签发和登录错误处理。

## 状态与安全边界

- 会话 TTL 为 5 分钟；Redis 中只保存凭据的 SHA-256 和暂存 token，不保存明文凭据。
- `credential` 为独立高熵值，必须和对应 `session_id` 一起使用；不同会话之间不能互取。
- token 取回使用 Redis 原子操作，成功后立即删除会话，重复取回返回 `410`。
- 会话创建、提交、轮询分别限流；挑战页发送 `no-store` 和 `no-referrer`，只使用公开 Site Key，不暴露 Secret Key。
- 缺少、错误或过期凭据不会返回 token；Turnstile 失败、过期或加载错误时页面提示用户返回桌面端重试。
