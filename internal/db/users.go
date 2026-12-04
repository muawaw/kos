package db

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	RoleSuperAdmin = "super_admin"
	RoleAdminUser  = "admin_user"
	RolePIC        = "pic"
	RoleNormalUser = "normal_user"

	PermDashboardView = "dashboard.view"
	PermRoomManage    = "room.manage"
	PermPriceManage   = "price.manage"
	PermQRPrint       = "qr.print"
	PermPaymentVerify = "payment.verify"
	PermPlaceManage   = "place.manage"
	PermBankManage    = "bank.manage"
	PermUserManage    = "user.manage"
	PermRoleManage    = "role.manage"

	ViewKamar      = "kamar"
	ViewVerifikasi = "verifikasi"
	ViewStatus     = "status"
)

var AllPermissions = []string{
	PermDashboardView,
	PermRoomManage,
	PermPriceManage,
	PermQRPrint,
	PermPaymentVerify,
	PermPlaceManage,
	PermBankManage,
	PermUserManage,
	PermRoleManage,
}

type User struct {
	ID           int64
	Username     string
	PasswordHash string
	Role         string
	RoleName     string
	RoleTier     int
	Permissions  []string
	PlaceSlug    string // "" for all places, or assigned place slug for scoped staff
	DefaultView  string // "kamar" | "verifikasi" | "status"
	IsActive     bool
	CreatedAt    time.Time
}

func (u *User) IsSuperAdmin() bool {
	return u != nil && u.IsActive && u.Role == RoleSuperAdmin
}

func (u *User) HasPermission(perm string) bool {
	if u == nil || !u.IsActive {
		return false
	}
	if u.Role == RoleSuperAdmin {
		return true
	}
	return slices.Contains(u.Permissions, perm)
}

func (u *User) CanAccessPlace(placeSlug string) bool {
	if u == nil || !u.IsActive {
		return false
	}
	if u.Role == RoleSuperAdmin || u.PlaceSlug == "" {
		return true
	}
	return u.PlaceSlug == placeSlug
}

func (u *User) CanManageTier(targetTier int) bool {
	if u == nil || !u.IsActive {
		return false
	}
	if u.IsSuperAdmin() {
		return targetTier < 100
	}
	return u.RoleTier > targetTier
}

func NormalizeDefaultView(v string) string {
	switch strings.TrimSpace(strings.ToLower(v)) {
	case ViewVerifikasi:
		return ViewVerifikasi
	case ViewStatus:
		return ViewStatus
	default:
		return ViewKamar
	}
}

func NormalizePermissions(perms []string) []string {
	seen := make(map[string]bool, len(perms))
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		p = strings.TrimSpace(p)
		if !slices.Contains(AllPermissions, p) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func joinPermissions(perms []string) string {
	return strings.Join(NormalizePermissions(perms), ",")
}

func splitPermissions(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return NormalizePermissions(strings.Split(raw, ","))
}

func (s *Store) CountUsers() (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func applyResolvedRole(u *User, userPerms string, roleName sql.NullString, roleTier sql.NullInt64, rolePerms sql.NullString) {
	if u.Role == RoleSuperAdmin {
		u.RoleTier = 100
		if roleName.Valid && roleName.String != "" {
			u.RoleName = roleName.String
		} else {
			u.RoleName = "Super Admin"
		}
		u.Permissions = slices.Clone(AllPermissions)
		return
	}
	if roleTier.Valid {
		u.RoleTier = int(roleTier.Int64)
		u.RoleName = roleName.String
		u.Permissions = splitPermissions(rolePerms.String)
		return
	}
	u.RoleTier = 0
	u.RoleName = u.Role
	u.Permissions = splitPermissions(userPerms)
}

func (s *Store) GetUserByUsername(username string) (*User, error) {
	var u User
	var userPerms string
	var roleName, rolePerms sql.NullString
	var roleTier sql.NullInt64
	err := s.DB.QueryRow(`
		SELECT u.id, u.username, u.password_hash, u.role, u.permissions, u.place_slug, u.default_view, u.is_active, u.created_at,
		       r.name, r.tier, r.permissions
		FROM users u
		LEFT JOIN roles r ON r.slug = u.role
		WHERE u.username = ?
	`, strings.TrimSpace(username)).Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &userPerms, &u.PlaceSlug, &u.DefaultView, &u.IsActive, &u.CreatedAt,
		&roleName, &roleTier, &rolePerms,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	applyResolvedRole(&u, userPerms, roleName, roleTier, rolePerms)
	u.DefaultView = NormalizeDefaultView(u.DefaultView)
	return &u, nil
}

func (s *Store) GetUserByID(id int64) (*User, error) {
	var u User
	var userPerms string
	var roleName, rolePerms sql.NullString
	var roleTier sql.NullInt64
	err := s.DB.QueryRow(`
		SELECT u.id, u.username, u.password_hash, u.role, u.permissions, u.place_slug, u.default_view, u.is_active, u.created_at,
		       r.name, r.tier, r.permissions
		FROM users u
		LEFT JOIN roles r ON r.slug = u.role
		WHERE u.id = ?
	`, id).Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &userPerms, &u.PlaceSlug, &u.DefaultView, &u.IsActive, &u.CreatedAt,
		&roleName, &roleTier, &rolePerms,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	applyResolvedRole(&u, userPerms, roleName, roleTier, rolePerms)
	u.DefaultView = NormalizeDefaultView(u.DefaultView)
	return &u, nil
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.DB.Query(`
		SELECT u.id, u.username, u.password_hash, u.role, u.permissions, u.place_slug, u.default_view, u.is_active, u.created_at,
		       r.name, r.tier, r.permissions
		FROM users u
		LEFT JOIN roles r ON r.slug = u.role
		ORDER BY COALESCE(r.tier, 0) DESC, u.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		var userPerms string
		var roleName, rolePerms sql.NullString
		var roleTier sql.NullInt64
		if err := rows.Scan(
			&u.ID, &u.Username, &u.PasswordHash, &u.Role, &userPerms, &u.PlaceSlug, &u.DefaultView, &u.IsActive, &u.CreatedAt,
			&roleName, &roleTier, &rolePerms,
		); err != nil {
			return nil, err
		}
		applyResolvedRole(&u, userPerms, roleName, roleTier, rolePerms)
		u.DefaultView = NormalizeDefaultView(u.DefaultView)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateUser(username, passwordHash, role string, perms []string, placeSlug, defaultView string) (*User, error) {
	username = strings.TrimSpace(username)
	role = strings.TrimSpace(role)
	if username == "" {
		return nil, errors.New("username tidak boleh kosong")
	}
	if role == "" {
		role = RolePIC
	}
	r, err := s.GetRole(role)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("role tidak ditemukan")
	}
	permStr := joinPermissions(perms)
	if permStr == "" {
		permStr = joinPermissions(r.Permissions)
	}
	if role == RoleSuperAdmin {
		permStr = strings.Join(AllPermissions, ",")
		placeSlug = ""
	} else {
		placeSlug = strings.TrimSpace(placeSlug)
	}
	res, err := s.DB.Exec(`
		INSERT INTO users (username, password_hash, role, permissions, place_slug, default_view, is_active)
		VALUES (?, ?, ?, ?, ?, ?, 1)
	`, username, passwordHash, role, permStr, placeSlug, NormalizeDefaultView(defaultView))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetUserByID(id)
}

func (s *Store) UpsertUser(username, passwordHash, role string, perms []string) error {
	username = strings.TrimSpace(username)
	role = strings.TrimSpace(role)
	permStr := joinPermissions(perms)
	placeSlug := s.resolvePlace("")
	if role == RoleSuperAdmin {
		permStr = strings.Join(AllPermissions, ",")
		placeSlug = ""
	}
	_, err := s.DB.Exec(`
		INSERT INTO users (username, password_hash, role, permissions, place_slug, default_view, is_active)
		VALUES (?, ?, ?, ?, ?, 'kamar', 1)
		ON CONFLICT(username) DO UPDATE SET
			password_hash = excluded.password_hash,
			role = excluded.role,
			permissions = excluded.permissions,
			is_active = 1
	`, username, passwordHash, role, permStr, placeSlug)
	return err
}

func (s *Store) UpdateUserAccess(id int64, role string, perms []string, placeSlug, defaultView string, isActive bool, newPasswordHash string) error {
	role = strings.TrimSpace(role)
	if role == "" || role == RoleSuperAdmin {
		return errors.New("role tidak valid untuk pengguna non-super")
	}
	r, err := s.GetRole(role)
	if err != nil {
		return err
	}
	if r == nil || r.Tier >= 100 {
		return errors.New("role tidak valid")
	}
	permStr := joinPermissions(perms)
	if permStr == "" {
		permStr = joinPermissions(r.Permissions)
	}
	placeSlug = strings.TrimSpace(placeSlug)
	dv := NormalizeDefaultView(defaultView)
	if newPasswordHash != "" {
		res, err := s.DB.Exec(`
			UPDATE users SET role = ?, permissions = ?, place_slug = ?, default_view = ?, is_active = ?, password_hash = ?
			WHERE id = ? AND role != ?
		`, role, permStr, placeSlug, dv, isActive, newPasswordHash, id, RoleSuperAdmin)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.New("pengguna tidak ditemukan atau tidak dapat diubah")
		}
		return nil
	}
	res, err := s.DB.Exec(`
		UPDATE users SET role = ?, permissions = ?, place_slug = ?, default_view = ?, is_active = ?
		WHERE id = ? AND role != ?
	`, role, permStr, placeSlug, dv, isActive, id, RoleSuperAdmin)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("pengguna tidak ditemukan atau tidak dapat diubah")
	}
	return nil
}

func (s *Store) UpdateUserPassword(id int64, newPasswordHash string) error {
	_, err := s.DB.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, newPasswordHash, id)
	return err
}

func (s *Store) DeleteUser(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM users WHERE id = ? AND role != ?`, id, RoleSuperAdmin)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("pengguna tidak ditemukan atau tidak dapat dihapus")
	}
	return nil
}
