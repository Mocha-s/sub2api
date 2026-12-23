# Deployment memory

## Sub2API application-only hot updates

The safe production path is an image replacement with a Compose override. It does not require database migrations or changes to user configuration.

1. Fetch and verify the requested Git commit. Record the current image, the `/app/data` bind mount, and hashes for `.env` and `data/config.yaml`.
2. Build `sub2api-local:main-<commit>` locally and transfer it with `docker save` and `docker load`.
3. Create `/opt/apps/sub2api/deploy/backups/main-<commit>-<UTC>/image-override.yml` with only the application image. Recreate only the `sub2api` service with the local Compose file and this override.
4. Check container health, `GET /health`, image tag, mount list, and configuration hashes. PostgreSQL and Redis remain running.
5. If any check fails, recreate the application with the previous backup override. Verify health before deleting anything.
6. Once the update succeeds, retain the newest backup only. On production, remove old `sub2api-local` application images and run `docker builder prune -af` and `docker image prune -f` to clear build cache and dangling images. Keep the running image and newest backup.

Do not touch `/opt/apps/sub2api/deploy/data`, Docker volumes, `.env`, or `data/config.yaml`. Never run `docker compose down -v`, `docker volume rm`, `docker volume prune`, or any command that deletes data volumes or user configuration. Cleanup must never remove the running image or the newest rollback backup.

## 2026-12-23 video reference update

The requested `6d498addb6723982810ecb4156a66516fb23cc96` build required the `bad68477b` MegaAI inline-reference behavior. The final deployment source kept the latest diagnostics changes while forwarding `data:` and HTTP(S) reference values unchanged. The deployment image was tagged `sub2api-local:main-d709f0a0f`. Production remained healthy and the data/configuration hashes were unchanged.
