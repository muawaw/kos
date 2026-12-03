package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/gateway"
	"github.com/muawaw/kos/internal/vault"
)

type countingGateway struct {
	calls atomic.Int32
}

func (c *countingGateway) Name() string { return "counting" }
func (c *countingGateway) CreateQRIS(_ context.Context, orderID string, amountIDR int) (*gateway.QRISResult, error) {
	c.calls.Add(1)
	time.Sleep(40 * time.Millisecond) // Simulate network latency to exercise per-room mutex.
	return &gateway.QRISResult{
		QRISString:   "QR-" + orderID,
		GatewayRefID: "ref-" + orderID,
		ExpiresAt:    time.Now().Add(25 * time.Minute),
	}, nil
}
func (c *countingGateway) ParseWebhook(_ http.Header, _ []byte) (*gateway.WebhookEvent, error) {
	return &gateway.WebhookEvent{}, nil
}
func (c *countingGateway) CheckStatus(_ context.Context, _ string) (*gateway.WebhookEvent, error) {
	return nil, nil
}

func TestQRISFeeCalculation(t *testing.T) {
	fee, total := CalculateQRISFee(1500000)
	if fee != 4000 || total != 1504000 {
		t.Fatalf("CalculateQRISFee(1500000) = (%d, %d), want (4000, 1504000)", fee, total)
	}
	fee0, total0 := CalculateQRISFee(0)
	if fee0 != 0 || total0 != 0 {
		t.Fatalf("CalculateQRISFee(0) = (%d, %d), want (0, 0)", fee0, total0)
	}
}

func TestConcurrentQRISNoDoubleChargeAndBankReveal(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	v := vault.NewStore(dir, "money-secret-key")
	_ = v.AssignTenant("tempat-1", "101", "08123456789", 5, time.Now())
	_, _ = store.AssignRoom("tempat-1", "101", "Budi", 5, time.Now())

	enc, _ := v.EncryptBankAccount("9876543210")
	_, _ = store.CreateBankAccount("BCA", enc, vault.MaskAccountNumber("9876543210"), "Owner Kos", true)

	gw := &countingGateway{}
	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    gw,
		SessionKey: "money-secret-key",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	// Fire 4 concurrent QRIS requests for the same room -> gateway must be called ONCE.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/qris", bytes.NewBufferString(`{"phone":"08123456789"}`))
			req.RemoteAddr = "203.0.113.10:1000"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent req %d got %d: %s", idx, rec.Code, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()
	if got := gw.calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 gateway CreateQRIS call under race, got %d", got)
	}

	// Bank info must reject wrong phone (401) and decrypt only for valid tenant phone (200).
	badReq := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/bank-info", bytes.NewBufferString(`{"phone":"08120000000"}`))
	badReq.RemoteAddr = "203.0.113.11:1000"
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("bank-info wrong phone = %d, want 401", badRec.Code)
	}

	okReq := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/bank-info", bytes.NewBufferString(`{"phone":"08123456789"}`))
	okReq.RemoteAddr = "203.0.113.12:1000"
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("bank-info valid phone = %d (%s), want 200", okRec.Code, okRec.Body.String())
	}
	var bankResp map[string]string
	_ = json.Unmarshal(okRec.Body.Bytes(), &bankResp)
	if bankResp["account_number"] != "9876543210" {
		t.Fatalf("decrypted bank account = %q, want 9876543210", bankResp["account_number"])
	}
}
