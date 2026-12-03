package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/vault"
)

const QRISAdminFeeIDR = 4000

// CalculateQRISFee adds the flat Rp 4.000 QRIS admin fee.
func CalculateQRISFee(baseIDR int) (feeIDR int, totalIDR int) {
	if baseIDR <= 0 {
		return 0, 0
	}
	return QRISAdminFeeIDR, baseIDR + QRISAdminFeeIDR
}

// keyedLock serializes concurrent money operations (e.g. double-clicked QRIS charge) per room.
type keyedLock struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newKeyedLock() *keyedLock {
	return &keyedLock{locks: make(map[string]*sync.Mutex)}
}

func (k *keyedLock) Lock(key string) func() {
	k.mu.Lock()
	m, ok := k.locks[key]
	if !ok {
		m = &sync.Mutex{}
		k.locks[key] = m
	}
	k.mu.Unlock()
	m.Lock()
	return func() { m.Unlock() }
}

// handleTenantBankInfo verifies tenant phone HMAC first, then decrypts active bank account server-side only.
func (s *Server) handleTenantBankInfo(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Terlalu banyak percobaan. Tunggu 1 menit lalu coba lagi ya.",
		})
		return
	}
	placeSlug := strings.TrimSpace(r.PathValue("place"))
	roomNum := strings.TrimSpace(r.PathValue("room"))

	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format permintaan tidak valid."})
		return
	}
	room, err := s.db.GetRoom(placeSlug, roomNum)
	if err != nil || room == nil || !room.IsOccupied {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Kamar ini tidak tersedia untuk pembayaran."})
		return
	}
	matched, err := s.vault.VerifyTenantPhone(placeSlug, roomNum, req.Phone)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memverifikasi nomor HP."})
		return
	}
	if !matched {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "Nomor HP nggak cocok sama data kamar ini. Coba cek lagi atau hubungi penjaga kos.",
		})
		return
	}

	active, err := s.db.GetActiveBankAccount()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memuat rekening tujuan."})
		return
	}
	if active != nil {
		plain, err := s.vault.DecryptBankAccount(active.AccountNumberEnc)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mendekripsi rekening tujuan."})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{
			"bank_name":      active.BankName,
			"account_number": plain,
			"account_holder": active.AccountHolder,
		})
		return
	}

	// Fallback to .env bank info only if no DB bank account has been configured yet.
	if s.bank.AccountNumber == "" || strings.Contains(strings.ToLower(s.bank.AccountNumber), "belum diatur") {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "Rekening transfer belum diatur oleh pemilik kos. Hubungi penjaga kos atau pilih metode lain.",
		})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{
		"bank_name":      s.bank.BankName,
		"account_number": s.bank.AccountNumber,
		"account_holder": s.bank.AccountHolder,
	})
}

func (s *Server) handleAdminBankPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/atur", http.StatusSeeOther)
		return
	}
	if !u.IsSuperAdmin() {
		http.Error(w, "Akses ditolak: hanya Super Admin yang bisa mengatur rekening bank.", http.StatusForbidden)
		return
	}
	banks, err := s.db.ListBankAccounts()
	if err != nil {
		http.Error(w, "Gagal memuat daftar rekening bank.", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "admin_bank.html", map[string]any{
		"Title":       "Rekening Bank Transfer",
		"CurrentUser": u,
		"Banks":       banks,
	})
}

func (s *Server) handleAdminCreateBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menambah rekening bank."})
		return
	}
	var req struct {
		BankName      string `json:"bank_name"`
		AccountNumber string `json:"account_number"`
		AccountHolder string `json:"account_holder"`
		MakeActive    bool   `json:"make_active"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	enc, err := s.vault.EncryptBankAccount(req.AccountNumber)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	masked := vault.MaskAccountNumber(req.AccountNumber)
	if _, err := s.db.CreateBankAccount(req.BankName, enc, masked, req.AccountHolder, req.MakeActive); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminActivateBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa mengaktifkan rekening."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.SetActiveBankAccount(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menghapus rekening."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.DeleteBankAccount(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// Super Admin Places & Rooms CRUD
func (s *Server) handleAdminCreatePlace(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menambah lokasi kos."})
		return
	}
	var req struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.CreatePlace(req.Slug, req.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Gagal menambah lokasi: %v", err)})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminUpdatePlace(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa mengubah lokasi kos."})
		return
	}
	var req struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.UpdatePlace(req.Slug, req.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminCreateRoom(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menambah kamar."})
		return
	}
	var req struct {
		PlaceSlug    string `json:"place_slug"`
		RoomNumber   string `json:"room_number"`
		Floor        int    `json:"floor"`
		MonthlyPrice int    `json:"monthly_price"`
		DueDay       int    `json:"due_day"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.CreateRoom(req.PlaceSlug, req.RoomNumber, req.Floor, req.MonthlyPrice, req.DueDay); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Gagal menambah kamar (nomor kamar mungkin sudah ada)."})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteRoom(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menghapus kamar."})
		return
	}
	var req struct {
		PlaceSlug  string `json:"place_slug"`
		RoomNumber string `json:"room_number"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.DeleteVacantRoom(req.PlaceSlug, req.RoomNumber); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = s.vault.VacateTenant(req.PlaceSlug, req.RoomNumber)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

var _ = db.DefaultPlaceSlug
