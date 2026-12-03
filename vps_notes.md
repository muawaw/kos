# VPS Sizing & Deployment Notes

## Measured Codebase Footprint

- **Static Linux `amd64` binary (`CGO_ENABLED=0`):** `14.38 MB` (embedded templates/CSS/JS + in-process `modernc.org/sqlite`, zero external DB daemon).
- **Runtime RAM profile:**
  - Idle Go server + SQLite WAL: `~15-25 MB`
  - Admin login (`Argon2id`, `m=65536`): `+64 MB` transient spike
  - Bank transfer screenshot OCR (`tesseract-ocr`): `+80-150 MB` for 2-4 seconds per scan
  - Caddy (automatic HTTPS): `~20-35 MB`
- **Disk usage:** `<50 MB` for 30 rooms over 6 months. Uploaded proof images are auto-compressed (`<=1280px`, JPEG quality 72, ~100-200 KB each) and permanently deleted after 180 days.

---

## Recommended VPS Specs to Checkout

### Option A: Bare-Metal (`systemd` + Caddy, No Docker) — Cheapest
- **Spec:** `1 vCPU`, `1 GB RAM`, `20 GB SSD`
- **Swap:** Add a `1 GB` swap file as a safety buffer for Tesseract OCR spikes.
- **Tip:** Cross-compile the `14.38 MB` binary on your laptop (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o kosan ./cmd/server`) and copy it to the VPS so no Go compiler RAM is needed on the server.

### Option B: Docker + Docker Compose + Caddy — Easiest Maintenance
- **Spec:** `1-2 vCPU`, `2 GB RAM`, `25-40 GB SSD`
- **Why 2 GB RAM:** Running `docker compose build` on the VPS needs ~400-600 MB RAM for the Go compiler alongside Docker Engine, Caddy, and Tesseract OCR.

### Common Requirements (Both Options)
- **OS:** Ubuntu 24.04 LTS 64-bit (`amd64` or `arm64`).
- **Region:** **Jakarta (Indonesia)** or **Singapore** for lowest latency to Indonesian tenants and Midtrans/Xendit webhooks.
- **Firewall / Open Ports:** `22` (SSH), `80` (HTTP), `443` (HTTPS). Keep `8080` bound to `127.0.0.1` (private).
- **Domain:** Point 1 domain/subdomain (e.g. `kos.domainkamu.com`) via DNS `A` record to the VPS IPv4 address.

---

## Quick VPS Setup Commands

### 1. Add 1 GB Swap (Important on 1 GB RAM VPS)
```bash
sudo fallocate -l 1G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

### 2. Deploy with Docker Compose (Option B)
```bash
git clone https://github.com/muawaw/kos.git /opt/kosan
cd /opt/kosan
cp .env.example .env
# Edit .env: set APP_ENV=production, APP_DOMAIN=kos.domainkamu.com, APP_HMAC_SECRET, and Midtrans/Xendit keys
docker compose run --rm kosan --init-admin --admin-user owner --admin-pass "sandi-kuat-kamu"
docker compose --profile proxy up -d --build
```

### 3. Deploy Bare-Metal with `systemd` + Caddy (Option A)
```bash
sudo apt update && sudo apt install -y caddy tesseract-ocr tesseract-ocr-ind
sudo mkdir -p /opt/kosan/data
# Copy built ./kosan binary, .env, Caddyfile, kosan.service to /opt/kosan
cd /opt/kosan
sudo ./kosan --init-admin --admin-user owner --admin-pass "sandi-kuat-kamu"
sudo chown -R www-data:www-data /opt/kosan
sudo chmod 600 /opt/kosan/.env /opt/kosan/data/tenants.json
sudo cp kosan.service /etc/systemd/system/kosan.service
sudo systemctl daemon-reload && sudo systemctl enable --now kosan
# Set APP_DOMAIN in /etc/caddy/Caddyfile (or replace {$APP_DOMAIN:kos.example.com} with your domain)
sudo cp Caddyfile /etc/caddy/Caddyfile && sudo systemctl reload caddy
```

### 4. Production Security Checklist
- Set `APP_ENV=production` in `.env` (enables `Secure` flag on session cookies).
- Generate a fresh 64-hex `APP_HMAC_SECRET` (`openssl rand -hex 32`) and back it up safely (used for tenant phone HMACs and AES-256-GCM encrypted bank accounts).
- Set Midtrans Notification URL / Xendit Webhook URL to `https://<APP_DOMAIN>/api/webhook/gateway`.
- Back up `/opt/kosan/data/` (`kosan.db`, `tenants.json`) daily.
