package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/muawaw/kos/internal/db"
)

func (s *Server) handleListRoles(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermUserManage) && !u.HasPermission(db.PermRoleManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin melihat daftar role."})
		return
	}
	roles, err := s.db.ListRoles()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memuat daftar role."})
		return
	}
	if roles == nil {
		roles = []db.Role{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": roles})
}

func (s *Server) handleCreateRole(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermRoleManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin membuat role."})
		return
	}
	var req struct {
		Slug        string   `json:"slug"`
		Name        string   `json:"name"`
		Tier        int      `json:"tier"`
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if !u.CanManageTier(req.Tier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa membuat role dengan tier setara atau lebih tinggi dari akun Anda."})
		return
	}
	role, err := s.db.CreateRole(req.Slug, req.Name, req.Tier, req.Permissions)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": "true", "role": role})
}

func (s *Server) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() && !u.HasPermission(db.PermRoleManage) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin mengubah role."})
		return
	}
	var req struct {
		Slug        string   `json:"slug"`
		Name        string   `json:"name"`
		Tier        int      `json:"tier"`
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	existing, err := s.db.GetRole(strings.TrimSpace(req.Slug))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal memuat data role."})
		return
	}
	if existing == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Role tidak ditemukan."})
		return
	}
	if !existing.IsEditable || existing.Slug == db.RoleSuperAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Role Super Admin tidak dapat diubah."})
		return
	}
	if !u.CanManageTier(existing.Tier) || !u.CanManageTier(req.Tier) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Tidak bisa mengubah role dengan tier setara atau lebih tinggi dari akun Anda."})
		return
	}
	role, err := s.db.UpdateRole(existing.Slug, req.Name, req.Tier, req.Permissions)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": "true", "role": role})
}

func (s *Server) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.IsSuperAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Hanya Super Admin yang bisa menghapus role."})
		return
	}
	var req struct {
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Format data tidak valid."})
		return
	}
	if err := s.db.DeleteRole(req.Slug); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}
