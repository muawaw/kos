# UI/UX Design Spec & Indonesian Daily Copywriting Guide

## 1. UX Principles (Zero Learning Curve)
1. **Mobile-First Thumb Zone:** Primary actions sit within easy thumb reach on 360px–414px screens; scales cleanly to 2-column/4-column grids on tablets and desktops.
2. **Color & Icon Redundancy (Colorblind-Safe):** Never rely on color alone. Pair status colors with bold Indonesian labels and clear icons (`✓ Lunas`, `! Belum Bayar`, `— Kosong`).
3. **Zero Clutter:** No charts, no accounting jargon, no hidden hamburger menus on the main view.
4. **Casual, Clear Daily Indonesian:** Avoid stiff bureaucratic language (*"Silakan melakukan otentikasi kredensial"* $\rightarrow$ use *"Masukkan nomor HP yang didaftarkan pas masuk kos"*).

---

## 2. Screen-by-Screen UI & Indonesian Copywriting

### Screen 1: Main Status View (`/`)
* **Header:**
  * Title: `Status Kosan — Desember 2026`
  * Summary Pill Bar:
    * `Terisi: 14/16 Kamar`
    * `Sudah Bayar: 11` (Green badge)
    * `Belum Bayar: 3` (Red badge)
* **Filter Tabs (Big tap targets):**
  * `[ Semua (16) ]`  `[ Belum Bayar (3) ]`  `[ Lunas (11) ]`  `[ Kosong (2) ]`
* **Room Card States:**
  * **Occupied + Unpaid (High Contrast Red Border/Tint):**
    * `Kamar 104`
    * `Terisi • Jatuh tempo tgl 5`
    * Badge: `BELUM BAYAR`
  * **Occupied + Paid (Calm Green Tint):**
    * `Kamar 101`
    * `Terisi • Lunas tgl 2 Des`
    * Badge: `LUNAS ✓`
  * **Vacant (Neutral Gray):**
    * `Kamar 102`
    * `Kamar Kosong`
    * Badge: `KOSONG`
* **Footer (Discreet Admin Entry):**
  * Small muted link at bottom: `Pengaturan Admin` (links to `/atur`).

---

### Screen 2: Tenant Payment Page (`/bayar/104`)
* **State A: Phone Verification Form**
  * Title: `Bayar Kos — Kamar 104`
  * Price Card:
    * Label: `Tagihan Bulan Desember 2026`
    * Amount: `Rp 1.500.000`
  * Input Field:
    * Label: `Nomor HP / WhatsApp Kamu`
    * Placeholder: `Contoh: 08123456789`
    * Helper text: `Pakai nomor HP yang didaftarkan pas awal masuk kos ya.`
  * Primary CTA Button (Full-width, 52px height):
    * `Lanjut Bayar QRIS`
  * Error Message (if phone doesn't match):
    * `Nomor HP nggak cocok sama data kamar ini. Coba cek lagi atau hubungi penjaga kos.`

* **State B: Active Dynamic QRIS Display**
  * Top Badge: `Kamar 104 • Rp 1.500.000`
  * Instruction Text:
    * `Scan QR di bawah pakai BCA Mobile, Livin', GoPay, DANA, OVO, atau aplikasi bank lainnya. Nominal otomatis pas, nggak perlu ketik manual.`
  * QR Code Box (White background, generous quiet zone padding)
  * Secondary Button (Crucial for single-phone tenants!):
    * `Simpan Gambar QR ke Galeri`
    * Tiny tip underneath: `Kalau bayar pakai HP ini, simpan gambar QR-nya lalu buka aplikasi bank/e-wallet dan pilih "Upload dari Galeri".`
  * Live Status Indicator:
    * `Menunggu pembayaran... Halaman ini otomatis berubah kalau sudah masuk.`

* **State C: Payment Success (`PAID`)**
  * Big Green Checkmark Icon
  * Heading: `Pembayaran Berhasil!`
  * Subtext: `Terima kasih, tagihan Kamar 104 bulan Desember 2026 (Rp 1.500.000) sudah lunas. Nggak perlu kirim bukti transfer ke penjaga kos.`

* **State D: Guardrails (Already Paid or Vacant Room)**
  * If already paid: `Kamar 104 bulan ini sudah LUNAS. Nggak perlu bayar lagi ya.`
  * If room is vacant: `Kamar 104 statusnya masih kosong. Hubungi penjaga kos kalau kamu penghuni baru.`

---

### Screen 3: Admin Login & Room Config (`/atur`)
* **Login Screen:**
  * Heading: `Masuk Pengaturan Kos`
  * Input 1: `Username`
  * Input 2: `Kata Sandi`
  * Button: `Masuk`
  * Error: `Username atau kata sandi salah.`

* **Config Dashboard (Mobile-friendly list of rooms):**
  * Each room row has two simple actions:
    * If Vacant (`Kosong`): Button `[ + Isi Kamar ]`
      * Opens bottom sheet/modal:
        * `Isi Kamar 102`
        * Input: `Nomor HP Penghuni Baru` (Placeholder: `0812...`)
        * Helper: `Nomor HP langsung diacak (enkripsi) demi keamanan data.`
        * Input: `Tanggal Jatuh Tempo Tiap Bulan` (Default: `5`)
        * Button: `Simpan Penghuni`
    * If Occupied (`Terisi`): Button `[ Kosongkan ]` & `[ Ubah Harga ]`
      * Confirmation dialog before vacating:
        * `Yakin mau kosongkan Kamar 104? Data penghuni lama bakal dihapus dari kamar ini.`
        * Buttons: `[ Batal ]`  `[ Ya, Kosongkan ]`