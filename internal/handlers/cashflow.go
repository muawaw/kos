package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/muawaw/kos/internal/db"
)

func canAccessCashflow(u *db.User) bool {
	return u != nil && (u.IsSuperAdmin() || u.Role == db.RoleAdminUser)
}

func (s *Server) handleAdminCashflowPage(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !canAccessCashflow(u) {
		http.Error(w, "Akses ditolak: menu ini khusus Admin User dan Super Admin.", http.StatusForbidden)
		return
	}

	allPlaces, err := s.db.ListPlaces()
	if err != nil {
		http.Error(w, "Gagal memuat daftar lokasi.", http.StatusInternalServerError)
		return
	}
	places := filterAccessiblePlaces(u, allPlaces)

	filterPlace := strings.TrimSpace(r.URL.Query().Get("place"))
	if u.PlaceSlug != "" {
		filterPlace = u.PlaceSlug
	}
	filterMonth := strings.TrimSpace(r.URL.Query().Get("month"))
	if filterMonth == "" && r.URL.Query().Get("all_months") != "1" {
		filterMonth = s.now().Format("2006-01")
	}
	filterKind := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("kind")))
	if filterKind != db.CashflowIn && filterKind != db.CashflowOut {
		filterKind = ""
	}

	entries, summary, err := s.db.ListCashflowEntries(filterPlace, filterMonth, filterKind)
	if err != nil {
		http.Error(w, "Gagal memuat rekap keuangan.", http.StatusInternalServerError)
		return
	}

	s.render(w, http.StatusOK, "admin_cashflow.html", map[string]any{
		"Title":       "Rekap Keuangan & Kas",
		"User":        u,
		"CurrentUser": u,
		"Places":      places,
		"FilterPlace": filterPlace,
		"FilterMonth": filterMonth,
		"FilterKind":  filterKind,
		"Today":       s.now().Format("2006-01-02"),
		"Entries":     entries,
		"Summary":     summary,
	})
}

func (s *Server) handleAdminCreateCashflow(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canAccessCashflow(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akses ditolak: khusus Admin User dan Super Admin."})
		return
	}
	var req struct {
		EntryDate   string `json:"entry_date"`
		PlaceSlug   string `json:"place_slug"`
		Kind        string `json:"kind"`
		Category    string `json:"category"`
		AmountIDR   int    `json:"amount_idr"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if u.PlaceSlug != "" && req.PlaceSlug != "" && req.PlaceSlug != u.PlaceSlug {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak punya akses ke lokasi kos ini."})
		return
	}
	id, err := s.db.CreateCashflowEntry(db.CashflowEntry{
		EntryDate:   req.EntryDate,
		PlaceSlug:   req.PlaceSlug,
		Kind:        req.Kind,
		Category:    req.Category,
		AmountIDR:   req.AmountIDR,
		Description: req.Description,
		CreatedBy:   u.Username,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": "true", "id": id})
}

func (s *Server) handleAdminUpdateCashflow(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canAccessCashflow(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akses ditolak: khusus Admin User dan Super Admin."})
		return
	}
	var req struct {
		ID          int64  `json:"id"`
		EntryDate   string `json:"entry_date"`
		PlaceSlug   string `json:"place_slug"`
		Kind        string `json:"kind"`
		Category    string `json:"category"`
		AmountIDR   int    `json:"amount_idr"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.UpdateCashflowEntry(db.CashflowEntry{
		ID:          req.ID,
		EntryDate:   req.EntryDate,
		PlaceSlug:   req.PlaceSlug,
		Kind:        req.Kind,
		Category:    req.Category,
		AmountIDR:   req.AmountIDR,
		Description: req.Description,
	}); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleAdminDeleteCashflow(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !canAccessCashflow(u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akses ditolak: khusus Admin User dan Super Admin."})
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.DeleteCashflowEntry(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}
