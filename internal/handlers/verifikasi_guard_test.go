package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/vault"
)

func TestManualPaidBlockedWhenProofPendingAndVerifikasiPagination(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	baseNow := time.Date(2026, 12, 10, 15, 0, 0, 0, wibZone)
	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
		{PlaceSlug: "tempat-1", RoomNumber: "102", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}
	inv101, _ := store.AssignRoom("tempat-1", "101", "A", 5, baseNow)
	_, _ = store.AssignRoom("tempat-1", "102", "B", 5, baseNow)
	if _, err := store.CreateUser("admin1", "hash", "super_admin", nil, "", "kamar"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Create 12 proofs for 101 so pagination (10/page) spans 2 pages, and 1 proof is still PENDING_MANUAL.
	var pendingID int64
	for i := 0; i < 12; i++ {
		p, err := store.CreatePaymentProof(inv101.InvoiceID, "tempat-1", "101", "cash", "", baseNow.Add(time.Hour))
		if err != nil {
			t.Fatalf("CreatePaymentProof %d: %v", i, err)
		}
		if i < 11 {
			_ = store.ReviewPaymentProof(p.ID, db.ProofRejected, "admin1", "dup")
		} else {
			pendingID = p.ID
		}
	}
	// Backdate 1 proof to 2026-11 to verify month filtering.
	if _, err := store.DB.Exec(`UPDATE payment_proofs SET created_at = '2026-11-15 08:00:00' WHERE id = 1`); err != nil {
		t.Fatalf("backdate proof: %v", err)
	}

	srv, err := New(Config{
		DB:         store,
		Vault:      vault.NewStore(dir, "guard-secret"),
		Gateway:    stubGateway{},
		SessionKey: "guard-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	srv.now = func() time.Time { return baseNow }
	h := srv.Routes()
	cookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("admin1", time.Now().Add(time.Hour))}

	// 1. Room 101 has a PENDING_MANUAL proof -> manual PAID toggle must return 409 Conflict.
	req := httptest.NewRequest(http.MethodPost, "/api/atur/invoice/status", bytes.NewBufferString(`{"place_slug":"tempat-1","room_number":"101","status":"PAID"}`))
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("manual PAID with pending proof = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Verifikasi Pembayaran") {
		t.Fatalf("409 message missing guidance: %s", rec.Body.String())
	}

	// 2. Room 102 has no pending proof -> manual PAID toggle succeeds (200).
	req = httptest.NewRequest(http.MethodPost, "/api/atur/invoice/status", bytes.NewBufferString(`{"place_slug":"tempat-1","room_number":"102","status":"PAID"}`))
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manual PAID without pending proof = %d, want 200", rec.Code)
	}

	// 3. Rejecting the pending proof unblocks manual PAID on 101.
	_ = store.ReviewPaymentProof(pendingID, db.ProofRejected, "admin1", "rejected")
	req = httptest.NewRequest(http.MethodPost, "/api/atur/invoice/status", bytes.NewBufferString(`{"place_slug":"tempat-1","room_number":"101","status":"PAID"}`))
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manual PAID after rejecting proof = %d, want 200", rec.Code)
	}

	// 4. Verifikasi pagination & month filter:
	// Current month (2026-12) has 11 proofs (because 1 was backdated to 2026-11) -> 2 pages.
	req = httptest.NewRequest(http.MethodGet, "/atur/verifikasi?all_months=1&page=1", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET verifikasi page 1 = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Halaman 1 dari 2 (12 bukti)") || !strings.Contains(rec.Body.String(), "page=2") {
		t.Fatalf("page 1 missing expected pagination info")
	}

	// Month 2026-11 has exactly 1 proof.
	req = httptest.NewRequest(http.MethodGet, "/atur/verifikasi?month=2026-11", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `class="proof-card"`) != 1 {
		t.Fatalf("month=2026-11 expected 1 proof-card, status=%d count=%d", rec.Code, strings.Count(rec.Body.String(), `class="proof-card"`))
	}
}

func TestQRISInactiveWhenGatewayUnconfigured(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	baseNow := time.Date(2026, 12, 10, 15, 0, 0, 0, wibZone)
	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}
	_, _ = store.AssignRoom("tempat-1", "101", "A", 5, baseNow)

	srv, err := New(Config{
		DB:         store,
		Vault:      vault.NewStore(dir, "qris-off-secret"),
		Gateway:    nil,
		SessionKey: "qris-off-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	// /tempat-1/bayar/101 must disable QRIS, show unavailable message, and default to bank_transfer.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tempat-1/bayar/101", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bayar = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`method-card--disabled`,
		`value="qris" disabled`,
		`Belum Tersedia`,
		`Pembayaran QRIS belum dapat digunakan saat ini.`,
		`value="bank_transfer" checked`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("bayar page missing %q when gateway is nil", want)
		}
	}

	// Direct POST to QRIS endpoint must return 503 Service Unavailable.
	req := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/qris", bytes.NewBufferString(`{"phone":"08123456789"}`))
	req.RemoteAddr = "198.51.100.20:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST qris with nil gateway = %d, want 503", rec.Code)
	}
}
