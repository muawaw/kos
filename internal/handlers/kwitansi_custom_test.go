package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/notify"
	"github.com/muawaw/kos/internal/vault"
)

// Run with: go test -v -run TestCustomKwitansiAndInvoiceCheck ./internal/handlers/...
func TestCustomKwitansiAndInvoiceCheck(t *testing.T) {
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

	v := vault.NewStore(dir, "custom-kwitansi-secret")
	if err := v.AssignTenant("tempat-1", "101", "081234567890", 5, baseNow); err != nil {
		t.Fatalf("vault.AssignTenant: %v", err)
	}
	inv, err := store.AssignRoom("tempat-1", "101", "Nama Rahasia", 5, baseNow)
	if err != nil {
		t.Fatalf("AssignRoom: %v", err)
	}
	if _, err := store.MarkInvoicePaid(inv.InvoiceID, "QRIS-REF-999", baseNow); err != nil {
		t.Fatalf("MarkInvoicePaid: %v", err)
	}
	if _, err := store.CreateUser("admin1", "hash", "super_admin", nil, "", "kamar"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	var mu sync.Mutex
	var waMsg string
	doneCh := make(chan struct{}, 1)

	notifier := notify.NewFonnteClient("mock-token")
	notifier.BaseURL = "https://fonnte.test/send"
	notifier.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		mu.Lock()
		waMsg = r.FormValue("message")
		mu.Unlock()
		select {
		case doneCh <- struct{}{}:
		default:
		}
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		_, _ = rec.WriteString(`{"status":true}`)
		return rec.Result(), nil
	})}

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		Notifier:   notifier,
		SessionKey: "custom-kwitansi-secret",
		Domain:     "kos.example.com",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	currentNow := baseNow
	srv.now = func() time.Time { return currentNow }
	h := srv.Routes()

	// 1. Trigger WhatsApp LUNAS receipt and capture signed kwitansi link.
	srv.notifyPaidReceipt(inv.InvoiceID, "QRIS")
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Fonnte LUNAS message")
	}

	mu.Lock()
	capturedMsg := waMsg
	mu.Unlock()
	t.Logf("\n--- Captured WhatsApp LUNAS Receipt ---\n%s\n---------------------------------------", capturedMsg)

	re := regexp.MustCompile(`https://kos\.example\.com/kwitansi/[^\s]+`)
	link := re.FindString(capturedMsg)
	if link == "" {
		t.Fatalf("signed kwitansi link not found in WhatsApp message")
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	t.Logf("Extracted signed URL: %s", link)

	// 2. Fetch signed kwitansi page and verify content, watermark, and no PII.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET kwitansi = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	wantWM := "LUNAS &#183; " + srv.kwitansiWatermarkCode(inv.InvoiceID, baseNow)
	for _, want := range []string{
		wantWM,
		"Kamar 101",
		"Desember 2026",
		"Rp 1.500.000",
		"QRIS",
		"Simpan PDF / Cetak",
		"no-print",
		"print-watermark",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("kwitansi HTML missing %q", want)
		}
	}
	if strings.Contains(html, "Nama Rahasia") || strings.Contains(html, "081234567890") {
		t.Fatal("kwitansi HTML leaked PII")
	}
	t.Logf("GET %s -> 200 OK (watermark + print controls present, 0 PII leaked)", parsed.Path)

	// 3. Advance clock past 7 days -> must return 403 error view.
	currentNow = baseNow.Add(7*24*time.Hour + time.Minute)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Link kwitansi sudah kedaluwarsa atau tidak valid.") {
		t.Fatalf("expired kwitansi = %d, unexpected response", rec.Code)
	}
	t.Logf("Expired (+7d1m) GET %s -> %d (error view verified)", parsed.Path, rec.Code)

	// 4. Inline invoice checker endpoint (strict 2-state output).
	cookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("admin1", time.Now().Add(time.Hour))}
	for _, tc := range []struct {
		label string
		input string
		want  bool
	}{
		{"valid lowercase+spaces", "  " + strings.ToLower(inv.InvoiceID) + "  ", true},
		{"unknown invoice", "INV-202612-999-FAKE", false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/atur/invoice-check?invoice_id="+url.QueryEscape(tc.input), nil)
		req.AddCookie(cookie)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", tc.label, r.Code)
		}
		var out map[string]bool
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out["match"] != tc.want {
			t.Fatalf("%s match = %v, want %v", tc.label, out["match"], tc.want)
		}
		t.Logf("Inline check [%s]: %s -> %s", tc.label, strings.TrimSpace(tc.input), strings.TrimSpace(r.Body.String()))
	}
}
