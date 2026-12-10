package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	MethodBankTransfer = "bank_transfer"
	MethodCash         = "cash"

	ProofPendingOCR    = "PENDING_OCR"
	ProofPendingManual = "PENDING_MANUAL"
	ProofApproved      = "APPROVED"
	ProofRejected      = "REJECTED"
)

type PaymentProof struct {
	ID         int64
	InvoiceID  string
	PlaceSlug  string
	PlaceName  string
	RoomNumber string
	TenantName string
	AmountIDR  int
	Method     string
	FilePath   string
	Status     string
	OCRNote    string
	ReviewedBy string
	ReviewedAt *time.Time
	CreatedAt  time.Time
	ExpiresAt  time.Time
	DeletedAt  *time.Time
}

func (s *Store) CreatePaymentProof(invoiceID, placeSlug, roomNumber, method, filePath string, expiresAt time.Time) (*PaymentProof, error) {
	status := ProofPendingManual
	if method == MethodBankTransfer {
		status = ProofPendingOCR
	}
	res, err := s.DB.Exec(`
		INSERT INTO payment_proofs (invoice_id, place_slug, room_number, method, file_path, status, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, invoiceID, s.resolvePlace(placeSlug), roomNumber, method, filePath, status, expiresAt.UTC())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetPaymentProof(id)
}

func (s *Store) GetPaymentProof(id int64) (*PaymentProof, error) {
	var p PaymentProof
	var reviewedAt, deletedAt sql.NullTime
	err := s.DB.QueryRow(`
		SELECT p.id, p.invoice_id, p.place_slug, COALESCE(pl.name, p.place_slug),
		       p.room_number, COALESCE(r.tenant_name, ''), COALESCE(i.amount_idr, 0),
		       p.method, p.file_path, p.status, p.ocr_note, p.reviewed_by, p.reviewed_at,
		       p.created_at, p.expires_at, p.deleted_at
		FROM payment_proofs p
		LEFT JOIN places pl ON pl.slug = p.place_slug
		LEFT JOIN rooms r ON r.place_slug = p.place_slug AND r.room_number = p.room_number
		LEFT JOIN invoices i ON i.invoice_id = p.invoice_id
		WHERE p.id = ?
	`, id).Scan(
		&p.ID, &p.InvoiceID, &p.PlaceSlug, &p.PlaceName,
		&p.RoomNumber, &p.TenantName, &p.AmountIDR,
		&p.Method, &p.FilePath, &p.Status, &p.OCRNote, &p.ReviewedBy, &reviewedAt,
		&p.CreatedAt, &p.ExpiresAt, &deletedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reviewedAt.Valid {
		t := reviewedAt.Time
		p.ReviewedAt = &t
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		p.DeletedAt = &t
	}
	return &p, nil
}

// GetLatestRoomProof returns the most recent payment proof for a room's current billing period.
func (s *Store) GetLatestRoomProof(placeSlug, roomNumber, period string) (*PaymentProof, error) {
	placeSlug = s.resolvePlace(placeSlug)
	var p PaymentProof
	var reviewedAt, deletedAt sql.NullTime
	err := s.DB.QueryRow(`
		SELECT p.id, p.invoice_id, p.place_slug, COALESCE(pl.name, p.place_slug),
		       p.room_number, COALESCE(r.tenant_name, ''), COALESCE(i.amount_idr, 0),
		       p.method, p.file_path, p.status, p.ocr_note, p.reviewed_by, p.reviewed_at,
		       p.created_at, p.expires_at, p.deleted_at
		FROM payment_proofs p
		JOIN invoices i ON i.invoice_id = p.invoice_id
		LEFT JOIN places pl ON pl.slug = p.place_slug
		LEFT JOIN rooms r ON r.place_slug = p.place_slug AND r.room_number = p.room_number
		WHERE p.place_slug = ? AND p.room_number = ? AND i.billing_period = ?
		ORDER BY p.id DESC
		LIMIT 1
	`, placeSlug, strings.TrimSpace(roomNumber), strings.TrimSpace(period)).Scan(
		&p.ID, &p.InvoiceID, &p.PlaceSlug, &p.PlaceName,
		&p.RoomNumber, &p.TenantName, &p.AmountIDR,
		&p.Method, &p.FilePath, &p.Status, &p.OCRNote, &p.ReviewedBy, &reviewedAt,
		&p.CreatedAt, &p.ExpiresAt, &deletedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reviewedAt.Valid {
		t := reviewedAt.Time
		p.ReviewedAt = &t
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		p.DeletedAt = &t
	}
	return &p, nil
}

func (s *Store) CountPendingProofs(placeSlug string) (int, error) {
	var n int
	var err error
	if placeSlug != "" {
		err = s.DB.QueryRow(`
			SELECT COUNT(*) FROM payment_proofs
			WHERE place_slug = ? AND status IN ('PENDING_MANUAL', 'PENDING_OCR')
		`, placeSlug).Scan(&n)
	} else {
		err = s.DB.QueryRow(`
			SELECT COUNT(*) FROM payment_proofs
			WHERE status IN ('PENDING_MANUAL', 'PENDING_OCR')
		`).Scan(&n)
	}
	return n, err
}

// HasPendingRoomProof returns true if the room's invoice for the billing period has a proof awaiting review.
func (s *Store) HasPendingRoomProof(placeSlug, roomNumber, period string) (bool, error) {
	placeSlug = s.resolvePlace(placeSlug)
	roomNumber = strings.TrimSpace(roomNumber)
	period = strings.TrimSpace(period)
	var one int
	err := s.DB.QueryRow(`
		SELECT 1
		FROM payment_proofs p
		JOIN invoices i ON i.invoice_id = p.invoice_id
		WHERE p.place_slug = ? AND p.room_number = ? AND i.billing_period = ?
		  AND p.status IN ('PENDING_MANUAL', 'PENDING_OCR')
		LIMIT 1
	`, placeSlug, roomNumber, period).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

func (s *Store) ListPaymentProofs(placeSlug string, limit int) ([]PaymentProof, error) {
	proofs, _, err := s.ListPaymentProofsPage(placeSlug, "", limit, 0)
	return proofs, err
}

func (s *Store) ListPaymentProofsPage(placeSlug, month string, limit, offset int) ([]PaymentProof, int, error) {
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}

	var conds []string
	var args []any
	if placeSlug != "" {
		conds = append(conds, "p.place_slug = ?")
		args = append(args, placeSlug)
	}
	if month != "" {
		conds = append(conds, "strftime('%Y-%m', p.created_at, '+7 hours') = ?")
		args = append(args, month)
	}
	whereClause := ""
	if len(conds) > 0 {
		whereClause = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM payment_proofs p "+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.DB.Query(`
		SELECT p.id, p.invoice_id, p.place_slug, COALESCE(pl.name, p.place_slug),
		       p.room_number, COALESCE(r.tenant_name, ''), COALESCE(i.amount_idr, 0),
		       p.method, p.file_path, p.status, p.ocr_note, p.reviewed_by, p.reviewed_at,
		       p.created_at, p.expires_at, p.deleted_at
		FROM payment_proofs p
		LEFT JOIN places pl ON pl.slug = p.place_slug
		LEFT JOIN rooms r ON r.place_slug = p.place_slug AND r.room_number = p.room_number
		LEFT JOIN invoices i ON i.invoice_id = p.invoice_id
		`+whereClause+`
		ORDER BY CASE p.status
			WHEN 'PENDING_MANUAL' THEN 0
			WHEN 'PENDING_OCR' THEN 1
			ELSE 2
		END, p.created_at DESC
		LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []PaymentProof
	for rows.Next() {
		var p PaymentProof
		var reviewedAt, deletedAt sql.NullTime
		if err := rows.Scan(
			&p.ID, &p.InvoiceID, &p.PlaceSlug, &p.PlaceName,
			&p.RoomNumber, &p.TenantName, &p.AmountIDR,
			&p.Method, &p.FilePath, &p.Status, &p.OCRNote, &p.ReviewedBy, &reviewedAt,
			&p.CreatedAt, &p.ExpiresAt, &deletedAt,
		); err != nil {
			return nil, 0, err
		}
		if reviewedAt.Valid {
			t := reviewedAt.Time
			p.ReviewedAt = &t
		}
		if deletedAt.Valid {
			t := deletedAt.Time
			p.DeletedAt = &t
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

func (s *Store) UpdateProofOCRResult(id int64, status, note string) error {
	_, err := s.DB.Exec(`
		UPDATE payment_proofs
		SET status = ?, ocr_note = ?
		WHERE id = ? AND status = 'PENDING_OCR'
	`, status, note, id)
	return err
}

func (s *Store) ReviewPaymentProof(id int64, status, reviewer, note string) error {
	_, err := s.DB.Exec(`
		UPDATE payment_proofs
		SET status = ?, reviewed_by = ?, reviewed_at = ?, ocr_note = CASE WHEN ? != '' THEN ? ELSE ocr_note END
		WHERE id = ?
	`, status, reviewer, time.Now().UTC(), note, note, id)
	return err
}

func (s *Store) ListExpiredProofMedia(now time.Time) ([]PaymentProof, error) {
	rows, err := s.DB.Query(`
		SELECT id, file_path
		FROM payment_proofs
		WHERE deleted_at IS NULL AND file_path != '' AND expires_at <= ?
	`, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PaymentProof
	for rows.Next() {
		var p PaymentProof
		if err := rows.Scan(&p.ID, &p.FilePath); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) MarkProofMediaDeleted(id int64, now time.Time) error {
	_, err := s.DB.Exec(`
		UPDATE payment_proofs
		SET file_path = '', deleted_at = ?
		WHERE id = ?
	`, now.UTC(), id)
	return err
}

func (s *Store) DeletePaymentProof(id int64) (string, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	var filePath string
	err = tx.QueryRow(`SELECT file_path FROM payment_proofs WHERE id = ?`, id).Scan(&filePath)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("bukti pembayaran tidak ditemukan")
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM payment_proofs WHERE id = ?`, id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return filePath, nil
}
