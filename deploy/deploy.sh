#!/usr/bin/env bash
set -euo pipefail

# One-command local deployment script (run from Git Bash on your laptop).
# First run: bootstraps VPS if needed, uploads deploy files + binary, initializes admin, starts kosan + caddy.
# Subsequent runs: cross-compiles binary, uploads, atomically swaps, and restarts kosan.
#
# Config: create .env.deploy in repo root (gitignored):
#   VPS_HOST=muawaw@<VPS_IP>
#   APP_DOMAIN=kos.domainkamu.com
#   ADMIN_PASS=GantiSandiKuat123

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

if [ -f "${ROOT_DIR}/.env.deploy" ]; then
  # shellcheck disable=SC1091
  source "${ROOT_DIR}/.env.deploy"
fi

VPS_HOST="${VPS_HOST:-${1:-}}"
if [ -z "${VPS_HOST}" ]; then
  echo "Error: VPS_HOST is not set." >&2
  echo "Usage: VPS_HOST=muawaw@<VPS_IP> bash deploy/deploy.sh" >&2
  echo "Or create .env.deploy with: VPS_HOST=muawaw@<VPS_IP>" >&2
  exit 1
fi

SSH_KEY="${SSH_KEY:-}"
if [ -z "${SSH_KEY}" ]; then
  if [ -f "${ROOT_DIR}/deploy/PK_SSH_VPS" ]; then
    SSH_KEY="${ROOT_DIR}/deploy/PK_SSH_VPS"
  elif [ -f "${HOME}/.ssh/id_ed25519" ]; then
    SSH_KEY="${HOME}/.ssh/id_ed25519"
  fi
fi

SSH_OPTS=()
if [ -n "${SSH_KEY}" ]; then
  SSH_OPTS=(-i "${SSH_KEY}")
fi

echo "[1/4] Cross-compiling Linux amd64 static binary..."
mkdir -p build
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o build/kosan ./cmd/server
ls -lh build/kosan

echo "[2/4] Checking VPS bootstrap state on ${VPS_HOST}..."
NEEDS_BOOTSTRAP="$(ssh "${SSH_OPTS[@]}" "${VPS_HOST}" "[ -f /etc/systemd/system/kosan.service ] && echo no || echo yes")"

if [ "${NEEDS_BOOTSTRAP}" = "yes" ] || [ "${FORCE_SETUP:-0}" = "1" ]; then
  echo "[2b/4] First-time VPS bootstrap: uploading deploy scripts (excluding private keys)..."
  ssh "${SSH_OPTS[@]}" "${VPS_HOST}" "mkdir -p ~/deploy-tmp && rm -f ~/deploy/PK_SSH_VPS"
  scp "${SSH_OPTS[@]}" \
    deploy/setup_vps.sh \
    deploy/kosan.service \
    deploy/Caddyfile \
    .env.example \
    "${VPS_HOST}:~/deploy-tmp/"
  ssh -t "${SSH_OPTS[@]}" "${VPS_HOST}" \
    "sudo bash ~/deploy-tmp/setup_vps.sh && rm -rf ~/deploy-tmp"
else
  # Keep service unit and Caddyfile in sync without re-running apt/ufw.
  scp "${SSH_OPTS[@]}" deploy/kosan.service deploy/Caddyfile "${VPS_HOST}:/tmp/"
  ssh -t "${SSH_OPTS[@]}" "${VPS_HOST}" \
    "sudo install -m 0644 /tmp/kosan.service /etc/systemd/system/kosan.service && sudo install -m 0644 /tmp/Caddyfile /etc/caddy/Caddyfile && rm -f /tmp/kosan.service /tmp/Caddyfile && sudo systemctl daemon-reload"
fi

echo "[3/4] Uploading binary and checking /opt/kosan/.env..."
scp "${SSH_OPTS[@]}" build/kosan "${VPS_HOST}:/tmp/kosan.new"

ENV_EXISTS="$(ssh "${SSH_OPTS[@]}" "${VPS_HOST}" "sudo test -f /opt/kosan/.env && echo yes || echo no")"
if [ "${ENV_EXISTS}" = "no" ]; then
  if [ -f "${ROOT_DIR}/.env.production" ]; then
    echo "Uploading local .env.production to /opt/kosan/.env..."
    scp "${SSH_OPTS[@]}" "${ROOT_DIR}/.env.production" "${VPS_HOST}:/tmp/kosan.env"
    ssh -t "${SSH_OPTS[@]}" "${VPS_HOST}" \
      "sudo install -o www-data -g www-data -m 0600 /tmp/kosan.env /opt/kosan/.env && rm -f /tmp/kosan.env"
  else
    APP_DOMAIN_VAL="${APP_DOMAIN:-:80}"
    APP_ENV_VAL="production"
    if [ "${APP_DOMAIN_VAL}" = ":80" ]; then
      # Allow HTTP cookie login until a domain with HTTPS is configured.
      APP_ENV_VAL="development"
    fi
    echo "Creating /opt/kosan/.env from .env.example (APP_DOMAIN=${APP_DOMAIN_VAL})..."
    scp "${SSH_OPTS[@]}" .env.example "${VPS_HOST}:/tmp/kosan.env"
    ssh -t "${SSH_OPTS[@]}" "${VPS_HOST}" \
      "sed -i 's|^APP_ENV=.*|APP_ENV=${APP_ENV_VAL}|' /tmp/kosan.env && \
       sed -i 's|^APP_DOMAIN=.*|APP_DOMAIN=${APP_DOMAIN_VAL}|' /tmp/kosan.env && \
       sed -i \"s|replace-with-64-hex-chars|\$(openssl rand -hex 32)|\" /tmp/kosan.env && \
       sudo install -o www-data -g www-data -m 0600 /tmp/kosan.env /opt/kosan/.env && rm -f /tmp/kosan.env"
  fi
fi

echo "[4/4] Swapping binary, initializing DB if empty, and restarting services..."
ADMIN_USER_VAL="${ADMIN_USER:-owner}"
ADMIN_PASS_VAL="${ADMIN_PASS:-}"

REMOTE_CMD="set -euo pipefail
sudo install -o www-data -g www-data -m 0755 /tmp/kosan.new /opt/kosan/kosan.new
sudo mv /opt/kosan/kosan.new /opt/kosan/kosan
rm -f /tmp/kosan.new
if ! sudo test -f /opt/kosan/data/kosan.db; then
  if [ -n '${ADMIN_PASS_VAL}' ]; then
    cd /opt/kosan && sudo -u www-data ./kosan --init-admin --admin-user '${ADMIN_USER_VAL}' --admin-pass '${ADMIN_PASS_VAL}'
    sudo chmod 600 /opt/kosan/data/tenants.json
  else
    echo 'Initial admin password not set; skipping --init-admin (set ADMIN_PASS in .env.deploy or run manually).'
  fi
fi
sudo systemctl restart kosan caddy
sudo systemctl status kosan caddy --no-pager -l"

ssh -t "${SSH_OPTS[@]}" "${VPS_HOST}" "${REMOTE_CMD}"
