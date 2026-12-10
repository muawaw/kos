package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/notify"
	"github.com/muawaw/kos/internal/ocr"
	"github.com/muawaw/kos/internal/storage"
)

type BankInfo struct {
	BankName      string
	AccountNumber string
	AccountHolder string
}

func (s *Server) handleLegacyBayarRedirect(w http.ResponseWriter, r *http.Request) {
	room := strings.TrimSpace(r.PathValue("room"))
	place := s.firstPlaceSlug()
	if room != "" {
		http.Redirect(w, r, "/"+place+"/bayar/"+room, http.StatusFound)
		return
	}
	http.Redirect(w, r, "/"+place+"/bayar", http.StatusFound)
}

func (s *Server) handleBayarPage(w http.ResponseWriter, r *http.Request) {
	placeSlug := strings.TrimSpace(r.PathValue("place"))
	selectedRoom := strings.TrimSpace(r.PathValue("room"))
	now := s.now()
	period := now.Format("2006-01")

	place, err := s.db.GetPlace(placeSlug)
	if err != nil {
		http.Error(w, "Gagal memuat lokasi kosan.", http.StatusInternalServerError)
		return
	}
	if place == nil {
		s.render(w, http.StatusNotFound, "bayar.html", map[string]any{
			"Title":     "Lokasi Tidak Ditemukan",
			"PlaceSlug": placeSlug,
			"NotFound":  true,
		})
		return
	}

	allRooms, err := s.db.ListRoomStatuses(place.Slug, period)
	if err != nil {
		http.Error(w, "Gagal memuat data kamar.", http.StatusInternalServerError)
		return
	}

	var occupiedRooms []db.RoomStatus
	var preselected *db.RoomStatus
	for i := range allRooms {
		rm := allRooms[i]
		if rm.IsOccupied {
			occupiedRooms = append(occupiedRooms, rm)
		}
		if selectedRoom != "" && rm.RoomNumber == selectedRoom {
			copyRm := rm
			preselected = &copyRm
		}
	}

	notFound := selectedRoom != "" && preselected == nil
	isVacant := preselected != nil && !preselected.IsOccupied
	isAlreadyPaid := preselected != nil && preselected.IsOccupied && preselected.InvoiceStatus == "PAID"
	isPendingVerification := false
	rejectedNote := ""

	if preselected != nil && preselected.IsOccupied {
		if latestProof, pErr := s.db.GetLatestRoomProof(place.Slug, preselected.RoomNumber, period); pErr == nil && latestProof != nil {
			isPending := latestProof.Status == db.ProofPendingManual || latestProof.Status == db.ProofPendingOCR
			inDelay := (latestProof.Method == db.MethodBankTransfer || latestProof.Method == db.MethodCash) &&
				now.Sub(latestProof.CreatedAt) < s.proofRevealWindow(latestProof.ID)
			if isPending || inDelay {
				isPendingVerification = true
				isAlreadyPaid = false
			} else if latestProof.Status == db.ProofRejected && !isAlreadyPaid {
				rejectedNote = latestProof.OCRNote
			}
		}
	}

	defaultRoom := selectedRoom
	var selectedInfo *db.RoomStatus
	if preselected != nil && preselected.IsOccupied {
		selectedInfo = preselected
	} else if selectedRoom == "" && len(occupiedRooms) > 0 {
		for i := range occupiedRooms {
			if occupiedRooms[i].InvoiceStatus != "PAID" {
				defaultRoom = occupiedRooms[i].RoomNumber
				selectedInfo = &occupiedRooms[i]
				break
			}
		}
		if selectedInfo == nil {
			defaultRoom = occupiedRooms[0].RoomNumber
			selectedInfo = &occupiedRooms[0]
		}
	}
	defaultAmount := 0
	isProrated := false
	prorateDays := 30
	dailyRateIDR := 0
	monthlyPrice := 0
	if selectedInfo != nil {
		defaultAmount = selectedInfo.ActiveAmountIDR
		if defaultAmount <= 0 {
			defaultAmount = selectedInfo.MonthlyPrice
		}
		isProrated = selectedInfo.IsProrated
		prorateDays = selectedInfo.ProrateDays
		dailyRateIDR = selectedInfo.DailyRateIDR
		monthlyPrice = selectedInfo.MonthlyPrice
	}

	title := "Bayar " + place.Name + " · " + FormatPeriodLabel(now)
	if selectedRoom != "" {
		title = "Bayar " + place.Name + " · Kamar " + selectedRoom
	}

	s.render(w, http.StatusOK, "bayar.html", map[string]any{
		"Title":                 title,
		"Place":                 place,
		"PlaceSlug":             place.Slug,
		"SelectedRoom":          defaultRoom,
		"RoomNumber":            selectedRoom,
		"PeriodLabel":           FormatPeriodLabel(now),
		"AmountIDR":             defaultAmount,
		"IsProrated":            isProrated,
		"ProrateDays":           prorateDays,
		"DailyRateIDR":          dailyRateIDR,
		"MonthlyPrice":          monthlyPrice,
		"OccupiedRooms":         occupiedRooms,
		"NotFound":              notFound,
		"IsVacant":              isVacant,
		"IsAlreadyPaid":         isAlreadyPaid,
		"IsPendingVerification": isPendingVerification,
		"RejectedNote":          rejectedNote,
		"QRISEnabled":           s.gateway != nil,
	})
}

func (s *Server) handleUploadProof(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Terlalu banyak percobaan. Tunggu 1 menit lalu coba lagi ya.",
		})
		return
	}
	if s.media == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Penyimpanan gambar belum siap."})
		return
	}

	placeSlug := strings.TrimSpace(r.PathValue("place"))
	roomNum := strings.TrimSpace(r.PathValue("room"))
	r.Body = http.MaxBytesReader(w, r.Body, storage.MaxUploadBytes+64*1024)
	if err := r.ParseMultipartForm(storage.MaxUploadBytes); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Ukuran foto terlalu besar (maksimal 10 MB) atau format tidak valid.",
		})
		return
	}

	phone := strings.TrimSpace(r.FormValue("phone"))
	method := strings.TrimSpace(r.FormValue("method"))
	if method != db.MethodBankTransfer && method != db.MethodCash {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Metode pembayaran tidak valid."})
		return
	}

	room, err := s.db.GetRoom(placeSlug, roomNum)
	if err != nil || room == nil || !room.IsOccupied {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Kamar ini tidak tersedia untuk pembayaran."})
		return
	}

	matched, err := s.vault.VerifyTenantPhone(placeSlug, roomNum, phone)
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

	now := s.now()
	inv, err := s.db.GetOrCreateInvoice(room, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyiapkan tagihan."})
		return
	}
	if inv.Status == "PAID" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "PAID"})
		return
	}
	if latestProof, _ := s.db.GetLatestRoomProof(placeSlug, room.RoomNumber, now.Format("2006-01")); latestProof != nil {
		isPending := latestProof.Status == db.ProofPendingManual || latestProof.Status == db.ProofPendingOCR
		inDelay := (latestProof.Method == db.MethodBankTransfer || latestProof.Method == db.MethodCash) &&
			now.Sub(latestProof.CreatedAt) < s.proofRevealWindow(latestProof.ID)
		if isPending || inDelay {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "Bukti pembayaran sebelumnya masih menunggu verifikasi. Muat ulang halaman ini nanti untuk cek status.",
			})
			return
		}
	}

	file, _, err := r.FormFile("proof_image")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Upload foto bukti pembayaran dulu ya."})
		return
	}
	defer file.Close()

	relPath, expiresAt, err := s.media.SaveCompressed(file, now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	proof, err := s.db.CreatePaymentProof(inv.InvoiceID, placeSlug, room.RoomNumber, method, relPath, expiresAt)
	if err != nil {
		log.Printf("create payment proof error place=%s room=%s: %v", placeSlug, room.RoomNumber, err)
		_ = s.media.Delete(relPath)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan bukti pembayaran."})
		return
	}

	if method == db.MethodBankTransfer {
		go s.runAsyncOCR(proof.ID, inv.InvoiceID, inv.AmountIDR, relPath, now)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":   proof.Status,
			"proof_id": proof.ID,
			"message":  "Bukti transfer diterima! Sistem sedang mengecek bukti transfer di latar belakang, verifikasi biasanya butuh 10 sampai 30 menit (pakai QRIS untuk konfirmasi instan).",
		})
		return
	}

	s.notifyAdminsPendingVerification(proof, "Pembayaran tunai perlu cek manual.")
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":   proof.Status,
		"proof_id": proof.ID,
		"message":  "Foto penyerahan tunai diterima! Verifikasi pembayaran tunai butuh waktu 10 sampai 30 menit karena pemilik kos harus cek dan konfirmasi manual dulu ya.",
	})
}

func (s *Server) runAsyncOCR(proofID int64, invoiceID string, amountIDR int, relPath string, uploadTime time.Time) {
	abs, err := s.media.AbsPath(relPath)
	if err != nil {
		_ = s.db.UpdateProofOCRResult(proofID, db.ProofPendingManual, "Gagal membaca path gambar.")
		if p, pErr := s.db.GetPaymentProof(proofID); pErr == nil && p != nil {
			s.notifyAdminsPendingVerification(p, "Gagal membaca path gambar.")
		}
		return
	}

	exp := ocr.ExpectedTransfer{
		AmountIDR:     amountIDR,
		BankName:      s.bank.BankName,
		AccountNumber: s.bank.AccountNumber,
		AccountHolder: s.bank.AccountHolder,
		UploadTime:    uploadTime,
	}
	if activeBank, bErr := s.db.GetActiveBankAccount(); bErr == nil && activeBank != nil {
		if plainAcct, dErr := s.vault.DecryptBankAccount(activeBank.AccountNumberEnc); dErr == nil && plainAcct != "" {
			exp.BankName = activeBank.BankName
			exp.AccountNumber = plainAcct
			exp.AccountHolder = activeBank.AccountHolder
		}
	}

	res := ocr.VerifyTransferScreenshot(context.Background(), abs, exp)
	switch res.Decision {
	case ocr.DecisionApprove:
		if _, err := s.db.MarkInvoicePaid(invoiceID, "OCR-BANK", s.now()); err != nil {
			log.Printf("ocr auto-paid db error proof=%d: %v", proofID, err)
			_ = s.db.UpdateProofOCRResult(proofID, db.ProofPendingManual, res.Summary+" (gagal update otomatis)")
			if p, pErr := s.db.GetPaymentProof(proofID); pErr == nil && p != nil {
				s.notifyAdminsPendingVerification(p, res.Summary)
			}
			return
		}
		_ = s.db.ReviewPaymentProof(proofID, db.ProofApproved, "system_ocr", res.Summary)
		s.notifyPaidReceiptWithDelay(invoiceID, "Transfer Bank", s.nonQRISDelay())
	case ocr.DecisionReject:
		_ = s.db.ReviewPaymentProof(proofID, db.ProofRejected, "system_ocr", res.Summary)
		if p, pErr := s.db.GetPaymentProof(proofID); pErr == nil && p != nil {
			s.notifyPaymentRejectedWithDelay(p, res.Summary, s.nonQRISDelay())
		}
	default:
		_ = s.db.UpdateProofOCRResult(proofID, db.ProofPendingManual, res.Summary)
		if p, pErr := s.db.GetPaymentProof(proofID); pErr == nil && p != nil {
			s.notifyAdminsPendingVerification(p, res.Summary)
		}
	}
}

func (s *Server) notifyAdminsPendingVerification(proof *db.PaymentProof, note string) {
	if s.notifier == nil || !s.notifier.Enabled() || s.vault == nil || proof == nil {
		return
	}
	key := fmt.Sprintf("proof-%d", proof.ID)
	claimed, err := s.db.ClaimNotification(key, db.NotifKindAdminPending, s.now())
	if err != nil || !claimed {
		return
	}
	methodLabel := "Transfer Bank"
	if strings.EqualFold(proof.Method, db.MethodCash) {
		methodLabel = "Tunai"
	}
	placeName := proof.PlaceName
	if placeName == "" {
		placeName = proof.PlaceSlug
	}
	msg := notify.FormatAdminPendingProofMessage(placeName, proof.RoomNumber, proof.TenantName, proof.AmountIDR, methodLabel, note, s.buildVerifyURL(proof.PlaceSlug))
	if s.sendToActiveAdmins(msg) == 0 {
		_ = s.db.ReleaseNotification(key, db.NotifKindAdminPending)
	}
}

func (s *Server) handleAdminVerifikasiPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin verifikasi pembayaran.", http.StatusForbidden)
		return
	}

	filterPlace := strings.TrimSpace(r.URL.Query().Get("place"))
	if u.PlaceSlug != "" {
		filterPlace = u.PlaceSlug
	}
	allMonths := r.URL.Query().Get("all_months") == "1"
	filterMonth := strings.TrimSpace(r.URL.Query().Get("month"))
	if allMonths {
		filterMonth = ""
	} else if filterMonth == "" {
		filterMonth = s.now().Format("2006-01")
	} else if _, parseErr := time.Parse("2006-01", filterMonth); parseErr != nil {
		filterMonth = s.now().Format("2006-01")
	}

	const perPage = 10
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	if page < 1 {
		page = 1
	}

	allPlaces, _ := s.db.ListPlaces()
	places := filterAccessiblePlaces(u, allPlaces)
	proofs, total, err := s.db.ListPaymentProofsPage(filterPlace, filterMonth, perPage, (page-1)*perPage)
	if err != nil {
		http.Error(w, "Gagal memuat daftar verifikasi.", http.StatusInternalServerError)
		return
	}
	totalPages := (total + perPage - 1) / perPage
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
		proofs, total, err = s.db.ListPaymentProofsPage(filterPlace, filterMonth, perPage, (page-1)*perPage)
		if err != nil {
			http.Error(w, "Gagal memuat daftar verifikasi.", http.StatusInternalServerError)
			return
		}
	}

	s.render(w, http.StatusOK, "admin_verifikasi.html", map[string]any{
		"Title":           "Verifikasi Pembayaran",
		"User":            u,
		"CurrentUser":     u,
		"IsSuperAdmin":    u.IsSuperAdmin(),
		"CanPrintQR":      u.HasPermission(db.PermQRPrint),
		"CanManagePlaces": u.IsSuperAdmin() || u.HasPermission(db.PermPlaceManage),
		"Places":          places,
		"ActivePlace":     filterPlace,
		"FilterMonth":     filterMonth,
		"AllMonths":       allMonths,
		"Page":            page,
		"TotalPages":      totalPages,
		"TotalProofs":     total,
		"HasPrev":         page > 1,
		"HasNext":         page < totalPages,
		"PrevPage":        page - 1,
		"NextPage":        page + 1,
		"Proofs":          proofs,
	})
}

func (s *Server) handleProofImage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	proof, err := s.db.GetPaymentProof(id)
	if err != nil || proof == nil || proof.FilePath == "" || proof.DeletedAt != nil {
		http.NotFound(w, r)
		return
	}
	if !u.CanAccessPlace(proof.PlaceSlug) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	abs, err := s.media.AbsPath(proof.FilePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(abs); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeFile(w, r, abs)
}

func (s *Server) handleApproveProof(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin konfirmasi pembayaran."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	proof, err := s.db.GetPaymentProof(req.ID)
	if err != nil || proof == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Bukti pembayaran tidak ditemukan."})
		return
	}
	if !u.CanAccessPlace(proof.PlaceSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	ref := "MANUAL-" + strings.ToUpper(proof.Method)
	if _, err := s.db.MarkInvoicePaid(proof.InvoiceID, ref, s.now()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menandai tagihan lunas."})
		return
	}
	if err := s.db.ReviewPaymentProof(proof.ID, db.ProofApproved, u.Username, "Dikonfirmasi manual oleh "+u.Username); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan status verifikasi."})
		return
	}
	methodLabel := "Transfer Bank"
	if strings.EqualFold(proof.Method, db.MethodCash) {
		methodLabel = "Tunai"
	}
	s.notifyPaidReceiptWithDelay(proof.InvoiceID, methodLabel, s.nonQRISDelay())
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleRejectProof(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menolak bukti pembayaran."})
		return
	}
	var req struct {
		ID   int64  `json:"id"`
		Note string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	proof, err := s.db.GetPaymentProof(req.ID)
	if err != nil || proof == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Bukti pembayaran tidak ditemukan."})
		return
	}
	if !u.CanAccessPlace(proof.PlaceSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Ditolak oleh " + u.Username
	}
	if err := s.db.ReviewPaymentProof(req.ID, db.ProofRejected, u.Username, note); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menolak bukti pembayaran."})
		return
	}
	s.notifyPaymentRejected(proof, note)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) notifyPaymentRejected(proof *db.PaymentProof, reason string) {
	s.notifyPaymentRejectedWithDelay(proof, reason, 0)
}

func (s *Server) notifyPaymentRejectedWithDelay(proof *db.PaymentProof, reason string, delay time.Duration) {
	if s.notifier == nil || !s.notifier.Enabled() || s.vault == nil || proof == nil {
		return
	}
	methodLabel := "Transfer Bank"
	if strings.EqualFold(proof.Method, db.MethodCash) {
		methodLabel = "Tunai"
	}
	period := ""
	if inv, err := s.db.GetInvoiceByOrderOrID(proof.InvoiceID); err == nil && inv != nil {
		period = inv.BillingPeriod
	}
	placeName := proof.PlaceName
	if placeName == "" {
		placeName = proof.PlaceSlug
	}
	if phone, err := s.vault.GetTenantPhone(proof.PlaceSlug, proof.RoomNumber); err == nil && phone != "" {
		payURL := notify.BuildPayURL(s.PublicBaseURL(), proof.PlaceSlug, proof.RoomNumber)
		msg := notify.FormatPaymentRejectedMessage(placeName, proof.RoomNumber, period, proof.AmountIDR, methodLabel, reason, payURL)
		s.notifier.SendAsyncDelayed(phone, msg, delay, nil)
	}

	key := fmt.Sprintf("proof-%d", proof.ID)
	if claimed, err := s.db.ClaimNotification(key, db.NotifKindAdminRejected, s.now()); err == nil && claimed {
		adminMsg := notify.FormatAdminRejectedMessage(placeName, proof.RoomNumber, proof.TenantName, period, proof.AmountIDR, methodLabel, reason, s.buildVerifyURL(proof.PlaceSlug))
		if s.sendToActiveAdmins(adminMsg) == 0 {
			_ = s.db.ReleaseNotification(key, db.NotifKindAdminRejected)
		}
	}
}

func (s *Server) handleDeleteProof(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menghapus bukti pembayaran."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	proof, err := s.db.GetPaymentProof(req.ID)
	if err != nil || proof == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Bukti pembayaran tidak ditemukan."})
		return
	}
	if !u.CanAccessPlace(proof.PlaceSlug) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	filePath, err := s.db.DeletePaymentProof(req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if filePath != "" {
		if s.media != nil {
			_ = s.media.Delete(filePath)
		} else {
			_ = os.Remove(filePath)
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}
