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

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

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

func (s *Store) UpdateBankAccount(id int64, bankName, accountEnc, accountMasked, accountHolder string) error {
	bankName = strings.TrimSpace(bankName)
	accountHolder = strings.TrimSpace(accountHolder)
	accountEnc = strings.TrimSpace(accountEnc)
	accountMasked = strings.TrimSpace(accountMasked)
	if bankName == "" || accountHolder == "" {
		return errors.New("nama bank dan atas nama wajib diisi")
	}
	var (
		res sql.Result
		err error
	)
	if accountEnc != "" {
		res, err = s.DB.Exec(`
			UPDATE bank_accounts
			SET bank_name = ?, account_number_enc = ?, account_masked = ?, account_holder = ?
			WHERE id = ?
		`, bankName, accountEnc, accountMasked, accountHolder, id)
	} else {
		res, err = s.DB.Exec(`
			UPDATE bank_accounts
			SET bank_name = ?, account_holder = ?
			WHERE id = ?
		`, bankName, accountHolder, id)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("rekening bank tidak ditemukan")
	}
	return nil
}

func (s *Store) DeleteBankAccount(id int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var wasActive bool
	err = tx.QueryRow(`SELECT is_active FROM bank_accounts WHERE id = ?`, id).Scan(&wasActive)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("rekening bank tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM bank_accounts WHERE id = ?`, id); err != nil {
		return err
	}
	if wasActive {
		var nextID int64
		if err := tx.QueryRow(`SELECT id FROM bank_accounts ORDER BY id DESC LIMIT 1`).Scan(&nextID); err == nil {
			if _, err := tx.Exec(`UPDATE bank_accounts SET is_active = 1 WHERE id = ?`, nextID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// Place & Room CRUD.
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

func (s *Store) UpdatePlace(oldSlug, newSlug, name string) error {
	oldSlug = strings.TrimSpace(oldSlug)
	newSlug = strings.ToLower(strings.TrimSpace(newSlug))
	name = strings.TrimSpace(name)
	if newSlug == "" {
		newSlug = oldSlug
	}
	if name == "" {
		return errors.New("nama lokasi tidak boleh kosong")
	}
	if !slugRe.MatchString(newSlug) {
		return errors.New("slug lokasi hanya boleh huruf kecil, angka, dan tanda hubung (contoh: tempat-3)")
	}

	var exists int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM places WHERE slug = ?`, oldSlug).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errors.New("lokasi tidak ditemukan")
	}

	if newSlug == oldSlug {
		_, err := s.DB.Exec(`UPDATE places SET name = ? WHERE slug = ?`, name, oldSlug)
		return err
	}

	var dup int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM places WHERE slug = ?`, newSlug).Scan(&dup); err != nil {
		return err
	}
	if dup > 0 {
		return errors.New("slug lokasi sudah digunakan")
	}

	if _, err := s.DB.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() { _, _ = s.DB.Exec(`PRAGMA foreign_keys = ON`) }()

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE places SET slug = ?, name = ? WHERE slug = ?`, newSlug, name, oldSlug); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE rooms SET place_slug = ? WHERE place_slug = ?`, newSlug, oldSlug); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE invoices SET place_slug = ? WHERE place_slug = ?`, newSlug, oldSlug); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE payment_proofs SET place_slug = ? WHERE place_slug = ?`, newSlug, oldSlug); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE users SET place_slug = ? WHERE place_slug = ?`, newSlug, oldSlug); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	if _, err := s.DB.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	return s.checkForeignKeys()
}

func (s *Store) DeletePlace(slug string) error {
	slug = strings.TrimSpace(slug)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM places WHERE slug = ?`, slug).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errors.New("lokasi tidak ditemukan")
	}

	if _, err := tx.Exec(`
		DELETE FROM payment_proofs
		WHERE place_slug = ? OR invoice_id IN (SELECT invoice_id FROM invoices WHERE place_slug = ?)
	`, slug, slug); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM invoices WHERE place_slug = ?`, slug); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM rooms WHERE place_slug = ?`, slug); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE users SET place_slug = '' WHERE place_slug = ?`, slug); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM places WHERE slug = ?`, slug); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateRoom(placeSlug, roomNumber string, floor, monthlyPrice, dueDay int) error {
	placeSlug = s.resolvePlace(placeSlug)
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

func (s *Store) UpdateRoom(placeSlug, oldRoomNumber, newRoomNumber string, floor, monthlyPrice, dueDay int) error {
	placeSlug = s.resolvePlace(placeSlug)
	oldRoomNumber = strings.TrimSpace(oldRoomNumber)
	newRoomNumber = strings.TrimSpace(newRoomNumber)
	if newRoomNumber == "" {
		newRoomNumber = oldRoomNumber
	}
	if oldRoomNumber == "" || newRoomNumber == "" {
		return errors.New("nomor kamar tidak boleh kosong")
	}
	if floor < 1 {
		floor = 1
	}
	if monthlyPrice <= 0 {
		return errors.New("harga bulanan harus lebih dari 0")
	}
	if dueDay < 1 || dueDay > 28 {
		return errors.New("due_day must be between 1 and 28")
	}

	var oldPrice int
	err := s.DB.QueryRow(`SELECT monthly_price FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, oldRoomNumber).Scan(&oldPrice)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("kamar tidak ditemukan")
	}
	if err != nil {
		return err
	}

	if newRoomNumber == oldRoomNumber {
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		if _, err := tx.Exec(`
			UPDATE rooms SET floor = ?, monthly_price = ?, due_day = ?
			WHERE place_slug = ? AND room_number = ?
		`, floor, monthlyPrice, dueDay, placeSlug, oldRoomNumber); err != nil {
			return err
		}
		if monthlyPrice != oldPrice {
			if _, err := tx.Exec(`
				UPDATE invoices SET amount_idr = ?, qris_string = NULL, qris_expires_at = NULL
				WHERE place_slug = ? AND room_number = ? AND status = 'UNPAID'
			`, monthlyPrice, placeSlug, oldRoomNumber); err != nil {
				return err
			}
		}
		return tx.Commit()
	}

	var dup int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, newRoomNumber).Scan(&dup); err != nil {
		return err
	}
	if dup > 0 {
		return errors.New("nomor kamar sudah digunakan di lokasi ini")
	}

	if _, err := s.DB.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() { _, _ = s.DB.Exec(`PRAGMA foreign_keys = ON`) }()

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
		UPDATE rooms SET room_number = ?, floor = ?, monthly_price = ?, due_day = ?
		WHERE place_slug = ? AND room_number = ?
	`, newRoomNumber, floor, monthlyPrice, dueDay, placeSlug, oldRoomNumber); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE invoices SET room_number = ? WHERE place_slug = ? AND room_number = ?`, newRoomNumber, placeSlug, oldRoomNumber); err != nil {
		return err
	}
	if monthlyPrice != oldPrice {
		if _, err := tx.Exec(`
			UPDATE invoices SET amount_idr = ?, qris_string = NULL, qris_expires_at = NULL
			WHERE place_slug = ? AND room_number = ? AND status = 'UNPAID'
		`, monthlyPrice, placeSlug, newRoomNumber); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE payment_proofs SET room_number = ? WHERE place_slug = ? AND room_number = ?`, newRoomNumber, placeSlug, oldRoomNumber); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	if _, err := s.DB.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	return s.checkForeignKeys()
}

func (s *Store) DeleteRoom(placeSlug, roomNumber string) error {
	return s.DeleteVacantRoom(placeSlug, roomNumber)
}

func (s *Store) DeleteVacantRoom(placeSlug, roomNumber string) error {
	placeSlug = s.resolvePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var occupied bool
	err = tx.QueryRow(`SELECT is_occupied FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber).Scan(&occupied)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("kamar tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if occupied {
		return errors.New("kosongkan kamar dulu sebelum menghapus kamar")
	}
	if _, err := tx.Exec(`
		DELETE FROM payment_proofs
		WHERE (place_slug = ? AND room_number = ?)
		   OR invoice_id IN (SELECT invoice_id FROM invoices WHERE place_slug = ? AND room_number = ?)
	`, placeSlug, roomNumber, placeSlug, roomNumber); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM invoices WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM rooms WHERE place_slug = ? AND room_number = ?`, placeSlug, roomNumber); err != nil {
		return err
	}
	return tx.Commit()
}
