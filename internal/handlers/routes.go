package handlers

import (
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/muawaw/kos/web"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// withLoggingAndRecovery catches panics and writes low-volume stdout logs for journalctl only.
func withLoggingAndRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if pv := recover(); pv != nil {
				log.Printf("[PANIC] %s %s: %v", r.Method, r.URL.Path, pv)
				if strings.HasPrefix(r.URL.Path, "/api/") {
					writeJSON(rec, http.StatusInternalServerError, map[string]string{
						"error": "Terjadi kesalahan internal server. Coba lagi sebentar.",
					})
				} else {
					http.Error(rec, "Terjadi kesalahan internal server.", http.StatusInternalServerError)
				}
				return
			}
			// Skip static assets and routine polling GETs to keep journalctl small.
			p := r.URL.Path
			if strings.HasPrefix(p, "/static/") || p == "/sw.js" || p == "/manifest.json" {
				return
			}
			dur := time.Since(start).Milliseconds()
			switch {
			case rec.status >= 500:
				log.Printf("[ERR] %d %s %s %dms", rec.status, r.Method, p, dur)
			case rec.status == http.StatusUnauthorized || rec.status == http.StatusForbidden || rec.status == http.StatusTooManyRequests:
				log.Printf("[WARN] %d %s %s %dms", rec.status, r.Method, p, dur)
			case r.Method != http.MethodGet && (strings.HasPrefix(p, "/api/") || p == "/atur/login" || p == "/login" || p == "/atur/logout"):
				log.Printf("[API] %d %s %s %dms", rec.status, r.Method, p, dur)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// Route declares one HTTP endpoint in a single-glance manifest (similar to JSX <Route />).
type Route struct {
	Method  string
	Path    string
	Access  string
	Page    string
	Handler http.HandlerFunc
}

// RouteTable is the single source of truth for every page and API endpoint.
func (s *Server) RouteTable() []Route {
	return []Route{
		// Public & Tenant Pages (multi-place hierarchy: /{place}/bayar/{room})
		{Method: "GET", Path: "/{$}", Access: "auth (login if anonymous)", Page: "admin_login | index", Handler: s.handleIndex},
		{Method: "GET", Path: "/login", Access: "public (redirects if auth)", Page: "admin_login.html", Handler: s.handleLoginPage},
		{Method: "POST", Path: "/login", Access: "public (auto-routes to home)", Page: "action", Handler: s.handleAdminLogin},
		{Method: "GET", Path: "/bayar", Access: "redirect -> /{first-place}/bayar", Page: "redirect", Handler: s.handleLegacyBayarRedirect},
		{Method: "GET", Path: "/{place}/bayar", Access: "public (QR door entry)", Page: "bayar.html", Handler: s.handleBayarPage},
		{Method: "GET", Path: "/{place}/bayar/{room}", Access: "public (room QR pre-select)", Page: "bayar.html", Handler: s.handleBayarPage},
		{Method: "GET", Path: "/kwitansi/{invoice_id}", Access: "public (HMAC signed, 7d expiry)", Page: "kwitansi.html", Handler: s.handleKwitansiPage},

		// Tenant Payment & Gateway APIs
		{Method: "POST", Path: "/api/{place}/bayar/{room}/qris", Access: "rate-limited (5/min/IP)", Page: "api", Handler: s.handleGenerateQRIS},
		{Method: "POST", Path: "/api/{place}/bayar/{room}/bank-info", Access: "rate-limited + phone HMAC", Page: "api", Handler: s.handleTenantBankInfo},
		{Method: "POST", Path: "/api/{place}/bayar/{room}/proof", Access: "rate-limited (5/min/IP)", Page: "api", Handler: s.handleUploadProof},
		{Method: "GET", Path: "/api/{place}/bayar/{room}/status", Access: "public polling", Page: "api", Handler: s.handlePaymentStatus},
		{Method: "POST", Path: "/api/webhook/gateway", Access: "gateway signature", Page: "api", Handler: s.handleWebhook},

		// Admin Auth & Dashboard Pages
		{Method: "GET", Path: "/atur", Access: "auth:dashboard.view (redirect -> / if anon)", Page: "admin_places | admin_dashboard", Handler: s.handleAdminPage},
		{Method: "GET", Path: "/atur/login", Access: "redirect -> /", Page: "redirect", Handler: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
		}},
		{Method: "POST", Path: "/atur/login", Access: "public (auto-routes to home)", Page: "action", Handler: s.handleAdminLogin},
		{Method: "POST", Path: "/atur/logout", Access: "auth", Page: "action", Handler: s.handleAdminLogout},
		{Method: "GET", Path: "/atur/print-qr", Access: "auth:qr.print", Page: "print_qr.html", Handler: s.handlePrintQR},
		{Method: "GET", Path: "/atur/verifikasi", Access: "auth:payment.verify", Page: "admin_verifikasi.html", Handler: s.handleAdminVerifikasiPage},
		{Method: "GET", Path: "/atur/proofs/{id}/image", Access: "auth:payment.verify", Page: "media", Handler: s.handleProofImage},
		{Method: "GET", Path: "/atur/bank", Access: "auth:bank.manage", Page: "admin_bank.html", Handler: s.handleAdminBankPage},
		{Method: "GET", Path: "/atur/notifikasi", Access: "auth:super_admin|admin_user", Page: "admin_notifikasi.html", Handler: s.handleAdminNotifyPage},
		{Method: "GET", Path: "/atur/keuangan", Access: "auth:super_admin|admin_user", Page: "admin_cashflow.html", Handler: s.handleAdminCashflowPage},
		{Method: "GET", Path: "/atur/users", Access: "auth:user.manage|role.manage", Page: "admin_users.html", Handler: s.handleAdminUsersPage},

		// Admin Mutation APIs
		{Method: "POST", Path: "/api/atur/assign", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminAssign},
		{Method: "POST", Path: "/api/atur/tenant/update", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminUpdateTenant},
		{Method: "POST", Path: "/api/atur/vacate", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminVacate},
		{Method: "POST", Path: "/api/atur/price", Access: "auth:price.manage", Page: "api", Handler: s.handleAdminPrice},
		{Method: "POST", Path: "/api/atur/places", Access: "auth:place.manage", Page: "api", Handler: s.handleAdminCreatePlace},
		{Method: "POST", Path: "/api/atur/places/update", Access: "auth:place.manage", Page: "api", Handler: s.handleAdminUpdatePlace},
		{Method: "POST", Path: "/api/atur/places/delete", Access: "auth:place.manage", Page: "api", Handler: s.handleAdminDeletePlace},
		{Method: "POST", Path: "/api/atur/rooms", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminCreateRoom},
		{Method: "POST", Path: "/api/atur/rooms/update", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminUpdateRoom},
		{Method: "POST", Path: "/api/atur/rooms/delete", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminDeleteRoom},
		{Method: "POST", Path: "/api/atur/bank", Access: "auth:bank.manage", Page: "api", Handler: s.handleAdminCreateBank},
		{Method: "POST", Path: "/api/atur/bank/update", Access: "auth:bank.manage", Page: "api", Handler: s.handleAdminUpdateBank},
		{Method: "POST", Path: "/api/atur/bank/activate", Access: "auth:bank.manage", Page: "api", Handler: s.handleAdminActivateBank},
		{Method: "POST", Path: "/api/atur/bank/delete", Access: "auth:bank.manage", Page: "api", Handler: s.handleAdminDeleteBank},
		{Method: "GET", Path: "/api/atur/bank/challenge", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminBankChallenge},
		{Method: "POST", Path: "/api/atur/bank/reveal", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminBankReveal},
		{Method: "POST", Path: "/api/atur/notifikasi", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminCreateNotifyPhone},
		{Method: "POST", Path: "/api/atur/notifikasi/toggle", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminToggleNotifyPhone},
		{Method: "POST", Path: "/api/atur/notifikasi/delete", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminDeleteNotifyPhone},
		{Method: "POST", Path: "/api/atur/keuangan", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminCreateCashflow},
		{Method: "POST", Path: "/api/atur/keuangan/update", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminUpdateCashflow},
		{Method: "POST", Path: "/api/atur/keuangan/delete", Access: "auth:super_admin|admin_user", Page: "api", Handler: s.handleAdminDeleteCashflow},
		{Method: "GET", Path: "/api/atur/invoice-check", Access: "auth:payment.verify", Page: "api", Handler: s.handleAdminInvoiceCheck},
		{Method: "POST", Path: "/api/atur/invoice/status", Access: "auth:payment.verify", Page: "api", Handler: s.handleAdminInvoiceStatus},
		{Method: "POST", Path: "/api/atur/proofs/approve", Access: "auth:payment.verify", Page: "api", Handler: s.handleApproveProof},
		{Method: "POST", Path: "/api/atur/proofs/reject", Access: "auth:payment.verify", Page: "api", Handler: s.handleRejectProof},
		{Method: "POST", Path: "/api/atur/proofs/delete", Access: "auth:payment.verify", Page: "api", Handler: s.handleDeleteProof},
		{Method: "POST", Path: "/api/atur/password", Access: "auth", Page: "api", Handler: s.handleChangeOwnPassword},
		{Method: "POST", Path: "/api/atur/me/password", Access: "auth", Page: "api", Handler: s.handleChangeOwnPassword},
		{Method: "POST", Path: "/api/atur/users", Access: "auth:user.manage", Page: "api", Handler: s.handleAdminCreateUser},
		{Method: "POST", Path: "/api/atur/users/update", Access: "auth:user.manage", Page: "api", Handler: s.handleAdminUpdateUser},
		{Method: "POST", Path: "/api/atur/users/delete", Access: "auth:user.manage", Page: "api", Handler: s.handleAdminDeleteUser},
		{Method: "GET", Path: "/api/atur/roles", Access: "auth:user.manage|role.manage", Page: "api", Handler: s.handleListRoles},
		{Method: "POST", Path: "/api/atur/roles", Access: "auth:role.manage", Page: "api", Handler: s.handleCreateRole},
		{Method: "POST", Path: "/api/atur/roles/update", Access: "auth:role.manage", Page: "api", Handler: s.handleUpdateRole},
		{Method: "POST", Path: "/api/atur/roles/delete", Access: "super_admin", Page: "api", Handler: s.handleDeleteRole},

		// PWA Assets
		{Method: "GET", Path: "/manifest.json", Access: "public", Page: "static", Handler: s.handleEmbeddedFile("static/manifest.json", "application/manifest+json")},
		{Method: "GET", Path: "/sw.js", Access: "public", Page: "static", Handler: s.handleEmbeddedFile("static/sw.js", "application/javascript")},
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	for _, rt := range s.RouteTable() {
		// Dispatched before ServeMux to avoid Go 1.22 wildcard conflict with GET /{place}/bayar.
		if rt.Path == "/kwitansi/{invoice_id}" {
			continue
		}
		mux.HandleFunc(rt.Method+" "+rt.Path, rt.Handler)
	}

	staticSub, _ := fs.Sub(web.Assets, "static")
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))

	// Dispatch /static/, /kwitansi/{invoice_id}, legacy /bayar/{room}, and sliding idle auto-logout before ServeMux.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/static/") {
			staticHandler.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/kwitansi/") {
			id := strings.TrimPrefix(r.URL.Path, "/kwitansi/")
			if id != "" && !strings.Contains(id, "/") {
				r.SetPathValue("invoice_id", id)
				s.handleKwitansiPage(w, r)
				return
			}
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/bayar/") {
			room := strings.TrimPrefix(r.URL.Path, "/bayar/")
			http.Redirect(w, r, "/"+s.firstPlaceSlug()+"/bayar/"+room, http.StatusFound)
			return
		}
		// Sliding 30-min inactivity auto-logout with 12h absolute hard cap.
		if r.URL.Path != "/atur/logout" {
			if _, err := r.Cookie(sessionCookieName); err == nil {
				if uname, absExp, ok := s.parseSession(r); ok {
					nextIdle := time.Now().Add(sessionIdleTTL)
					if nextIdle.After(absExp) {
						nextIdle = absExp
					}
					s.setSessionCookie(w, s.signSessionWithCap(uname, nextIdle, absExp))
				} else {
					s.clearSessionCookie(w)
				}
			}
		}
		// Redirect unmatched GET page URLs cleanly to Home (/) instead of a dead 404.
		if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") {
			if _, pattern := mux.Handler(r); pattern == "" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	return withLoggingAndRecovery(handler)
}
