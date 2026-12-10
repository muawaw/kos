package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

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
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermBankManage) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin mengatur rekening bank.", http.StatusForbidden)
		return
	}
	banks, err := s.db.ListBankAccounts()
	if err != nil {
		http.Error(w, "Gagal memuat daftar rekening bank.", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "admin_bank.html", map[string]any{
		"Title":         "Rekening Bank Transfer",
		"User":          u,
		"CurrentUser":   u,
		"Banks":         banks,
		"CanRevealBank": canRevealBank(u),
	})
}

func canRevealBank(u *db.User) bool {
	if u == nil {
		return false
	}
	return u.Role == db.RoleSuperAdmin || u.Role == db.RoleAdminUser
}

func (s *Server) signBankChallenge(username string, expUnix int64, answer string) string {
	payload := fmt.Sprintf("bank_reveal|%s|%d|%s", username, expUnix, answer)
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%d|%s", username, expUnix, sig)))
}

func (s *Server) verifyBankChallenge(token, username, answer string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return false
	}
	if parts[0] != username {
		return false
	}
	expUnix, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || s.now().Unix() > expUnix {
		return false
	}
	payload := fmt.Sprintf("bank_reveal|%s|%d|%s", username, expUnix, strings.TrimSpace(answer))
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(parts[2]), []byte(expectedSig))
}

func (s *Server) handleAdminBankChallenge(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canRevealBank(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin dan Admin User yang boleh melihat nomor rekening."})
		return
	}
	n1, err1 := rand.Int(rand.Reader, big.NewInt(40))
	n2, err2 := rand.Int(rand.Reader, big.NewInt(17))
	if err1 != nil || err2 != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal membuat tantangan verifikasi."})
		return
	}
	a := int(n1.Int64()) + 10
	b := int(n2.Int64()) + 3
	exp := s.now().Add(2 * time.Minute).Unix()
	token := s.signBankChallenge(u.Username, exp, strconv.Itoa(a+b))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{
		"token":  token,
		"prompt": fmt.Sprintf("Berapa hasil dari %d + %d?", a, b),
	})
}

func (s *Server) handleAdminBankReveal(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canRevealBank(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin dan Admin User yang boleh melihat nomor rekening."})
		return
	}
	var req struct {
		ID     int64  `json:"id"`
		Token  string `json:"token"`
		Answer string `json:"answer"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if req.ID <= 0 || strings.TrimSpace(req.Token) == "" || strings.TrimSpace(req.Answer) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Lengkapi jawaban verifikasi terlebih dahulu."})
		return
	}
	if !s.verifyBankChallenge(req.Token, u.Username, req.Answer) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Jawaban verifikasi salah atau kedaluwarsa. Coba soal baru."})
		return
	}
	banks, err := s.db.ListBankAccounts()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memuat data rekening."})
		return
	}
	var target *db.BankAccount
	for i := range banks {
		if banks[i].ID == req.ID {
			target = &banks[i]
			break
		}
	}
	if target == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Rekening bank tidak ditemukan."})
		return
	}
	plain, err := s.vault.DecryptBankAccount(target.AccountNumberEnc)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mendekripsi nomor rekening."})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{
		"bank_name":      target.BankName,
		"account_number": plain,
		"account_holder": target.AccountHolder,
	})
}

func (s *Server) handleAdminCreateBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermBankManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menambah rekening bank."})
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

func (s *Server) handleAdminUpdateBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermBankManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah rekening bank."})
		return
	}
	var req struct {
		ID            int64  `json:"id"`
		BankName      string `json:"bank_name"`
		AccountNumber string `json:"account_number"`
		AccountHolder string `json:"account_holder"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	var enc, masked string
	if acct := strings.TrimSpace(req.AccountNumber); acct != "" {
		var err error
		enc, err = s.vault.EncryptBankAccount(acct)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		masked = vault.MaskAccountNumber(acct)
	}
	if err := s.db.UpdateBankAccount(req.ID, req.BankName, enc, masked, req.AccountHolder); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminActivateBank(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermBankManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengaktifkan rekening."})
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
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermBankManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menghapus rekening."})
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

// Places, Rooms & Invoice CRUD
func (s *Server) handleAdminCreatePlace(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermPlaceManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menambah lokasi kos."})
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
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermPlaceManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah lokasi kos."})
		return
	}
	var req struct {
		OldSlug string `json:"old_slug"`
		NewSlug string `json:"new_slug"`
		Slug    string `json:"slug"`
		Name    string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	oldSlug := strings.TrimSpace(req.OldSlug)
	if oldSlug == "" {
		oldSlug = strings.TrimSpace(req.Slug)
	}
	newSlug := strings.ToLower(strings.TrimSpace(req.NewSlug))
	if newSlug == "" {
		newSlug = oldSlug
	}
	if err := s.db.UpdatePlace(oldSlug, newSlug, req.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if oldSlug != newSlug {
		if err := s.vault.RenamePlace(oldSlug, newSlug); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Lokasi diubah, tapi gagal migrasi vault: " + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true", "slug": newSlug})
}

func (s *Server) handleAdminDeletePlace(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermPlaceManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menghapus lokasi kos."})
		return
	}
	var req struct {
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if err := s.db.DeletePlace(slug); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = s.vault.DeletePlace(slug)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminCreateRoom(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menambah kamar."})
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
	placeSlug := strings.TrimSpace(req.PlaceSlug)
	if placeSlug == "" {
		placeSlug = s.firstPlaceSlug()
	}
	if !u.CanAccessPlace(placeSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	if err := s.db.CreateRoom(placeSlug, req.RoomNumber, req.Floor, req.MonthlyPrice, req.DueDay); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Gagal menambah kamar (nomor kamar mungkin sudah ada)."})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminUpdateRoom(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah kamar."})
		return
	}
	var req struct {
		PlaceSlug     string `json:"place_slug"`
		OldRoomNumber string `json:"old_room_number"`
		RoomNumber    string `json:"room_number"`
		Floor         int    `json:"floor"`
		MonthlyPrice  int    `json:"monthly_price"`
		DueDay        int    `json:"due_day"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	placeSlug := strings.TrimSpace(req.PlaceSlug)
	if placeSlug == "" {
		placeSlug = s.firstPlaceSlug()
	}
	if !u.CanAccessPlace(placeSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	oldRoom := strings.TrimSpace(req.OldRoomNumber)
	newRoom := strings.TrimSpace(req.RoomNumber)
	if oldRoom == "" {
		oldRoom = newRoom
	}
	if newRoom == "" {
		newRoom = oldRoom
	}
	if err := s.db.UpdateRoom(placeSlug, oldRoom, newRoom, req.Floor, req.MonthlyPrice, req.DueDay); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if oldRoom != newRoom {
		if err := s.vault.RenameRoom(placeSlug, oldRoom, newRoom); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Kamar diubah, tapi gagal migrasi vault: " + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteRoom(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menghapus kamar."})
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
	placeSlug := strings.TrimSpace(req.PlaceSlug)
	if placeSlug == "" {
		placeSlug = s.firstPlaceSlug()
	}
	if !u.CanAccessPlace(placeSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	if err := s.db.DeleteRoom(placeSlug, req.RoomNumber); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = s.vault.VacateTenant(placeSlug, req.RoomNumber)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminInvoiceStatus(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermPaymentVerify) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah status pembayaran."})
		return
	}
	var req struct {
		PlaceSlug  string `json:"place_slug"`
		RoomNumber string `json:"room_number"`
		Status     string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	placeSlug := strings.TrimSpace(req.PlaceSlug)
	if placeSlug == "" {
		placeSlug = s.firstPlaceSlug()
	}
	if !u.CanAccessPlace(placeSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	period := s.now().Format("2006-01")
	if strings.EqualFold(strings.TrimSpace(req.Status), "PAID") {
		hasPending, err := s.db.HasPendingRoomProof(placeSlug, req.RoomNumber, period)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memeriksa bukti pembayaran yang menunggu."})
			return
		}
		if hasPending {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "Masih ada bukti pembayaran yang menunggu verifikasi untuk kamar ini. Cek dan konfirmasi lewat menu Verifikasi Pembayaran dulu.",
			})
			return
		}
	}
	if err := s.db.SetRoomInvoiceStatus(placeSlug, req.RoomNumber, period, req.Status); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.EqualFold(strings.TrimSpace(req.Status), "PAID") {
		if inv, err := s.db.GetCurrentInvoice(placeSlug, req.RoomNumber, period); err == nil && inv != nil {
			s.notifyPaidReceipt(inv.InvoiceID, "Konfirmasi Admin")
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminNotifyPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !canRevealBank(u) {
		http.Error(w, "Akses ditolak: hanya Super Admin dan Admin User yang bisa mengatur notifikasi WhatsApp.", http.StatusForbidden)
		return
	}
	phones, err := s.db.ListAdminNotifyPhones()
	if err != nil {
		http.Error(w, "Gagal memuat daftar penerima notifikasi.", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, "admin_notifikasi.html", map[string]any{
		"Title":         "Notifikasi WhatsApp Admin",
		"User":          u,
		"CurrentUser":   u,
		"Phones":        phones,
		"FonnteEnabled": s.notifier != nil && s.notifier.Enabled(),
	})
}

func (s *Server) handleAdminCreateNotifyPhone(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canRevealBank(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin dan Admin User yang boleh menambah nomor notifikasi."})
		return
	}
	var req struct {
		Label string `json:"label"`
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	normalized, err := vault.NormalizePhone(req.Phone)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nomor WhatsApp tidak valid (contoh: 081234567890)."})
		return
	}
	enc, err := s.vault.EncryptPhone(normalized)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengenkripsi nomor WhatsApp."})
		return
	}
	masked := vault.MaskAccountNumber(normalized)
	if _, err := s.db.CreateAdminNotifyPhone(req.Label, enc, masked); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminToggleNotifyPhone(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canRevealBank(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akses ditolak."})
		return
	}
	var req struct {
		ID       int64 `json:"id"`
		IsActive bool  `json:"is_active"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.ToggleAdminNotifyPhone(req.ID, req.IsActive); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteNotifyPhone(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canRevealBank(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akses ditolak."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.DeleteAdminNotifyPhone(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

var _ = db.DefaultPlaceSlug
