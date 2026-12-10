# Kosan Billing & Room Monitoring PWA

[Bahasa Indonesia](#bahasa-indonesia) | [English](#english)

---

## Bahasa Indonesia

Aplikasi web berbasis Go, SQLite (WAL), dan vault JSON terenkripsi untuk memantau kamar kos dan menagih sewa bulanan. Tampilannya dibuat khusus untuk layar HP supaya pemilik atau penjaga kos bisa cek status kamar dan pembayaran langsung dari ponsel. Aplikasi ini berjalan ringan di bawah 50 MB RAM pada VPS Ubuntu 1 GB, dan tidak menyimpan nomor HP penghuni dalam bentuk teks biasa di SQLite atau log.

Kamu bebas memakai aplikasi ini langsung apa adanya (tinggal konfigurasi dan jalan), atau mengubah kode sumbernya sesuai kebutuhan bisnis kosanmu. Semoga bermanfaat untuk sesama pemilik usaha kos.

### Video tutorial

https://github.com/muawaw/kos/raw/main/docs/kosan-tutorial.mp4

Jika pemutar video tidak muncul, buka langsung [docs/kosan-tutorial.mp4](docs/kosan-tutorial.mp4).

### Catatan keamanan dan privasi data

Urusan keamanan sepenuhnya ada di tangan kamu, dan saya sangat menyarankan untuk menambah lapisan keamanan sendiri kalau aplikasi ini menyimpan data sensitif. Saat ini aplikasi hanya memakai enkripsi dasar (HMAC-SHA256 dan AES-256-GCM) supaya orang awam tidak mudah membaca data penting. Aplikasi ini belum pernah melalui pentest atau audit keamanan, jadi untuk praktisi keamanan atau developer berpengalaman mungkin masih terasa berisiko.

Untuk verifikasi penghuni, saya sengaja memakai nomor HP dan bukan nomor KTP (NIK). Menyimpan nomor KTP berisiko tinggi terkait denda UU PDP, dan aplikasi ini juga belum mengikuti standar ISO 27001 tentang Sistem Manajemen Keamanan Informasi. Nomor HP dipilih sebagai pendekatan yang risikonya lebih rendah; sisanya silakan sesuaikan sendiri.

### Catatan pembuat

Proyek ini dibuat sepenuhnya dengan cara vibe coding memakai Gemini 4 Neon. Latar belakang saya adalah ABAP Developer, bukan Go Developer ataupun Web Developer, jadi jangan terlalu keras menilai kodenya. Saya hanya memanfaatkan tool Agentic AI yang ada. Di tengah tren banyak orang membuat SaaS dengan vibe coding lalu menjualnya, saya lebih memilih membagikannya secara open source. Saya sendiri sering terbantu oleh AI dan komunitas open source saat dulu kesulitan membangun aplikasi web, jadi saya senang kalau proyek ini bisa membantu pemilik usaha kos lainnya.

### Tampilan depan dan kustomisasi

Frontend sengaja dibuat sederhana memakai template HTML Go, CSS biasa, dan Vanilla JS (`web/templates`, `web/static`) supaya tetap ringan, cepat dibuka di HP, dan fokus membantu proses pembayaran. Kalau kamu ingin tampilan yang lebih modern atau mau ganti ke framework frontend lain, silakan ubah atau bangun ulang UI/UX-nya sendiri.

### Payment gateway dan notifikasi WhatsApp

- Midtrans QRIS (`internal/gateway/midtrans.go`): sudah dites dan siap pakai. Tinggal isi `MIDTRANS_SERVER_KEY` dan atur URL webhook di dashboard Midtrans. Kalau `MIDTRANS_SERVER_KEY` dan `XENDIT_SECRET_KEY` dikosongkan di `.env`, opsi QRIS otomatis nonaktif (abu-abu) di halaman bayar dan penghuni langsung diarahkan ke Transfer Bank atau Tunai.
- Xendit QRIS (`internal/gateway/xendit.go`): baru berupa boilerplate placeholder dan belum dites. Silakan lanjutkan, tes sendiri, atau ganti dengan penyedia pembayaran lain kalau dibutuhkan.
- Transfer bank dan tunai: sudah tersedia upload bukti bayar dengan pengecekan OCR Tesseract untuk transfer bank, serta verifikasi manual oleh admin untuk tunai atau kasus yang butuh dicek ulang. Tombol `Tandai Lunas` di Kelola Kamar otomatis dikunci kalau masih ada bukti bayar yang menunggu verifikasi supaya dicek dulu di `/atur/verifikasi`.
- Kwitansi PDF sisi klien (`GET /kwitansi/{invoice_id}`): link bertanda tangan HMAC-SHA256 yang berlaku 7 hari otomatis dikirim lewat pesan WhatsApp `LUNAS` (tanpa PII, dengan watermark kriptografi `LUNAS · XXXX-XXXX` yang hanya muncul saat cetak/Simpan PDF). Di mode lokal (`APP_ENV=development`), `APP_DOMAIN` placeholder seperti `kos.example.com` otomatis diganti ke IP LAN komputer supaya bisa langsung dibuka dari HP di Wi-Fi yang sama.
- Notifikasi WhatsApp lewat Fonnte (`internal/notify/fonnte.go`): sudah dites dan siap pakai. Tinggal isi `FONNTE_TOKEN` di `.env` dan daftarkan nomor pemilik/admin di `/atur/notifikasi` supaya langsung dapat pesan setiap ada pembayaran masuk, ditolak, atau menunggu verifikasi (plus pengingat H-3 otomatis ke penghuni). Kalau kamu pakai layanan WA lain, silakan ganti sendiri.

### Struktur proyek

- `cmd/server/main.go`: server HTTP, pembaca `.env`, inisialisasi admin (`--init-admin`), dan jadwal pengingat H-3.
- `internal/db`: skema SQLite WAL untuk lokasi kos, kamar, tagihan, bukti bayar, role RBAC, rekening bank, dan log deduplikasi notifikasi.
- `internal/vault`: penyimpanan data penghuni terenkripsi (`data/tenants.json` memakai HMAC-SHA256 dan AES-256-GCM) serta normalisasi nomor HP Indonesia (`08...` menjadi `628...`).
- `internal/gateway`: antarmuka `PaymentGateway` dengan adapter Midtrans (sudah dites) dan Xendit (boilerplate).
- `internal/notify`: klien Fonnte tanpa dependensi tambahan dan format pesan WhatsApp.
- `internal/ocr`: validasi tangkapan layar bukti transfer memakai Tesseract OCR.
- `internal/handlers`: routing `net/http`, sesi admin bertanda tangan HMAC (`HttpOnly`, `SameSite=Strict`), RBAC, rate limiter, dan generator stiker QR pintu.
- `web/templates`, `web/static`: file HTML, CSS, Vanilla JS, manifest PWA, dan Service Worker yang tertanam di binary.

### Menjalankan di lokal

```bash
cp .env.example .env
# Edit .env: isi APP_HMAC_SECRET, serta opsional MIDTRANS_SERVER_KEY (kosongkan jika QRIS belum dipakai) dan FONNTE_TOKEN

go build -o kosan ./cmd/server
./kosan --init-admin --admin-user owner --admin-pass "ganti-sandi-kuat"
./kosan
```

Daftar halaman utama:
- `http://localhost:8080/` (halaman login saat belum masuk; ringkasan status kamar setelah login)
- `http://localhost:8080/atur` (dashboard admin, lokasi kos, kamar, dan penghuni)
- `http://localhost:8080/atur/verifikasi` (verifikasi bukti bayar dengan filter bulan, paginasi 10/halaman, dan cek nomor invoice)
- `http://localhost:8080/atur/keuangan` (rekap kas masuk/keluar dan jurnal keuangan per lokasi/bulan)
- `http://localhost:8080/atur/notifikasi` (daftar nomor WA pemilik/admin penerima notifikasi)
- `http://localhost:8080/atur/bank` (daftar rekening bank transfer)
- `http://localhost:8080/atur/users` (pengguna dan role bertingkat)
- `http://localhost:8080/atur/print-qr` (cetak stiker QR untuk pintu kamar)
- `http://localhost:8080/<place-slug>/bayar/<room>` (halaman pembayaran publik untuk penghuni)
- `http://localhost:8080/kwitansi/<invoice-id>?exp=...&sig=...` (kwitansi PDF sisi klien bertanda tangan HMAC, berlaku 7 hari)

### Deploy dengan Docker

```bash
cp .env.example .env
# Edit .env: isi APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, MIDTRANS_SERVER_KEY, FONNTE_TOKEN

docker compose run --rm kosan --init-admin --admin-user owner --admin-pass "ganti-sandi-kuat"
# Hanya aplikasi (127.0.0.1:8080):
docker compose up -d --build
# Atau sekaligus Caddy untuk HTTPS otomatis:
docker compose --profile proxy up -d --build
```

### Deploy otomatis ke VPS (GitHub Actions atau skrip lokal)

File `deploy/deploy_vps.sh` dan `.github/workflows/deploy.yml` tidak menyimpan IP, domain, atau sandi secara hardcode. Semua nilai diambil dari variabel lingkungan atau GitHub Secrets, jadi orang lain tinggal clone atau fork repo ini.

#### Opsi 1: GitHub Actions

Tambahkan Repository Secrets di GitHub (`Settings -> Secrets and variables -> Actions`):

| Secret | Wajib | Keterangan |
|--------|-------|------------|
| `VPS_HOST` | Ya | Target SSH, misalnya `ubuntu@203.0.113.10` |
| `VPS_SSH_KEY` | Ya | Private SSH key yang cocok dengan `~/.ssh/authorized_keys` di VPS |
| `VPS_PORT` | Tidak | Port SSH (bawaan `22`) |
| `APP_DOMAIN` | Deploy pertama | Domain untuk HTTPS Caddy, misalnya `kos.example.com` (bawaan `:80`) |
| `ADMIN_USER` | Deploy pertama | Username super admin awal (bawaan `owner`) |
| `ADMIN_PASS` | Deploy pertama | Password super admin awal (menjalankan `--init-admin` jika tabel user masih kosong) |

Setelah push ke branch `main` (atau menjalankan workflow `Deploy to VPS` secara manual), GitHub Actions akan menjalankan `go test`, mengompilasi binary Linux `amd64`, lalu men-deploy ke VPS dengan `systemd` dan Caddy.

#### Opsi 2: Jalankan `deploy/deploy_vps.sh` dari komputer lokal

Buat file `.env.deploy` di root repo (file ini sudah masuk `.gitignore`):

```env
VPS_HOST=ubuntu@203.0.113.10
APP_DOMAIN=kos.example.com
ADMIN_USER=owner
ADMIN_PASS=ganti-sandi-kuat
```

Lalu jalankan:

```bash
bash deploy/deploy_vps.sh
```

Lihat [vps_notes.md](vps_notes.md) untuk rekomendasi spesifikasi VPS, pembuatan swap, dan checklist keamanan produksi.

### Konfigurasi Midtrans, Xendit, dan Fonnte

Midtrans (sudah dites dan siap pakai):
1. Isi `PAYMENT_PROVIDER=midtrans`, `PAYMENT_IS_PRODUCTION=false` (ubah ke `true` saat live), dan `MIDTRANS_SERVER_KEY=...` di `.env`.
2. Di dashboard Midtrans (`Settings -> Configuration`), isi Payment Notification URL dengan `https://<APP_DOMAIN>/api/webhook/gateway`.
3. Daftarkan penghuni di `/atur`, buka `/<place>/bayar/<room>`, masukkan nomor HP penghuni, lalu coba bayar QRIS yang muncul.

Xendit (boilerplate, belum dites):
1. Isi `PAYMENT_PROVIDER=xendit`, `XENDIT_SECRET_KEY=...`, dan `XENDIT_WEBHOOK_TOKEN=...` di `.env`.
2. Di dashboard Xendit, arahkan URL callback QR Code ke `https://<APP_DOMAIN>/api/webhook/gateway`.
3. Cek dan tes `internal/gateway/xendit.go` terlebih dahulu sebelum dipakai di produksi.

Fonnte WhatsApp (sudah dites dan siap pakai):
1. Isi `FONNTE_TOKEN=<token-device-fonnte>` di `.env`, lalu restart server.
2. Tambahkan nomor WhatsApp pemilik atau pengurus kos di `/atur/notifikasi` supaya langsung mendapat notifikasi setiap transaksi.

---

## English

Mobile-oriented Go, SQLite (WAL), and encrypted JSON vault web app for boarding house (kosan) room monitoring and monthly rent collection. It runs under 50 MB RAM on a 1 GB Ubuntu VPS and stores no plain tenant phone numbers in SQLite or logs.

You can run this project as-is after setting your keys, or modify the codebase to fit your own business. Hopefully it helps other boarding house owners manage daily payments more easily.

### Video tutorial

https://github.com/muawaw/kos/raw/main/docs/kosan-tutorial.mp4

If the inline player does not load, open [docs/kosan-tutorial.mp4](docs/kosan-tutorial.mp4) directly.

### Security and data privacy

Security is up to you, and I strongly encourage adding your own hardening since this app handles sensitive data. Right now it only uses basic encryption (HMAC-SHA256 and AES-256-GCM) so non-technical people cannot easily read sensitive fields. It has never been pentested or security-audited, so experienced engineers may consider it too risky out of the box.

I use the tenant's mobile phone number as the verification key instead of an Indonesian ID card number (No. KTP). Storing KTP numbers carries real legal risk under Indonesia's UU PDP (Personal Data Protection Law), and this project is not built under ISO 27001 (Information Security Management System). Using a phone number is the less risky option; everything beyond that is up to you.

### Author's note

This project was vibe-coded with Gemini 4 Neon. My background is ABAP development, not Go or web development, so go easy on the code. I am just making the most of Agentic AI tools. In an era where people vibe-code SaaS apps and sell everything, I prefer sharing this as open source. I used to struggle building web apps myself and open source always came to the rescue, so I am glad if this helps fellow boarding house owners.

### Frontend and customization

The frontend uses server-rendered Go HTML templates, plain CSS, and Vanilla JS (`web/templates`, `web/static`) with a mobile-first layout so it stays light, fast on phones, and focused on payment tracking. Feel free to redesign the UI/UX or replace the frontend with your preferred stack.

### Payment gateways and WhatsApp notifications

- Midtrans QRIS (`internal/gateway/midtrans.go`): tested and ready to use. Set `MIDTRANS_SERVER_KEY` and configure the webhook URL in Midtrans Dashboard. Leaving `MIDTRANS_SERVER_KEY` and `XENDIT_SECRET_KEY` empty disables QRIS cleanly (greyed out on `/bayar` and defaults to Bank Transfer or Cash).
- Xendit QRIS (`internal/gateway/xendit.go`): boilerplate placeholder only and not tested yet. Feel free to test, finish, or swap in another provider.
- Bank transfer and cash: includes proof upload with Tesseract OCR verification for bank transfers and manual admin review for cash or edge cases. Manual `Tandai Lunas` in room management is blocked while a proof is still waiting for review in `/atur/verifikasi`.
- Client-side PDF receipt (`GET /kwitansi/{invoice_id}`): 7-day HMAC-SHA256 signed link appended to the WhatsApp `LUNAS` receipt (zero PII, with a print-only cryptographic watermark `LUNAS · XXXX-XXXX`). In `APP_ENV=development`, placeholder domains like `kos.example.com` automatically resolve outbound WhatsApp links to your machine's LAN IPv4 so phones on the same Wi-Fi can open them.
- WhatsApp notifications via Fonnte (`internal/notify/fonnte.go`): tested and ready to use. Set `FONNTE_TOKEN` in `.env` and add owner/admin numbers in `/atur/notifikasi` to receive alerts on paid, rejected, and pending transactions (plus automated D-3 tenant reminders). Feel free to replace Fonnte with another WhatsApp provider if you prefer.

### Project structure

- `cmd/server/main.go`: HTTP server, `.env` loader, `--init-admin` CLI initializer, and D-3 reminder scheduler.
- `internal/db`: SQLite WAL schema for places, rooms, invoices, payment proofs, RBAC roles, bank accounts, and notification deduplication.
- `internal/vault`: encrypted JSON tenant vault (`data/tenants.json` using HMAC-SHA256 and AES-256-GCM) and Indonesian phone normalization (`08...` to `628...`).
- `internal/gateway`: `PaymentGateway` interface with Midtrans (tested) and Xendit (boilerplate) adapters.
- `internal/notify`: zero-dependency Fonnte WhatsApp client and message templates.
- `internal/ocr`: Tesseract OCR validation for bank transfer screenshots.
- `internal/handlers`: `net/http` routes, HMAC-signed `HttpOnly` `SameSite=Strict` sessions, RBAC, rate limiter, and printable door QR generator.
- `web/templates`, `web/static`: embedded mobile-first HTML, CSS, Vanilla JS, PWA manifest, and Service Worker.

### Local quickstart

```bash
cp .env.example .env
# Edit .env: set APP_HMAC_SECRET, plus optional MIDTRANS_SERVER_KEY (leave empty to keep QRIS inactive) and FONNTE_TOKEN

go build -o kosan ./cmd/server
./kosan --init-admin --admin-user owner --admin-pass "change-this-password"
./kosan
```

Main routes:
- `http://localhost:8080/` (login page when logged out; room status overview when logged in)
- `http://localhost:8080/atur` (admin dashboard, places, rooms, and tenants)
- `http://localhost:8080/atur/verifikasi` (payment proof verification with month filter, 10/page pagination, and inline invoice checker)
- `http://localhost:8080/atur/keuangan` (cashflow summary and accounting journal by location/month)
- `http://localhost:8080/atur/notifikasi` (owner/admin WhatsApp alert recipients)
- `http://localhost:8080/atur/bank` (bank transfer accounts)
- `http://localhost:8080/atur/users` (users and hierarchical RBAC roles)
- `http://localhost:8080/atur/print-qr` (printable door QR stickers)
- `http://localhost:8080/<place-slug>/bayar/<room>` (public tenant payment page)
- `http://localhost:8080/kwitansi/<invoice-id>?exp=...&sig=...` (7-day HMAC-signed client-side PDF receipt)

### Docker deployment

```bash
cp .env.example .env
# Edit .env: set APP_ENV=production, APP_DOMAIN, APP_HMAC_SECRET, MIDTRANS_SERVER_KEY, FONNTE_TOKEN

docker compose run --rm kosan --init-admin --admin-user owner --admin-pass "change-this-password"
# App only (127.0.0.1:8080):
docker compose up -d --build
# Or with Caddy automatic HTTPS:
docker compose --profile proxy up -d --build
```

### VPS auto-deploy (GitHub Actions or local script)

`deploy/deploy_vps.sh` and `.github/workflows/deploy.yml` contain no hardcoded hosts or credentials. All values come from environment variables or GitHub Secrets so anyone can clone or fork the repo.

#### Option 1: GitHub Actions

Add these Repository Secrets in GitHub (`Settings -> Secrets and variables -> Actions`):

| Secret | Required | Description |
|--------|----------|-------------|
| `VPS_HOST` | Yes | SSH target, e.g. `ubuntu@203.0.113.10` |
| `VPS_SSH_KEY` | Yes | Private SSH key matching `~/.ssh/authorized_keys` on the VPS |
| `VPS_PORT` | No | SSH port (defaults to `22`) |
| `APP_DOMAIN` | First run | Domain for Caddy HTTPS, e.g. `kos.example.com` (defaults to `:80`) |
| `ADMIN_USER` | First run | Initial super admin username (defaults to `owner`) |
| `ADMIN_PASS` | First run | Initial super admin password (runs `--init-admin` when DB has 0 users) |

Push to `main` (or trigger `Deploy to VPS` manually) to run `go test`, cross-compile the Linux `amd64` binary, and deploy with `systemd` and Caddy.

#### Option 2: Local `deploy/deploy_vps.sh`

Create a gitignored `.env.deploy` file in the repo root:

```env
VPS_HOST=ubuntu@203.0.113.10
APP_DOMAIN=kos.example.com
ADMIN_USER=owner
ADMIN_PASS=change-this-password
```

Then run:

```bash
bash deploy/deploy_vps.sh
```

See [vps_notes.md](vps_notes.md) for VPS sizing, swap setup, and production security checklist.

### Midtrans, Xendit, and Fonnte setup

Midtrans (tested and ready):
1. Set `PAYMENT_PROVIDER=midtrans`, `PAYMENT_IS_PRODUCTION=false` (or `true` for live), and `MIDTRANS_SERVER_KEY=...` in `.env`.
2. In Midtrans Dashboard (`Settings -> Configuration`), set Payment Notification URL to `https://<APP_DOMAIN>/api/webhook/gateway`.
3. Assign a room in `/atur`, open `/<place>/bayar/<room>`, verify with the tenant's phone number, and pay the generated QRIS.

Xendit (boilerplate, not tested):
1. Set `PAYMENT_PROVIDER=xendit`, `XENDIT_SECRET_KEY=...`, and `XENDIT_WEBHOOK_TOKEN=...` in `.env`.
2. In Xendit Dashboard, set the QR Code callback URL to `https://<APP_DOMAIN>/api/webhook/gateway`.
3. Review and test `internal/gateway/xendit.go` before using it in production.

Fonnte WhatsApp (tested and ready):
1. Set `FONNTE_TOKEN=<your-fonnte-device-token>` in `.env` and restart the server.
2. Add your owner/admin WhatsApp number(s) in `/atur/notifikasi` to receive transaction alerts.
