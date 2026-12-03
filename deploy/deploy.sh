#!/usr/bin/env bash
set -euo pipefail

# Local zero-downtime deploy script: cross-compiles Linux amd64 static binary, uploads, and atomically swaps.
# Usage: VPS_HOST=ubuntu@<VPS_IP> bash deploy/deploy.sh   (or set VPS_HOST in .env.deploy)

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

if [ -f "${ROOT_DIR}/.env.deploy" ]; then
  # shellcheck disable=SC1091
  source "${ROOT_DIR}/.env.deploy"
fi

if [ -z "${VPS_HOST:-}" ]; then
  echo "Error: VPS_HOST is not set. Export VPS_HOST=user@your-vps-ip or create .env.deploy." >&2
  exit 1
fi

echo "[1/3] Cross-compiling Linux amd64 static binary..."
mkdir -p build
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o build/kosan ./cmd/server
ls -lh build/kosan

echo "[2/3] Uploading binary to ${VPS_HOST}:/tmp/kosan.new..."
scp build/kosan "${VPS_HOST}:/tmp/kosan.new"

echo "[3/3] Atomically swapping binary and restarting kosan.service..."
ssh "${VPS_HOST}" "sudo install -o www-data -g www-data -m 0755 /tmp/kosan.new /opt/kosan/kosan.new && sudo mv /opt/kosan/kosan.new /opt/kosan/kosan && rm -f /tmp/kosan.new && sudo systemctl restart kosan && sudo systemctl status kosan --no-pager"
