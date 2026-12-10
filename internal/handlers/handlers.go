package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/gateway"
	"github.com/muawaw/kos/internal/notify"
	"github.com/muawaw/kos/internal/storage"
	"github.com/muawaw/kos/internal/vault"
	"github.com/muawaw/kos/web"
	qrcode "github.com/skip2/go-qrcode"
)

const (
	sessionCookieName = "kosan_admin_session"
	sessionIdleTTL    = 30 * time.Minute // Auto-logout after 30 minutes of inactivity
	sessionTTL        = 12 * time.Hour   // Hard cap per login session
	qrisRateLimit     = 5
	qrisRateWindow    = time.Minute
)

var wibZone = time.FixedZone("WIB", 7*3600)

var indoMonths = [12]string{
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

var indoMonthsShort = [12]string{
	"Jan", "Feb", "Mar", "Apr", "Mei", "Jun",
	"Jul", "Agu", "Sep", "Okt", "Nov", "Des",
}

type Server struct {
	db           *db.Store
	vault        *vault.Store
	gateway      gateway.PaymentGateway
	media        *storage.MediaStore
	notifier     *notify.FonnteClient
	bank         BankInfo
	sessionKey          []byte
	domain              string
	listenAddr          string
	secureCookie        bool
	paymentIsProduction bool
	templates           map[string]*template.Template
	limiter             *ipRateLimiter
	roomLocks           *keyedLock
	now                 func() time.Time
	nonQRISReceiptDelay func() time.Duration
}

type Config struct {
	DB           *db.Store
	Vault        *vault.Store
	Gateway      gateway.PaymentGateway
	Media        *storage.MediaStore
	Notifier     *notify.FonnteClient
	Bank         BankInfo
	SessionKey          string
	Domain              string
	ListenAddr          string
	SecureCookie        bool
	PaymentIsProduction bool
}

func New(cfg Config) (*Server, error) {
	funcMap := template.FuncMap{
		"formatIDR":       FormatIDR,
		"formatPaidShort":  FormatPaidShort,
		"formatTimeWIB":    FormatTimeWIB,
		"formatTimePtrWIB": FormatTimePtrWIB,
		"permLabel":        PermLabel,
		"viewLabel":       ViewLabel,
		"joinPerms":       func(p []string) string { return strings.Join(p, ",") },
	}
	pages := []string{
		"index.html",
		"bayar.html",
		"admin_login.html",
		"admin_places.html",
		"admin_dashboard.html",
		"admin_users.html",
		"admin_verifikasi.html",
		"admin_bank.html",
		"admin_notifikasi.html",
		"admin_cashflow.html",
		"print_qr.html",
		"kwitansi.html",
	}
	tmpls := make(map[string]*template.Template, len(pages))
	for _, p := range pages {
		t, err := template.New("layout").Funcs(funcMap).ParseFS(
			web.Assets, "templates/layout.html", "templates/"+p,
		)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", p, err)
		}
		tmpls[p] = t
	}

	return &Server{
		db:           cfg.DB,
		vault:        cfg.Vault,
		gateway:      cfg.Gateway,
		media:        cfg.Media,
		notifier:     cfg.Notifier,
		bank:         cfg.Bank,
		sessionKey:          []byte(cfg.SessionKey),
		domain:              strings.TrimRight(cfg.Domain, "/"),
		listenAddr:          strings.TrimSpace(cfg.ListenAddr),
		secureCookie:        cfg.SecureCookie,
		paymentIsProduction: cfg.PaymentIsProduction,
		templates:           tmpls,
		limiter:             newIPRateLimiter(qrisRateLimit, qrisRateWindow),
		roomLocks:           newKeyedLock(),
		now:                 func() time.Time { return time.Now().In(wibZone) },
		nonQRISReceiptDelay: randomNonQRISDelay,
	}, nil
}

// randomNonQRISDelay returns a 5 to 10 minute delay for non-QRIS WhatsApp notices so QRIS stays realtime.
func randomNonQRISDelay() time.Duration {
	var b [1]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 7 * time.Minute
	}
	mins := 5 + int(b[0])%6 // 5..10 minutes
	return time.Duration(mins) * time.Minute
}

func (s *Server) nonQRISDelay() time.Duration {
	if s.nonQRISReceiptDelay == nil {
		return 0
	}
	return s.nonQRISReceiptDelay()
}

// proofRevealWindow returns a deterministic 5..10 min window per proof so /bayar refresh does not flicker.
func (s *Server) proofRevealWindow(proofID int64) time.Duration {
	if s.nonQRISReceiptDelay == nil {
		return 0
	}
	if s.nonQRISReceiptDelay() == 0 {
		return 0
	}
	return time.Duration(5+(proofID%6)) * time.Minute
}

func (s *Server) handleEmbeddedFile(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := web.Assets.ReadFile(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	}
}

type RoomSummary struct {
	TotalRooms        int
	OccupiedRooms     int
	VacantRooms       int
	PaidCount         int
	UnpaidCount       int
	PendingProofCount int
}

func (s *Server) firstPlaceSlug() string {
	if slug, err := s.db.FirstPlaceSlug(); err == nil && slug != "" {
		return slug
	}
	return db.DefaultPlaceSlug
}

func filterAccessiblePlaces(u *db.User, places []db.Place) []db.Place {
	out := make([]db.Place, 0, len(places))
	for _, p := range places {
		if u.CanAccessPlace(p.Slug) {
			out = append(out, p)
		}
	}
	return out
}

func canManageDashboard(u *db.User) bool {
	if u.IsSuperAdmin() {
		return true
	}
	if !u.HasPermission(db.PermDashboardView) {
		return false
	}
	if u.Role != db.RoleNormalUser {
		return true
	}
	return u.HasPermission(db.PermRoomManage) ||
		u.HasPermission(db.PermPriceManage) ||
		u.HasPermission(db.PermQRPrint) ||
		u.HasPermission(db.PermPaymentVerify) ||
		u.HasPermission(db.PermPlaceManage) ||
		u.HasPermission(db.PermBankManage) ||
		u.HasPermission(db.PermUserManage) ||
		u.HasPermission(db.PermRoleManage)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.authenticatedUser(r); ok {
		http.Redirect(w, r, userLandingRoute(u), http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "admin_login.html", map[string]any{
		"Title": "Masuk Pengaturan Kos",
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		s.render(w, http.StatusOK, "admin_login.html", map[string]any{
			"Title": "Masuk Pengaturan Kos",
		})
		return
	}

	now := s.now()
	period := now.Format("2006-01")
	allPlaces, err := s.db.ListPlaces()
	if err != nil {
		http.Error(w, "Gagal memuat lokasi kosan.", http.StatusInternalServerError)
		return
	}
	places := filterAccessiblePlaces(u, allPlaces)

	reqSlug := strings.TrimSpace(r.URL.Query().Get("place"))
	var activePlace *db.Place
	findPlace := func(slug string) *db.Place {
		if slug == "" {
			return nil
		}
		for i := range places {
			if places[i].Slug == slug {
				p := places[i]
				return &p
			}
		}
		return nil
	}
	if activePlace = findPlace(reqSlug); activePlace == nil {
		activePlace = findPlace(u.PlaceSlug)
	}
	if activePlace == nil && len(places) > 0 {
		p := places[0]
		activePlace = &p
	}

	var rooms []db.RoomStatus
	if activePlace != nil {
		rooms, err = s.db.ListRoomStatuses(activePlace.Slug, period)
		if err != nil {
			http.Error(w, "Gagal memuat data kamar.", http.StatusInternalServerError)
			return
		}
	}

	summary := RoomSummary{TotalRooms: len(rooms)}
	for _, rm := range rooms {
		summary.PendingProofCount += rm.PendingProofCount
		if !rm.IsOccupied {
			summary.VacantRooms++
			continue
		}
		summary.OccupiedRooms++
		if rm.InvoiceStatus == "PAID" {
			summary.PaidCount++
		} else {
			summary.UnpaidCount++
		}
	}

	placeName := "Kosan"
	if activePlace != nil {
		placeName = activePlace.Name
	}

	s.render(w, http.StatusOK, "index.html", map[string]any{
		"Title":              "Status " + placeName + " · " + FormatPeriodLabel(now),
		"PeriodLabel":        FormatPeriodLabel(now),
		"User":               u,
		"CurrentUser":        u,
		"Places":             places,
		"ActivePlace":        activePlace,
		"Rooms":              rooms,
		"Summary":            summary,
		"TotalCount":         summary.TotalRooms,
		"OccupiedCount":      summary.OccupiedRooms,
		"PaidCount":          summary.PaidCount,
		"UnpaidCount":        summary.UnpaidCount,
		"VacantCount":        summary.VacantRooms,
		"CanManageDashboard": canManageDashboard(u),
		"CanViewTenants":     u.IsSuperAdmin() || u.HasPermission(db.PermRoomManage) || u.HasPermission(db.PermPaymentVerify),
	})
}

func (s *Server) handleGenerateQRIS(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "Terlalu banyak percobaan. Tunggu 1 menit lalu coba lagi ya.",
		})
		return
	}
	if s.gateway == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "Pembayaran QRIS belum dapat digunakan saat ini. Silakan pilih Transfer Bank atau Tunai.",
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
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": "Kamar ini tidak tersedia untuk pembayaran.",
		})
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

	// Serialize concurrent QRIS generation per room to prevent double gateway charges.
	unlock := s.roomLocks.Lock(placeSlug + ":" + roomNum)
	defer unlock()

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
	if latestProof, _ := s.db.GetLatestRoomProof(placeSlug, roomNum, now.Format("2006-01")); latestProof != nil {
		isPending := latestProof.Status == db.ProofPendingManual || latestProof.Status == db.ProofPendingOCR
		inDelay := (latestProof.Method == db.MethodBankTransfer || latestProof.Method == db.MethodCash) &&
			now.Sub(latestProof.CreatedAt) < s.proofRevealWindow(latestProof.ID)
		if isPending || inDelay {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "Bukti pembayaran sebelumnya masih dalam verifikasi. Muat ulang halaman ini nanti untuk cek status.",
			})
			return
		}
	}

	feeIDR, totalIDR := CalculateQRISFee(inv.AmountIDR)

	qrisStr := inv.QRISString
	expiresAt := time.Time{}
	if inv.QRISExpiresAt != nil {
		expiresAt = *inv.QRISExpiresAt
	}

	// Reuse unexpired QRIS (with 30s safety buffer); otherwise mint a fresh gateway_order_id.
	var qrImageURL string
	gatewayRefID := inv.GatewayRefID
	if qrisStr == "" || expiresAt.Before(time.Now().Add(30*time.Second)) {
		if s.gateway == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "Payment gateway belum dikonfigurasi di server.",
			})
			return
		}
		gwOrderID := sanitizeGatewayOrderID(inv.InvoiceID, time.Now().Unix()%100000)
		res, err := s.gateway.CreateQRIS(r.Context(), gwOrderID, totalIDR)
		if err != nil {
			log.Printf("gateway create qris error place=%s room=%s: %v", placeSlug, roomNum, err)
			msg := "Gagal terhubung ke layanan QRIS. Coba lagi sebentar ya."
			if strings.Contains(err.Error(), "MIDTRANS_SERVER_KEY") || strings.Contains(err.Error(), "placeholder") {
				msg = err.Error()
			} else if strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "status 401") {
				msg = "Midtrans Server Key ditolak (401). Pastikan memakai Sandbox Server Key asli (SB-Mid-server-...) di .env."
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
			return
		}
		qrisToStore := res.QRISString
		if qrisToStore == "" {
			qrisToStore = res.QRImageURL
		}
		if err := s.db.SaveInvoiceQRIS(inv.InvoiceID, gwOrderID, qrisToStore, res.ExpiresAt, res.GatewayRefID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan QRIS."})
			return
		}
		qrisStr = res.QRISString
		qrImageURL = res.QRImageURL
		gatewayRefID = res.GatewayRefID
		expiresAt = res.ExpiresAt
	} else if strings.HasPrefix(qrisStr, "http://") || strings.HasPrefix(qrisStr, "https://") {
		qrImageURL = qrisStr
		qrisStr = ""
	}

	var dataURL string
	if qrisStr != "" {
		pngBytes, err := qrcode.Encode(qrisStr, qrcode.Medium, 320)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal membuat gambar QR."})
			return
		}
		dataURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	} else {
		dataURL = qrImageURL
	}

	resp := map[string]any{
		"status":            "UNPAID",
		"invoice_id":        inv.InvoiceID,
		"base_amount_idr":   inv.AmountIDR,
		"admin_fee_idr":     feeIDR,
		"total_amount_idr":  totalIDR,
		"qr_image_data_url": dataURL,
		"expires_at":        expiresAt.UTC().Format(time.RFC3339),
		"server_now":        time.Now().UTC().Format(time.RFC3339),
	}
	if !s.paymentIsProduction {
		sandboxQRURL := qrImageURL
		if sandboxQRURL == "" && gatewayRefID != "" {
			sandboxQRURL = "https://api.sandbox.midtrans.com/v4/qris/" + gatewayRefID + "/qr-code"
		}
		if sandboxQRURL != "" {
			resp["sandbox_qr_url"] = sandboxQRURL
			resp["sandbox_simulator_url"] = "https://simulator.sandbox.midtrans.com/v2/qris/index"
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// sanitizeGatewayOrderID strips characters Midtrans rejects (e.g. spaces in room names) and enforces 50-char limit.
func sanitizeGatewayOrderID(invoiceID string, suffix int64) string {
	var b strings.Builder
	for _, r := range invoiceID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '~' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "INV"
	}
	suf := fmt.Sprintf("-%d", suffix)
	if maxBase := 50 - len(suf); len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	return base + suf
}

func (s *Server) handlePaymentStatus(w http.ResponseWriter, r *http.Request) {
	placeSlug := strings.TrimSpace(r.PathValue("place"))
	roomNum := strings.TrimSpace(r.PathValue("room"))
	inv, err := s.db.GetCurrentInvoice(placeSlug, roomNum, s.now().Format("2006-01"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "db error"})
		return
	}
	if inv == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "UNPAID"})
		return
	}
	// Sync status with Midtrans API when still UNPAID so localhost Sandbox testing settles without webhooks.
	if inv.Status == "UNPAID" && inv.GatewayOrderID != "" && s.gateway != nil {
		if ev, err := s.gateway.CheckStatus(r.Context(), inv.GatewayOrderID); err == nil && ev != nil && ev.Paid {
			if ok, _ := s.db.MarkInvoicePaid(inv.InvoiceID, ev.GatewayRefID, ev.PaidAt.In(wibZone)); ok {
				inv.Status = "PAID"
				t := ev.PaidAt.In(wibZone)
				inv.PaidAt = &t
				s.notifyPaidReceipt(inv.InvoiceID, "QRIS")
			}
		}
	}
	resp := map[string]any{"status": inv.Status}
	if inv.PaidAt != nil {
		resp["paid_at"] = inv.PaidAt.In(wibZone).Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if s.gateway == nil {
		http.Error(w, "gateway not configured", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	ev, err := s.gateway.ParseWebhook(r.Header, body)
	if err != nil {
		log.Printf("webhook rejected: %v", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if ev.Paid {
		if _, err := s.db.MarkInvoicePaid(ev.InvoiceID, ev.GatewayRefID, ev.PaidAt.In(wibZone)); err != nil {
			log.Printf("webhook db update failed invoice=%s: %v", ev.InvoiceID, err)
			http.Error(w, "db update failed", http.StatusInternalServerError)
			return
		}
		s.notifyPaidReceipt(ev.InvoiceID, "QRIS")
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) notifyPaidReceipt(orderOrInvoiceID, method string) {
	s.notifyPaidReceiptWithDelay(orderOrInvoiceID, method, 0)
}

func (s *Server) notifyPaidReceiptWithDelay(orderOrInvoiceID, method string, delay time.Duration) {
	if s.notifier == nil || !s.notifier.Enabled() || s.vault == nil {
		return
	}
	inv, err := s.db.GetInvoiceByOrderOrID(orderOrInvoiceID)
	if err != nil || inv == nil || inv.Status != "PAID" {
		return
	}
	placeName := inv.PlaceSlug
	if place, err := s.db.GetPlace(inv.PlaceSlug); err == nil && place != nil && place.Name != "" {
		placeName = place.Name
	}
	paidAt := s.now()
	if inv.PaidAt != nil {
		paidAt = *inv.PaidAt
	}
	invoiceID := inv.InvoiceID

	if phone, err := s.vault.GetTenantPhone(inv.PlaceSlug, inv.RoomNumber); err == nil && phone != "" {
		if claimed, err := s.db.ClaimNotification(invoiceID, db.NotifKindPaidReceipt, s.now()); err == nil && claimed {
			kwitansiURL := s.buildKwitansiURL(invoiceID)
			msg := notify.FormatPaidReceiptMessage(placeName, inv.RoomNumber, inv.BillingPeriod, inv.AmountIDR, method, paidAt, invoiceID, kwitansiURL)
			s.notifier.SendAsyncDelayed(phone, msg, delay, func(sendErr error) {
				if sendErr != nil {
					_ = s.db.ReleaseNotification(invoiceID, db.NotifKindPaidReceipt)
				}
			})
		}
	}

	// Alert active admin/owner numbers immediately so bank history can be checked right away.
	if claimed, err := s.db.ClaimNotification(invoiceID, db.NotifKindAdminPaid, s.now()); err == nil && claimed {
		tenantName := ""
		if room, err := s.db.GetRoom(inv.PlaceSlug, inv.RoomNumber); err == nil && room != nil {
			tenantName = room.TenantName
		}
		adminMsg := notify.FormatAdminPaidMessage(placeName, inv.RoomNumber, tenantName, inv.BillingPeriod, inv.AmountIDR, method, paidAt, invoiceID)
		if s.sendToActiveAdmins(adminMsg) == 0 {
			_ = s.db.ReleaseNotification(invoiceID, db.NotifKindAdminPaid)
		}
	}
}

func (s *Server) sendToActiveAdmins(msg string) int {
	if s.notifier == nil || !s.notifier.Enabled() || s.vault == nil {
		return 0
	}
	recipients, err := s.db.ListActiveAdminNotifyPhones()
	if err != nil || len(recipients) == 0 {
		return 0
	}
	sent := 0
	for _, rec := range recipients {
		phone, decErr := s.vault.DecryptPhone(rec.PhoneEnc)
		if decErr != nil || phone == "" {
			continue
		}
		s.notifier.SendAsync(phone, msg, nil)
		sent++
	}
	return sent
}

func (s *Server) buildVerifyURL(placeSlug string) string {
	base := s.PublicBaseURL()
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/atur/verifikasi?place=%s", base, placeSlug)
}

func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !u.HasPermission(db.PermDashboardView) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin monitoring dashboard.", http.StatusForbidden)
		return
	}

	now := s.now()
	period := now.Format("2006-01")
	selectedPlace := strings.TrimSpace(r.URL.Query().Get("place"))
	canManagePlaces := u.IsSuperAdmin() || u.HasPermission(db.PermPlaceManage)
	canManageUsers := u.IsSuperAdmin() || u.HasPermission(db.PermUserManage) || u.HasPermission(db.PermRoleManage)
	canManageBanks := u.IsSuperAdmin() || u.HasPermission(db.PermBankManage)

	// Hub view for Super Admin or users with PermPlaceManage when ?place= is omitted.
	if canManagePlaces && selectedPlace == "" {
		places, err := s.db.ListPlacesWithSummary(period)
		if err != nil {
			http.Error(w, "Gagal memuat daftar lokasi kosan.", http.StatusInternalServerError)
			return
		}
		pendingTotal, _ := s.db.CountPendingProofs("")
		s.render(w, http.StatusOK, "admin_places.html", map[string]any{
			"Title":             "Pilih Lokasi Kosan",
			"User":              u,
			"CurrentUser":       u,
			"PeriodLabel":       FormatPeriodLabel(now),
			"Places":            places,
			"PendingProofCount": pendingTotal,
			"CanManagePlaces":   canManagePlaces,
			"CanManageUsers":    canManageUsers,
			"CanManageBanks":    canManageBanks,
			"CanVerifyPayment":  u.HasPermission(db.PermPaymentVerify),
		})
		return
	}

	allPlaces, err := s.db.ListPlaces()
	if err != nil {
		http.Error(w, "Gagal memuat daftar lokasi kosan.", http.StatusInternalServerError)
		return
	}
	accessiblePlaces := filterAccessiblePlaces(u, allPlaces)

	var place *db.Place
	findPlace := func(slug string) *db.Place {
		if slug == "" {
			return nil
		}
		for i := range accessiblePlaces {
			if accessiblePlaces[i].Slug == slug {
				p := accessiblePlaces[i]
				return &p
			}
		}
		return nil
	}
	if selectedPlace != "" && u.CanAccessPlace(selectedPlace) {
		place = findPlace(selectedPlace)
	}
	if place == nil && u.PlaceSlug != "" {
		place = findPlace(u.PlaceSlug)
	}
	if place == nil && len(accessiblePlaces) > 0 {
		p := accessiblePlaces[0]
		place = &p
	}

	if place == nil {
		s.render(w, http.StatusOK, "admin_dashboard.html", map[string]any{
			"Title":             "Pengaturan Kosan",
			"User":              u,
			"CurrentUser":       u,
			"Place":             nil,
			"Places":            accessiblePlaces,
			"Rooms":             nil,
			"PendingProofCount": 0,
			"PeriodLabel":       FormatPeriodLabel(now),
			"NoPlace":           true,
			"IsSuperAdmin":      u.IsSuperAdmin(),
			"CanManageRoom":     u.HasPermission(db.PermRoomManage),
			"CanManageRooms":    u.HasPermission(db.PermRoomManage),
			"CanManagePrice":    u.HasPermission(db.PermPriceManage),
			"CanPrintQR":        u.HasPermission(db.PermQRPrint),
			"CanVerifyPayment":  u.HasPermission(db.PermPaymentVerify),
			"CanManagePlaces":   canManagePlaces,
			"CanManageBanks":    canManageBanks,
			"CanManageUsers":    canManageUsers,
		})
		return
	}

	rooms, err := s.db.ListRoomStatuses(place.Slug, period)
	if err != nil {
		http.Error(w, "Gagal memuat data kamar.", http.StatusInternalServerError)
		return
	}
	pendingPlace, _ := s.db.CountPendingProofs(place.Slug)
	var occupied, paid, unpaid, vacant int
	for _, rm := range rooms {
		if !rm.IsOccupied {
			vacant++
			continue
		}
		occupied++
		if rm.InvoiceStatus == "PAID" {
			paid++
		} else {
			unpaid++
		}
	}
	s.render(w, http.StatusOK, "admin_dashboard.html", map[string]any{
		"Title":             "Pengaturan " + place.Name,
		"User":              u,
		"CurrentUser":       u,
		"Place":             place,
		"Places":            accessiblePlaces,
		"Rooms":             rooms,
		"TotalCount":        len(rooms),
		"OccupiedCount":     occupied,
		"PaidCount":         paid,
		"UnpaidCount":       unpaid,
		"VacantCount":       vacant,
		"PendingProofCount": pendingPlace,
		"PeriodLabel":       FormatPeriodLabel(now),
		"NoPlace":           false,
		"IsSuperAdmin":      u.IsSuperAdmin(),
		"CanManageRoom":     u.HasPermission(db.PermRoomManage),
		"CanManageRooms":    u.HasPermission(db.PermRoomManage),
		"CanManagePrice":    u.HasPermission(db.PermPriceManage),
		"CanPrintQR":        u.HasPermission(db.PermQRPrint),
		"CanVerifyPayment":  u.HasPermission(db.PermPaymentVerify),
		"CanManagePlaces":   canManagePlaces,
		"CanManageBanks":    canManageBanks,
		"CanManageUsers":    canManageUsers,
	})
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Permintaan tidak valid.", http.StatusBadRequest)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")

	u, err := s.db.GetUserByUsername(username)
	if err != nil || u == nil || !vault.VerifyPassword(password, u.PasswordHash) {
		s.render(w, http.StatusUnauthorized, "admin_login.html", map[string]any{
			"Title": "Masuk Pengaturan Kos",
			"Error": "Username atau kata sandi salah.",
		})
		return
	}
	if !u.IsActive {
		s.render(w, http.StatusForbidden, "admin_login.html", map[string]any{
			"Title": "Masuk Pengaturan Kos",
			"Error": "Akun ini sedang nonaktif. Hubungi pemilik kos.",
		})
		return
	}

	now := time.Now()
	token := s.signSessionWithCap(u.Username, now.Add(sessionIdleTTL), now.Add(sessionTTL))
	s.setSessionCookie(w, token)

	// Auto-route based on role config.
	http.Redirect(w, r, userLandingRoute(u), http.StatusSeeOther)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionIdleTTL.Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secureCookie,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func userLandingRoute(u *db.User) string {
	if u.IsSuperAdmin() || u.HasPermission(db.PermPlaceManage) {
		return "/atur"
	}
	placeQuery := ""
	if u.PlaceSlug != "" {
		placeQuery = "?place=" + u.PlaceSlug
	}
	if u.Role == db.RoleNormalUser || u.DefaultView == db.ViewStatus {
		return "/" + placeQuery
	}
	if u.DefaultView == db.ViewVerifikasi && u.HasPermission(db.PermPaymentVerify) {
		return "/atur/verifikasi" + placeQuery
	}
	if u.HasPermission(db.PermDashboardView) {
		return "/atur" + placeQuery
	}
	return "/" + placeQuery
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handlePrintQR(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !u.HasPermission(db.PermQRPrint) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin cetak QR.", http.StatusForbidden)
		return
	}

	placeSlug := strings.TrimSpace(r.URL.Query().Get("place"))
	if u.PlaceSlug != "" {
		placeSlug = u.PlaceSlug
	}
	if placeSlug == "" {
		placeSlug = s.firstPlaceSlug()
	}
	if !u.CanAccessPlace(placeSlug) {
		http.Error(w, "Akses ditolak: tidak punya akses ke lokasi ini.", http.StatusForbidden)
		return
	}
	place, err := s.db.GetPlace(placeSlug)
	if err != nil || place == nil {
		http.Error(w, "Lokasi kosan tidak ditemukan.", http.StatusNotFound)
		return
	}
	rooms, err := s.db.ListRooms(place.Slug)
	if err != nil {
		http.Error(w, "Gagal memuat kamar.", http.StatusInternalServerError)
		return
	}
	allPlaces, _ := s.db.ListPlaces()
	places := filterAccessiblePlaces(u, allPlaces)

	// Follows live host/scheme; swaps localhost -> real Wi-Fi/LAN IPv4 so phones can scan directly.
	baseURL, isLocal := requestBaseURL(r)
	if custom := strings.TrimRight(strings.TrimSpace(r.URL.Query().Get("base")), "/"); custom != "" {
		if strings.HasPrefix(custom, "http://") || strings.HasPrefix(custom, "https://") {
			baseURL = custom
		}
	}

	type sticker struct {
		RoomNumber string
		URL        string
		QRDataURL  template.URL
	}
	stickers := make([]sticker, 0, len(rooms))
	for _, rm := range rooms {
		target := baseURL + "/" + place.Slug + "/bayar/" + rm.RoomNumber
		pngBytes, err := qrcode.Encode(target, qrcode.Medium, 256)
		if err != nil {
			http.Error(w, "Gagal membuat QR.", http.StatusInternalServerError)
			return
		}
		stickers = append(stickers, sticker{
			RoomNumber: rm.RoomNumber,
			URL:        target,
			QRDataURL:  template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)),
		})
	}

	s.render(w, http.StatusOK, "print_qr.html", map[string]any{
		"Title":            "Stiker QR · " + place.Name,
		"Place":            place,
		"Places":           places,
		"BaseURL":          baseURL,
		"IsLocal":          isLocal,
		"IsSuperAdmin":     u.IsSuperAdmin(),
		"CanVerifyPayment": u.HasPermission(db.PermPaymentVerify),
		"Stickers":         stickers,
	})
}

func requestBaseURL(r *http.Request) (string, bool) {
	scheme := "http"
	if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto != "" {
		scheme = proto
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if fwdHost := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); fwdHost != "" {
		host = fwdHost
	}

	// Replace loopback host with real outbound Wi-Fi/LAN IPv4 so phone QR scans work on the same Wi-Fi.
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		h = host
		port = ""
	}
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		if lanIP := detectLANIPv4(); lanIP != "" {
			if port != "" {
				host = net.JoinHostPort(lanIP, port)
			} else {
				host = lanIP
			}
		}
		return scheme + "://" + host, true
	}
	return scheme + "://" + host, false
}

func detectLANIPv4() string {
	// Ask OS routing table for the actual outbound LAN IP (avoids WSL/Hyper-V/Docker virtual adapters).
	if conn, err := net.Dial("udp", "8.8.8.8:80"); err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
			if ip4 := addr.IP.To4(); ip4 != nil && !ip4.IsLoopback() {
				return ip4.String()
			}
		}
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var fallback string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if strings.Contains(name, "wsl") || strings.Contains(name, "vethernet") ||
			strings.Contains(name, "docker") || strings.Contains(name, "virtual") ||
			strings.Contains(name, "vmware") || strings.Contains(name, "vbox") ||
			strings.Contains(name, "hyper-v") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 != nil && !ip4.IsLoopback() && ip4.IsPrivate() {
				if ip4[0] == 192 && ip4[1] == 168 {
					return ip4.String()
				}
				if fallback == "" {
					fallback = ip4.String()
				}
			}
		}
	}
	return fallback
}

func (s *Server) handleAdminAssign(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah status kamar."})
		return
	}
	var req struct {
		PlaceSlug   string `json:"place_slug"`
		RoomNumber  string `json:"room_number"`
		TenantName  string `json:"tenant_name"`
		Phone       string `json:"phone"`
		DueDay      int    `json:"due_day"`
		CheckInDate string `json:"check_in_date"`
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
	if req.DueDay < 1 || req.DueDay > 28 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Tanggal jatuh tempo harus antara 1 sampai 28."})
		return
	}
	if _, err := vault.NormalizePhone(req.Phone); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nomor HP tidak valid."})
		return
	}

	now := s.now()
	if err := s.vault.AssignTenant(placeSlug, req.RoomNumber, req.Phone, req.DueDay, now); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menyimpan hash nomor HP."})
		return
	}
	if _, err := s.db.AssignRoomWithCheckIn(placeSlug, req.RoomNumber, req.TenantName, req.DueDay, req.CheckInDate, now); err != nil {
		_ = s.vault.VacateTenant(placeSlug, req.RoomNumber)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengisi kamar."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminUpdateTenant(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah data penghuni."})
		return
	}
	var req struct {
		PlaceSlug   string `json:"place_slug"`
		RoomNumber  string `json:"room_number"`
		TenantName  string `json:"tenant_name"`
		DueDay      int    `json:"due_day"`
		CheckInDate string `json:"check_in_date"`
		Phone       string `json:"phone"`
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
	if req.DueDay < 1 || req.DueDay > 28 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Tanggal jatuh tempo harus antara 1 sampai 28."})
		return
	}
	phone := strings.TrimSpace(req.Phone)
	if phone != "" {
		if _, err := vault.NormalizePhone(phone); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nomor HP tidak valid."})
			return
		}
	}
	if err := s.db.UpdateTenantWithCheckIn(placeSlug, req.RoomNumber, req.TenantName, req.DueDay, req.CheckInDate, s.now().Format("2006-01")); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if phone != "" {
		if err := s.vault.AssignTenant(placeSlug, req.RoomNumber, phone, req.DueDay, s.now()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memperbarui hash nomor HP."})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminVacate(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermRoomManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah status kamar."})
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
	if err := s.vault.VacateTenant(placeSlug, req.RoomNumber); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal menghapus data penghuni."})
		return
	}
	if err := s.db.VacateRoom(placeSlug, req.RoomNumber, s.now().Format("2006-01")); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengosongkan kamar."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminPrice(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermPriceManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah harga kamar."})
		return
	}
	var req struct {
		PlaceSlug    string `json:"place_slug"`
		RoomNumber   string `json:"room_number"`
		MonthlyPrice int    `json:"monthly_price"`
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
	if req.MonthlyPrice <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Harga harus lebih dari 0."})
		return
	}
	if err := s.db.UpdateRoomPrice(placeSlug, req.RoomNumber, req.MonthlyPrice, s.now().Format("2006-01")); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengubah harga kamar."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminUsersPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermUserManage) && !u.HasPermission(db.PermRoleManage) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin mengelola pengguna dan role.", http.StatusForbidden)
		return
	}
	users, err := s.db.ListUsers()
	if err != nil {
		http.Error(w, "Gagal memuat daftar pengguna.", http.StatusInternalServerError)
		return
	}
	roles, err := s.db.ListRoles()
	if err != nil {
		http.Error(w, "Gagal memuat daftar role.", http.StatusInternalServerError)
		return
	}
	places, _ := s.db.ListPlaces()
	placeNames := make(map[string]string, len(places))
	for _, p := range places {
		placeNames[p.Slug] = p.Name
	}

	s.render(w, http.StatusOK, "admin_users.html", map[string]any{
		"Title":          "Kelola Pengguna & Hak Akses",
		"User":           u,
		"CurrentUser":    u,
		"Users":          users,
		"Roles":          roles,
		"Places":         places,
		"PlaceNames":     placeNames,
		"AllPermissions": db.AllPermissions,
		"CanManageRoles": u.IsSuperAdmin() || u.HasPermission(db.PermRoleManage),
		"CanManageUsers": u.IsSuperAdmin() || u.HasPermission(db.PermUserManage),
	})
}

func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if !vault.VerifyPassword(req.CurrentPassword, u.PasswordHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Kata sandi saat ini salah."})
		return
	}
	newHash, err := vault.HashPassword(req.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Kata sandi baru minimal 8 karakter."})
		return
	}
	if err := s.db.UpdateUserPassword(u.ID, newHash); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memperbarui kata sandi."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermUserManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menambah pengguna."})
		return
	}
	var req struct {
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		Role        string   `json:"role"`
		PlaceSlug   string   `json:"place_slug"`
		DefaultView string   `json:"default_view"`
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	roleSlug := strings.TrimSpace(req.Role)
	if roleSlug == "" || strings.EqualFold(roleSlug, db.RoleSuperAdmin) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nama role tidak valid atau tidak boleh super_admin."})
		return
	}
	targetRole, err := s.db.GetRole(roleSlug)
	if err != nil || targetRole == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Role tidak ditemukan."})
		return
	}
	if !u.CanManageTier(targetRole.Tier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa membuat pengguna dengan tier role setara atau lebih tinggi."})
		return
	}
	hash, err := vault.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Kata sandi minimal 8 karakter."})
		return
	}
	if _, err := s.db.CreateUser(req.Username, hash, targetRole.Slug, req.Permissions, req.PlaceSlug, req.DefaultView); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Gagal membuat pengguna (username mungkin sudah dipakai)."})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermUserManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah pengguna."})
		return
	}
	var req struct {
		ID          int64    `json:"id"`
		Role        string   `json:"role"`
		PlaceSlug   string   `json:"place_slug"`
		DefaultView string   `json:"default_view"`
		Permissions []string `json:"permissions"`
		IsActive    bool     `json:"is_active"`
		Password    string   `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	existing, err := s.db.GetUserByID(req.ID)
	if err != nil || existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Pengguna tidak ditemukan."})
		return
	}
	if !u.CanManageTier(existing.RoleTier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa mengubah pengguna dengan tier role setara atau lebih tinggi."})
		return
	}
	targetRole, err := s.db.GetRole(strings.TrimSpace(req.Role))
	if err != nil || targetRole == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Role tidak ditemukan."})
		return
	}
	if !u.CanManageTier(targetRole.Tier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa menetapkan role dengan tier setara atau lebih tinggi."})
		return
	}
	var newHash string
	if req.Password != "" {
		h, err := vault.HashPassword(req.Password)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Kata sandi baru minimal 8 karakter."})
			return
		}
		newHash = h
	}
	if err := s.db.UpdateUserAccess(req.ID, targetRole.Slug, req.Permissions, req.PlaceSlug, req.DefaultView, req.IsActive, newHash); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermUserManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin menghapus pengguna."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	existing, err := s.db.GetUserByID(req.ID)
	if err != nil || existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Pengguna tidak ditemukan."})
		return
	}
	if !u.CanManageTier(existing.RoleTier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa menghapus pengguna dengan tier role setara atau lebih tinggi."})
		return
	}
	if err := s.db.DeleteUser(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	t, ok := s.templates[page]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		log.Printf("render %s error: %v", page, err)
	}
}

func (s *Server) signSession(username string, exp time.Time) string {
	return s.signSessionWithCap(username, exp, time.Now().Add(sessionTTL))
}

func (s *Server) signSessionWithCap(username string, idleExp, absExp time.Time) string {
	payload := username + "|" + strconv.FormatInt(idleExp.Unix(), 10) + "|" + strconv.FormatInt(absExp.Unix(), 10)
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload + "|" + sig))
}

func (s *Server) authenticatedUser(r *http.Request) (*db.User, bool) {
	username, ok := s.authenticatedAdmin(r)
	if !ok {
		return nil, false
	}
	u, err := s.db.GetUserByUsername(username)
	if err != nil || u == nil || !u.IsActive {
		return nil, false
	}
	return u, true
}

func PermLabel(perm string) string {
	switch perm {
	case db.PermDashboardView:
		return "Monitoring Dashboard"
	case db.PermRoomManage:
		return "Kelola Kamar & Penghuni"
	case db.PermPriceManage:
		return "Ubah Harga"
	case db.PermQRPrint:
		return "Cetak QR Pintu"
	case db.PermPaymentVerify:
		return "Verifikasi Pembayaran"
	case db.PermPlaceManage:
		return "Kelola Lokasi Kos"
	case db.PermBankManage:
		return "Kelola Rekening Bank"
	case db.PermUserManage:
		return "Kelola Pengguna"
	case db.PermRoleManage:
		return "Kelola Role & Hak Akses"
	default:
		return perm
	}
}

func ViewLabel(view string) string {
	switch view {
	case db.ViewVerifikasi:
		return "Verifikasi Pembayaran"
	case db.ViewStatus:
		return "Monitoring Status Publik"
	default:
		return "Dashboard Kamar"
	}
}

func FormatTimeWIB(t time.Time) string {
	local := t.In(wibZone)
	return fmt.Sprintf("%d %s %d, %02d:%02d WIB", local.Day(), indoMonthsShort[local.Month()-1], local.Year(), local.Hour(), local.Minute())
}

func FormatTimePtrWIB(t *time.Time) string {
	if t == nil {
		return ""
	}
	return FormatTimeWIB(*t)
}

func (s *Server) authenticatedAdmin(r *http.Request) (string, bool) {
	uname, _, ok := s.parseSession(r)
	return uname, ok
}

func (s *Server) parseSession(r *http.Request) (string, time.Time, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return "", time.Time{}, false
	}
	parts := strings.Split(string(raw), "|")
	nowUnix := time.Now().Unix()

	switch len(parts) {
	case 4:
		username, idleStr, absStr, gotSig := parts[0], parts[1], parts[2], parts[3]
		idleUnix, err1 := strconv.ParseInt(idleStr, 10, 64)
		absUnix, err2 := strconv.ParseInt(absStr, 10, 64)
		if err1 != nil || err2 != nil || nowUnix > idleUnix || nowUnix > absUnix {
			return "", time.Time{}, false
		}
		mac := hmac.New(sha256.New, s.sessionKey)
		mac.Write([]byte(username + "|" + idleStr + "|" + absStr))
		wantSig := hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(gotSig), []byte(wantSig)) {
			return "", time.Time{}, false
		}
		return username, time.Unix(absUnix, 0), true
	case 3:
		username, expStr, gotSig := parts[0], parts[1], parts[2]
		expUnix, err := strconv.ParseInt(expStr, 10, 64)
		if err != nil || nowUnix > expUnix {
			return "", time.Time{}, false
		}
		mac := hmac.New(sha256.New, s.sessionKey)
		mac.Write([]byte(username + "|" + expStr))
		wantSig := hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(gotSig), []byte(wantSig)) {
			return "", time.Time{}, false
		}
		return username, time.Now().Add(sessionTTL), true
	default:
		return "", time.Time{}, false
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func FormatPeriodLabel(t time.Time) string {
	return fmt.Sprintf("%s %d", indoMonths[t.Month()-1], t.Year())
}

func FormatPaidShort(t *time.Time) string {
	if t == nil {
		return ""
	}
	local := t.In(wibZone)
	return fmt.Sprintf("tgl %d %s", local.Day(), indoMonthsShort[local.Month()-1])
}

func FormatIDR(amount int) string {
	neg := amount < 0
	if neg {
		amount = -amount
	}
	s := strconv.Itoa(amount)
	n := len(s)
	if n <= 3 {
		if neg {
			return "-Rp " + s
		}
		return "Rp " + s
	}
	var b strings.Builder
	rem := n % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if n > rem {
			b.WriteByte('.')
		}
	}
	for i := rem; i < n; i += 3 {
		if i > rem {
			b.WriteByte('.')
		}
		b.WriteString(s[i : i+3])
	}
	if neg {
		return "-Rp " + b.String()
	}
	return "Rp " + b.String()
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if first != "" {
			return first
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ipRateLimiter tracks per-IP request timestamps in a sliding window.
// shortcut: in-memory map, move to shared store only if running multiple replicas.
type ipRateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string][]time.Time
}

func newIPRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{
		limit:  limit,
		window: window,
		hits:   make(map[string][]time.Time),
	}
}

func (l *ipRateLimiter) Allow(ip string) bool {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	recent := l.hits[ip][:0]
	for _, ts := range l.hits[ip] {
		if ts.After(cutoff) {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= l.limit {
		l.hits[ip] = recent
		return false
	}
	l.hits[ip] = append(recent, now)
	return true
}

var _ = errors.New
