package handlers

import (
	"crypto/hmac"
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
	bank         BankInfo
	sessionKey   []byte
	domain       string
	secureCookie bool
	templates    map[string]*template.Template
	limiter      *ipRateLimiter
	roomLocks    *keyedLock
	now          func() time.Time
}

type Config struct {
	DB           *db.Store
	Vault        *vault.Store
	Gateway      gateway.PaymentGateway
	Media        *storage.MediaStore
	Bank         BankInfo
	SessionKey   string
	Domain       string
	SecureCookie bool
}

func New(cfg Config) (*Server, error) {
	funcMap := template.FuncMap{
		"formatIDR":       FormatIDR,
		"formatPaidShort": FormatPaidShort,
		"formatTimeWIB":   FormatTimeWIB,
		"permLabel":       PermLabel,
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
		"print_qr.html",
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
		bank:         cfg.Bank,
		sessionKey:   []byte(cfg.SessionKey),
		domain:       strings.TrimRight(cfg.Domain, "/"),
		secureCookie: cfg.SecureCookie,
		templates:    tmpls,
		limiter:      newIPRateLimiter(qrisRateLimit, qrisRateWindow),
		roomLocks:    newKeyedLock(),
		now:          func() time.Time { return time.Now().In(wibZone) },
	}, nil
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

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	period := now.Format("2006-01")
	places, err := s.db.ListPlaces()
	if err != nil {
		http.Error(w, "Gagal memuat lokasi kosan.", http.StatusInternalServerError)
		return
	}

	activeSlug := strings.TrimSpace(r.URL.Query().Get("place"))
	if activeSlug == "" && len(places) > 0 {
		activeSlug = places[0].Slug
	}
	activePlace, _ := s.db.GetPlace(activeSlug)
	if activePlace == nil && len(places) > 0 {
		p := places[0]
		activePlace = &p
		activeSlug = p.Slug
	}

	rooms, err := s.db.ListRoomStatuses(activeSlug, period)
	if err != nil {
		http.Error(w, "Gagal memuat data kamar.", http.StatusInternalServerError)
		return
	}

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

	placeName := "Kosan"
	if activePlace != nil {
		placeName = activePlace.Name
	}

	s.render(w, http.StatusOK, "index.html", map[string]any{
		"Title":         "Status " + placeName + " · " + FormatPeriodLabel(now),
		"PeriodLabel":   FormatPeriodLabel(now),
		"Places":        places,
		"ActivePlace":   activePlace,
		"Rooms":         rooms,
		"TotalCount":    len(rooms),
		"OccupiedCount": occupied,
		"PaidCount":     paid,
		"UnpaidCount":   unpaid,
		"VacantCount":   vacant,
	})
}

func (s *Server) handleGenerateQRIS(w http.ResponseWriter, r *http.Request) {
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

	feeIDR, totalIDR := CalculateQRISFee(inv.AmountIDR)

	qrisStr := inv.QRISString
	expiresAt := time.Time{}
	if inv.QRISExpiresAt != nil {
		expiresAt = *inv.QRISExpiresAt
	}

	// Reuse unexpired QRIS (with 30s safety buffer); otherwise mint a fresh gateway_order_id.
	var qrImageURL string
	if qrisStr == "" || expiresAt.Before(time.Now().Add(30*time.Second)) {
		if s.gateway == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "Payment gateway belum dikonfigurasi di server.",
			})
			return
		}
		gwOrderID := fmt.Sprintf("%s-%d", inv.InvoiceID, time.Now().Unix()%100000)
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

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "UNPAID",
		"invoice_id":        inv.InvoiceID,
		"base_amount_idr":   inv.AmountIDR,
		"admin_fee_idr":     feeIDR,
		"total_amount_idr":  totalIDR,
		"qr_image_data_url": dataURL,
		"expires_at":        expiresAt.UTC().Format(time.RFC3339),
		"server_now":        time.Now().UTC().Format(time.RFC3339),
	})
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
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		s.render(w, http.StatusOK, "admin_login.html", map[string]any{
			"Title": "Masuk Pengaturan Kos",
		})
		return
	}
	if !u.HasPermission(db.PermDashboardView) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin monitoring dashboard.", http.StatusForbidden)
		return
	}

	now := s.now()
	period := now.Format("2006-01")
	selectedPlace := strings.TrimSpace(r.URL.Query().Get("place"))

	// Super Admin selects which place to manage first when ?place= is omitted.
	if u.IsSuperAdmin() && selectedPlace == "" {
		places, err := s.db.ListPlacesWithSummary(period)
		if err != nil {
			http.Error(w, "Gagal memuat daftar lokasi kosan.", http.StatusInternalServerError)
			return
		}
		pendingTotal, _ := s.db.CountPendingProofs("")
		s.render(w, http.StatusOK, "admin_places.html", map[string]any{
			"Title":             "Pilih Lokasi Kosan",
			"CurrentUser":       u,
			"PeriodLabel":       FormatPeriodLabel(now),
			"Places":            places,
			"PendingProofCount": pendingTotal,
		})
		return
	}

	if !u.IsSuperAdmin() {
		selectedPlace = u.PlaceSlug
		if selectedPlace == "" {
			selectedPlace = db.DefaultPlaceSlug
		}
	}

	place, err := s.db.GetPlace(selectedPlace)
	if err != nil || place == nil {
		http.Redirect(w, r, "/atur", http.StatusSeeOther)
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
		"Place":             place,
		"Rooms":             rooms,
		"TotalCount":        len(rooms),
		"OccupiedCount":     occupied,
		"PaidCount":         paid,
		"UnpaidCount":       unpaid,
		"VacantCount":       vacant,
		"PendingProofCount": pendingPlace,
		"CurrentUser":       u,
		"IsSuperAdmin":      u.IsSuperAdmin(),
		"CanManageRoom":     u.HasPermission(db.PermRoomManage),
		"CanManagePrice":    u.HasPermission(db.PermPriceManage),
		"CanPrintQR":        u.HasPermission(db.PermQRPrint),
		"CanVerifyPayment":  u.HasPermission(db.PermPaymentVerify),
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

	token := s.signSession(u.Username, time.Now().Add(sessionIdleTTL))
	s.setSessionCookie(w, token)

	// Auto-route based on role config (Super Admin -> /atur home, staff -> assigned place home).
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
	if u.IsSuperAdmin() {
		return "/atur"
	}
	place := u.PlaceSlug
	if place == "" {
		place = db.DefaultPlaceSlug
	}
	switch u.DefaultView {
	case db.ViewVerifikasi:
		if u.HasPermission(db.PermPaymentVerify) {
			return "/atur/verifikasi?place=" + place
		}
	case db.ViewStatus:
		return "/?place=" + place
	}
	if u.HasPermission(db.PermDashboardView) {
		return "/atur?place=" + place
	}
	return "/?place=" + place
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handlePrintQR(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/atur", http.StatusSeeOther)
		return
	}
	if !u.HasPermission(db.PermQRPrint) {
		http.Error(w, "Akses ditolak: akun ini tidak punya izin cetak QR.", http.StatusForbidden)
		return
	}

	placeSlug := strings.TrimSpace(r.URL.Query().Get("place"))
	if !u.IsSuperAdmin() {
		placeSlug = u.PlaceSlug
	}
	if placeSlug == "" {
		placeSlug = db.DefaultPlaceSlug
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
	places, _ := s.db.ListPlaces()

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
		PlaceSlug  string `json:"place_slug"`
		RoomNumber string `json:"room_number"`
		TenantName string `json:"tenant_name"`
		Phone      string `json:"phone"`
		DueDay     int    `json:"due_day"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	placeSlug := strings.TrimSpace(req.PlaceSlug)
	if placeSlug == "" {
		placeSlug = db.DefaultPlaceSlug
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
	if _, err := s.db.AssignRoom(placeSlug, req.RoomNumber, req.TenantName, req.DueDay, now); err != nil {
		_ = s.vault.VacateTenant(placeSlug, req.RoomNumber)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengisi kamar."})
		return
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
		placeSlug = db.DefaultPlaceSlug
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
		placeSlug = db.DefaultPlaceSlug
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
		http.Redirect(w, r, "/atur", http.StatusSeeOther)
		return
	}
	if !u.IsSuperAdmin() {
		http.Error(w, "Akses ditolak: hanya Super Admin yang bisa mengelola pengguna dan role.", http.StatusForbidden)
		return
	}
	users, err := s.db.ListUsers()
	if err != nil {
		http.Error(w, "Gagal memuat daftar pengguna.", http.StatusInternalServerError)
		return
	}
	places, _ := s.db.ListPlaces()
	placeNames := make(map[string]string, len(places))
	for _, p := range places {
		placeNames[p.Slug] = p.Name
	}

	s.render(w, http.StatusOK, "admin_users.html", map[string]any{
		"Title":       "Kelola Pengguna & Hak Akses",
		"CurrentUser": u,
		"Users":       users,
		"Places":      places,
		"PlaceNames":  placeNames,
	})
}

func (s *Server) handleSuperAdminOwnPassword(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa mengganti kata sandi di sini."})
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
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menambah pengguna."})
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
	role := strings.TrimSpace(req.Role)
	if role == "" || strings.EqualFold(role, db.RoleSuperAdmin) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Nama role tidak valid atau tidak boleh super_admin."})
		return
	}
	hash, err := vault.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Kata sandi minimal 8 karakter."})
		return
	}
	if _, err := s.db.CreateUser(req.Username, hash, role, req.Permissions, req.PlaceSlug, req.DefaultView); err != nil {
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
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa mengubah hak akses."})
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
	var newHash string
	if req.Password != "" {
		h, err := vault.HashPassword(req.Password)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Kata sandi baru minimal 8 karakter."})
			return
		}
		newHash = h
	}
	if err := s.db.UpdateUserAccess(req.ID, req.Role, req.Permissions, req.PlaceSlug, req.DefaultView, req.IsActive, newHash); err != nil {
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
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menghapus pengguna."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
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
	payload := username + "|" + strconv.FormatInt(exp.Unix(), 10)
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
		return "Isi & Kosongkan Kamar"
	case db.PermPriceManage:
		return "Ubah Harga"
	case db.PermQRPrint:
		return "Cetak QR Pintu"
	case db.PermPaymentVerify:
		return "Verifikasi Pembayaran"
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

func (s *Server) authenticatedAdmin(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return "", false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return "", false
	}
	username, expStr, gotSig := parts[0], parts[1], parts[2]
	expUnix, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		return "", false
	}
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(username + "|" + expStr))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(gotSig), []byte(wantSig)) {
		return "", false
	}
	return username, true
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
