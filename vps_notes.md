# VPS Sizing & Deployment Notes / Catatan Spesifikasi & Deploy VPS

[Bahasa Indonesia](#bahasa-indonesia) | [English](#english)

---

## Bahasa Indonesia

### Ukuran aplikasi dan penggunaan RAM

- Binary statis Linux `amd64` (`CGO_ENABLED=0`): sekitar `14.4 MB` (template/CSS/JS tertanam di dalam binary, memakai `modernc.org/sqlite` tanpa server database terpisah).
- Pemakaian RAM saat berjalan:
  - Server Go + SQLite WAL saat idle: `~15-25 MB`
  - Login admin (`Argon2id`, `m=65536`): lonjakan sementara `+64 MB`
  - Scan OCR bukti transfer (`tesseract-ocr`): `+80-150 MB` selama 2-4 detik per gambar
  - Caddy (HTTPS otomatis): `~20-35 MB`
- Pemakaian disk: di bawah `50 MB` untuk 30 kamar selama 6 bulan. Foto bukti bayar otomatis dikompres (`<=1280px`, JPEG kualitas 72, ~100-200 KB) dan dihapus permanen setelah 180 hari.

### Rekomendasi spesifikasi VPS

#### Opsi A: Bare-metal (`systemd` + Caddy, tanpa Docker) - paling hemat
- Spesifikasi: `1 vCPU`, `1 GB RAM`, `20 GB SSD`.
- Tambahkan `1 GB` swap file sebagai cadangan saat Tesseract OCR berjalan.
- Kompilasi binary di laptop atau GitHub Actions (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o kosan ./cmd/server`) supaya VPS tidak butuh RAM untuk compiler Go.

#### Opsi B: Docker + Docker Compose + Caddy - paling praktis dirawat
- Spesifikasi: `1-2 vCPU`, `2 GB RAM`, `25-40 GB SSD`.
- `docker compose build` di VPS butuh sekitar 400-600 MB RAM untuk compiler Go bersamaan dengan Docker Engine, Caddy, dan Tesseract OCR.

#### Syarat umum (kedua opsi)
- OS: Ubuntu 24.04 LTS 64-bit (`amd64` atau `arm64`).
- Region: Jakarta atau Singapore supaya latensi ke penghuni dan webhook Midtrans/Xendit rendah.
- Firewall: buka port `22` (SSH), `80` (HTTP), `443` (HTTPS). Biarkan port `8080` hanya di `127.0.0.1`.
- Domain: arahkan satu domain/subdomain (misalnya `kos.domainkamu.com`) lewat DNS `A` record ke IPv4 VPS.

### Perintah setup cepat di VPS

#### 1. Tambah 1 GB swap (penting untuk VPS 1 GB RAM)
```bash
sudo fallocate -l 1G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

#### 2. Deploy dengan Docker Compose (Opsi B)
```bash
git clone https://github.com/muawaw/kos.git /opt/kosan
cd /opt/kosan
cp .env.example .env
# Edit .env: isi APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, MIDTRANS_SERVER_KEY, FONNTE_TOKEN
docker compose run --rm kosan --init-admin --admin-user owner --admin-pass "sandi-kuat-kamu"
docker compose --profile proxy up -d --build
```

#### 3. Deploy bare-metal dengan `systemd` + Caddy (Opsi A)
```bash
sudo apt update && sudo apt install -y caddy tesseract-ocr tesseract-ocr-ind
sudo mkdir -p /opt/kosan/data
# Salin binary ./kosan, .env, Caddyfile, kosan.service ke /opt/kosan
cd /opt/kosan
sudo ./kosan --init-admin --admin-user owner --admin-pass "sandi-kuat-kamu"
sudo chown -R www-data:www-data /opt/kosan
sudo chmod 600 /opt/kosan/.env /opt/kosan/data/tenants.json
sudo cp kosan.service /etc/systemd/system/kosan.service
sudo systemctl daemon-reload && sudo systemctl enable --now kosan
sudo cp Caddyfile /etc/caddy/Caddyfile && sudo systemctl reload caddy
```

#### 4. Checklist keamanan produksi
- Isi `APP_ENV=production` di `.env` supaya cookie sesi memakai flag `Secure`.
- Buat `APP_HMAC_SECRET` baru sepanjang 64 karakter hex (`openssl rand -hex 32`) dan simpan backup-nya (dipakai untuk HMAC nomor HP dan enkripsi AES-256-GCM rekening bank).
- Arahkan URL webhook Midtrans/Xendit ke `https://<APP_DOMAIN>/api/webhook/gateway`.
- Backup folder `/opt/kosan/data/` (`kosan.db`, `tenants.json`) secara rutin setiap hari.

---

## English

### Measured codebase footprint

- Static Linux `amd64` binary (`CGO_ENABLED=0`): about `14.4 MB` (embedded templates/CSS/JS and in-process `modernc.org/sqlite`, no external DB daemon).
- Runtime RAM profile:
  - Idle Go server + SQLite WAL: `~15-25 MB`
  - Admin login (`Argon2id`, `m=65536`): `+64 MB` transient spike
  - Bank transfer screenshot OCR (`tesseract-ocr`): `+80-150 MB` for 2-4 seconds per scan
  - Caddy (automatic HTTPS): `~20-35 MB`
- Disk usage: under `50 MB` for 30 rooms over 6 months. Uploaded proof images are compressed (`<=1280px`, JPEG quality 72, ~100-200 KB each) and deleted after 180 days.

### Recommended VPS specs

#### Option A: Bare-metal (`systemd` + Caddy, no Docker) - cheapest
- Spec: `1 vCPU`, `1 GB RAM`, `20 GB SSD`.
- Add a `1 GB` swap file as a buffer for Tesseract OCR spikes.
- Cross-compile the binary on your laptop or in GitHub Actions (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o kosan ./cmd/server`) so the server does not need RAM for the Go compiler.

#### Option B: Docker + Docker Compose + Caddy - easiest maintenance
- Spec: `1-2 vCPU`, `2 GB RAM`, `25-40 GB SSD`.
- Running `docker compose build` on the VPS uses about 400-600 MB RAM for the Go compiler alongside Docker Engine, Caddy, and Tesseract OCR.

#### Common requirements (both options)
- OS: Ubuntu 24.04 LTS 64-bit (`amd64` or `arm64`).
- Region: Jakarta or Singapore for low latency to Indonesian tenants and Midtrans/Xendit webhooks.
- Firewall: open ports `22` (SSH), `80` (HTTP), and `443` (HTTPS). Keep `8080` bound to `127.0.0.1`.
- Domain: point one domain/subdomain (e.g. `kos.example.com`) via DNS `A` record to the VPS IPv4 address.

### Quick VPS setup commands

#### 1. Add 1 GB swap (important on 1 GB RAM VPS)
```bash
sudo fallocate -l 1G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

#### 2. Deploy with Docker Compose (Option B)
```bash
git clone https://github.com/muawaw/kos.git /opt/kosan
cd /opt/kosan
cp .env.example .env
# Edit .env: set APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, MIDTRANS_SERVER_KEY, FONNTE_TOKEN
docker compose run --rm kosan --init-admin --admin-user owner --admin-pass "change-this-password"
docker compose --profile proxy up -d --build
```

#### 3. Deploy bare-metal with `systemd` + Caddy (Option A)
```bash
sudo apt update && sudo apt install -y caddy tesseract-ocr tesseract-ocr-ind
sudo mkdir -p /opt/kosan/data
# Copy built ./kosan binary, .env, Caddyfile, kosan.service to /opt/kosan
cd /opt/kosan
sudo ./kosan --init-admin --admin-user owner --admin-pass "change-this-password"
sudo chown -R www-data:www-data /opt/kosan
sudo chmod 600 /opt/kosan/.env /opt/kosan/data/tenants.json
sudo cp kosan.service /etc/systemd/system/kosan.service
sudo systemctl daemon-reload && sudo systemctl enable --now kosan
sudo cp Caddyfile /etc/caddy/Caddyfile && sudo systemctl reload caddy
```

#### 4. Production security checklist
- Set `APP_ENV=production` in `.env` so session cookies use the `Secure` flag.
- Generate a fresh 64-hex `APP_HMAC_SECRET` (`openssl rand -hex 32`) and back it up safely (used for tenant phone HMACs and AES-256-GCM encrypted bank accounts).
- Set Midtrans Notification URL / Xendit Webhook URL to `https://<APP_DOMAIN>/api/webhook/gateway`.
- Back up `/opt/kosan/data/` (`kosan.db`, `tenants.json`) daily.
