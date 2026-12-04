package db

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

var roleSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

type Role struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Tier        int      `json:"tier"`
	Permissions []string `json:"permissions"`
	IsSystem    bool     `json:"is_system"`
	IsEditable  bool     `json:"is_editable"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

func (s *Store) SeedDefaultRoles() error {
	defaults := []struct {
		slug       string
		name       string
		tier       int
		perms      string
		isSystem   int
		isEditable int
	}{
		{
			slug:       RoleSuperAdmin,
			name:       "Super Admin",
			tier:       100,
			perms:      strings.Join(AllPermissions, ","),
			isSystem:   1,
			isEditable: 0,
		},
		{
			slug:       RoleAdminUser,
			name:       "Admin User",
			tier:       75,
			perms:      strings.Join([]string{PermDashboardView, PermRoomManage, PermPriceManage, PermQRPrint, PermPaymentVerify, PermPlaceManage, PermBankManage, PermUserManage}, ","),
			isSystem:   1,
			isEditable: 1,
		},
		{
			slug:       RolePIC,
			name:       "PIC",
			tier:       50,
			perms:      strings.Join([]string{PermDashboardView, PermRoomManage, PermPriceManage, PermQRPrint, PermPaymentVerify}, ","),
			isSystem:   1,
			isEditable: 1,
		},
		{
			slug:       RoleNormalUser,
			name:       "Normal User",
			tier:       25,
			perms:      PermDashboardView,
			isSystem:   1,
			isEditable: 1,
		},
	}

	for _, d := range defaults {
		if _, err := s.DB.Exec(`
			INSERT OR IGNORE INTO roles (slug, name, tier, permissions, is_system, is_editable, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		`, d.slug, d.name, d.tier, d.perms, d.isSystem, d.isEditable); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ListRoles() ([]Role, error) {
	rows, err := s.DB.Query(`
		SELECT slug, name, tier, permissions, is_system, is_editable, COALESCE(created_at, ''), COALESCE(updated_at, '')
		FROM roles
		ORDER BY tier DESC, slug ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Role
	for rows.Next() {
		var r Role
		var perms string
		var isSys, isEdit int
		if err := rows.Scan(&r.Slug, &r.Name, &r.Tier, &perms, &isSys, &isEdit, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Permissions = splitPermissions(perms)
		r.IsSystem = isSys != 0
		r.IsEditable = isEdit != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRole(slug string) (*Role, error) {
	var r Role
	var perms string
	var isSys, isEdit int
	err := s.DB.QueryRow(`
		SELECT slug, name, tier, permissions, is_system, is_editable, COALESCE(created_at, ''), COALESCE(updated_at, '')
		FROM roles
		WHERE slug = ?
	`, strings.TrimSpace(slug)).Scan(&r.Slug, &r.Name, &r.Tier, &perms, &isSys, &isEdit, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Permissions = splitPermissions(perms)
	r.IsSystem = isSys != 0
	r.IsEditable = isEdit != 0
	return &r, nil
}

func (s *Store) CreateRole(slug, name string, tier int, permissions []string) (*Role, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	name = strings.TrimSpace(name)
	if !roleSlugRe.MatchString(slug) {
		return nil, errors.New("slug role hanya boleh huruf kecil, angka, garis bawah, dan tanda hubung")
	}
	if name == "" {
		return nil, errors.New("nama role tidak boleh kosong")
	}
	if tier <= 0 || tier >= 100 {
		return nil, errors.New("tier role harus antara 1 dan 99")
	}
	existing, err := s.GetRole(slug)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, errors.New("slug role sudah digunakan")
	}
	permStr := joinPermissions(permissions)
	if _, err := s.DB.Exec(`
		INSERT INTO roles (slug, name, tier, permissions, is_system, is_editable, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
	`, slug, name, tier, permStr); err != nil {
		return nil, err
	}
	return s.GetRole(slug)
}

func (s *Store) UpdateRole(slug, name string, tier int, permissions []string) (*Role, error) {
	slug = strings.TrimSpace(slug)
	name = strings.TrimSpace(name)
	existing, err := s.GetRole(slug)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errors.New("role tidak ditemukan")
	}
	if !existing.IsEditable || existing.Slug == RoleSuperAdmin {
		return nil, errors.New("role ini tidak dapat diubah")
	}
	if name == "" {
		return nil, errors.New("nama role tidak boleh kosong")
	}
	if tier <= 0 || tier >= 100 {
		return nil, errors.New("tier role harus antara 1 dan 99")
	}
	permStr := joinPermissions(permissions)
	if _, err := s.DB.Exec(`
		UPDATE roles
		SET name = ?, tier = ?, permissions = ?, updated_at = CURRENT_TIMESTAMP
		WHERE slug = ? AND is_editable = 1
	`, name, tier, permStr, slug); err != nil {
		return nil, err
	}
	return s.GetRole(slug)
}

func (s *Store) DeleteRole(slug string) error {
	slug = strings.TrimSpace(slug)
	existing, err := s.GetRole(slug)
	if err != nil {
		return err
	}
	if existing == nil {
		return errors.New("role tidak ditemukan")
	}
	if existing.IsSystem || existing.Slug == RoleSuperAdmin {
		return errors.New("role bawaan sistem tidak dapat dihapus")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE users SET role = ? WHERE role = ?`, RoleNormalUser, slug); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM roles WHERE slug = ? AND is_system = 0`, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("role tidak dapat dihapus")
	}
	return tx.Commit()
}
