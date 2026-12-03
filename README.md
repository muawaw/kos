# Kosan QRIS Billing & Monitoring PWA

Lightweight Go + SQLite (WAL) + flat JSON vault Progressive Web App for kosan room occupancy and Dynamic QRIS rent collection (Midtrans / Xendit). Built to run under 50 MB RAM on a 1 GB Ubuntu VPS with zero raw tenant PII stored on disk.

## Project Structure

- `cmd/server/main.go`: HTTP server, `.env` loader, `--init-admin` CLI initializer.
- `internal/db`: SQLite WAL schema, rooms/invoices queries, `days_delta` calculation.
- `internal/vault`: Flat JSON stores (`data/admins.json` with Argon2id, `data/tenants.json` with HMAC-SHA256) and Indonesian phone normalization (`08...` -> `628...`).
- `internal/gateway`: `PaymentGateway` interface with Midtrans Core API (QRIS) and Xendit QR Codes API adapters + webhook verification.
- `internal/handlers`: `net/http` routes, HMAC-signed `HttpOnly` `SameSite=Strict` admin sessions, per-IP rate limiter, QR PNG generator.
- `web/templates`, `web/static`: Embedded HTML templates, mobile-first CSS, vanilla JS, PWA manifest, and Service Worker.

## Local Quickstart

```bash
cp .env.example .env
# Edit .env and set APP_HMAC_SECRET and sandbox gateway keys

go build -o kosan ./cmd/server
./kosan --init-admin --admin-user owner --admin-pass "ganti-sandi-kuat"
./kosan
```

Open:
- `http://localhost:8080/` — Public room status view
- `http://localhost:8080/atur` — Admin login & room config
- `http://localhost:8080/atur/print-qr` — Printable door QR stickers (requires admin login)
- `http://localhost:8080/bayar/101` — Direct tenant payment page

## Ubuntu VPS Deployment (1 GB RAM)

1. Build static Linux binary:
   ```bash
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o kosan ./cmd/server
   ```
2. Copy files to `/opt/kosan`:
   ```bash
   sudo mkdir -p /opt/kosan/data
   sudo cp kosan .env.example /opt/kosan/
   sudo cp /opt/kosan/.env.example /opt/kosan/.env
   sudo nano /opt/kosan/.env
   ```
   Set `APP_ENV=production`, `APP_DOMAIN=kos.domainkamu.com`, `APP_HMAC_SECRET=$(openssl rand -hex 32)`, and your Midtrans/Xendit keys.
3. Initialize admin accounts and seed rooms:
   ```bash
   cd /opt/kosan
   sudo ./kosan --init-admin --admin-user owner --admin-pass "sandi-owner" --pic-user pic_kos --pic-pass "sandi-pic"
   sudo chown -R www-data:www-data /opt/kosan
   sudo chmod 600 /opt/kosan/.env /opt/kosan/data/admins.json /opt/kosan/data/tenants.json
   ```
4. Install `systemd` service:
   ```bash
   sudo cp kosan.service /etc/systemd/system/kosan.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now kosan
   sudo systemctl status kosan
   ```
5. Configure Caddy (automatic HTTPS):
   Replace `kos.example.com` in `Caddyfile` with your domain, copy to `/etc/caddy/Caddyfile`, and reload:
   ```bash
   sudo cp Caddyfile /etc/caddy/Caddyfile
   sudo systemctl reload caddy
   ```

## Midtrans & Xendit Sandbox Testing

### Midtrans Sandbox
1. Set `PAYMENT_PROVIDER=midtrans`, `PAYMENT_IS_PRODUCTION=false`, and `MIDTRANS_SERVER_KEY=SB-Mid-server-...` in `.env`.
2. In Midtrans Sandbox Dashboard -> Settings -> Configuration, set Payment Notification URL to `https://<APP_DOMAIN>/api/webhook/gateway`.
3. Assign a room in `/atur`, open `/bayar/<room>`, submit the registered phone number, and pay the generated QRIS using the Midtrans QRIS Simulator.

### Xendit Sandbox
1. Set `PAYMENT_PROVIDER=xendit`, `XENDIT_SECRET_KEY=xnd_development_...`, and `XENDIT_WEBHOOK_TOKEN=...` in `.env`.
2. In Xendit Dashboard (Test Mode) -> Settings -> Webhooks, set QR Code callback URL to `https://<APP_DOMAIN>/api/webhook/gateway` and copy the verification token into `XENDIT_WEBHOOK_TOKEN`.
3. Generate QRIS on `/bayar/<room>` and trigger a test QR payment in Xendit Dashboard; verify `/bayar/<room>` flips to `Pembayaran Berhasil!` within 4 seconds.
