# Business Requirements Document (BRD) — Kosan QRIS Billing & Monitoring System

## 1. Executive Summary
A lightweight, mobile-first Progressive Web App (PWA) for managing kosan room occupancy and automated rent collection via Dynamic QRIS (Midtrans/Xendit). The system eliminates manual cash handling, bank transfer screenshots, and human calculation errors while minimizing Indonesian Personal Data Protection Law (UU PDP) exposure and operational complexity for non-technical staff (PIC) and tenants.

---

## 2. Core System Decisions & Schema Evaluation

### Payment Flow Comparison: Schema 1 vs. Schema 2

| Dimension | Schema 1: Door-Sticker QR + Room/Phone Verification | Schema 2: Main View Link / PIC-Assisted Flow |
| :--- | :--- | :--- |
| **Mechanism** | Print a static URL QR sticker per room (e.g., `https://kos.domain/bayar/104`). Tenant scans with phone camera $\rightarrow$ opens web page $\rightarrow$ enters registered WhatsApp/Phone number $\rightarrow$ system verifies `room_id + phone_hash` $\rightarrow$ generates Dynamic QRIS with exact room price. | Public link on main dashboard where user picks room from dropdown, or PIC generates QR on their device for tenant to scan. |
| **Human Error Risk** | **Near Zero.** Room is pre-bound to the door URL (`/bayar/104`), and phone number verification blocks paying for the wrong room. | **High.** Non-tech-savvy tenants or PICs can tap the wrong room number in a dropdown and pay someone else's rent. |
| **PIC Dependency** | **Zero.** Tenants self-serve 24/7 from their room door. PIC only monitors green/red room status. | **High.** Requires PIC intervention or reading instructions on a public dashboard. |
| **Security & Privacy** | **High.** Payment route is hidden from the main dashboard (URL-level access only) and gated by phone number verification. | **Low.** Exposes payment generation controls on the main monitoring view. |
| **VERDICT** | **SELECTED (Recommended).** Zero PIC friction, zero wrong-room payments, works even when PIC is offline. | **REJECTED.** Relies too heavily on PIC tech literacy and increases mis-payment risk. |

> **Note on QRIS Sticker vs. URL QR Sticker:** A Bank Indonesia QRIS payload cannot directly open a web browser—it only opens banking/e-wallet payment screens. Therefore, the printed sticker on each room door is a **Standard Web URL QR Code** pointing to `https://domain.com/bayar/{room_number}`. When scanned with a phone camera (or Google Lens), it opens the web page, verifies their phone number, and renders the **Dynamic QRIS** on screen (which they either scan from a second device or screenshot/save to gallery and upload into BCA Mobile / GoPay / Dana / Livin' via *"Pilih dari Galeri"*).

---

## 3. Data Governance & UU PDP Compliance Strategy
To minimize regulatory risk under **UU No. 27 Tahun 2022 (UU PDP)**:
1. **Zero KTP Storage:** No KTP images, NIK, or full legal names are stored anywhere on the server. Physical/offline verification happens once at check-in.
2. **Hashed Identifiers Only (`data/tenants.json`):**
   - Tenant phone numbers are normalized (`0812...` $\rightarrow$ `62812...`) and stored exclusively as **salted SHA-256 hashes** (`HMAC-SHA256` with server secret).
   - Even if the server disk is compromised, raw tenant phone numbers cannot be reversed.
3. **Minimal Relational DB (`SQLite`):**
   - Stores only non-PII financial analytics: `room_number`, `billing_period`, `amount_idr`, `status`, `created_at`, `paid_at`, `days_delta` (early/late metric), and `gateway_ref_id`.

---

## 4. Functional Requirements

### FR-1: Main Room Status View (`/`)
- **Access:** Public or view-only URL for owner & PIC (no login required to view status, zero destructive buttons).
- **Display:** Grid of room cards showing:
  - Room Number (e.g., `Kamar 101`)
  - Occupancy Status (`Terisi` vs. `Kosong`)
  - Payment Status if occupied (`Lunas` [Green] vs. `Belum Bayar` [Red])
  - Monthly price tag (subtle)
- **Constraint:** **NO** payment buttons or config links exposed prominently on the main view (Config accessed via discreet icon or `/atur`).

### FR-2: Hidden Tenant Payment Portal (`/bayar/:room_number`)
- **Access:** Direct URL only (via printed room door QR sticker). Not linked from `/`.
- **Flow:**
  1. Displays Room Number & Monthly Rent Price (e.g., `Kamar 104 — Rp 1.500.000`).
  2. If room is `Kosong` or already `Lunas` for the current period, displays clear Indonesian message blocking duplicate payment.
  3. Prompts tenant for their registered WhatsApp/HP number (`Masukkan No. HP yang didaftarkan pas masuk kos`).
  4. Backend hashes input with `HMAC-SHA256` and compares against `tenants.json`.
  5. On match: calls Midtrans/Xendit API to generate a **Dynamic QRIS** locked to `amount_idr` and `invoice_id`, displays QR image + *"Simpan / Screenshot QR"* instructions, and polls/listens for settlement.

### FR-3: Admin Configuration Menu (`/atur`)
- **Authentication:** Login modal/page verified against `data/admins.json` (max 2 admin accounts, passwords hashed with `Argon2id` or `bcrypt`, HTTP-only session cookie).
- **Capabilities:**
  1. **Assign Room (`Isi Kamar`):** Select vacant room, input tenant phone number (hashed immediately before saving to `tenants.json`), set check-in/billing due day.
  2. **De-assign Room (`Kosongkan Kamar`):** Mark room as vacant (`Kosong`), wipe tenant hash from `tenants.json`, retain historical payment logs in SQLite.
  3. **Adjust Room Price (`Ubah Harga`):** Update base monthly rate per room.

### FR-4: Automated Webhook & Analytics Engine
- Receives `POST /api/webhook/payment` from Midtrans/Xendit.
- Verifies cryptographic signature key.
- Marks invoice `PAID`, records exact `paid_at` timestamp, and computes `days_from_due` (negative = early, `0` = on time, positive = late) for owner cash-flow analytics.

---

## 5. D-3 Automated Reminder Cost-Benefit Analysis (Optional Module)

| Channel | Cost per Message (Indonesia) | 30 Rooms / Month | Pros | Cons | Verdict |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Official WhatsApp Business API** (Fonnte / Wablas / Meta) | ~Rp 400 – Rp 650 (Utility template) or ~Rp 30k/mo flat unofficial gateway | ~Rp 15,000 – Rp 30,000 / mo | 98% open rate; can send direct clickable link `domain.com/bayar/104` | Requires storing raw phone number (UU PDP scope increases) | **Worth it** if you accept storing phone numbers encrypted, or skip for V1. |
| **SMS Gateway** (Twilio / Vonage / Zenziva) | ~Rp 500 – Rp 900 / SMS | ~Rp 20,000 – Rp 30,000 / mo | Works without internet | Low open rate, looks like spam, often blocked by carrier filters | **Not worth it.** |
| **Zero-PII Alternative (Recommended V1)** | **Rp 0** | **Rp 0** | Zero raw phone numbers stored; 100% UU PDP safe | PIC checks red cards on `/` on due date and knocks on door / chats manually | **Best for V1.** Add WA automation only if late payments exceed 20%. |