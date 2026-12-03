# Session State

- **Last updated**: 2026-12-03 12:58 WIB
- **Strictness profile**: moderate | **Auto-update**: true
- **Context load**: unknown
- **Current focus**: Multi-place hierarchy (`places`, `/{place}/bayar/{room}`), role-based auto-routing, Super Admin self-password & user password config, tenant monitoring name, and LAN phone QR auto-detection.

## Active Files in Scope

- `cmd/server/main.go`
- `internal/db/{sqlite,users,proofs}.go`, `internal/vault/vault.go`
- `internal/handlers/{routes,handlers,proofs}.go`
- `web/templates/{admin_places,admin_dashboard,admin_users,admin_verifikasi,bayar,index,print_qr,layout}.html`
- `web/static/{app.css,app.js,sw.js}`

## Completed and Verified Work

- LAN phone access fix: `requestBaseURL` swaps loopback (`localhost`/`127.0.0.1`) to PC LAN IPv4 for `/atur/print-qr` QR URLs; `main.go` logs both PC and HP Wi-Fi URLs on startup.
- Multi-place layer: added SQLite `places` table (`tempat-1` / `Kosan 1`, `tempat-2` / `Kosan 2`), safe in-place migration for legacy DBs, `/{place}/bayar/{room}` payment hierarchy, Super Admin place selector at `/atur`, and per-user `place_slug` + `default_view` auto-routing on login.
- Password management: added `POST /api/atur/me/password` + `Ganti Sandi Saya` dialog for Super Admin alongside user password reset in `/atur/users`.
- Tenant name: added `tenant_name` column to `rooms` + `Nama Penghuni` input in `Isi Kamar` (monitoring only, not used in payment verification).

## Architecture Notes & Guardrails

- Payment verification remains strictly `place + room + HMAC-SHA256(phone)` (`data/tenants.json` keyed by `place:room` with legacy `tempat-1` fallback).
- Non-super users are server-side locked to their configured `place_slug` (`403 Forbidden` on other places).

## Active Blockers or Open Questions

- Windows Firewall may still block inbound TCP 8080 from phone until allowed in an elevated Administrator PowerShell.

## Exact Next Step

- Restart `go run ./cmd/server`, allow TCP 8080 in Windows Firewall if phone times out, and test `http://192.168.0.118:8080/atur`.
