# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Sub2API is an AI API gateway that distributes upstream LLM subscription quotas (Claude, OpenAI/Codex, Gemini, Antigravity) to end users via platform-issued API keys. The gateway handles auth, billing, account scheduling, rate limiting, and request forwarding, and exposes Claude/OpenAI/Gemini-compatible endpoints so existing clients (Claude Code, Codex CLI, Gemini CLI) can point at it unchanged.

Single-binary deployment: the Go backend embeds the built Vue frontend (`-tags embed`) and serves both API and UI from port 8080.

## Common commands

All commands run from repo root unless noted. Toolchain matches CI: Go from `backend/go.mod` (CI asserts go1.27.2), Node 20, pnpm 9. For local runs copy `deploy/config.example.yaml` to `backend/config.yaml`.

```bash
# Backend tests (run from backend/, or use top-level make)
cd backend && go test -tags=unit ./...           # unit tests
cd backend && go test -tags=integration ./...    # integration tests (needs Postgres + Redis)
cd backend && go test -tags=e2e -v -timeout=300s ./internal/integration/...   # e2e
cd backend && golangci-lint run ./...            # lint (v2.14 in CI)

# Top-level wrappers
make test                    # backend tests + frontend lint/typecheck/critical vitest
make test-backend            # delegates to backend/Makefile
make test-frontend           # eslint check + vue-tsc typecheck + critical vitest specs
make test-frontend-critical  # only the small whitelist of must-pass specs (see Makefile)
make build                   # build backend + frontend
make secret-scan             # python3 tools/secret_scan.py

# Frontend (always pnpm — npm will break CI)
cd frontend && pnpm install
cd frontend && pnpm dev                          # hot-reload dev server
cd frontend && pnpm build                        # outputs to ../backend/internal/web/dist/
cd frontend && pnpm exec vitest run path/to/spec # single spec

# Backend dev server (no embedded frontend, run frontend dev separately)
cd backend && go run ./cmd/server

# Production build with embedded frontend
cd frontend && pnpm build
cd backend && go build -tags embed -o sub2api ./cmd/server
```

## Code generation — MUST re-run after schema or DI changes

Two generators run via `go generate`. CI does not regenerate; committing the generated files is required.

```bash
cd backend
go generate ./ent           # after editing ent/schema/*.go  → regenerates ent/ ORM code
go generate ./cmd/server    # after changing wire.go         → regenerates wire_gen.go
# Equivalent: cd backend && make generate
```

If you add a method to an interface in `service/` or `repository/`, every stub/mock implementing it in `_test.go` files must be updated — search with `grep -r "type.*Stub.*struct" internal/` and `grep -r "type.*Mock.*struct" internal/`. The compiler error is `does not implement interface (missing method XXX)`.

## Architecture

### Layering (backend/internal)

```
handler/    HTTP layer — Gin handlers, request/response shaping, streaming
  ├── gateway_handler.go            Claude-compatible /v1/messages, /v1/responses, etc.
  ├── openai_gateway_handler.go     OpenAI-compatible /v1/chat/completions, /v1/responses
  ├── gemini_v1beta_handler.go      Gemini-native /v1beta/models/*
  └── admin/                        Admin API (account/channel/dashboard/...)
service/    Business logic — account scheduling, billing, OAuth, channel monitor, ...
repository/ Data access — Ent queries, Redis caches, S3/PG backup
domain/     Cross-cutting constants and small value types
config/     Viper-based config loader + per-section structs
server/     Gin engine setup, middleware wiring, route registration
  ├── middleware/  auth (JWT/API key/admin), CORS, CSP, body limit, rate limit
  └── routes/      one file per route group (auth/user/admin/gateway/payment)
payment/    Payment provider registry (EasyPay/Alipay/WeChat/Stripe/Airwallex)
setup/      First-run setup wizard (runs before main server until config exists)
pkg/        Reusable, mostly-provider-agnostic helpers (oauth, httpclient, claude/openai/gemini SDK adapters)
ent/        Generated ORM. ent/schema/ is the source of truth — never edit ent/*.go directly
migrations/ Ordered SQL migrations (NNN_*.sql), applied at startup
```

### Dependency injection (Wire)

`cmd/server/wire.go` declares the providers; `wire_gen.go` is generated. Each layer exports a `ProviderSet` (`config.ProviderSet`, `service.ProviderSet`, etc.) that wire composes into `initializeApplication`. The cleanup function in `wire.go` aggregates every long-running service's `.Stop()` for graceful shutdown — when you add a new background service, it must be added here or it will leak on shutdown.

### Gateway routing (server/routes/gateway.go)

The same `/v1/messages`, `/v1/responses`, `/v1/chat/completions` paths dispatch to either the Anthropic-style handler (`h.Gateway`) or OpenAI-style handler (`h.OpenAIGateway`) based on the calling API key's group platform (`getGroupPlatform(c)`). API keys belong to groups; groups have a platform; the platform decides the upstream protocol.

The platform list lives in `domain/constants.go` + `domain/platforms.go` (each platform's `Gateway` field). Besides anthropic/openai/gemini/antigravity there are: `grok` (own handler branch, including video tasks), OpenAI-compatible CN/aggregator providers (kimi, zhipu, deepseek, minimax, opencode_go, command_code, cline, …) that all go through the OpenAI gateway via `domain.UsesOpenAIGateway`, and `composite` groups, which resolve the request's model to a target platform/group via `service.CompositeRouteResolver`. Video status/content requests carry no model, so composite groups route them by the stored task ID instead. Group-level model allowlists are enforced as route middleware.

Antigravity has dedicated `/antigravity/v1` (Claude) and `/antigravity/v1beta` (Gemini) routes that force `service.PlatformAntigravity` and never mix with regular accounts. Hybrid mode (opt-in per account) also lets antigravity accounts serve the general `/v1` endpoints.

### Account scheduling

`service/account*` files implement multi-account selection: sticky sessions (via `session_id` header — Nginx must have `underscores_in_headers on`), concurrency limits, load factors, expiry handling, OAuth token refresh, and channel-level health monitoring.

### Run modes

- `RUN_MODE=standard` (default) — full SaaS features.
- `RUN_MODE=simple` — hides billing/quota/SaaS UI. In `release` gin mode, you must also set `SIMPLE_MODE_CONFIRM=true` or startup is refused.

### Frontend embedding

`backend/internal/web/embed_on.go` (built with `-tags embed`) loads the Vue dist via `embed.FS`; `embed_off.go` is the no-op stub for `go run`. `web.NewFrontendServer` also injects runtime settings (CSP frame-src origins, etc.) into the HTML at request time and caches it; settings updates invalidate the cache.

### Setup wizard

If config + DB aren't initialized, `setup.NeedsSetup()` triggers a minimal wizard server on the same port instead of the main server. `AutoSetupEnabled()` allows fully-env-driven init for Docker — used by `deploy/docker-entrypoint.sh`.

## Conventions specific to this repo

- **pnpm only.** `pnpm-lock.yaml` must be committed alongside `package.json` — CI runs `pnpm install --frozen-lockfile` and fails on drift.
- **Test build tags.** Most tests use `//go:build unit` or `//go:build integration`. Plain `go test ./...` runs only the un-tagged subset. CI runs both tagged suites separately.
- **Ent generation is hand-committed.** Modifying `ent/schema/*.go` without running `go generate ./ent` and committing the result will leave the build broken.
- **Wire generation is hand-committed.** Same story for `cmd/server/wire_gen.go`.
- **Frontend critical tests.** `Makefile` whitelists a small set of vitest specs that must pass (auth callbacks, payment, profile, admin settings). When changing those views, run `make test-frontend-critical`.
- **`security.url_allowlist`** rejects HTTP URLs by default. Disabling allowlist (`enabled: false`) still requires `allow_insecure_http: true` to use HTTP — see README for the security caveats.
- **Migrations are ordered SQL files**, applied at startup. New migrations must use the next sequential prefix and be idempotent (`IF NOT EXISTS`, `ON CONFLICT DO NOTHING`).

## Reference

- `DEV_GUIDE.md` — local-env setup, common pitfalls (mostly in Chinese; covers Windows-specific gotchas, OpenAI model-mapping batch-edit trap, PR checklist).
- `docs/PAYMENT.md` — payment provider configuration.
- `deploy/config.example.yaml` — full annotated config reference (the canonical list of every `config.yaml` key).

## Production hot-update runbook

The production application runs from a local Docker image and uses a Compose override for image-only updates. Follow this runbook when deploying a requested commit.

- Fetch and verify the exact commit before building. Keep the repository clean.
- Capture the current application image, `/app/data` mount, and SHA-256 hashes for `/opt/apps/sub2api/deploy/.env` and `/opt/apps/sub2api/deploy/data/config.yaml`.
- Build `sub2api-local:main-<commit>`, transfer it with `docker save | gzip | ssh ... docker load`, and write a timestamped override in `/opt/apps/sub2api/deploy/backups/` containing only the new image.
- Run `docker compose -f docker-compose.local.yml -f <override> up -d --force-recreate sub2api`. Do not recreate PostgreSQL or Redis and do not alter the `/app/data` bind mount, `.env`, or `data/config.yaml`.
- Validate the image tag, container health, `/health`, mount list, and unchanged configuration hashes. Keep the previous override and image until validation passes.
- On failure, recreate `sub2api` with the previous override and verify health. Rollback happens before cleanup.
- After success, keep only the newest deployment backup. On the production host, remove old `sub2api-local` application images and run `docker builder prune -af` plus `docker image prune -f` for build cache and dangling images. Keep the running image and newest rollback backup. Never run `docker compose down -v`, `docker volume rm`, `docker volume prune`, or any command that deletes data volumes, `/opt/apps/sub2api/deploy/data`, `.env`, or `data/config.yaml`.
