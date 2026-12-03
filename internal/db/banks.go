package db

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
)

type BankAccount struct {
	ID               int64
	BankName         string
	AccountNumberEnc string
	AccountMasked    string
	AccountHolder    string
	IsActive         bool
	CreatedAt        time.Time
}

var slugRe = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func (s *Store) ListBankAccounts() ([]BankAccount, error) {
	rows, err := s.DB.Query(`
		SELECT id, bank_name, account_number_enc, account_masked, account_holder, is_active, created_at
		FROM bank_accounts
		ORDER BY is_active DESC, id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BankAccount
	for rows.Next() {
		var b BankAccount
		if err := rows.Scan(&b.ID, &b.BankName, &b.AccountNumberEnc, &b.AccountMasked, &b.AccountHolder, &b.IsActive, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) GetActiveBankAccount() (*BankAccount, error) {
	var b BankAccount
	err := s.DB.QueryRow(`
		SELECT id, bank_name, account_number_enc, account_masked, account_holder, is_active, created_at
		FROM bank_accounts
		WHERE is_active = 1
		ORDER BY id DESC
		LIMIT 1
	`).Scan(&b.ID, &b.BankName, &b.AccountNumberEnc, &b.AccountMasked, &b.AccountHolder, &b.IsActive, &b.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) CreateBankAccount(bankName, accountEnc, accountMasked, accountHolder string, makeActive bool) (*BankAccount, error) {
	bankName = strings.TrimSpace(bankName)
	accountHolder = strings.TrimSpace(accountHolder)
	if bankName == "" || accountEnc == "" || accountHolder == "" {
		return nil, errors.New("nama bank, nomor rekening, dan atas nama wajib diisi")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Auto-activate if this is the first bank account.
	var existingCount int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM bank_accounts`).Scan(&existingCount)
	if existingCount == 0 {
		makeActive = true
	}
	if makeActive {
		if _, err := tx.Exec(`UPDATE bank_accounts SET is_active = 0`); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(`
		INSERT INTO bank_accounts (bank_name, account_number_enc, account_masked, account_holder, is_active)
		VALUES (?, ?, ?, ?, ?)
	`, bankName, accountEnc, accountMasked, accountHolder, makeActive)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &BankAccount{
		ID:               id,
		BankName:         bankName,
		AccountNumberEnc: accountEnc,
		AccountMasked:    accountMasked,
		AccountHolder:    accountHolder,
		IsActive:         makeActive,
	}, nil
}

func (s *Store) SetActiveBankAccount(id int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE bank_accounts SET is_active = 0`); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE bank_accounts SET is_active = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("rekening bank tidak ditemukan")
	}
	return tx.Commit()
}

func (s *Store) DeleteBankAccount(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM bank_accounts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("rekening bank tidak ditemukan")
	}
	return nil
}

// Place & Room CRUD for Super Admin.
func (s *Store) CreatePlace(slug, name string) error {
	slug = strings.ToLower(strings.TrimSpace(slug))
	name = strings.TrimSpace(name)
	if !slugRe.MatchString(slug) {
		return errors.New("slug lokasi hanya boleh huruf kecil, angka, dan tanda hubung (contoh: tempat-3)")
	}
	if name == "" {
		return errors.New("nama lokasi tidak boleh kosong")
	}
	_, err := s.DB.Exec(`INSERT INTO places (slug, name) VALUES (?, ?)`, slug, name)
	return err
}

func (s *Store) UpdatePlace(slug, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("nama lokasi tidak boleh kosong")
	}
	res, err := s.DB.Exec(`UPDATE places SET name = ? WHERE slug = ?`, name, strings.TrimSpace(slug))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("lokasi tidak ditemukan")
	}
	return nil
}

func (s *Store) CreateRoom(placeSlug, roomNumber string, floor, monthlyPrice, dueDay int) error {
	placeSlug = normalizePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	if roomNumber == "" {
		return errors.New("nomor kamar tidak boleh kosong")
	}
	if floor < 1 {
		floor = 1
	}
	if monthlyPrice <= 0 {
		return errors.New("harga bulanan harus lebih dari 0")
	}
	if dueDay < 1 || dueDay > 28 {
		dueDay = 5
	}
	_, err := s.DB.Exec(`
		INSERT INTO rooms (place_slug, room_number, floor, monthly_price, is_occupied, due_day)
		VALUES (?, ?, ?, ?, 0, ?)
	`, placeSlug, roomNumber, floor, monthlyPrice, dueDay)
	return err
}

func (s *Store) DeleteVacantRoom(placeSlug, roomNumber string) error {
	placeSlug = normalizePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	var occupied bool
	err := s.DB.QueryRow(`SELECT is_occupied FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&occupied)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("kamar tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if occupied {
		return errors.New("kosongkan kamar dulu sebelum menghapus kamar")
	}
	var invCount int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM invoices WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&invCount)
	if invCount > 0 {
		return errors.New("kamar sudah punya riwayat transaksi sehingga tidak bisa dihapus permanen")
	}
	_, err = s.DB.Exec(`DELETE FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber)
	return err
}
