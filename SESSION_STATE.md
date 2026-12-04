# Session State

- **Last updated**: 2026-12-04 13:10 WIB
- **Strictness profile**: moderate | **Auto-update**: true
- **Context load**: unknown
- **Current focus**: Login-first `/` entry, index-dashboard data sync, full CRUD (including place slug rename/delete), and hierarchical RBAC roles — all implemented and passing `go test ./...` locally, ready for commit and VPS deploy.

## Active Files in Scope

- `internal/db/roles.go`, `internal/db/users.go`, `internal/db/sqlite.go`, `internal/db/banks.go`, `internal/db/proofs.go`
- `internal/vault/vault.go`
- `internal/handlers/routes.go`, `internal/handlers/handlers.go`, `internal/handlers/manage.go`, `internal/handlers/proofs.go`, `internal/handlers/roles.go`
- `web/templates/admin_login.html`, `web/templates/index.html`, `web/templates/admin_places.html`, `web/templates/admin_dashboard.html`, `web/templates/admin_bank.html`, `web/templates/admin_verifikasi.html`, `web/templates/admin_users.html`, `web/templates/layout.html`
- `web/static/app.js`, `web/static/app.css`
- `deploy/deploy_vps.sh`, `.github/workflows/deploy.yml`, `.gitignore`

## Completed and Verified Work

- **Task 1 (Login-first `/`)**: `GET /` renders `admin_login.html` when unauthenticated and `index.html` when authenticated; `GET /login` and `POST /login` added; `GET /atur` redirects `303 -> /` when logged out; session enforces 30m idle sliding TTL + 12h absolute cap; public QR payment routes (`/{place}/bayar/{room}`, `/api/verify`, `/api/payment/...`, `/api/webhook/...`) remain accessible.
- **Task 2 (Index-Dashboard Sync)**: `handleIndex` and `handleAdminPage` share `ListRoomStatuses` (now including `PendingProofCount` and `PaidAt`), `Summary`, scoped `Places` (`CanAccessPlace`), `?place=` link preservation across index/dashboard/verifikasi, and `NoPlace` fallback preventing stale `users.place_slug` redirect loops; removed hardcoded `"tempat-1"` fallbacks.
- **Task 3 (Full CRUD)**: Added atomic Place slug rename (`UpdatePlace` + `vault.RenamePlace`) and Delete Place (`DeletePlace` + `vault.DeletePlace`), Edit Room (`UpdateRoom` + `vault.RenameRoom`), Edit Tenant without vacating (`UpdateTenant`), Edit Bank (`UpdateBankAccount`, auto-activating next bank on delete), Manual Invoice PAID/UNPAID toggle (`SetRoomInvoiceStatus`), Delete Payment Proof (`DeletePaymentProof`), reject notes, and self-service password change for all authenticated users (`/api/atur/password`).
- **Task 4 (Hierarchical RBAC Roles)**: Added `roles` table seeding 4 hierarchical system roles (`Super Admin` 100 locked > `Admin User` 75 > `PIC` 50 > `Normal User` 25) plus custom roles (tier 1-99). Super Admin can dynamically edit all roles except `super_admin` and CRUD custom roles; `CanManageTier` blocks lower/equal tiers from editing higher/equal tiers on both users and roles.
- **Verification**: `go test -count=1 -v ./...` passes (17/17 tests across 6 packages), `go build ./...` passes, `node --check web/static/app.js` passes, 0 em dashes in templates/static.

## Architecture Notes & Guardrails

- Never commit `.env`, `.env.deploy`, `deploy/deploy_vps.sh`, SSH keys (`deploy/PK_SSH_VPS`, `deploy/SSH_VPS.pub`), or `data/` (all gitignored).
- Payment verification stays strictly `place + room + HMAC-SHA256(phone)`; no raw tenant phone numbers or PII in SQLite or logs.
- Renaming a place slug migrates SQLite rows and `data/tenants.json` vault keys atomically, but previously printed QR stickers pointing to `/{old-slug}/bayar/{room}` will need reprinting.
- On VPS, `EnvironmentFile=/opt/kosan/.env` overrides `Environment=` in `kosan.service`. Use `~/.ssh/id_ed25519` (`-o IdentitiesOnly=yes`) for VPS SSH.

## Active Blockers or Open Questions

- Midtrans account activation still pending: `/opt/kosan/.env` still has `PAYMENT_IS_PRODUCTION=false` and placeholder `MIDTRANS_SERVER_KEY`.
- Changes are local and uncommitted; not yet deployed to VPS (`https://kosanku.duckdns.org/`).

## Exact Next Step

1. Review `git status` / `git diff` in `kosan/`, commit and push, then deploy to VPS via `bash deploy/deploy_vps.sh`.
2. Smoke-test login on `https://kosanku.duckdns.org/`, place slug rename/delete, and role hierarchy in browser.
3. Once Midtrans is approved, set `PAYMENT_IS_PRODUCTION=true` and real `MIDTRANS_SERVER_KEY` in `/opt/kosan/.env`, then `sudo systemctl restart kosan`.
