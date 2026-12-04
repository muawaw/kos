package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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

func TestLoginFirstSessionCapAndStalePlace(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	v := vault.NewStore(dir, "login-secret")

	superHash, _ := vault.HashPassword("superpass123")
	_, _ = store.CreateUser("owner", superHash, db.RoleSuperAdmin, nil, "", db.ViewKamar)
	normalHash, _ := vault.HashPassword("normalpass123")
	_, _ = store.CreateUser("viewer", normalHash, db.RoleNormalUser, nil, "tempat-1", db.ViewStatus)

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "login-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	// Unauthenticated GET / renders login page; GET /atur redirects to /.
	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "password") {
		t.Fatalf("anon GET / = %d, expected login form", recRoot.Code)
	}

	recAtur := httptest.NewRecorder()
	h.ServeHTTP(recAtur, httptest.NewRequest(http.MethodGet, "/atur", nil))
	if recAtur.Code != http.StatusSeeOther || recAtur.Header().Get("Location") != "/" {
		t.Fatalf("anon GET /atur = %d loc=%q, want 303 -> /", recAtur.Code, recAtur.Header().Get("Location"))
	}

	// POST /login for normal_user routes to /?place=tempat-1.
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=viewer&password=normalpass123"))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recLogin := httptest.NewRecorder()
	h.ServeHTTP(recLogin, loginReq)
	if recLogin.Code != http.StatusSeeOther || recLogin.Header().Get("Location") != "/?place=tempat-1" {
		t.Fatalf("normal_user POST /login = %d loc=%q, want 303 -> /?place=tempat-1", recLogin.Code, recLogin.Header().Get("Location"))
	}

	// Non-super user can change own password via POST /api/atur/password.
	viewerCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("viewer", time.Now().Add(time.Hour))}
	pwReq := httptest.NewRequest(http.MethodPost, "/api/atur/password", bytes.NewBufferString(`{"current_password":"normalpass123","new_password":"newviewer456"}`))
	pwReq.AddCookie(viewerCookie)
	recPw := httptest.NewRecorder()
	h.ServeHTTP(recPw, pwReq)
	if recPw.Code != http.StatusOK {
		t.Fatalf("viewer POST /api/atur/password = %d (%s), want 200", recPw.Code, recPw.Body.String())
	}

	// Absolute session cap expired rejects even if idleExp is in future.
	expiredCap := srv.signSessionWithCap("owner", time.Now().Add(20*time.Minute), time.Now().Add(-time.Minute))
	reqCap := httptest.NewRequest(http.MethodGet, "/atur", nil)
	reqCap.AddCookie(&http.Cookie{Name: sessionCookieName, Value: expiredCap})
	recCap := httptest.NewRecorder()
	h.ServeHTTP(recCap, reqCap)
	if recCap.Code != http.StatusSeeOther || recCap.Header().Get("Location") != "/" {
		t.Fatalf("expired abs cap GET /atur = %d loc=%q, want 303 -> /", recCap.Code, recCap.Header().Get("Location"))
	}

	// Stale users.place_slug (deleted place) must render 200 OK on /atur instead of infinite redirect.
	picHash, _ := vault.HashPassword("picpass123")
	_, _ = store.CreateUser("stale_pic", picHash, db.RolePIC, nil, "ghost-place", db.ViewKamar)
	staleCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("stale_pic", time.Now().Add(time.Hour))}
	reqStale := httptest.NewRequest(http.MethodGet, "/atur", nil)
	reqStale.AddCookie(staleCookie)
	recStale := httptest.NewRecorder()
	h.ServeHTTP(recStale, reqStale)
	if recStale.Code != http.StatusOK {
		t.Fatalf("stale place_slug GET /atur = %d, want 200 (no redirect loop)", recStale.Code)
	}
}

func TestFullCRUDAndHierarchicalRoles(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	v := vault.NewStore(dir, "crud-secret")
	_ = v.AssignTenant("tempat-1", "101", "08123456789", 5, time.Now())
	_, _ = store.AssignRoom("tempat-1", "101", "Siti", 5, time.Now())

	superHash, _ := vault.HashPassword("superpass123")
	_, _ = store.CreateUser("owner", superHash, db.RoleSuperAdmin, nil, "", db.ViewKamar)
	adminHash, _ := vault.HashPassword("adminpass123")
	_, _ = store.CreateUser("mgr", adminHash, db.RoleAdminUser, nil, "", db.ViewKamar)

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "crud-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	h := srv.Routes()

	superCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("owner", time.Now().Add(time.Hour))}
	adminCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("mgr", time.Now().Add(time.Hour))}

	doPost := func(path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Place rename migrates DB and vault.
	if rec := doPost("/api/atur/places/update", `{"old_slug":"tempat-1","new_slug":"kos-utama","name":"Kos Utama"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("places/update = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ok, _ := v.VerifyTenantPhone("kos-utama", "101", "08123456789"); !ok {
		t.Fatal("vault phone did not migrate after place slug rename")
	}

	// Room rename migrates DB and vault.
	if rec := doPost("/api/atur/rooms/update", `{"place_slug":"kos-utama","old_room_number":"101","room_number":"A1","floor":2,"monthly_price":1750000,"due_day":10}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("rooms/update = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ok, _ := v.VerifyTenantPhone("kos-utama", "A1", "08123456789"); !ok {
		t.Fatal("vault phone did not migrate after room rename")
	}

	// Tenant update with new phone.
	if rec := doPost("/api/atur/tenant/update", `{"place_slug":"kos-utama","room_number":"A1","tenant_name":"Siti Baru","due_day":12,"phone":"081299998888"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("tenant/update = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ok, _ := v.VerifyTenantPhone("kos-utama", "A1", "081299998888"); !ok {
		t.Fatal("vault phone did not update on tenant/update")
	}

	// Invoice status toggle PAID -> UNPAID.
	if rec := doPost("/api/atur/invoice/status", `{"place_slug":"kos-utama","room_number":"A1","status":"PAID"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("invoice/status PAID = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := doPost("/api/atur/invoice/status", `{"place_slug":"kos-utama","room_number":"A1","status":"UNPAID"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("invoice/status UNPAID = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Bank create + update (keep existing account number when empty).
	if rec := doPost("/api/atur/bank", `{"bank_name":"BCA","account_number":"1234567890","account_holder":"Pemilik","make_active":true}`, superCookie); rec.Code != http.StatusCreated {
		t.Fatalf("bank create = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	banks, _ := store.ListBankAccounts()
	if rec := doPost("/api/atur/bank/update", `{"id":`+strconv.FormatInt(banks[0].ID, 10)+`,"bank_name":"Mandiri","account_holder":"Pemilik Baru"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("bank/update = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Place create + delete.
	if rec := doPost("/api/atur/places", `{"slug":"kos-sementara","name":"Kos Sementara"}`, superCookie); rec.Code != http.StatusCreated {
		t.Fatalf("places create = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if rec := doPost("/api/atur/places/delete", `{"slug":"kos-sementara"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("places/delete = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Hierarchical Role CRUD: Super Admin creates custom role, edits pic, cannot edit super_admin, deletes custom role.
	if rec := doPost("/api/atur/roles", `{"slug":"kasir","name":"Kasir","tier":40,"permissions":["dashboard.view","payment.verify"]}`, superCookie); rec.Code != http.StatusCreated {
		t.Fatalf("roles create = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if rec := doPost("/api/atur/roles/update", `{"slug":"pic","name":"PIC Lapangan","tier":50,"permissions":["dashboard.view","room.manage"]}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("roles/update pic = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := doPost("/api/atur/roles/update", `{"slug":"super_admin","name":"Hacked","tier":99,"permissions":["dashboard.view"]}`, superCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("roles/update super_admin = %d, want 403", rec.Code)
	}
	if rec := doPost("/api/atur/roles/delete", `{"slug":"pic"}`, superCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("roles/delete system role = %d, want 400", rec.Code)
	}
	if rec := doPost("/api/atur/roles/delete", `{"slug":"kasir"}`, superCookie); rec.Code != http.StatusOK {
		t.Fatalf("roles/delete custom = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Tier hierarchy enforcement: admin_user (75) can create pic (50), CANNOT create admin_user (75) or delete super_admin (100).
	if rec := doPost("/api/atur/users", `{"username":"pic_baru","password":"picpassword123","role":"pic","place_slug":"kos-utama"}`, adminCookie); rec.Code != http.StatusCreated {
		t.Fatalf("admin create pic = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if rec := doPost("/api/atur/users", `{"username":"admin_peer","password":"adminpass123","role":"admin_user"}`, adminCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("admin create peer admin_user = %d, want 403", rec.Code)
	}
	ownerUser, _ := store.GetUserByUsername("owner")
	if rec := doPost("/api/atur/users/delete", `{"id":`+strconv.FormatInt(ownerUser.ID, 10)+`}`, adminCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("admin delete super_admin = %d, want 403", rec.Code)
	}
}
