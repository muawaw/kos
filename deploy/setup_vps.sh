#!/usr/bin/env bash
set -euo pipefail

# One-time idempotent VPS bootstrap for Ubuntu 24.04 LTS (1 GB RAM, bare-metal systemd + Caddy).
# Run from repo root on VPS: sudo bash deploy/setup_vps.sh

if [ "${EUID}" -ne 0 ]; then
  echo "Run as root: sudo bash deploy/setup_vps.sh" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

echo "[1/7] Configuring 1 GB swap (/swapfile)..."
if [ ! -f /swapfile ]; then
  fallocate -l 1G /swapfile
  chmod 600 /swapfile
  mkswap /swapfile
  swapon /swapfile
elif ! swapon --show | grep -q '/swapfile'; then
  chmod 600 /swapfile
  swapon /swapfile
fi
if ! grep -q '^/swapfile ' /etc/fstab; then
  echo '/swapfile none swap sw 0 0' >> /etc/fstab
fi
sysctl -w vm.swappiness=20 >/dev/null
echo 'vm.swappiness=20' > /etc/sysctl.d/99-kosan-swap.conf

echo "[2/7] Configuring UFW firewall (22, 80, 443)..."
apt-get update -y
apt-get install -y ufw curl gnupg debian-keyring debian-archive-keyring apt-transport-https
ufw default deny incoming
ufw default allow outgoing
ufw allow 22/tcp
ufw allow 80/tcp
ufw allow 443/tcp
ufw --force enable

echo "[3/7] Installing Caddy (Cloudsmith repo), Tesseract OCR (id+en), and sqlite3..."
if [ ! -f /etc/apt/sources.list.d/caddy-stable.list ]; then
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
    | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
    | tee /etc/apt/sources.list.d/caddy-stable.list >/dev/null
  chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg /etc/apt/sources.list.d/caddy-stable.list
  apt-get update -y
fi
apt-get install -y caddy tesseract-ocr tesseract-ocr-ind sqlite3

echo "[4/7] Preparing /opt/kosan directories and strict permissions..."
mkdir -p /opt/kosan/data /opt/kosan/backups
chown -R www-data:www-data /opt/kosan
chmod 750 /opt/kosan /opt/kosan/data /opt/kosan/backups
if [ -f /opt/kosan/.env ]; then
  chown www-data:www-data /opt/kosan/.env
  chmod 600 /opt/kosan/.env
fi
if [ -f /opt/kosan/data/tenants.json ]; then
  chown www-data:www-data /opt/kosan/data/tenants.json
  chmod 600 /opt/kosan/data/tenants.json
fi

echo "[5/7] Installing systemd unit and Caddyfile..."
install -m 0644 "${SCRIPT_DIR}/kosan.service" /etc/systemd/system/kosan.service
install -m 0644 "${SCRIPT_DIR}/Caddyfile" /etc/caddy/Caddyfile

# Load APP_DOMAIN from /opt/kosan/.env into caddy.service so {$APP_DOMAIN} resolves automatically.
mkdir -p /etc/systemd/system/caddy.service.d
cat <<'EOF' > /etc/systemd/system/caddy.service.d/kosan-env.conf
[Service]
EnvironmentFile=-/opt/kosan/.env
EOF

systemctl daemon-reload
systemctl enable kosan caddy

echo "[6/7] Installing daily SQLite + tenants.json backup cron (14-day retention)..."
cat <<'EOF' > /etc/cron.d/kosan-backup
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/sbin:/bin:/usr/sbin:/usr/bin
# Daily at 03:15 server time: safe WAL online backup + 14-day retention
15 3 * * * www-data [ -f /opt/kosan/data/kosan.db ] && sqlite3 /opt/kosan/data/kosan.db ".backup '/opt/kosan/backups/kosan-$(date +\%Y\%m\%d).db'" && [ -f /opt/kosan/data/tenants.json ] && cp -p /opt/kosan/data/tenants.json "/opt/kosan/backups/tenants-$(date +\%Y\%m\%d).json" && chmod 600 /opt/kosan/backups/tenants-*.json; find /opt/kosan/backups -type f -mtime +14 -delete
EOF
chmod 0644 /etc/cron.d/kosan-backup

echo "[7/7] Bootstrap complete."
echo "Next steps:"
echo "  1. Create /opt/kosan/.env (chmod 600, owned by www-data) with APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, and Midtrans/Xendit keys."
echo "  2. Deploy binary from local machine: VPS_HOST=ubuntu@<VPS_IP> bash deploy/deploy.sh"
echo "  3. Initialize admin once: sudo -u www-data /opt/kosan/kosan --init-admin --admin-user owner --admin-pass '<strong-pass>'"
echo "  4. Reload Caddy after setting APP_DOMAIN: sudo systemctl restart caddy"
