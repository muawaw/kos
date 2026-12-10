package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/notify"
	"github.com/muawaw/kos/internal/vault"
)

func TestKwitansiSignedRouteAndMethods(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	baseNow := time.Date(2026, 12, 10, 14, 30, 0, 0, wibZone)
	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
		{PlaceSlug: "tempat-1", RoomNumber: "102", Floor: 1, MonthlyPrice: 1200000, DueDay: 5},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}

	invPaid, err := store.AssignRoom("tempat-1", "101", "Budi Rahasia", 5, baseNow)
	if err != nil {
		t.Fatalf("AssignRoom 101: %v", err)
	}
	invUnpaid, err := store.AssignRoom("tempat-1", "102", "Siti", 5, baseNow)
	if err != nil {
		t.Fatalf("AssignRoom 102: %v", err)
	}

	if _, err := store.MarkInvoicePaid(invPaid.InvoiceID, "midtrans-ref-1", baseNow); err != nil {
		t.Fatalf("MarkInvoicePaid: %v", err)
	}

	v := vault.NewStore(dir, "kwitansi-secret")
	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "kwitansi-secret",
		Domain:     "kos.example.com",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	currentNow := baseNow
	srv.now = func() time.Time { return currentNow }
	h := srv.Routes()

	signedURL := srv.buildKwitansiURL(invPaid.InvoiceID)
	u, err := url.Parse(signedURL)
	if err != nil {
		t.Fatalf("parse signedURL: %v", err)
	}
	if u.Host != "kos.example.com" || u.Path != "/kwitansi/"+invPaid.InvoiceID {
		t.Fatalf("unexpected kwitansi url: %s", signedURL)
	}

	// Valid signed URL renders receipt with print watermark and zero PII.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u.RequestURI(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET valid kwitansi = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	wantWM := "LUNAS &#183; " + srv.kwitansiWatermarkCode(invPaid.InvoiceID, baseNow)
	for _, want := range []string{
		"Kwitansi Pembayaran",
		wantWM,
		"Kamar 101",
		"Desember 2026",
		"Rp 1.500.000",
		"QRIS",
		"Simpan PDF / Cetak",
		"Jika tombol tidak merespons, buka link ini di Chrome atau Safari lalu pilih Bagikan &gt; Cetak / Simpan PDF.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("kwitansi body missing %q", want)
		}
	}
	if strings.Contains(body, "LUNAS - "+invPaid.InvoiceID) {
		t.Error("watermark must not expose raw invoice ID")
	}
	if strings.Contains(body, "Budi Rahasia") {
		t.Error("kwitansi body leaked tenant name PII")
	}

	// Tampered signature returns 403 generic error.
	badSigURL := u.Path + "?exp=" + u.Query().Get("exp") + "&sig=deadbeef"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, badSigURL, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tampered sig = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Link kwitansi sudah kedaluwarsa atau tidak valid.") {
		t.Fatal("tampered sig missing expected error message")
	}

	// Expired (> 7 days) returns 403 generic error.
	currentNow = baseNow.Add(7*24*time.Hour + time.Second)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u.RequestURI(), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expired link = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Link kwitansi sudah kedaluwarsa atau tidak valid.") {
		t.Fatal("expired link missing expected error message")
	}
	currentNow = baseNow

	// Validly signed URL for UNPAID invoice returns 404 generic error.
	unpaidURL, _ := url.Parse(srv.buildKwitansiURL(invUnpaid.InvoiceID))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, unpaidURL.RequestURI(), nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unpaid kwitansi = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Link kwitansi sudah kedaluwarsa atau tidak valid.") {
		t.Fatal("unpaid kwitansi missing expected error message")
	}

	// Approved bank_transfer proof overrides method label to Transfer Bank.
	proof, err := store.CreatePaymentProof(invPaid.InvoiceID, "tempat-1", "101", "bank_transfer", "proof.jpg", baseNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof: %v", err)
	}
	if err := store.ReviewPaymentProof(proof.ID, "APPROVED", "admin", "ok"); err != nil {
		t.Fatalf("ReviewPaymentProof: %v", err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u.RequestURI(), nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Transfer Bank") {
		t.Fatalf("expected Transfer Bank method, status=%d", rec.Code)
	}

	// Deleted OCR-approved proof still falls back to Transfer Bank via gateway_ref_id='OCR-BANK'.
	if _, err := store.DB.Exec(`UPDATE invoices SET gateway_ref_id = 'OCR-BANK' WHERE invoice_id = ?`, invPaid.InvoiceID); err != nil {
		t.Fatalf("set OCR-BANK ref: %v", err)
	}
	if _, err := store.DeletePaymentProof(proof.ID); err != nil {
		t.Fatalf("DeletePaymentProof: %v", err)
	}
	recOCR, err := store.GetPaidReceipt(invPaid.InvoiceID)
	if err != nil || recOCR == nil || recOCR.PaymentMethod != "Transfer Bank" {
		t.Fatalf("OCR-BANK fallback method = %+v, want Transfer Bank", recOCR)
	}

	// Fonnte paid receipt message includes signed kwitansi link when provided.
	msg := notify.FormatPaidReceiptMessage("Tempat 1", "101", "2026-12", 1500000, "QRIS", baseNow, invPaid.InvoiceID, signedURL)
	if !strings.Contains(msg, signedURL) {
		t.Fatalf("paid receipt message missing kwitansi URL: %s", msg)
	}

	// Manual PAID toggle (gateway_ref_id='manual') shows Konfirmasi Admin, and UNPAID clears notification_logs.
	if err := store.SetRoomInvoiceStatus("tempat-1", "102", "2026-12", "PAID"); err != nil {
		t.Fatalf("SetRoomInvoiceStatus PAID: %v", err)
	}
	recManual, err := store.GetPaidReceipt(invUnpaid.InvoiceID)
	if err != nil || recManual == nil || recManual.PaymentMethod != "Konfirmasi Admin" {
		t.Fatalf("manual receipt method = %+v, want Konfirmasi Admin", recManual)
	}
	if claimed, err := store.ClaimNotification(invUnpaid.InvoiceID, db.NotifKindPaidReceipt, baseNow); err != nil || !claimed {
		t.Fatalf("first ClaimNotification = (%v, %v), want (true, nil)", claimed, err)
	}
	if err := store.SetRoomInvoiceStatus("tempat-1", "102", "2026-12", "UNPAID"); err != nil {
		t.Fatalf("SetRoomInvoiceStatus UNPAID: %v", err)
	}
	if claimed, err := store.ClaimNotification(invUnpaid.InvoiceID, db.NotifKindPaidReceipt, baseNow); err != nil || !claimed {
		t.Fatalf("ClaimNotification after UNPAID revert = (%v, %v), want (true, nil)", claimed, err)
	}

	// Dev mode placeholder domain detection.
	for _, tc := range []struct {
		domain string
		want   bool
	}{
		{"", true},
		{"kos.example.com", true},
		{"http://localhost:8080", true},
		{"http://192.168.1.10:8080", false},
		{"kos.mydomain.id", false},
	} {
		if got := isDevPlaceholderDomain(tc.domain); got != tc.want {
			t.Errorf("isDevPlaceholderDomain(%q) = %v, want %v", tc.domain, got, tc.want)
		}
	}
}

func TestAdminInvoiceCheckEndpoint(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	baseNow := time.Date(2026, 12, 10, 14, 30, 0, 0, wibZone)
	if err := store.CreatePlace("tempat-2", "Tempat 2"); err != nil {
		t.Fatalf("CreatePlace: %v", err)
	}
	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
		{PlaceSlug: "tempat-2", RoomNumber: "201", Floor: 2, MonthlyPrice: 1500000, DueDay: 5},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}

	inv1, _ := store.AssignRoom("tempat-1", "101", "A", 5, baseNow)
	inv2, _ := store.AssignRoom("tempat-2", "201", "B", 5, baseNow)
	_, _ = store.MarkInvoicePaid(inv1.InvoiceID, "", baseNow)
	_, _ = store.MarkInvoicePaid(inv2.InvoiceID, "", baseNow)

	if _, err := store.CreateUser("pic1", "hash", "pic", []string{db.PermPaymentVerify}, "tempat-1", "kamar"); err != nil {
		t.Fatalf("CreateUser pic1: %v", err)
	}
	if _, err := store.CreateUser("super1", "hash", "super_admin", nil, "", "kamar"); err != nil {
		t.Fatalf("CreateUser super1: %v", err)
	}

	srv, err := New(Config{
		DB:         store,
		Vault:      vault.NewStore(dir, "check-secret"),
		Gateway:    stubGateway{},
		SessionKey: "check-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	// Anonymous -> 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/atur/invoice-check?invoice_id="+inv1.InvoiceID, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon check = %d, want 401", rec.Code)
	}

	picCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("pic1", time.Now().Add(time.Hour))}
	superCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("super1", time.Now().Add(time.Hour))}

	check := func(c *http.Cookie, q string) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/atur/invoice-check?invoice_id="+url.QueryEscape(q), nil)
		req.AddCookie(c)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != http.StatusOK {
			t.Fatalf("check %q = %d, want 200", q, r.Code)
		}
		var out map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatalf("json decode: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("expected strictly 1 key in response, got %v", out)
		}
		return out
	}

	// Case-insensitive + whitespace trimmed match for own place.
	if got := check(picCookie, "  "+strings.ToLower(inv1.InvoiceID)+"  "); got["match"] != true {
		t.Fatalf("pic1 own invoice = %v, want true", got)
	}
	// PIC cannot match invoice from another place.
	if got := check(picCookie, inv2.InvoiceID); got["match"] != false {
		t.Fatalf("pic1 other-place invoice = %v, want false", got)
	}
	// Super admin matches across places.
	if got := check(superCookie, inv2.InvoiceID); got["match"] != true {
		t.Fatalf("super1 other-place invoice = %v, want true", got)
	}
	// Unknown invoice returns false.
	if got := check(superCookie, "INV-DOES-NOT-EXIST-"+strconv.Itoa(1)); got["match"] != false {
		t.Fatalf("unknown invoice = %v, want false", got)
	}
}
