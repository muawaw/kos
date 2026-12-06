package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	CashflowIn  = "IN"
	CashflowOut = "OUT"
)

var cashflowWIB = time.FixedZone("WIB", 7*3600)

type CashflowEntry struct {
	ID          int64     `json:"id"`
	EntryDate   string    `json:"entry_date"` // YYYY-MM-DD
	PlaceSlug   string    `json:"place_slug"` // "" = Semua / Umum
	PlaceName   string    `json:"place_name"`
	Kind        string    `json:"kind"`     // "IN" or "OUT"
	Category    string    `json:"category"` // e.g. "Sewa Kamar", "Commitment Fee", "Operasional"
	AmountIDR   int       `json:"amount_idr"`
	Description string    `json:"description"`
	InvoiceID   string    `json:"invoice_id"` // non-empty for auto-injected paid invoices
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
}

type CashflowSummary struct {
	TotalIn  int
	TotalOut int
	Net      int
}

const cashflowSchemaSQL = `
CREATE TABLE IF NOT EXISTS cashflow_entries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    entry_date TEXT NOT NULL,
    place_slug TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    category TEXT NOT NULL,
    amount_idr INTEGER NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    invoice_id TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_cashflow_invoice ON cashflow_entries(invoice_id) WHERE invoice_id != '';
CREATE INDEX IF NOT EXISTS idx_cashflow_date_place ON cashflow_entries(entry_date DESC, place_slug);
`

func (s *Store) ensureCashflowSchema() error {
	if _, err := s.DB.Exec(cashflowSchemaSQL); err != nil {
		return err
	}
	// Backfill any already-PAID invoices into the journal (idempotent via unique index on invoice_id).
	_, err := s.DB.Exec(`
		INSERT OR IGNORE INTO cashflow_entries (entry_date, place_slug, kind, category, amount_idr, description, invoice_id, created_by)
		SELECT
			COALESCE(substr(datetime(paid_at, '+7 hours'), 1, 10), substr(due_date, 1, 10)),
			place_slug,
			'IN',
			'Sewa Kamar',
			amount_idr,
			'Pembayaran Kamar ' || room_number || ' (' || billing_period || ')',
			invoice_id,
			'system'
		FROM invoices
		WHERE status = 'PAID'
	`)
	return err
}

func recordInvoiceCashflowTx(tx *sql.Tx, invoiceID string, paidAt time.Time) error {
	var placeSlug, roomNumber, period string
	var amountIDR int
	err := tx.QueryRow(`
		SELECT place_slug, room_number, billing_period, amount_idr
		FROM invoices
		WHERE invoice_id = ?
	`, invoiceID).Scan(&placeSlug, &roomNumber, &period, &amountIDR)
	if err != nil {
		return err
	}
	entryDate := paidAt.In(cashflowWIB).Format("2006-01-02")
	desc := fmt.Sprintf("Pembayaran Kamar %s (%s)", roomNumber, period)
	_, err = tx.Exec(`
		INSERT OR IGNORE INTO cashflow_entries (entry_date, place_slug, kind, category, amount_idr, description, invoice_id, created_by)
		VALUES (?, ?, 'IN', 'Sewa Kamar', ?, ?, ?, 'system')
	`, entryDate, placeSlug, amountIDR, desc, invoiceID)
	return err
}

func (s *Store) ListCashflowEntries(placeSlug, month, kind string) ([]CashflowEntry, CashflowSummary, error) {
	placeSlug = strings.TrimSpace(placeSlug)
	month = strings.TrimSpace(month)
	kind = strings.ToUpper(strings.TrimSpace(kind))

	var where []string
	var args []any
	if placeSlug != "" {
		where = append(where, "c.place_slug = ?")
		args = append(args, placeSlug)
	}
	if month != "" {
		where = append(where, "substr(c.entry_date, 1, 7) = ?")
		args = append(args, month)
	}

	q := `
		SELECT c.id, c.entry_date, c.place_slug, COALESCE(p.name, ''), c.kind, c.category,
		       c.amount_idr, c.description, c.invoice_id, c.created_by, c.created_at
		FROM cashflow_entries c
		LEFT JOIN places p ON p.slug = c.place_slug
	`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY c.entry_date DESC, c.id DESC LIMIT 300"

	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, CashflowSummary{}, err
	}
	defer rows.Close()

	var out []CashflowEntry
	var sum CashflowSummary
	for rows.Next() {
		var e CashflowEntry
		if err := rows.Scan(
			&e.ID, &e.EntryDate, &e.PlaceSlug, &e.PlaceName, &e.Kind, &e.Category,
			&e.AmountIDR, &e.Description, &e.InvoiceID, &e.CreatedBy, &e.CreatedAt,
		); err != nil {
			return nil, CashflowSummary{}, err
		}
		if e.Kind == CashflowIn {
			sum.TotalIn += e.AmountIDR
		} else {
			sum.TotalOut += e.AmountIDR
		}
		if kind == "" || e.Kind == kind {
			out = append(out, e)
		}
	}
	sum.Net = sum.TotalIn - sum.TotalOut
	return out, sum, rows.Err()
}

func validateCashflowInput(e *CashflowEntry) error {
	e.EntryDate = strings.TrimSpace(e.EntryDate)
	if _, err := time.Parse("2006-01-02", e.EntryDate); err != nil {
		return errors.New("tanggal transaksi tidak valid (YYYY-MM-DD)")
	}
	e.Kind = strings.ToUpper(strings.TrimSpace(e.Kind))
	if e.Kind != CashflowIn && e.Kind != CashflowOut {
		return errors.New("jenis transaksi harus IN atau OUT")
	}
	e.Category = strings.TrimSpace(e.Category)
	if e.Category == "" {
		return errors.New("kategori wajib diisi")
	}
	if e.AmountIDR <= 0 {
		return errors.New("nominal harus lebih dari 0")
	}
	e.PlaceSlug = strings.TrimSpace(e.PlaceSlug)
	e.Description = strings.TrimSpace(e.Description)
	return nil
}

func (s *Store) CreateCashflowEntry(e CashflowEntry) (int64, error) {
	if err := validateCashflowInput(&e); err != nil {
		return 0, err
	}
	res, err := s.DB.Exec(`
		INSERT INTO cashflow_entries (entry_date, place_slug, kind, category, amount_idr, description, invoice_id, created_by)
		VALUES (?, ?, ?, ?, ?, ?, '', ?)
	`, e.EntryDate, e.PlaceSlug, e.Kind, e.Category, e.AmountIDR, e.Description, strings.TrimSpace(e.CreatedBy))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateCashflowEntry(e CashflowEntry) error {
	if e.ID <= 0 {
		return errors.New("id transaksi tidak valid")
	}
	if err := validateCashflowInput(&e); err != nil {
		return err
	}
	var invoiceID string
	err := s.DB.QueryRow(`SELECT invoice_id FROM cashflow_entries WHERE id = ?`, e.ID).Scan(&invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("catatan transaksi tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if invoiceID != "" {
		return errors.New("transaksi otomatis dari pembayaran sewa tidak bisa diubah manual")
	}
	_, err = s.DB.Exec(`
		UPDATE cashflow_entries
		SET entry_date = ?, place_slug = ?, kind = ?, category = ?, amount_idr = ?, description = ?
		WHERE id = ? AND invoice_id = ''
	`, e.EntryDate, e.PlaceSlug, e.Kind, e.Category, e.AmountIDR, e.Description, e.ID)
	return err
}

func (s *Store) DeleteCashflowEntry(id int64) error {
	if id <= 0 {
		return errors.New("id transaksi tidak valid")
	}
	var invoiceID string
	err := s.DB.QueryRow(`SELECT invoice_id FROM cashflow_entries WHERE id = ?`, id).Scan(&invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("catatan transaksi tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if invoiceID != "" {
		return errors.New("transaksi otomatis dari pembayaran sewa tidak bisa dihapus manual")
	}
	_, err = s.DB.Exec(`DELETE FROM cashflow_entries WHERE id = ? AND invoice_id = ''`, id)
	return err
}
