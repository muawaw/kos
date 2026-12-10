package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const DefaultPlaceSlug = "tempat-1"

const schemaSQL = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS places (
    slug TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS rooms (
    place_slug TEXT NOT NULL DEFAULT 'tempat-1',
    room_number TEXT NOT NULL,
    floor INTEGER NOT NULL DEFAULT 1,
    monthly_price INTEGER NOT NULL,
    is_occupied BOOLEAN NOT NULL DEFAULT 0,
    due_day INTEGER NOT NULL DEFAULT 1,
    tenant_name TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (place_slug, room_number),
    FOREIGN KEY (place_slug) REFERENCES places(slug)
);

CREATE TABLE IF NOT EXISTS invoices (
    invoice_id TEXT PRIMARY KEY,
    place_slug TEXT NOT NULL DEFAULT 'tempat-1',
    room_number TEXT NOT NULL,
    billing_period TEXT NOT NULL,
    amount_idr INTEGER NOT NULL,
    due_date TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'UNPAID',
    gateway_order_id TEXT NOT NULL DEFAULT '',
    qris_string TEXT,
    qris_expires_at DATETIME,
    gateway_ref_id TEXT,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    paid_at DATETIME,
    days_delta INTEGER,
    FOREIGN KEY (place_slug, room_number) REFERENCES rooms(place_slug, room_number)
);

CREATE INDEX IF NOT EXISTS idx_invoices_period_status ON invoices(billing_period, status);
CREATE INDEX IF NOT EXISTS idx_invoices_room ON invoices(place_slug, room_number);

CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'pic',
    permissions TEXT NOT NULL DEFAULT '',
    place_slug TEXT NOT NULL DEFAULT '',
    default_view TEXT NOT NULL DEFAULT 'kamar',
    is_active BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS payment_proofs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id TEXT NOT NULL,
    place_slug TEXT NOT NULL DEFAULT 'tempat-1',
    room_number TEXT NOT NULL,
    method TEXT NOT NULL,
    file_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'PENDING_MANUAL',
    ocr_note TEXT NOT NULL DEFAULT '',
    reviewed_by TEXT NOT NULL DEFAULT '',
    reviewed_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME NOT NULL,
    deleted_at DATETIME,
    FOREIGN KEY (invoice_id) REFERENCES invoices(invoice_id)
);

CREATE INDEX IF NOT EXISTS idx_proofs_status ON payment_proofs(status, created_at);
CREATE INDEX IF NOT EXISTS idx_proofs_expires ON payment_proofs(expires_at, deleted_at);

CREATE TABLE IF NOT EXISTS bank_accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    bank_name TEXT NOT NULL,
    account_number_enc TEXT NOT NULL,
    account_masked TEXT NOT NULL,
    account_holder TEXT NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS roles (
    slug TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    tier INTEGER NOT NULL,
    permissions TEXT NOT NULL DEFAULT '',
    is_system INTEGER NOT NULL DEFAULT 0,
    is_editable INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS notification_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    sent_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(invoice_id, kind)
);

CREATE TABLE IF NOT EXISTS admin_notify_phones (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    label TEXT NOT NULL DEFAULT '',
    phone_enc TEXT NOT NULL,
    phone_masked TEXT NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`

type Place struct {
	Slug          string
	Name          string
	TotalRooms    int
	OccupiedRooms int
	PaidRooms     int
	UnpaidRooms   int
}

type Room struct {
	PlaceSlug    string
	RoomNumber   string
	Floor        int
	MonthlyPrice int
	IsOccupied   bool
	DueDay       int
	TenantName   string
	CheckInDate  string // YYYY-MM-DD, optional
}

type Invoice struct {
	InvoiceID      string
	PlaceSlug      string
	RoomNumber     string
	BillingPeriod  string
	AmountIDR      int
	DueDate        string
	Status         string
	GatewayOrderID string
	QRISString     string
	QRISExpiresAt  *time.Time
	GatewayRefID   string
	CreatedAt      time.Time
	PaidAt         *time.Time
	DaysDelta      *int
}

type RoomStatus struct {
	Room
	InvoiceStatus     string // "PAID", "UNPAID", or "" when vacant
	PaidAt            *time.Time
	InvoiceID         string
	PendingProofCount int
	ActiveAmountIDR   int
	ProrateDays       int
	DailyRateIDR      int
	IsProrated        bool
}

type Store struct {
	DB *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return nil, err
	}
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// Single writer avoids SQLITE_BUSY under concurrent webhooks on a small VPS.
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(schemaSQL); err != nil {
		_ = conn.Close()
		return nil, err
	}
	s := &Store{DB: conn}
	if err := s.migrateSchema(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

func (s *Store) hasColumn(table, col string) (bool, error) {
	rows, err := s.DB.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateSchema upgrades legacy single-place databases safely in place.
func (s *Store) migrateSchema() error {
	if err := s.SeedDefaultPlaces(); err != nil {
		return err
	}
	if err := s.SeedDefaultRoles(); err != nil {
		return err
	}
	if err := s.ensureCashflowSchema(); err != nil {
		return err
	}
	if hasOrderID, err := s.hasColumn("invoices", "gateway_order_id"); err == nil && !hasOrderID {
		if _, err := s.DB.Exec(`ALTER TABLE invoices ADD COLUMN gateway_order_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if hasCheckIn, err := s.hasColumn("rooms", "check_in_date"); err == nil && !hasCheckIn {
		if _, err := s.DB.Exec(`ALTER TABLE rooms ADD COLUMN check_in_date TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}

	roomsHasPlace, err := s.hasColumn("rooms", "place_slug")
	if err != nil {
		return err
	}
	if !roomsHasPlace {
		if _, err := s.DB.Exec(`PRAGMA foreign_keys = OFF;`); err != nil {
			return err
		}
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		stmts := []string{
			`ALTER TABLE rooms RENAME TO rooms_old`,
			`CREATE TABLE rooms (
				place_slug TEXT NOT NULL DEFAULT 'tempat-1',
				room_number TEXT NOT NULL,
				floor INTEGER NOT NULL DEFAULT 1,
				monthly_price INTEGER NOT NULL,
				is_occupied BOOLEAN NOT NULL DEFAULT 0,
				due_day INTEGER NOT NULL DEFAULT 1,
				tenant_name TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (place_slug, room_number),
				FOREIGN KEY (place_slug) REFERENCES places(slug)
			)`,
			`INSERT INTO rooms (place_slug, room_number, floor, monthly_price, is_occupied, due_day, tenant_name)
			 SELECT 'tempat-1', room_number, floor, monthly_price, is_occupied, due_day, '' FROM rooms_old`,
			`DROP TABLE rooms_old`,
			`ALTER TABLE invoices RENAME TO invoices_old`,
			`CREATE TABLE invoices (
				invoice_id TEXT PRIMARY KEY,
				place_slug TEXT NOT NULL DEFAULT 'tempat-1',
				room_number TEXT NOT NULL,
				billing_period TEXT NOT NULL,
				amount_idr INTEGER NOT NULL,
				due_date TEXT NOT NULL,
				status TEXT NOT NULL DEFAULT 'UNPAID',
				qris_string TEXT,
				qris_expires_at DATETIME,
				gateway_ref_id TEXT,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				paid_at DATETIME,
				days_delta INTEGER,
				FOREIGN KEY (place_slug, room_number) REFERENCES rooms(place_slug, room_number)
			)`,
			`INSERT INTO invoices (invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status, qris_string, qris_expires_at, gateway_ref_id, created_at, paid_at, days_delta)
			 SELECT invoice_id, 'tempat-1', room_number, billing_period, amount_idr, due_date, status, qris_string, qris_expires_at, gateway_ref_id, created_at, paid_at, days_delta FROM invoices_old`,
			`DROP TABLE invoices_old`,
			`CREATE INDEX IF NOT EXISTS idx_invoices_period_status ON invoices(billing_period, status)`,
			`CREATE INDEX IF NOT EXISTS idx_invoices_room ON invoices(place_slug, room_number)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if _, err := s.DB.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
			return err
		}
	}

	if ok, _ := s.hasColumn("rooms", "tenant_name"); !ok {
		if _, err := s.DB.Exec(`ALTER TABLE rooms ADD COLUMN tenant_name TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if ok, _ := s.hasColumn("users", "place_slug"); !ok {
		if _, err := s.DB.Exec(`ALTER TABLE users ADD COLUMN place_slug TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if ok, _ := s.hasColumn("users", "default_view"); !ok {
		if _, err := s.DB.Exec(`ALTER TABLE users ADD COLUMN default_view TEXT NOT NULL DEFAULT 'kamar'`); err != nil {
			return err
		}
	}
	if ok, _ := s.hasColumn("payment_proofs", "place_slug"); !ok {
		if _, err := s.DB.Exec(`ALTER TABLE payment_proofs ADD COLUMN place_slug TEXT NOT NULL DEFAULT 'tempat-1'`); err != nil {
			return err
		}
	}
	if ok, _ := s.hasColumn("payment_proofs", "reviewed_at"); !ok {
		if _, err := s.DB.Exec(`ALTER TABLE payment_proofs ADD COLUMN reviewed_at DATETIME`); err != nil {
			return err
		}
	}
	// Repair legacy migration bug where renaming invoices->invoices_old rewrote payment_proofs FK to "invoices_old".
	var proofDDL string
	if err := s.DB.QueryRow(`SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'table' AND name = 'payment_proofs'`).Scan(&proofDDL); err == nil && strings.Contains(proofDDL, "invoices_old") {
		if _, err := s.DB.Exec(`PRAGMA foreign_keys = OFF;`); err != nil {
			return err
		}
		tx, err := s.DB.Begin()
		if err != nil {
			_, _ = s.DB.Exec(`PRAGMA foreign_keys = ON;`)
			return err
		}
		repairStmts := []string{
			`CREATE TABLE payment_proofs_fixed (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				invoice_id TEXT NOT NULL,
				place_slug TEXT NOT NULL DEFAULT 'tempat-1',
				room_number TEXT NOT NULL,
				method TEXT NOT NULL,
				file_path TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'PENDING_MANUAL',
				ocr_note TEXT NOT NULL DEFAULT '',
				reviewed_by TEXT NOT NULL DEFAULT '',
				reviewed_at DATETIME,
				created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
				expires_at DATETIME NOT NULL,
				deleted_at DATETIME,
				FOREIGN KEY (invoice_id) REFERENCES invoices(invoice_id)
			)`,
			`INSERT INTO payment_proofs_fixed (id, invoice_id, place_slug, room_number, method, file_path, status, ocr_note, reviewed_by, reviewed_at, created_at, expires_at, deleted_at)
			 SELECT id, invoice_id, place_slug, room_number, method, file_path, status, ocr_note, reviewed_by, reviewed_at, created_at, expires_at, deleted_at FROM payment_proofs`,
			`DROP TABLE payment_proofs`,
			`ALTER TABLE payment_proofs_fixed RENAME TO payment_proofs`,
			`CREATE INDEX IF NOT EXISTS idx_proofs_status ON payment_proofs(status, created_at)`,
			`CREATE INDEX IF NOT EXISTS idx_proofs_expires ON payment_proofs(expires_at, deleted_at)`,
		}
		for _, q := range repairStmts {
			if _, err := tx.Exec(q); err != nil {
				_ = tx.Rollback()
				_, _ = s.DB.Exec(`PRAGMA foreign_keys = ON;`)
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			_, _ = s.DB.Exec(`PRAGMA foreign_keys = ON;`)
			return err
		}
		if _, err := s.DB.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SeedDefaultPlaces() error {
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM places`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	_, err := s.DB.Exec(`INSERT OR IGNORE INTO places (slug, name) VALUES ('tempat-1', 'Kosan 1')`)
	return err
}

func (s *Store) ListPlaces() ([]Place, error) {
	rows, err := s.DB.Query(`SELECT slug, name FROM places ORDER BY slug ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Place
	for rows.Next() {
		var p Place
		if err := rows.Scan(&p.Slug, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ListPlacesWithSummary(period string) ([]Place, error) {
	places, err := s.ListPlaces()
	if err != nil {
		return nil, err
	}
	for i := range places {
		rooms, err := s.ListRoomStatuses(places[i].Slug, period)
		if err != nil {
			return nil, err
		}
		places[i].TotalRooms = len(rooms)
		for _, rm := range rooms {
			if !rm.IsOccupied {
				continue
			}
			places[i].OccupiedRooms++
			if rm.InvoiceStatus == "PAID" {
				places[i].PaidRooms++
			} else {
				places[i].UnpaidRooms++
			}
		}
	}
	return places, nil
}

func (s *Store) GetPlace(slug string) (*Place, error) {
	var p Place
	err := s.DB.QueryRow(`SELECT slug, name FROM places WHERE slug = ?`, strings.TrimSpace(slug)).Scan(&p.Slug, &p.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) FirstPlaceSlug() (string, error) {
	var slug string
	err := s.DB.QueryRow(`SELECT slug FROM places ORDER BY slug ASC LIMIT 1`).Scan(&slug)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return slug, err
}

func (s *Store) resolvePlace(placeSlug string) string {
	p := strings.TrimSpace(placeSlug)
	if p != "" {
		return p
	}
	if first, err := s.FirstPlaceSlug(); err == nil && first != "" {
		return first
	}
	return DefaultPlaceSlug
}

func (s *Store) checkForeignKeys() error {
	rows, err := s.DB.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("pelanggaran integritas relasi database (foreign key check gagal)")
	}
	return rows.Err()
}

func normalizePlace(placeSlug string) string {
	p := strings.TrimSpace(placeSlug)
	if p == "" {
		return DefaultPlaceSlug
	}
	return p
}

func (s *Store) SeedRooms(rooms []Room) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
		INSERT OR IGNORE INTO rooms (place_slug, room_number, floor, monthly_price, is_occupied, due_day, tenant_name)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, r := range rooms {
		if _, err := stmt.Exec(s.resolvePlace(r.PlaceSlug), r.RoomNumber, r.Floor, r.MonthlyPrice, r.IsOccupied, r.DueDay, r.TenantName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListRooms(placeSlug string) ([]Room, error) {
	placeSlug = s.resolvePlace(placeSlug)
	rows, err := s.DB.Query(`
		SELECT place_slug, room_number, floor, monthly_price, is_occupied, due_day, tenant_name, COALESCE(check_in_date, '')
		FROM rooms
		WHERE place_slug = ?
		ORDER BY floor ASC, room_number ASC
	`, placeSlug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Room
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.PlaceSlug, &r.RoomNumber, &r.Floor, &r.MonthlyPrice, &r.IsOccupied, &r.DueDay, &r.TenantName, &r.CheckInDate); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetRoom(placeSlug, roomNumber string) (*Room, error) {
	placeSlug = s.resolvePlace(placeSlug)
	var r Room
	err := s.DB.QueryRow(`
		SELECT place_slug, room_number, floor, monthly_price, is_occupied, due_day, tenant_name, COALESCE(check_in_date, '')
		FROM rooms
		WHERE place_slug = ? AND room_number = ?
	`, placeSlug, roomNumber).Scan(&r.PlaceSlug, &r.RoomNumber, &r.Floor, &r.MonthlyPrice, &r.IsOccupied, &r.DueDay, &r.TenantName, &r.CheckInDate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListRoomStatuses(placeSlug, period string) ([]RoomStatus, error) {
	placeSlug = s.resolvePlace(placeSlug)
	rooms, err := s.ListRooms(placeSlug)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(`
		SELECT room_number, invoice_id, status, paid_at, amount_idr
		FROM invoices
		WHERE place_slug = ? AND billing_period = ? AND status IN ('PAID', 'UNPAID')
		ORDER BY CASE status WHEN 'PAID' THEN 0 ELSE 1 END, created_at DESC
	`, placeSlug, period)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byRoom := make(map[string]struct {
		id     string
		status string
		paidAt *time.Time
		amount int
	})
	for rows.Next() {
		var rn, id, st string
		var paidAt sql.NullTime
		var amount int
		if err := rows.Scan(&rn, &id, &st, &paidAt, &amount); err != nil {
			return nil, err
		}
		if _, exists := byRoom[rn]; !exists {
			var t *time.Time
			if paidAt.Valid {
				val := paidAt.Time
				t = &val
			}
			byRoom[rn] = struct {
				id     string
				status string
				paidAt *time.Time
				amount int
			}{id: id, status: st, paidAt: t, amount: amount}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	pendingByRoom := make(map[string]int)
	pRows, err := s.DB.Query(`
		SELECT room_number, COUNT(*)
		FROM payment_proofs
		WHERE place_slug = ? AND status IN ('PENDING_MANUAL', 'PENDING_OCR')
		GROUP BY room_number
	`, placeSlug)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var rn string
		var cnt int
		if err := pRows.Scan(&rn, &cnt); err != nil {
			return nil, err
		}
		pendingByRoom[rn] = cnt
	}
	if err := pRows.Err(); err != nil {
		return nil, err
	}

	out := make([]RoomStatus, 0, len(rooms))
	for _, r := range rooms {
		rs := RoomStatus{
			Room:              r,
			PendingProofCount: pendingByRoom[r.RoomNumber],
		}
		if r.IsOccupied {
			amt, days, daily, prorated := CalculateProrate(r.MonthlyPrice, r.DueDay, r.CheckInDate, period)
			rs.ActiveAmountIDR = amt
			rs.ProrateDays = days
			rs.DailyRateIDR = daily
			rs.IsProrated = prorated
			if inv, ok := byRoom[r.RoomNumber]; ok {
				rs.InvoiceID = inv.id
				rs.InvoiceStatus = inv.status
				rs.PaidAt = inv.paidAt
				if inv.amount > 0 {
					rs.ActiveAmountIDR = inv.amount
				}
			} else {
				rs.InvoiceStatus = "UNPAID"
			}
		}
		out = append(out, rs)
	}
	return out, nil
}

// CalculateProrate computes flat 30-day daily-rate billing for a tenant's first billing month:
// (monthlyPrice / 30) * daysUntilDue when checkInDate falls in the same billing period and days < 30.
func CalculateProrate(monthlyPrice, dueDay int, checkInDate, period string) (amountIDR, days, dailyRate int, isProrated bool) {
	dailyRate = (monthlyPrice + 15) / 30
	checkInDate = strings.TrimSpace(checkInDate)
	if checkInDate == "" || len(checkInDate) < 7 || checkInDate[:7] != period {
		return monthlyPrice, 30, dailyRate, false
	}
	checkIn, err := time.Parse("2006-01-02", checkInDate)
	if err != nil {
		return monthlyPrice, 30, dailyRate, false
	}
	if dueDay < 1 || dueDay > 28 {
		return monthlyPrice, 30, dailyRate, false
	}
	due, err := time.Parse("2006-01-02", fmt.Sprintf("%s-%02d", period, dueDay))
	if err != nil {
		return monthlyPrice, 30, dailyRate, false
	}
	if checkIn.After(due) {
		due = due.AddDate(0, 1, 0)
	}
	n := int(due.Sub(checkIn).Hours() / 24)
	if n <= 0 || n >= 30 {
		return monthlyPrice, 30, dailyRate, false
	}
	amount := (monthlyPrice*n + 15) / 30
	return amount, n, dailyRate, true
}

func (s *Store) AssignRoom(placeSlug, roomNumber, tenantName string, dueDay int, now time.Time) (*Invoice, error) {
	return s.AssignRoomWithCheckIn(placeSlug, roomNumber, tenantName, dueDay, "", now)
}

func (s *Store) AssignRoomWithCheckIn(placeSlug, roomNumber, tenantName string, dueDay int, checkInDate string, now time.Time) (*Invoice, error) {
	placeSlug = s.resolvePlace(placeSlug)
	if dueDay < 1 || dueDay > 28 {
		return nil, errors.New("due_day must be between 1 and 28")
	}
	checkInDate = strings.TrimSpace(checkInDate)
	if checkInDate != "" {
		if _, err := time.Parse("2006-01-02", checkInDate); err != nil {
			return nil, errors.New("format tanggal masuk tidak valid (YYYY-MM-DD)")
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var price int
	if err := tx.QueryRow(`SELECT monthly_price FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&price); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
		UPDATE rooms SET is_occupied = 1, due_day = ?, tenant_name = ?, check_in_date = ?
		WHERE place_slug = ? AND room_number = ?
	`, dueDay, strings.TrimSpace(tenantName), checkInDate, placeSlug, roomNumber); err != nil {
		return nil, err
	}
	invAmount, _, _, _ := CalculateProrate(price, dueDay, checkInDate, now.Format("2006-01"))
	inv, err := ensureActiveInvoiceTx(tx, placeSlug, roomNumber, invAmount, dueDay, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return inv, nil
}

func (s *Store) UpdateTenant(placeSlug, roomNumber, tenantName string, dueDay int) error {
	return s.UpdateTenantWithCheckIn(placeSlug, roomNumber, tenantName, dueDay, "", "")
}

func (s *Store) UpdateTenantWithCheckIn(placeSlug, roomNumber, tenantName string, dueDay int, checkInDate, period string) error {
	placeSlug = s.resolvePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	tenantName = strings.TrimSpace(tenantName)
	checkInDate = strings.TrimSpace(checkInDate)
	if dueDay < 1 || dueDay > 28 {
		return errors.New("due_day must be between 1 and 28")
	}
	if checkInDate != "" {
		if _, err := time.Parse("2006-01-02", checkInDate); err != nil {
			return errors.New("format tanggal masuk tidak valid (YYYY-MM-DD)")
		}
	}
	var occupied bool
	var monthlyPrice int
	err := s.DB.QueryRow(`SELECT is_occupied, monthly_price FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&occupied, &monthlyPrice)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("kamar tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if !occupied {
		return errors.New("kamar sedang kosong")
	}
	if _, err = s.DB.Exec(`
		UPDATE rooms SET tenant_name = ?, due_day = ?, check_in_date = ?
		WHERE place_slug = ? AND room_number = ? AND is_occupied = 1
	`, tenantName, dueDay, checkInDate, placeSlug, roomNumber); err != nil {
		return err
	}
	if period != "" {
		newAmount, _, _, _ := CalculateProrate(monthlyPrice, dueDay, checkInDate, period)
		_, _ = s.DB.Exec(`
			UPDATE invoices
			SET amount_idr = ?, due_date = ?, qris_string = NULL, qris_expires_at = NULL
			WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status = 'UNPAID'
		`, newAmount, fmt.Sprintf("%s-%02d", period, dueDay), placeSlug, roomNumber, period)
	}
	return nil
}

func (s *Store) VacateRoom(placeSlug, roomNumber, period string) error {
	placeSlug = s.resolvePlace(placeSlug)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE rooms SET is_occupied = 0, tenant_name = '', check_in_date = '' WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE invoices SET status = 'EXPIRED', qris_string = NULL, qris_expires_at = NULL
		WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status = 'UNPAID'
	`, placeSlug, roomNumber, period); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpdateRoomPrice(placeSlug, roomNumber string, newPrice int, period string) error {
	placeSlug = s.resolvePlace(placeSlug)
	if newPrice <= 0 {
		return errors.New("monthly_price must be positive")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`UPDATE rooms SET monthly_price = ? WHERE place_slug = ? AND room_number = ?`, newPrice, placeSlug, roomNumber)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.Exec(`
		UPDATE invoices SET amount_idr = ?, qris_string = NULL, qris_expires_at = NULL
		WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status = 'UNPAID'
	`, newPrice, placeSlug, roomNumber, period); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetRoomInvoiceStatus(placeSlug, roomNumber, period, status string) error {
	placeSlug = s.resolvePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	period = strings.TrimSpace(period)
	status = strings.ToUpper(strings.TrimSpace(status))
	if status != "PAID" && status != "UNPAID" {
		return errors.New("status tagihan harus PAID atau UNPAID")
	}
	if period == "" {
		period = time.Now().Format("2006-01")
	}
	now := time.Now().UTC()

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var price, dueDay int
	err = tx.QueryRow(`SELECT monthly_price, due_day FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&price, &dueDay)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("kamar tidak ditemukan")
	}
	if err != nil {
		return err
	}

	var invoiceID, dueDate string
	err = tx.QueryRow(`
		SELECT invoice_id, due_date
		FROM invoices
		WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status IN ('PAID', 'UNPAID')
		ORDER BY CASE status WHEN 'PAID' THEN 0 ELSE 1 END, created_at DESC
		LIMIT 1
	`, placeSlug, roomNumber, period).Scan(&invoiceID, &dueDate)

	if errors.Is(err, sql.ErrNoRows) {
		periodTime, parseErr := time.Parse("2006-01", period)
		if parseErr != nil {
			periodTime = now
		}
		invoiceID = generateInvoiceID(placeSlug, roomNumber, periodTime)
		dueDate = fmt.Sprintf("%s-%02d", period, dueDay)
		if _, err := tx.Exec(`
			INSERT INTO invoices (invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status)
			VALUES (?, ?, ?, ?, ?, ?, 'UNPAID')
		`, invoiceID, placeSlug, roomNumber, period, price, dueDate); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	if status == "PAID" {
		delta, err := CalculateDaysDelta(dueDate, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`
			UPDATE invoices
			SET status = 'PAID', paid_at = ?, days_delta = ?, gateway_ref_id = COALESCE(NULLIF(gateway_ref_id, ''), 'manual')
			WHERE invoice_id = ?
		`, now, delta, invoiceID); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`
			UPDATE invoices
			SET status = 'UNPAID', paid_at = NULL, days_delta = NULL
			WHERE invoice_id = ?
		`, invoiceID); err != nil {
			return err
		}
		// Clear paid notification locks so re-marking PAID can send receipts again.
		if _, err := tx.Exec(`
			DELETE FROM notification_logs
			WHERE invoice_id = ? AND kind IN (?, ?)
		`, invoiceID, NotifKindPaidReceipt, NotifKindAdminPaid); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Store) GetOrCreateInvoice(room *Room, now time.Time) (*Invoice, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	invAmount, _, _, _ := CalculateProrate(room.MonthlyPrice, room.DueDay, room.CheckInDate, now.Format("2006-01"))
	inv, err := ensureActiveInvoiceTx(tx, s.resolvePlace(room.PlaceSlug), room.RoomNumber, invAmount, room.DueDay, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return inv, nil
}

func (s *Store) GetCurrentInvoice(placeSlug, roomNumber, period string) (*Invoice, error) {
	placeSlug = s.resolvePlace(placeSlug)
	row := s.DB.QueryRow(`
		SELECT invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status,
		       COALESCE(gateway_order_id, ''), COALESCE(qris_string, ''), qris_expires_at, COALESCE(gateway_ref_id, ''),
		       created_at, paid_at, days_delta
		FROM invoices
		WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status IN ('PAID', 'UNPAID')
		ORDER BY CASE status WHEN 'PAID' THEN 0 ELSE 1 END, created_at DESC
		LIMIT 1
	`, placeSlug, roomNumber, period)
	inv, err := scanInvoice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return inv, err
}

func (s *Store) SaveInvoiceQRIS(invoiceID, gatewayOrderID, qrisString string, expiresAt time.Time, gatewayRefID string) error {
	_, err := s.DB.Exec(`
		UPDATE invoices
		SET gateway_order_id = ?, qris_string = ?, qris_expires_at = ?, gateway_ref_id = ?
		WHERE invoice_id = ? AND status = 'UNPAID'
	`, gatewayOrderID, qrisString, expiresAt.UTC(), gatewayRefID, invoiceID)
	return err
}

func (s *Store) MarkInvoicePaid(orderOrInvoiceID, gatewayRefID string, paidAt time.Time) (bool, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var invoiceID, status, dueDate string
	err = tx.QueryRow(`
		SELECT invoice_id, status, due_date
		FROM invoices
		WHERE invoice_id = ? OR gateway_order_id = ?
		LIMIT 1
	`, orderOrInvoiceID, orderOrInvoiceID).Scan(&invoiceID, &status, &dueDate)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status == "PAID" {
		return true, nil
	}
	if status == "EXPIRED" {
		// Prevent settling a voided/vacated invoice.
		return false, nil
	}

	delta, err := CalculateDaysDelta(dueDate, paidAt)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(`
		UPDATE invoices
		SET status = 'PAID', paid_at = ?, days_delta = ?, gateway_ref_id = COALESCE(NULLIF(?, ''), gateway_ref_id)
		WHERE invoice_id = ? AND status = 'UNPAID'
	`, paidAt.UTC(), delta, gatewayRefID, invoiceID)
	if err != nil {
		return false, err
	}
	if err := recordInvoiceCashflowTx(tx, invoiceID, paidAt); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func CalculateDaysDelta(dueDate string, paidAt time.Time) (int, error) {
	due, err := time.Parse("2006-01-02", dueDate)
	if err != nil {
		return 0, err
	}
	paidDay := time.Date(paidAt.Year(), paidAt.Month(), paidAt.Day(), 0, 0, 0, 0, time.UTC)
	return int(paidDay.Sub(due).Hours() / 24), nil
}

func ensureActiveInvoiceTx(tx *sql.Tx, placeSlug, roomNumber string, amountIDR, dueDay int, now time.Time) (*Invoice, error) {
	period := now.Format("2006-01")
	row := tx.QueryRow(`
		SELECT invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status,
		       COALESCE(gateway_order_id, ''), COALESCE(qris_string, ''), qris_expires_at, COALESCE(gateway_ref_id, ''),
		       created_at, paid_at, days_delta
		FROM invoices
		WHERE place_slug = ? AND room_number = ? AND billing_period = ? AND status IN ('PAID', 'UNPAID')
		ORDER BY CASE status WHEN 'PAID' THEN 0 ELSE 1 END, created_at DESC
		LIMIT 1
	`, placeSlug, roomNumber, period)
	existing, err := scanInvoice(row)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	invID := generateInvoiceID(placeSlug, roomNumber, now)
	dueDate := fmt.Sprintf("%s-%02d", period, dueDay)
	if _, err := tx.Exec(`
		INSERT INTO invoices (invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status)
		VALUES (?, ?, ?, ?, ?, ?, 'UNPAID')
	`, invID, placeSlug, roomNumber, period, amountIDR, dueDate); err != nil {
		return nil, err
	}
	return &Invoice{
		InvoiceID:     invID,
		PlaceSlug:     placeSlug,
		RoomNumber:    roomNumber,
		BillingPeriod: period,
		AmountIDR:     amountIDR,
		DueDate:       dueDate,
		Status:        "UNPAID",
		CreatedAt:     now.UTC(),
	}, nil
}

func scanInvoice(row *sql.Row) (*Invoice, error) {
	var inv Invoice
	var qrisExp, paidAt sql.NullTime
	var delta sql.NullInt64
	err := row.Scan(
		&inv.InvoiceID, &inv.PlaceSlug, &inv.RoomNumber, &inv.BillingPeriod, &inv.AmountIDR, &inv.DueDate,
		&inv.Status, &inv.GatewayOrderID, &inv.QRISString, &qrisExp, &inv.GatewayRefID,
		&inv.CreatedAt, &paidAt, &delta,
	)
	if err != nil {
		return nil, err
	}
	if qrisExp.Valid {
		t := qrisExp.Time
		inv.QRISExpiresAt = &t
	}
	if paidAt.Valid {
		t := paidAt.Time
		inv.PaidAt = &t
	}
	if delta.Valid {
		d := int(delta.Int64)
		inv.DaysDelta = &d
	}
	return &inv, nil
}

func generateInvoiceID(placeSlug, roomNumber string, now time.Time) string {
	buf := make([]byte, 2)
	_, _ = rand.Read(buf)
	suffix := strings.ToUpper(hex.EncodeToString(buf))
	tag := strings.ToUpper(strings.ReplaceAll(placeSlug, "-", ""))
	var roomTag strings.Builder
	for _, r := range strings.TrimSpace(roomNumber) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			roomTag.WriteRune(r)
		} else {
			roomTag.WriteByte('-')
		}
	}
	rn := strings.Trim(roomTag.String(), "-")
	if rn == "" {
		rn = "ROOM"
	}
	return fmt.Sprintf("INV-%s-%s-%s-%s", now.Format("200601"), tag, rn, suffix)
}

const (
	NotifKindDueD3         = "due_d3"
	NotifKindPaidReceipt   = "paid_receipt"
	NotifKindAdminPending  = "admin_pending"
	NotifKindAdminPaid     = "admin_paid"
	NotifKindAdminRejected = "admin_rejected"
)

type AdminNotifyPhone struct {
	ID          int64     `json:"id"`
	Label       string    `json:"label"`
	PhoneEnc    string    `json:"-"`
	PhoneMasked string    `json:"phone_masked"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Store) ListAdminNotifyPhones() ([]AdminNotifyPhone, error) {
	rows, err := s.DB.Query(`
		SELECT id, label, phone_enc, phone_masked, is_active, created_at
		FROM admin_notify_phones
		ORDER BY is_active DESC, id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminNotifyPhone
	for rows.Next() {
		var p AdminNotifyPhone
		if err := rows.Scan(&p.ID, &p.Label, &p.PhoneEnc, &p.PhoneMasked, &p.IsActive, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ListActiveAdminNotifyPhones() ([]AdminNotifyPhone, error) {
	all, err := s.ListAdminNotifyPhones()
	if err != nil {
		return nil, err
	}
	var active []AdminNotifyPhone
	for _, p := range all {
		if p.IsActive {
			active = append(active, p)
		}
	}
	return active, nil
}

func (s *Store) CreateAdminNotifyPhone(label, phoneEnc, phoneMasked string) (int64, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Admin"
	}
	if strings.TrimSpace(phoneEnc) == "" {
		return 0, errors.New("nomor WhatsApp tidak valid")
	}
	res, err := s.DB.Exec(`
		INSERT INTO admin_notify_phones (label, phone_enc, phone_masked, is_active)
		VALUES (?, ?, ?, 1)
	`, label, phoneEnc, phoneMasked)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ToggleAdminNotifyPhone(id int64, active bool) error {
	res, err := s.DB.Exec(`UPDATE admin_notify_phones SET is_active = ? WHERE id = ?`, active, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("penerima notifikasi tidak ditemukan")
	}
	return nil
}

func (s *Store) DeleteAdminNotifyPhone(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM admin_notify_phones WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("penerima notifikasi tidak ditemukan")
	}
	return nil
}

// ClaimNotification atomically records a notification send slot for (invoiceID, kind).
// Returns (true, nil) if newly claimed, or (false, nil) if already sent.
func (s *Store) ClaimNotification(invoiceID, kind string, now time.Time) (bool, error) {
	invoiceID = strings.TrimSpace(invoiceID)
	kind = strings.TrimSpace(kind)
	if invoiceID == "" || kind == "" {
		return false, errors.New("invoice_id and kind are required")
	}
	res, err := s.DB.Exec(`
		INSERT OR IGNORE INTO notification_logs (invoice_id, kind, sent_at)
		VALUES (?, ?, ?)
	`, invoiceID, kind, now.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ReleaseNotification removes a claimed slot if delivery failed so a future retry can send.
func (s *Store) ReleaseNotification(invoiceID, kind string) error {
	_, err := s.DB.Exec(`DELETE FROM notification_logs WHERE invoice_id = ? AND kind = ?`,
		strings.TrimSpace(invoiceID), strings.TrimSpace(kind))
	return err
}

func (s *Store) GetInvoiceByOrderOrID(orderOrInvoiceID string) (*Invoice, error) {
	id := strings.TrimSpace(orderOrInvoiceID)
	if id == "" {
		return nil, nil
	}
	row := s.DB.QueryRow(`
		SELECT invoice_id, place_slug, room_number, billing_period, amount_idr, due_date, status,
		       COALESCE(gateway_order_id, ''), COALESCE(qris_string, ''), qris_expires_at, COALESCE(gateway_ref_id, ''),
		       created_at, paid_at, days_delta
		FROM invoices
		WHERE invoice_id = ? OR gateway_order_id = ?
		LIMIT 1
	`, id, id)
	inv, err := scanInvoice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return inv, err
}

// PaidReceipt holds non-sensitive fields displayed on the public signed kwitansi page.
type PaidReceipt struct {
	InvoiceID     string
	PlaceSlug     string
	PlaceName     string
	RoomNumber    string
	BillingPeriod string
	AmountIDR     int
	PaymentMethod string
	PaidAt        time.Time
}

func (s *Store) GetPaidReceipt(invoiceID string) (*PaidReceipt, error) {
	id := strings.TrimSpace(invoiceID)
	if id == "" {
		return nil, nil
	}
	var (
		rec          PaidReceipt
		gatewayRefID string
		proofMethod  sql.NullString
		paidAt       sql.NullTime
		createdAt    time.Time
	)
	err := s.DB.QueryRow(`
		SELECT i.invoice_id, i.place_slug, COALESCE(p.name, i.place_slug), i.room_number,
		       i.billing_period, i.amount_idr, COALESCE(i.gateway_ref_id, ''),
		       (SELECT pp.method FROM payment_proofs pp
		        WHERE pp.invoice_id = i.invoice_id AND pp.status = 'APPROVED'
		        ORDER BY pp.id DESC LIMIT 1),
		       i.paid_at, i.created_at
		FROM invoices i
		LEFT JOIN places p ON p.slug = i.place_slug
		WHERE i.invoice_id = ? AND i.status = 'PAID'
		LIMIT 1
	`, id).Scan(
		&rec.InvoiceID, &rec.PlaceSlug, &rec.PlaceName, &rec.RoomNumber,
		&rec.BillingPeriod, &rec.AmountIDR, &gatewayRefID,
		&proofMethod, &paidAt, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if paidAt.Valid {
		rec.PaidAt = paidAt.Time
	} else {
		rec.PaidAt = createdAt
	}
	ref := strings.TrimSpace(gatewayRefID)
	isManualRef := ref == "" || strings.EqualFold(ref, "manual") || strings.HasPrefix(strings.ToUpper(ref), "MANUAL-")
	switch {
	case proofMethod.Valid && proofMethod.String == "bank_transfer":
		rec.PaymentMethod = "Transfer Bank"
	case proofMethod.Valid && proofMethod.String == "cash":
		rec.PaymentMethod = "Tunai / Cash"
	case strings.EqualFold(ref, "OCR-BANK"):
		rec.PaymentMethod = "Transfer Bank"
	case !isManualRef:
		rec.PaymentMethod = "QRIS"
	default:
		rec.PaymentMethod = "Konfirmasi Admin"
	}
	return &rec, nil
}

// CheckPaidInvoice returns true only if a PAID invoice matches case-insensitively (scoped to placeSlug when set).
func (s *Store) CheckPaidInvoice(invoiceID, placeSlug string) (bool, error) {
	id := strings.TrimSpace(invoiceID)
	if id == "" {
		return false, nil
	}
	var one int
	var err error
	if placeSlug != "" {
		err = s.DB.QueryRow(`
			SELECT 1 FROM invoices
			WHERE LOWER(TRIM(invoice_id)) = LOWER(TRIM(?)) AND status = 'PAID' AND place_slug = ?
			LIMIT 1
		`, id, placeSlug).Scan(&one)
	} else {
		err = s.DB.QueryRow(`
			SELECT 1 FROM invoices
			WHERE LOWER(TRIM(invoice_id)) = LOWER(TRIM(?)) AND status = 'PAID'
			LIMIT 1
		`, id).Scan(&one)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}
