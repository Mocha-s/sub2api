# Canvas Hidden Composite Groups & Managed Keys — Cross-Repo Contract (v1)

Status: Frozen for implementation across `sub2api` (`feat/canvas-hidden-groups`) and `aigcdo_canvas` (`feat/multigroup-hidden-gateway-keys`).

## 1. Architecture Summary

- Every Studio model gateway group card maps 1:1 to one Sub2API **hidden composite group** (`platform = "composite"`, `subscription_type = "standard"`, `dynamic_rate_billing_enabled = true`, `hidden_from_users = true`, `managed_by = "canvas"`, `external_key = "studio:<instance>:<card_id>"`) bound to a single concrete target group via `composite_group_targets`.
- Legacy aggregate group (`AIGCDO_APPLICATION_GROUP_ID`) remains active during transition as fallback for unlinked legacy cards and in-flight legacy tasks.
- Regular users never see hidden groups or `source = "canvas"` managed keys in any user-facing Sub2API UI or API.
- Studio backend communicates with Sub2API's `/api/v1/canvas/service/*` endpoints using a dedicated least-privilege service credential (`X-Canvas-Service-Key`), completely separate from full Admin API Keys.

---

## 2. Sub2API Schema & Migration (`270_canvas_hidden_groups_and_managed_keys.sql`)

### `groups` table
- `hidden_from_users BOOLEAN NOT NULL DEFAULT FALSE`
- `managed_by VARCHAR(32) NOT NULL DEFAULT ''` (values: `''`, `'canvas'`)
- `external_key VARCHAR(128) NULL`
- Partial unique index:
  ```sql
  CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_managed_external_key_active
      ON groups (managed_by, external_key)
      WHERE external_key IS NOT NULL AND deleted_at IS NULL;
  ```

### `api_keys` table
- `source VARCHAR(32) NOT NULL DEFAULT 'user'` (values: `'user'`, `'canvas'`)
- Indexes:
  ```sql
  CREATE INDEX IF NOT EXISTS idx_api_keys_user_group_source_active
      ON api_keys (user_id, group_id, source)
      WHERE deleted_at IS NULL;
  CREATE INDEX IF NOT EXISTS idx_api_keys_team_user_group_source_active
      ON api_keys (team_id, user_id, group_id, source)
      WHERE deleted_at IS NULL AND team_id IS NOT NULL;
  ```

---

## 3. Scoped Service Authentication

- Sub2API config: `canvas.service_key` (env `CANVAS_SERVICE_KEY`).
- Studio config: `AIGCDO_CANVAS_SERVICE_KEY` (or `AIGCDO_CANVAS_SERVICE_KEY_FILE`).
- Header: `X-Canvas-Service-Key: <secret>`.
- Verification: constant-time compare against `cfg.Canvas.ServiceKey`.
  - If `cfg.Canvas.ServiceKey == ""`: return `503` with reason `CANVAS_SERVICE_NOT_CONFIGURED`.
  - If header missing or mismatch: return `401` with reason `UNAUTHORIZED`.
  - `X-Canvas-Service-Key` is **only** accepted on `/api/v1/canvas/service/*`, never on `/api/v1/admin/*`.

---

## 4. Sub2API Service API (`/api/v1/canvas/service/*`)

All responses use standard Sub2API envelopes:
- Success: `{"code": 0, "message": "success", "data": ...}`
- Error: `{"code": <http_status>, "message": "...", "reason": "<REASON_CODE>"}`

### 4.1 `GET /api/v1/canvas/service/groups`
Lists existing hidden/canvas-managed groups and concrete target groups available for binding.
```json
{
  "managed_groups": [
    {
      "id": 108,
      "name": "Canvas · 生图便宜渠道",
      "description": "Managed by AIGCDO Studio",
      "status": "active",
      "platform": "composite",
      "subscription_type": "standard",
      "hidden_from_users": true,
      "managed_by": "canvas",
      "external_key": "studio:default:img-cheap",
      "dynamic_rate_billing_enabled": true,
      "target_group_ids": [12],
      "active_target_count": 1,
      "targets": [
        {"id": 12, "name": "便宜生图池", "platform": "openai", "status": "active"}
      ]
    }
  ],
  "target_groups": [
    {
      "id": 12,
      "name": "便宜生图池",
      "platform": "openai",
      "status": "active",
      "subscription_type": "standard",
      "is_exclusive": false,
      "hidden_from_users": false
    }
  ]
}
```
- `target_groups`: all non-deleted `active` groups where `platform != 'composite'` and `subscription_type == 'standard'`.
- `managed_groups`: all non-deleted groups where `hidden_from_users == true OR managed_by == 'canvas'`.

### 4.2 `GET /api/v1/canvas/service/groups/:id`
Returns a single `ManagedGroup` object for a non-deleted group with `hidden_from_users == true || managed_by == 'canvas'`. Returns `404 GROUP_NOT_FOUND` otherwise.

### 4.3 `PUT /api/v1/canvas/service/groups`
Idempotent upsert of a Canvas-managed hidden composite group by `external_key`.
Request body:
```json
{
  "external_key": "studio:default:img-cheap",
  "name": "Canvas · 生图便宜渠道",
  "description": "Managed by AIGCDO Studio",
  "target_group_id": 12,
  "enabled": true
}
```
Rules:
- `external_key`: required, `^[A-Za-z0-9:._-]{1,128}$`.
- `name`: required, 1–100 chars. If another unrelated group holds `name`, return `409 GROUP_NAME_CONFLICT`.
- `target_group_id`: required, positive int, must reference a non-deleted `active` group with `platform != 'composite'` and `subscription_type == 'standard'` (else `400 INVALID_TARGET_GROUP` or `404 TARGET_GROUP_NOT_FOUND`).
- `enabled`: optional bool (default `true` on create).
- On create: sets `platform = 'composite'`, `subscription_type = 'standard'`, `hidden_from_users = true`, `managed_by = 'canvas'`, `external_key`, `dynamic_rate_billing_enabled = true`, `is_exclusive = false`, `rate_multiplier = 1.0`, `status = 'active'|'inactive'`, and binds single `CompositeGroupTarget(target_group_id, priority=100, enabled=true)`.
- On update: updates `name`, `description`, `status` (when `enabled != nil`), enforces `hidden_from_users = true`, `dynamic_rate_billing_enabled = true`, and reconciles `composite_group_targets` so only `target_group_id` is active.
- Response: single `ManagedGroup` object.

### 4.4 `POST /api/v1/canvas/service/keys/ensure`
Idempotently ensures a personal `source = "canvas"` managed key for `(user_id, group_id)`.
Request body:
```json
{
  "user_id": 42,
  "group_id": 108,
  "name": "aigcdo-108-0123456789abcdef",
  "custom_key": "sk-<64 hex chars>"
}
```
Rules:
- Validates `user_id > 0` and user is `active` (else `403 USER_INACTIVE` / `404 USER_NOT_FOUND`).
- Validates `group_id > 0`, group exists, `status == "active"`, and group is Canvas-eligible (`hidden_from_users == true || managed_by == "canvas"` or matches `canvas.login_group_id` / `canvas.fallback_group_id`). Disabled -> `403 GROUP_DISABLED`; ineligible -> `403 GROUP_NOT_ALLOWED`.
- If an active `source = "canvas"` key already exists for `(user_id, group_id, name)`: returns it idempotently without modifying or creating a duplicate.
- Otherwise creates `APIKey` with `source = "canvas"`, `status = "active"`, `key = custom_key`.
- **Exempt** from `MaxActivePerUser` and `MaxPerUserPerHour`.
- Response:
  ```json
  {
    "id": 901,
    "user_id": 42,
    "name": "aigcdo-108-0123456789abcdef",
    "key": "sk-...",
    "group_id": 108,
    "status": "active",
    "source": "canvas"
  }
  ```

### 4.5 `GET /api/v1/canvas/service/keys/:id`
Query params: `user_id` (required positive int).
Returns live status of one `source = "canvas"` key belonging to `user_id` (404 if missing, deleted, wrong owner, or `source != "canvas"`):
```json
{
  "id": 901,
  "user_id": 42,
  "name": "aigcdo-108-0123456789abcdef",
  "key": "sk-...",
  "group_id": 108,
  "status": "active",
  "source": "canvas",
  "user_active": true,
  "group_status": "active",
  "group_eligible": true
}
```

### 4.6 `POST /api/v1/canvas/service/team-keys/ensure`
Idempotently ensures a team payment `source = "canvas"` key for `(user_id, team_id, group_id)`.
Request body:
```json
{
  "user_id": 42,
  "team_id": 7,
  "group_id": 108,
  "name": "aigcdo-team-7-108-0123456789abcdef",
  "regenerate": false
}
```
Rules:
- Checks team exists & active (`403 TEAM_DISABLED`), `team_payment_enabled == true` (`403 TEAM_PAYMENT_DISABLED`), user is active team member (`403 TEAM_NOT_MEMBER`), and `group_id` is active, `subscription_type == "standard"`, and Canvas-eligible (`403 GROUP_NOT_ALLOWED` / `GROUP_DISABLED`).
- If an active `source = "canvas"` key already exists for `(user_id, team_id, group_id, name)`:
  - When `regenerate == false`: returns metadata (`key` omitted/null since stored hashed), does NOT rotate.
  - When `regenerate == true`: rotates credential (for `uncertain` recovery only) and returns fresh `key`.
- Otherwise creates a new team payment key (`source = "canvas"`, prefix `sk-team-pay.`) **exempt** from `team.max_api_keys` and returns it with raw `key`.
- Response:
  ```json
  {
    "id": 955,
    "user_id": 42,
    "team_id": 7,
    "group_id": 108,
    "name": "aigcdo-team-7-108-0123456789abcdef",
    "status": "active",
    "source": "canvas",
    "key_prefix": "sk-team-pay.xxxx",
    "key": "sk-team-pay....-t",
    "expires_at": null
  }
  ```

### 4.7 `GET /api/v1/canvas/service/team-keys/:id`
Query params: `team_id`, `user_id` (both required).
Returns live status of one `source = "canvas"` team payment key (404 if missing/deleted/wrong owner/team/source):
```json
{
  "id": 955,
  "user_id": 42,
  "team_id": 7,
  "group_id": 108,
  "name": "aigcdo-team-7-108-0123456789abcdef",
  "status": "active",
  "source": "canvas",
  "key_prefix": "sk-team-pay.xxxx",
  "expires_at": null,
  "team_active": true,
  "team_payment_enabled": true,
  "member_active": true,
  "group_status": "active",
  "group_eligible": true
}
```

---

## 5. User-Facing Filtering & Gateway Auth Guarantees (Sub2API)

1. **Block user JWT access to hidden groups**: `POST /api/v1/keys`, `PUT /api/v1/keys/:id`, `POST /api/v1/teams/:id/api-keys`, `PUT /api/v1/teams/:id/api-keys/:key_id` reject `group.HiddenFromUsers == true` with `403 GROUP_NOT_ALLOWED`.
2. **Hide hidden groups from user lists**: `GET /api/v1/groups/available`, `GET /api/v1/groups/rates`, and `GetUserGroupVisibility` exclude `hidden_from_users == true`.
3. **Hide managed keys from user lists & mutations**: `GET /api/v1/keys`, `GET /api/v1/keys/:id`, `PUT/DELETE /api/v1/keys/:id`, `GET /api/v1/teams/:id/api-keys`, `PUT/DELETE /api/v1/teams/:id/api-keys/:key_id` exclude/hide `source == "canvas"` (returning 404 on direct user mutation/read). Admin endpoints retain full visibility.
4. **Quota exemption**:
   - Personal `CountByUserID` for `MaxActivePerUser` and hourly counter `MaxPerUserPerHour` exclude `source == "canvas"`.
   - Team `MaxAPIKeys` count excludes `source == "canvas"`.
5. **Model Plaza (`GET /api/v1/model-plaza`)**:
   - Anonymous and user-JWT calls exclude `hidden_from_users == true`.
   - Calls authenticated with a valid `APIKey` whose `source == "canvas"` (personal or team) bypass the `hidden_from_users` exclusion ONLY for `*apiKey.GroupID` and return that single bound group's pricing & upstream status.
6. **Usage & Team Usage**:
   - Usage totals and logs remain intact for billing reconciliation.
   - Hidden groups have their `group_name` redacted to `"Studio"` (and hidden `group_id` redacted / rejected as user query filters); user `?api_key_id=` filter rejects `source == "canvas"` keys.
7. **Task Logs (`/api/v1/task-logs*`)**:
   - Remain accessible to the submitting user / team owner regardless of `hidden_from_users` so cross-session media recovery continues to work.
8. **Gateway Inference Middleware (`api_key_auth.go`)**:
   - `validateAPIKeyGroupAllowed`: allows `apiKey.Source == "canvas"` when `apiKey.Group` is Canvas-eligible (`hidden_from_users || managed_by == "canvas"`).
   - `abortIfAPIKeyGroupUnavailable`: when `group` is disabled (`!group.IsActive()`, not deleted), still allows read-only in-flight task poll/content requests (`IsCanvasVideoParentRead`, `isAsyncImageTaskRead`, and GET video status/content routes `/v1/videos/:id`, `/v1/videos/:id/content`, `/v1/video/generations/:id`, `/v1/video/generations/:id/content`), while continuing to block new submissions with `403 GROUP_DISABLED`.

---

## 6. Studio (`aigcdo_canvas`) Contract Commitments

- Group card schema adds: `sub2apiGroupId: int | null`, `sub2apiGroupManaged: bool`, `sub2apiTargetGroupId: int | null`, `isDefaultCompatGroup: bool`.
- Media catalog composite ID: `catalogId = "grp:<card_id>:<requestPattern>"` (preserving `apiModel = requestPattern`, `gatewayModel = upstreamModel`, `gatewayGroupId = card_id`, `sub2apiGroupId = <int | null>`).
- Legacy bare `model` submissions: single match resolves automatically; multi-match resolves to the card marked `isDefaultCompatGroup` (or legacy default group) and surfaces a clear compatibility warning; in-flight legacy tasks strictly keep their original `gateway_key_id` & `group_id`.
- Personal key SQLite table upgrades primary key to `(user_id, gateway_id, group_id)` with `source` (`'user'` | `'canvas'`) and one-shot idempotent migration from legacy `application-keys.db` + `strategy-application-keys.db`.
- Team payment removes single-group lock on `AigcdoTeamPayment`; missing/unavailable group key fails explicitly and never falls back to personal balance.
- `resolve()` keeps returning single `RequestCredential`; `resolve_task_keyring()` adds per-group keyring; Hermes keeps `per_turn_required` per-turn credentials without broadcasting the full keyring.
