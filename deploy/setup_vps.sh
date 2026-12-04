#!/usr/bin/env bash
set -euo pipefail

# One-time idempotent VPS bootstrap for Biznet Gio NEO Lite SS 2.1
# (1 vCPU, 2 GB RAM, 60 GB SSD, Jakarta, Ubuntu 24.04 LTS amd64) — bare-metal systemd + Caddy.
# Note: NEO Lite opens all ports by default; if attaching a Biznet Gio Security Group,
# add ACCEPT inbound rules for TCP 22, 80, and 443 before enabling it.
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
    | gpg --yes --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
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
# Cap systemd-journald disk usage so stdout/journalctl logs never fill the VPS disk.
mkdir -p /etc/systemd/journald.conf.d
cat <<'EOF' > /etc/systemd/journald.conf.d/kosan-limit.conf
[Journal]
SystemMaxUse=50M
MaxRetentionSec=7day
RateLimitIntervalSec=30s
RateLimitBurst=200
EOF
systemctl restart systemd-journald || true
# Enable services on boot without starting yet: fill /opt/kosan/.env and run ./kosan --init-admin first.
systemctl enable kosan caddy

echo "[6/7] Installing daily SQLite + tenants.json backup cron (14-day retention)..."
cat <<'EOF' > /etc/cron.d/kosan-backup
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/sbin:/bin:/usr/sbin:/usr/bin
# Daily at 03:15 server time: safe WAL online backup + 14-day retention
15 3 * * * www-data [ -f /opt/kosan/data/kosan.db ] && sqlite3 /opt/kosan/data/kosan.db ".backup '/opt/kosan/backups/kosan-$(date +\%F).db'" && chmod 600 "/opt/kosan/backups/kosan-$(date +\%F).db"; [ -f /opt/kosan/data/tenants.json ] && cp -p /opt/kosan/data/tenants.json "/opt/kosan/backups/tenants-$(date +\%F).json" && chmod 600 "/opt/kosan/backups/tenants-$(date +\%F).json"; find /opt/kosan/backups -type f -mtime +14 -delete
EOF
chmod 0644 /etc/cron.d/kosan-backup

# IMPORTANT OPERATOR REMINDER (complete before starting kosan.service):
#   1. Fill /opt/kosan/.env (APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, Midtrans/Xendit keys)
#      and set strict permissions: chmod 600 /opt/kosan/.env
#   2. Copy/deploy the kosan binary to /opt/kosan/kosan, then initialize admin and rooms once:
#      cd /opt/kosan && sudo -u www-data ./kosan --init-admin --admin-user owner --admin-pass '<strong-pass>'
#      and ensure strict permissions: chmod 600 /opt/kosan/data/tenants.json
#   3. Start kosan.service and restart caddy once APP_DOMAIN is set in /opt/kosan/.env:
#      sudo systemctl restart kosan caddy

echo "[7/7] Bootstrap complete."
echo "Next steps (complete BEFORE starting kosan.service):"
echo "  1. Create & fill /opt/kosan/.env (chown www-data:www-data, chmod 600) with APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, and Midtrans/Xendit keys."
echo "  2. Deploy binary from local machine: VPS_HOST=ubuntu@<VPS_IP> bash deploy/deploy.sh (or copy binary to /opt/kosan/kosan)."
echo "  3. Run ./kosan --init-admin once: cd /opt/kosan && sudo -u www-data ./kosan --init-admin --admin-user owner --admin-pass '<strong-pass>' && sudo chmod 600 /opt/kosan/data/tenants.json"
echo "  4. Start/restart services: sudo systemctl restart kosan caddy"
