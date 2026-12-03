package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/gateway"
	"github.com/muawaw/kos/internal/vault"
)

type stubGateway struct{}

func (stubGateway) Name() string { return "stub" }
func (stubGateway) CreateQRIS(_ context.Context, invoiceID string, _ int) (*gateway.QRISResult, error) {
	return &gateway.QRISResult{
		QRISString:   "000201010212" + invoiceID,
		GatewayRefID: "ref-" + invoiceID,
		ExpiresAt:    time.Now().Add(20 * time.Minute),
	}, nil
}
func (stubGateway) ParseWebhook(_ http.Header, _ []byte) (*gateway.WebhookEvent, error) {
	return &gateway.WebhookEvent{}, nil
}
func (stubGateway) CheckStatus(_ context.Context, _ string) (*gateway.WebhookEvent, error) {
	return nil, nil
}

func TestEndToEndRoutesAndRateLimit(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "104", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	v := vault.NewStore(dir, "test-hmac-secret")
	_ = v.AssignTenant("tempat-1", "104", "08123456789", 5, time.Now())
	_, _ = store.AssignRoom("tempat-1", "104", "Andi", 5, time.Now())

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "test-hmac-secret",
		Domain:     "kos.example.com",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	// Main page must not expose /bayar/ links.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "/bayar/") {
		t.Fatal("GET / must not expose /bayar/ payment links")
	}

	// Wrong phone returns 401; 6th request in a minute returns 429.
	for i := 1; i <= 6; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/104/qris", bytes.NewBufferString(`{"phone":"08120000000"}`))
		req.RemoteAddr = "198.51.100.10:12345"
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if i <= 5 && r.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i, r.Code)
		}
		if i == 6 && r.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt 6: got %d, want 429", r.Code)
		}
	}

	// Valid phone from fresh IP generates QRIS PNG data URL.
	req := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/104/qris", bytes.NewBufferString(`{"phone":"08123456789"}`))
	req.RemoteAddr = "198.51.100.11:12345"
	r := httptest.NewRecorder()
	h.ServeHTTP(r, req)
	if r.Code != http.StatusOK {
		t.Fatalf("valid QRIS request: got %d (%s), want 200", r.Code, r.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.HasPrefix(resp["qr_image_data_url"].(string), "data:image/png;base64,") {
		t.Fatal("missing PNG data URL in QRIS response")
	}
}

func TestRBACMultiPlaceAndSelfPassword(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	_ = store.CreatePlace("tempat-2", "Kosan 2")
	_ = store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5},
		{PlaceSlug: "tempat-2", RoomNumber: "101", Floor: 1, MonthlyPrice: 1600000, DueDay: 5},
	})
	v := vault.NewStore(dir, "rbac-secret")

	superHash, _ := vault.HashPassword("superpass123")
	if _, err := store.CreateUser("owner", superHash, db.RoleSuperAdmin, db.AllPermissions, "", db.ViewKamar); err != nil {
		t.Fatalf("CreateUser owner: %v", err)
	}

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "rbac-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	superCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("owner", time.Now().Add(time.Hour))}

	// Super Admin creates a PIC assigned strictly to tempat-1.
	createReq := httptest.NewRequest(http.MethodPost, "/api/atur/users", bytes.NewBufferString(
		`{"username":"penjaga","password":"staffpass123","role":"pic","place_slug":"tempat-1","default_view":"kamar","permissions":["dashboard.view","room.manage"]}`,
	))
	createReq.AddCookie(superCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, createReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("super admin create user = %d (%s), want 201", rec.Code, rec.Body.String())
	}

	staffCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("penjaga", time.Now().Add(time.Hour))}

	// Staff CAN assign room in tempat-1 with tenant_name, CANNOT assign in tempat-2 or access /atur/users.
	reqAssignOK := httptest.NewRequest(http.MethodPost, "/api/atur/assign", bytes.NewBufferString(
		`{"place_slug":"tempat-1","room_number":"101","tenant_name":"Rina","phone":"08123456789","due_day":5}`,
	))
	reqAssignOK.AddCookie(staffCookie)
	r1 := httptest.NewRecorder()
	h.ServeHTTP(r1, reqAssignOK)
	if r1.Code != http.StatusOK {
		t.Fatalf("staff assign tempat-1 = %d (%s), want 200", r1.Code, r1.Body.String())
	}

	reqAssignOther := httptest.NewRequest(http.MethodPost, "/api/atur/assign", bytes.NewBufferString(
		`{"place_slug":"tempat-2","room_number":"101","tenant_name":"Tono","phone":"08123456789","due_day":5}`,
	))
	reqAssignOther.AddCookie(staffCookie)
	r2 := httptest.NewRecorder()
	h.ServeHTTP(r2, reqAssignOther)
	if r2.Code != http.StatusForbidden {
		t.Fatalf("staff assign tempat-2 = %d, want 403", r2.Code)
	}

	reqUsers := httptest.NewRequest(http.MethodGet, "/atur/users", nil)
	reqUsers.AddCookie(staffCookie)
	r3 := httptest.NewRecorder()
	h.ServeHTTP(r3, reqUsers)
	if r3.Code != http.StatusForbidden {
		t.Fatalf("staff GET /atur/users = %d, want 403", r3.Code)
	}

	// Super Admin updates own password.
	reqSelfPass := httptest.NewRequest(http.MethodPost, "/api/atur/me/password", bytes.NewBufferString(
		`{"current_password":"superpass123","new_password":"newsuperpass456"}`,
	))
	reqSelfPass.AddCookie(superCookie)
	r4 := httptest.NewRecorder()
	h.ServeHTTP(r4, reqSelfPass)
	if r4.Code != http.StatusOK {
		t.Fatalf("super admin self password = %d (%s), want 200", r4.Code, r4.Body.String())
	}
	updatedOwner, _ := store.GetUserByUsername("owner")
	if !vault.VerifyPassword("newsuperpass456", updatedOwner.PasswordHash) {
		t.Fatal("updated super admin password did not verify")
	}
}
