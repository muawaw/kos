# Master Prompt for Coding Agent (Build Blueprint)

Copy and paste the prompt below directly to your coding agent (Cursor, Claude Code, Windsurf, etc.) along with the three Markdown files above:

---

```text
Build a production-ready, ultra-lightweight Progressive Web App (PWA) for Kosan Room & Dynamic QRIS Management based on the attached `01_BRD.md`, `02_TECH_ARCHITECTURE.md`, and `03_UI_UX_COPYWRITING.md`.

### Strict Technical Constraints:
1. **Stack:** Go (Golang 1.22+) backend using standard `net/http` + `html/template`, SQLite (WAL mode) for relational payment/analytics logs, and flat JSON files (`data/admins.json`, `data/tenants.json`) for admin credentials and tenant phone hashes.
2. **Memory Budget:** Must run smoothly under 50MB RAM on a 1GB RAM Ubuntu VPS. Do NOT use heavy JS frameworks (no React/Next.js/Node runtime). Use embedded HTML templates, clean responsive CSS (Tailwind standalone CLI or lightweight custom CSS), and minimal vanilla JS.
3. **UU PDP & Security Rules:**
   - NEVER store raw tenant phone numbers, KTP, or names in SQLite or JSON.
   - Normalize tenant phone numbers (`08...` -> `628...`) and store ONLY `HMAC-SHA256` hashes in `data/tenants.json` using `APP_HMAC_SECRET` from `.env`.
   - Hash admin passwords (max 2 users) using `Argon2id` in `data/admins.json`.
   - Use HTTP-only, SameSite=Strict session cookies for `/atur` admin routes.
   - Add IP-based rate limiting on `POST /api/bayar/:room/qris` to prevent brute-forcing phone numbers.
4. **Payment Gateway Integration:**
   - Implement a clean `PaymentGateway` interface in Go with concrete adapters for **Midtrans Core API (QRIS)** and **Xendit QR Codes API**, selectable via `PAYMENT_PROVIDER=midtrans|xendit` in `.env`.
   - Include full webhook signature verification on `POST /api/webhook/gateway`.
   - Automatically calculate `days_delta` (paid date minus due date) upon settlement for early/late payment analytics.
5. **UI/UX & Copywriting:**
   - All user-facing text MUST strictly use the casual, daily Indonesian copy specified in `03_UI_UX_COPYWRITING.md`.
   - Do NOT put payment buttons on the main `/` view; `/bayar/:room` must only be accessible via direct URL (from printed door QR stickers).
   - Include a downloadable/printable QR sticker generator page inside `/atur/print-qr` that generates printable door stickers pointing to `https://<DOMAIN>/bayar/<room_number>`.

### Deliverables to Generate:
1. Complete Go project structure (`cmd/server/main.go`, `internal/db`, `internal/vault`, `internal/gateway`, `internal/handlers`, `web/templates`, `web/static`).
2. CLI initialization flag (`./kosan --init-admin`) to generate `data/admins.json` and seed initial rooms.
3. `Caddyfile` and `systemd` service unit file (`kosan.service`) for one-command deployment on an Ubuntu VPS.
4. `README.md` with exact VPS deployment steps and Midtrans/Xendit sandbox testing instructions.
```