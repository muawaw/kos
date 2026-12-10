# Session State

- **Last updated**: 2026-12-10 16:44 WIB
- **Strictness profile**: moderate | **Auto-update**: true
- **Context load**: unknown
- **Current focus**: Unified `PublicBaseURL()` LAN IP dev fallback across all outbound WhatsApp links (kwitansi, verify, rejected re-upload, D-3 reminder), switched kwitansi print watermark to zero-PII 8-hex HMAC code (`LUNAS · XXXX-XXXX`), and confirmed no admin fee is parsed by OCR so omitted from kwitansi PDF.

- **Active Files in Scope**:
  - `internal/handlers/kwitansi.go`, `internal/handlers/kwitansi_test.go`, `internal/handlers/kwitansi_custom_test.go`, `internal/handlers/verifikasi_guard_test.go`, `internal/notify/d3_reminder_custom_test.go`
  - `internal/db/sqlite.go`, `internal/db/proofs.go`, `internal/notify/fonnte.go`, `internal/handlers/routes.go`, `internal/handlers/handlers.go`, `internal/handlers/manage.go`, `internal/handlers/proofs.go`, `cmd/server/main.go`
  - `web/templates/kwitansi.html`, `web/templates/admin_verifikasi.html`, `web/templates/admin_dashboard.html`, `web/templates/layout.html`, `web/static/app.css`, `web/static/app.js`
  - `internal/db/cashflow.go`, `internal/db/cashflow_test.go`, `internal/handlers/cashflow.go`, `web/templates/admin_cashflow.html`

- `web/templates/index.html`, `internal/handlers/manage.go`
- `internal/db/roles.go`, `internal/db/users.go`, `internal/db/sqlite.go`, `internal/db/banks.go`, `internal/db/proofs.go`
- `internal/vault/vault.go`, `internal/vault/crypto.go`
- `internal/notify/fonnte.go`, `internal/notify/fonnte_test.go`, `cmd/server/main.go`, `.env.example`
- `internal/handlers/routes.go`, `internal/handlers/handlers.go`, `internal/handlers/proofs.go`, `internal/handlers/roles.go`
- `web/templates/admin_login.html`, `web/templates/admin_places.html`, `web/templates/admin_dashboard.html`, `web/templates/admin_bank.html`, `web/templates/admin_verifikasi.html`, `web/templates/admin_notifikasi.html`, `web/templates/admin_users.html`, `web/templates/layout.html`
- `web/static/app.js`, `web/static/app.css`
- `README.md`, `vps_notes.md`, `Dockerfile`, `deploy/deploy_vps.sh`, `.github/workflows/deploy.yml`, `.gitignore`

## Completed and Verified Work

- **Task 1 (Login-first `/`)**: `GET /` renders `admin_login.html` when unauthenticated and `index.html` when authenticated; `GET /login` and `POST /login` added; `GET /atur` redirects `303 -> /` when logged out; session enforces 30m idle sliding TTL + 12h absolute cap; public QR payment routes (`/{place}/bayar/{room}`, `/api/verify`, `/api/payment/...`, `/api/webhook/...`) remain accessible.
- **Task 2 (Index-Dashboard Sync)**: `handleIndex` and `handleAdminPage` share `ListRoomStatuses` (now including `PendingProofCount` and `PaidAt`), `Summary`, scoped `Places` (`CanAccessPlace`), `?place=` link preservation across index/dashboard/verifikasi, and `NoPlace` fallback preventing stale `users.place_slug` redirect loops; removed hardcoded `"tempat-1"` fallbacks.
- **Task 3 (Full CRUD)**: Added atomic Place slug rename (`UpdatePlace` + `vault.RenamePlace`) and Delete Place (`DeletePlace` + `vault.DeletePlace`), Edit Room (`UpdateRoom` + `vault.RenameRoom`), Edit Tenant without vacating (`UpdateTenant`), Edit Bank (`UpdateBankAccount`, auto-activating next bank on delete), Manual Invoice PAID/UNPAID toggle (`SetRoomInvoiceStatus`), Delete Payment Proof (`DeletePaymentProof`), reject notes, and self-service password change for all authenticated users (`/api/atur/password`).
- **Task 4 (Hierarchical RBAC Roles)**: Added `roles` table seeding 4 hierarchical system roles (`Super Admin` 100 locked > `Admin User` 75 > `PIC` 50 > `Normal User` 25) plus custom roles (tier 1-99). Super Admin can dynamically edit all roles except `super_admin` and CRUD custom roles; `CanManageTier` blocks lower/equal tiers from editing higher/equal tiers on both users and roles.
- **Bank Account Reveal**: Added role-gated (`super_admin` and `admin_user` only) decrypted bank account reveal behind a 2-minute HMAC-signed math captcha (`/api/atur/bank/challenge`, `/api/atur/bank/reveal`) with auto-hide after 30s or dialog close.
- **CI Auto-Deploy**: Sanitized `deploy/deploy_vps.sh` for CI, removed it from `.gitignore`, and added `.github/workflows/deploy.yml` (`go test` + SSH deploy on push to `main`).
- **Fonnte WhatsApp Notifications**: Added AES-256-GCM `PhoneEnc` to `vault.TenantAssignment` (decrypted in memory only; legacy tenants without `PhoneEnc` skipped gracefully), zero-dep `internal/notify/fonnte.go` client (`FONNTE_TOKEN`, 10s timeout, async sends), `notification_logs` deduplication table (`due_d3`, `paid_receipt`), daily 09:00 WIB D-3 reminder scheduler in `cmd/server/main.go`, and payment-success/rejection WhatsApp triggers across Midtrans webhook, proof approve/reject, OCR auto-approve, and admin manual PAID toggle.
- **Hardening, Error Handling & Low-Volume Logging**: Added panic recovery + stdout-only `withLoggingAndRecovery` middleware (logs only 5xx, 401/403/429, and state-changing API/auth calls to `journalctl`; skips static/polling GETs; zero disk log files), capped VPS `journald` to 50MB / 7 days in `deploy/setup_vps.sh`, added console-only API/global error logging + friendly HTTP error mapping in `app.js`, fixed Midtrans `order_id` space sanitization, auto-repaired legacy `payment_proofs` FK (`invoices_old`), added sandbox QR URL helper, Rupiah live thousand-separator inputs, and proof image lightbox modal with Close button.
- **OCR Strict Validation, Delayed Non-QRIS Receipts & Admin Transaction Alerts**: Hardened `internal/ocr/ocr.go` to validate Bank Name, Bank Account, Recipient Name (against active DB bank account), Indonesian bank/e-wallet receipt structure (anti-Notes-spoofing), exact amount, success status, and 24h timestamp window; auto-rejects transfers to wrong accounts (sends WA rejection), routes cut bank/long-name/amount/age cases to manual review (alerts admins), and auto-approves only full strict matches with 10–30 min delayed WA receipts so QRIS stays realtime; added `/atur/notifikasi` (`admin_notify_phones`) so all active admin/owner numbers receive immediate WhatsApp alerts on every transaction outcome (paid/LUNAS with bank-history check reminder, rejected/failed, and pending manual verification), deduplicated via `notification_logs`.
- **Public Release Prep & Bilingual Docs**: Audited repo for secrets, sanitized personal domain references, updated `Dockerfile` (defaults + `HEALTHCHECK`), wired optional bootstrap GitHub Secrets in `deploy/deploy_vps.sh` and `.github/workflows/deploy.yml`, and rewrote `README.md` and `vps_notes.md` in Bahasa Indonesia + English (including security/UU PDP disclaimer and author note). Pushed to `origin/main` (`ce51bc9`, `b8259d1`).
- **Tanggal Masuk & Flat-30 Prorate Billing**: Added `rooms.check_in_date`, `db.CalculateProrate` (`(monthlyPrice / 30) * daysUntilDue` for first month < 30 days), Tanggal Masuk inputs in Assign/Edit Tenant modals (`admin_dashboard.html`), and daily-rate prorate notice on `/<place>/bayar/<room>` (`bayar.html`).
- **Cashflow Recap & Accounting Journal (`/atur/keuangan`)**: Added `cashflow_entries` table (`internal/db/cashflow.go`) with automatic injection of paid invoices (`MarkInvoicePaid` + idempotent backfill), manual IN/OUT CRUD for commitment fees and operational costs, location/month/kind filters + all-location aggregation, gated to `admin_user` and `super_admin` (`internal/handlers/cashflow.go`, `web/templates/admin_cashflow.html`).
- **Searchable Location Picker on Print QR**: Replaced location pill bar in `web/templates/print_qr.html` with a mobile-friendly searchable dropdown (`#qr-place-search` + `#qr-place-select`).
- **Mobile-First PWA Header & Dropdown Polish**: Shortened all `<header>` `<h1>` titles to 1–2 words and removed verbose header subtitles across all templates (`admin_bank.html`, `admin_cashflow.html`, `admin_login.html`, `admin_notifikasi.html`, `admin_places.html`, `admin_users.html`, `admin_verifikasi.html`, `print_qr.html`, `index.html`); moved single-button searchable location dropdown (`[data-place-dropdown]`) into `<main>` on `print_qr.html` and `admin_verifikasi.html`; fixed `dialog-cashflow` close binding and added clickable 3-card cashflow summary dashboard (`Kas Masuk`, `Kas Keluar`, `Saldo`). Pushed to `origin/main` (`6b50c71`, `c52f70c`).
- **Expiring Client-Side PDF Kwitansi & Inline Invoice Checker**: Added stateless 7-day HMAC-SHA256 signed `GET /kwitansi/{invoice_id}` (dispatched pre-mux in `routes.go` to avoid Go 1.22 wildcard conflict with `GET /{place}/bayar`), appended signed kwitansi link to Fonnte `LUNAS` receipt message when `DOMAIN` is configured, derived `Metode Bayar` from approved `payment_proofs` / `gateway_ref_id` without schema changes, added `web/templates/kwitansi.html` with `window.print()`, `.no-print` controls, and print-only diagonal `.print-watermark`, and added inline `Cek Nomor Invoice` card + `GET /api/atur/invoice-check` (place-scoped, strict 2-state `{match}` response) on `/atur/verifikasi`.
- **Manual Paid Guard, Dev LAN Kwitansi URL, Notification Reset & Verifikasi Month/Pagination**: Fixed `SetRoomInvoiceStatus` to clear `paid_receipt`/`admin_paid` from `notification_logs` on `UNPAID` revert; fixed `GetPaidReceipt` so `gateway_ref_id = 'manual'` shows `Konfirmasi Admin`; added dev-mode LAN IPv4 fallback (`http://<LAN_IP>:<port>/kwitansi/...`) in `kwitansiBaseURL` when `APP_DOMAIN` is a placeholder/loopback; blocked `POST /api/atur/invoice/status` (`PAID`) with `409 Conflict` when a pending proof exists (`HasPendingRoomProof`) and replaced `Tandai Lunas` with `Cek Verifikasi (N)` in `admin_dashboard.html`; added SQL `LIMIT`/`OFFSET` pagination (10/page) and WIB month filter (`<input type="month">` + `Semua Bulan`) to `/atur/verifikasi`; added custom D-3 reminder and kwitansi tests.
- **Verification**: `go test -count=1 ./...` passes across all 7 packages (`db`, `gateway`, `handlers`, `notify`, `ocr`, `storage`, `vault`) and `go build ./...` passes.

## Architecture Notes & Guardrails

- Never commit `.env`, `.env.deploy`, `deploy/deploy_vps.sh`, SSH keys (`deploy/PK_SSH_VPS`, `deploy/SSH_VPS.pub`), or `data/` (all gitignored).
- Payment verification stays strictly `place + room + HMAC-SHA256(phone)`; no raw tenant phone numbers or PII in SQLite or logs.
- Renaming a place slug migrates SQLite rows and `data/tenants.json` vault keys atomically, but previously printed QR stickers pointing to `/{old-slug}/bayar/{room}` will need reprinting.
- On VPS, `EnvironmentFile=/opt/kosan/.env` overrides `Environment=` in `kosan.service`. Use `~/.ssh/id_ed25519` (`-o IdentitiesOnly=yes`) for VPS SSH.

## Active Blockers or Open Questions

- Midtrans account activation still pending: `/opt/kosan/.env` still has `PAYMENT_IS_PRODUCTION=false` and placeholder `MIDTRANS_SERVER_KEY`.

## Exact Next Step

1. Ready for next feature or bugfix task.
2. Once Midtrans is approved, set `PAYMENT_IS_PRODUCTION=true` and real `MIDTRANS_SERVER_KEY` in `/opt/kosan/.env`, then `sudo systemctl restart kosan`.
