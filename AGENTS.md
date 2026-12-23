# Repository Guidelines

## Project Structure

- The Go API starts in `backend/cmd/server`. Under `backend/internal/`, keep HTTP handling in `handler/`, business logic in `service/`, and data access in `repository/`.
- Edit Ent schemas in `backend/ent/schema/` and put SQL migrations in `backend/migrations/`. After schema changes, run `make -C backend generate` and include regenerated Ent and Wire files in your commit.
- The Vue 3 app lives in `frontend/src/`. Use `views/` for pages, `components/` for reusable UI, `api/` for clients, and `assets/` for bundled resources. Put static files served unchanged in `frontend/public/`.

## Build and Local Development

Match CI with Go 1.27.2, Node.js 20, and pnpm 9. Start PostgreSQL and Redis. Use `deploy/config.example.yaml` as a template for `backend/config.yaml`. Keep local credentials out of Git.

Run these commands from the repository root. Start the two development servers in separate terminals.

- `pnpm --dir frontend install --frozen-lockfile` installs locked dependencies.
- `(cd backend && go run ./cmd/server)` starts the API.
- `pnpm --dir frontend dev` starts Vite.
- `make build` compiles the Go server and builds the frontend separately.

## Coding Style and Naming

Format Go with `gofmt` using tabs for indentation. Use mixedCase for private names and PascalCase for exported names. Run `golangci-lint run ./...` from `backend/`.

Use two spaces in Vue and TypeScript. Name components in PascalCase and composables like `useModelWhitelist.ts`. Run `pnpm --dir frontend lint:check` to check ESLint rules without editing files.

## Testing

- Place Go `*_test.go` files beside the code they test. Name test functions `TestXxx`. Run `make -C backend test-unit test-integration` for both CI suites.
- Put Vitest specs in nearby `__tests__/` directories as `*.spec.ts`. `make test-frontend` runs lint, type checks, and critical specs. Run `pnpm --dir frontend test:coverage` for the full suite. The coverage target is 80% each for statements, branches, functions, and lines.

## Commits and Pull Requests

Follow recent commit subjects such as `fix(images): support large Gemini image results`. Use a short imperative summary and a relevant scope.

Explain the change and how you tested it. Link related issues and include screenshots for visible UI changes. Commit `frontend/pnpm-lock.yaml` with dependency updates. Follow the CLA bot’s instructions to sign once before merge.

## Production hot updates

Use this sequence for an application-only Docker hot update.

1. Fetch the requested commit and verify it with `git show`. Keep the worktree clean before building.
2. Record the running image, `/app/data` mount, and hashes for `/opt/apps/sub2api/deploy/.env` and `/opt/apps/sub2api/deploy/data/config.yaml`.
3. Build a uniquely tagged image such as `sub2api-local:main-<commit>`, transfer it to production with `docker save` and `docker load`, and create a timestamped Compose image override under `/opt/apps/sub2api/deploy/backups/`.
4. Run Compose with `docker-compose.local.yml` plus that override and recreate only `sub2api`. Keep PostgreSQL, Redis, `/app/data`, `.env`, and `data/config.yaml` unchanged.
5. Verify the application is healthy, the image tag is the requested commit, the only application mount remains `/app/data`, and the configuration hashes match the pre-update values.
6. If health or validation fails, use the previous timestamped image override and image to recreate `sub2api`, then verify health before any cleanup.
7. After a successful update, retain only the newest deployment backup. On the production host, remove old `sub2api-local` application images and run `docker builder prune -af` plus `docker image prune -f` to clear build cache and dangling images. Never remove the running image or newest rollback backup. Never run `docker compose down -v`, `docker volume rm`, `docker volume prune`, or any command that deletes data volumes, `/opt/apps/sub2api/deploy/data`, `.env`, or `data/config.yaml`.
