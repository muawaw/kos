package handlers

import (
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/web"
)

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
		{Method: "GET", Path: "/{$}", Access: "public", Page: "index.html", Handler: s.handleIndex},
		{Method: "GET", Path: "/bayar", Access: "redirect -> /tempat-1/bayar", Page: "redirect", Handler: s.handleLegacyBayarRedirect},
		{Method: "GET", Path: "/{place}/bayar", Access: "public (QR door entry)", Page: "bayar.html", Handler: s.handleBayarPage},
		{Method: "GET", Path: "/{place}/bayar/{room}", Access: "public (room QR pre-select)", Page: "bayar.html", Handler: s.handleBayarPage},

		// Tenant Payment & Gateway APIs
		{Method: "POST", Path: "/api/{place}/bayar/{room}/qris", Access: "rate-limited (5/min/IP)", Page: "api", Handler: s.handleGenerateQRIS},
		{Method: "POST", Path: "/api/{place}/bayar/{room}/bank-info", Access: "rate-limited + phone HMAC", Page: "api", Handler: s.handleTenantBankInfo},
		{Method: "POST", Path: "/api/{place}/bayar/{room}/proof", Access: "rate-limited (5/min/IP)", Page: "api", Handler: s.handleUploadProof},
		{Method: "GET", Path: "/api/{place}/bayar/{room}/status", Access: "public polling", Page: "api", Handler: s.handlePaymentStatus},
		{Method: "POST", Path: "/api/webhook/gateway", Access: "gateway signature", Page: "api", Handler: s.handleWebhook},

		// Admin Auth & Dashboard Pages
		{Method: "GET", Path: "/atur", Access: "auth:dashboard.view (super picks place first)", Page: "admin_login | admin_places | admin_dashboard", Handler: s.handleAdminPage},
		{Method: "GET", Path: "/atur/login", Access: "redirect -> /atur", Page: "redirect", Handler: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/atur", http.StatusSeeOther)
		}},
		{Method: "POST", Path: "/atur/login", Access: "public (auto-routes to home)", Page: "action", Handler: s.handleAdminLogin},
		{Method: "POST", Path: "/atur/logout", Access: "auth", Page: "action", Handler: s.handleAdminLogout},
		{Method: "GET", Path: "/atur/print-qr", Access: "auth:qr.print", Page: "print_qr.html", Handler: s.handlePrintQR},
		{Method: "GET", Path: "/atur/verifikasi", Access: "auth:payment.verify", Page: "admin_verifikasi.html", Handler: s.handleAdminVerifikasiPage},
		{Method: "GET", Path: "/atur/proofs/{id}/image", Access: "auth:payment.verify", Page: "media", Handler: s.handleProofImage},
		{Method: "GET", Path: "/atur/bank", Access: "super_admin", Page: "admin_bank.html", Handler: s.handleAdminBankPage},
		{Method: "GET", Path: "/atur/users", Access: "super_admin", Page: "admin_users.html", Handler: s.handleAdminUsersPage},

		// Admin Mutation APIs
		{Method: "POST", Path: "/api/atur/assign", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminAssign},
		{Method: "POST", Path: "/api/atur/vacate", Access: "auth:room.manage", Page: "api", Handler: s.handleAdminVacate},
		{Method: "POST", Path: "/api/atur/price", Access: "auth:price.manage", Page: "api", Handler: s.handleAdminPrice},
		{Method: "POST", Path: "/api/atur/places", Access: "super_admin", Page: "api", Handler: s.handleAdminCreatePlace},
		{Method: "POST", Path: "/api/atur/places/update", Access: "super_admin", Page: "api", Handler: s.handleAdminUpdatePlace},
		{Method: "POST", Path: "/api/atur/rooms", Access: "super_admin", Page: "api", Handler: s.handleAdminCreateRoom},
		{Method: "POST", Path: "/api/atur/rooms/delete", Access: "super_admin", Page: "api", Handler: s.handleAdminDeleteRoom},
		{Method: "POST", Path: "/api/atur/bank", Access: "super_admin", Page: "api", Handler: s.handleAdminCreateBank},
		{Method: "POST", Path: "/api/atur/bank/activate", Access: "super_admin", Page: "api", Handler: s.handleAdminActivateBank},
		{Method: "POST", Path: "/api/atur/bank/delete", Access: "super_admin", Page: "api", Handler: s.handleAdminDeleteBank},
		{Method: "POST", Path: "/api/atur/proofs/approve", Access: "auth:payment.verify", Page: "api", Handler: s.handleApproveProof},
		{Method: "POST", Path: "/api/atur/proofs/reject", Access: "auth:payment.verify", Page: "api", Handler: s.handleRejectProof},
		{Method: "POST", Path: "/api/atur/me/password", Access: "super_admin", Page: "api", Handler: s.handleSuperAdminOwnPassword},
		{Method: "POST", Path: "/api/atur/users", Access: "super_admin", Page: "api", Handler: s.handleAdminCreateUser},
		{Method: "POST", Path: "/api/atur/users/update", Access: "super_admin", Page: "api", Handler: s.handleAdminUpdateUser},
		{Method: "POST", Path: "/api/atur/users/delete", Access: "super_admin", Page: "api", Handler: s.handleAdminDeleteUser},

		// PWA Assets
		{Method: "GET", Path: "/manifest.json", Access: "public", Page: "static", Handler: s.handleEmbeddedFile("static/manifest.json", "application/manifest+json")},
		{Method: "GET", Path: "/sw.js", Access: "public", Page: "static", Handler: s.handleEmbeddedFile("static/sw.js", "application/javascript")},
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	for _, rt := range s.RouteTable() {
		mux.HandleFunc(rt.Method+" "+rt.Path, rt.Handler)
	}

	staticSub, _ := fs.Sub(web.Assets, "static")
	staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))

	// Dispatch /static/, legacy /bayar/{room}, and sliding idle auto-logout before ServeMux.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/static/") {
			staticHandler.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/bayar/") {
			room := strings.TrimPrefix(r.URL.Path, "/bayar/")
			http.Redirect(w, r, "/"+db.DefaultPlaceSlug+"/bayar/"+room, http.StatusFound)
			return
		}
		// Sliding 30-min inactivity auto-logout: refresh valid sessions on activity, clear stale cookies.
		if r.URL.Path != "/atur/logout" {
			if _, err := r.Cookie(sessionCookieName); err == nil {
				if uname, ok := s.authenticatedAdmin(r); ok {
					s.setSessionCookie(w, s.signSession(uname, time.Now().Add(sessionIdleTTL)))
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
}
