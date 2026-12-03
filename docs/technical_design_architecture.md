# Technical Design Document (TDD) & Lightweight VPS Architecture

## 1. Recommended Tech Stack (Optimized for 512MB–1GB RAM Cheap VPS)

To guarantee **zero-downtime webhook reception** on a cheap VPS (Rp 50k–80k/month, 1 vCPU, 1 GB RAM) without Node/JVM memory bloat:

- **Backend & Server:** **Go (Golang 1.22+)** using standard library `net/http` + `html/template` (or embedded single binary).
  - *Why:* Compiles to a single ~12MB static binary, uses **~15–25 MB RAM** at idle (leaving 90%+ RAM free), handles concurrent webhooks in <2ms, and requires zero runtime dependencies.
- **Database (Payment Logs & Rooms):** **SQLite (`modernc.org/sqlite` or `mattn/go-sqlite3`)** in WAL mode.
  - *Why:* Zero separate database daemon (saves 200–400 MB RAM vs. PostgreSQL/MySQL), ACID-compliant relational SQL for early/late payment analytics, single `.db` file easy to back up daily.
- **Sensitive Config & Auth Store:** Local JSON files (`admins.json`, `tenants.json`) protected by `0600` file permissions and cryptographic hashing.
- **Frontend:** **Server-Rendered HTML + Vanilla JS + Tailwind CSS (compiled/minified)** + PWA `manifest.json` & Service Worker.
  - *Why:* Instant load on cheap Android phones over 4G, zero heavy SPA bundle overhead, responsive mobile-first grid that expands cleanly on tablets/desktops.
- **Reverse Proxy & SSL:** **Caddy** (automatic Let's Encrypt HTTPS out of the box with a 4-line `Caddyfile`).

---

## 2. System Architecture Diagram

```text
+-------------------------------------------------------------------+
|                        CHEAP UBUNTU VPS (1GB RAM)                 |
|                                                                   |
|  [Tenant / PIC Browser]                                           |
|         |  HTTPS (443)                                            |
|         v                                                         |
|  +-------------+      Reverse Proxy       +--------------------+  |
|  |    Caddy    | -----------------------> |  Go App Binary     |  |
|  | (Auto SSL)  |                          |  (:8080, ~20MB RAM)|  |
|  +-------------+                          +---------+----------+  |
|                                                     |             |
|                   +---------------------------------+             |
|                   |                                 |             |
|                   v                                 v             |
|      +-------------------------+       +-----------------------+  |
|      |   Flat JSON Vault       |       |   SQLite (WAL Mode)   |  |
|      | - admins.json (Argon2)  |       | - rooms               |  |
|      | - tenants.json (HMAC)   |       | - invoices            |  |
|      +-------------------------+       | - payment_logs        |  |
|                                        +-----------+-----------+  |
+----------------------------------------------------|--------------+
                                                     | HTTPS API &
                                                     | Webhook POST
                                                     v
                                         +-----------------------+
                                         |  Midtrans / Xendit    |
                                         |  Dynamic QRIS Engine  |
                                         +-----------------------+
```

---

## 3. Data Schemas

### A. `data/admins.json` (Max 2 Admin Users)
```json
{
  "admins": [
    {
      "username": "owner",
      "password_hash": "$argon2id$v=19$m=65536,t=3,p=2$..."
    },
    {
      "username": "pic_kos",
      "password_hash": "$argon2id$v=19$m=65536,t=3,p=2$..."
    }
  ]
}
```

### B. `data/tenants.json` (Room-to-Hashed-Phone Mapping — Zero Raw PII)
```json
{
  "hmac_salt_version": "v1",
  "assignments": {
    "101": {
      "phone_hmac": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "due_day": 5,
      "assigned_at": "2026-11-05T10:00:00+07:00"
    },
    "102": null
  }
}
```
*Phone Normalization Rule before HMAC-SHA256:* Strip spaces/dashes/pluses; replace leading `0` with `62` (e.g., `0812-3456-789` $\rightarrow$ `628123456789`).

### C. SQLite Relational Schema (`data/kosan.db`)
```sql
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

CREATE TABLE rooms (
    room_number TEXT PRIMARY KEY,          -- e.g., '101', '102', '201'
    floor INTEGER NOT NULL DEFAULT 1,
    monthly_price INTEGER NOT NULL,        -- IDR, e.g., 1500000
    is_occupied BOOLEAN NOT NULL DEFAULT 0,
    due_day INTEGER NOT NULL DEFAULT 1     -- Day of month (1-28)
);

CREATE TABLE invoices (
    invoice_id TEXT PRIMARY KEY,           -- e.g., 'INV-202612-101-A9F2'
    room_number TEXT NOT NULL,
    billing_period TEXT NOT NULL,          -- 'YYYY-MM', e.g., '2026-12'
    amount_idr INTEGER NOT NULL,
    due_date TEXT NOT NULL,                -- 'YYYY-MM-DD'
    status TEXT NOT NULL DEFAULT 'UNPAID', -- 'UNPAID' | 'PAID' | 'EXPIRED'
    qris_string TEXT,                      -- Cached active QRIS string
    qris_expires_at DATETIME,
    gateway_ref_id TEXT,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    paid_at DATETIME,
    days_delta INTEGER,                    -- (paid_date - due_date) in days: negative=early, positive=late
    FOREIGN KEY (room_number) REFERENCES rooms(room_number)
);

CREATE INDEX idx_invoices_period_status ON invoices(billing_period, status);
CREATE INDEX idx_invoices_room ON invoices(room_number);
```

---

## 4. API Routes & Security Design

| Method & Route | Access | Purpose |
| :--- | :--- | :--- |
| `GET /` | Public (Read-Only) | Main dashboard: room occupancy & current month payment grid. |
| `GET /bayar/:room` | Direct URL Only | Tenant room payment screen (phone input + price display). |
| `POST /api/bayar/:room/qris` | Rate-Limited (5 req/min/IP) | Verifies `HMAC(phone)` against `tenants.json`; reuses unexpired QRIS or calls Midtrans/Xendit to generate a fresh Dynamic QRIS. |
| `GET /api/bayar/:room/status` | Public Polling | Lightweight JSON poll (`{"status":"PAID"}`) so tenant screen auto-flips to green checkmark upon payment. |
| `POST /api/webhook/gateway` | Gateway Signature Verified | Receives payment settlement from Midtrans/Xendit, validates SHA-512 signature, updates SQLite `invoices` + `days_delta`. |
| `GET /atur` & `POST /atur/login` | Admin Auth Required | Login screen & admin room assignment / pricing panel. |
| `POST /api/atur/assign` | Admin Session Cookie | Assigns room (`is_occupied=1`), hashes phone to `tenants.json`, generates current month `UNPAID` invoice. |
| `POST /api/atur/vacate` | Admin Session Cookie | Vacates room (`is_occupied=0`), clears `tenants.json` slot, voids current `UNPAID` invoice. |

---

## 5. Step-by-Step Dynamic QRIS Verification & Generation Flow

```text
1. Tenant scans door sticker -> Opens https://kos.domain/bayar/104
2. Page shows: "Kamar 104 | Tagihan Bulan Ini: Rp 1.500.000" + Input HP
3. Tenant inputs "08123456789" -> Clicks "Buat QR Pembayaran"
4. Backend:
   a. Normalizes phone -> "628123456789"
   b. Computes HMAC-SHA256(secret, "628123456789")
   c. Compares constant-time against tenants.json["assignments"]["104"]["phone_hmac"]
   d. If mismatch -> Return 401: "Nomor HP tidak cocok dengan penghuni kamar ini."
   e. If match -> Check SQLite for active UNPAID invoice for 104 this period.
      - If valid unexpired QRIS exists -> return cached QRIS (prevents API spam).
      - Else -> Call Midtrans Core API (/v2/charge, payment_type: "qris") or Xendit QR Codes API with exact amount & unique order_id.
5. Frontend renders high-contrast QRIS image + "Simpan Gambar QR" button + auto-checks status every 4 seconds.
6. Tenant pays via e-wallet/m-banking -> Gateway sends Webhook -> DB updates -> Tenant screen turns green ("Pembayaran Berhasil!").
```