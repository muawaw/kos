package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/gateway"
	"github.com/muawaw/kos/internal/notify"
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

	// Bank account number reveal: Super Admin & Admin User succeed with valid math captcha; wrong answer -> 400; PIC -> 403.
	solveBankChallenge := func(cookie *http.Cookie) (string, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/atur/bank/challenge", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("bank/challenge = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var out struct {
			Token  string `json:"token"`
			Prompt string `json:"prompt"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal challenge: %v", err)
		}
		var a, b int
		if _, err := fmt.Sscanf(out.Prompt, "Berapa hasil dari %d + %d?", &a, &b); err != nil {
			t.Fatalf("parse prompt %q: %v", out.Prompt, err)
		}
		return out.Token, strconv.Itoa(a + b)
	}

	bankIDStr := strconv.FormatInt(banks[0].ID, 10)
	tokSuper, ansSuper := solveBankChallenge(superCookie)
	if rec := doPost("/api/atur/bank/reveal", `{"id":`+bankIDStr+`,"token":"`+tokSuper+`","answer":"9999"}`, superCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("bank/reveal wrong captcha = %d, want 400", rec.Code)
	}
	if rec := doPost("/api/atur/bank/reveal", `{"id":`+bankIDStr+`,"token":"`+tokSuper+`","answer":"`+ansSuper+`"}`, superCookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "1234567890") {
		t.Fatalf("bank/reveal super_admin = %d (%s), want 200 with account number", rec.Code, rec.Body.String())
	}

	tokAdmin, ansAdmin := solveBankChallenge(adminCookie)
	if rec := doPost("/api/atur/bank/reveal", `{"id":`+bankIDStr+`,"token":"`+tokAdmin+`","answer":"`+ansAdmin+`"}`, adminCookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "1234567890") {
		t.Fatalf("bank/reveal admin_user = %d (%s), want 200 with account number", rec.Code, rec.Body.String())
	}

	// PIC cannot access challenge or reveal even if bank.manage were granted.
	_, _ = store.UpdateRole(db.RolePIC, "PIC Lapangan", 50, []string{db.PermDashboardView, db.PermBankManage})
	picCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("pic_baru", time.Now().Add(time.Hour))}
	reqPicChallenge := httptest.NewRequest(http.MethodGet, "/api/atur/bank/challenge", nil)
	reqPicChallenge.AddCookie(picCookie)
	recPicChallenge := httptest.NewRecorder()
	h.ServeHTTP(recPicChallenge, reqPicChallenge)
	if recPicChallenge.Code != http.StatusForbidden {
		t.Fatalf("PIC bank/challenge = %d, want 403", recPicChallenge.Code)
	}
	if rec := doPost("/api/atur/bank/reveal", `{"id":`+bankIDStr+`,"token":"`+tokAdmin+`","answer":"`+ansAdmin+`"}`, picCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("PIC bank/reveal = %d, want 403", rec.Code)
	}
	reqPicBankPage := httptest.NewRequest(http.MethodGet, "/atur/bank", nil)
	reqPicBankPage.AddCookie(picCookie)
	recPicBankPage := httptest.NewRecorder()
	h.ServeHTTP(recPicBankPage, reqPicBankPage)
	if recPicBankPage.Code != http.StatusOK || strings.Contains(recPicBankPage.Body.String(), "data-open-reveal-bank") {
		t.Fatalf("PIC /atur/bank = %d, should not render reveal button", recPicBankPage.Code)
	}
}

type webhookStubGateway struct {
	stubGateway
	ev *gateway.WebhookEvent
}

func (w webhookStubGateway) ParseWebhook(headers http.Header, body []byte) (*gateway.WebhookEvent, error) {
	return w.ev, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPaymentSuccessReceiptNotifications(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	now := time.Date(2026, 5, 10, 14, 30, 0, 0, wibZone)
	_ = store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1200000, DueDay: 10},
		{PlaceSlug: "tempat-1", RoomNumber: "102", Floor: 1, MonthlyPrice: 1300000, DueDay: 10},
		{PlaceSlug: "tempat-1", RoomNumber: "103", Floor: 1, MonthlyPrice: 1400000, DueDay: 10},
		{PlaceSlug: "tempat-1", RoomNumber: "104", Floor: 1, MonthlyPrice: 1500000, DueDay: 10},
	})
	v := vault.NewStore(dir, "notif-secret")
	for _, tc := range []struct{ room, phone string }{
		{"101", "081211111101"},
		{"102", "081211111102"},
		{"103", "081211111103"},
		{"104", "081211111104"},
	} {
		_ = v.AssignTenant("tempat-1", tc.room, tc.phone, 10, now)
		_, _ = store.AssignRoom("tempat-1", tc.room, "Tenant "+tc.room, 10, now)
	}
	superHash, _ := vault.HashPassword("superpass123")
	_, _ = store.CreateUser("owner", superHash, db.RoleSuperAdmin, nil, "", db.ViewKamar)

	inv101, _ := store.GetCurrentInvoice("tempat-1", "101", now.Format("2006-01"))
	inv102, _ := store.GetCurrentInvoice("tempat-1", "102", now.Format("2006-01"))
	proof102, err := store.CreatePaymentProof(inv102.InvoiceID, "tempat-1", "102", db.MethodBankTransfer, "proof.jpg", now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof: %v", err)
	}

	type waCall struct{ target, msg string }
	ch := make(chan waCall, 10)
	notifier := notify.NewFonnteClient("tok-test")
	notifier.BaseURL = "https://fonnte.test/send"
	notifier.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		_ = r.ParseForm()
		ch <- waCall{target: r.FormValue("target"), msg: r.FormValue("message")}
		rec.Header().Set("Content-Type", "application/json")
		_, _ = rec.WriteString(`{"status":true}`)
		return rec.Result(), nil
	})}

	gw := webhookStubGateway{ev: &gateway.WebhookEvent{
		InvoiceID:    inv101.InvoiceID,
		GatewayRefID: "MID-101",
		Paid:         true,
		PaidAt:       now,
	}}
	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    gw,
		Notifier:   notifier,
		SessionKey: "notif-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	srv.now = func() time.Time { return now }
	srv.nonQRISReceiptDelay = func() time.Duration { return 0 }
	h := srv.Routes()
	superCookie := &http.Cookie{Name: sessionCookieName, Value: srv.signSession("owner", time.Now().Add(time.Hour))}

	waitWA := func(wantTarget, wantMethod, wantRoom string) {
		t.Helper()
		select {
		case got := <-ch:
			if got.target != wantTarget {
				t.Fatalf("WA target = %q, want %q", got.target, wantTarget)
			}
			for _, sub := range []string{"LUNAS", wantRoom, wantMethod, "WIB"} {
				if !strings.Contains(got.msg, sub) {
					t.Fatalf("WA receipt missing %q:\n%s", sub, got.msg)
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for WA receipt for room %s", wantRoom)
		}
	}

	// (a) Midtrans QRIS webhook + duplicate webhook (must send only once).
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/webhook/gateway", bytes.NewBufferString(`{}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("webhook #%d = %d", i+1, rec.Code)
		}
	}
	waitWA("6281211111101", "QRIS", "101")

	// (b) Transfer proof approval.
	reqApprove := httptest.NewRequest(http.MethodPost, "/api/atur/proofs/approve", bytes.NewBufferString(`{"id":`+strconv.FormatInt(proof102.ID, 10)+`}`))
	reqApprove.AddCookie(superCookie)
	recApprove := httptest.NewRecorder()
	h.ServeHTTP(recApprove, reqApprove)
	if recApprove.Code != http.StatusOK {
		t.Fatalf("proofs/approve = %d (%s)", recApprove.Code, recApprove.Body.String())
	}
	waitWA("6281211111102", "Transfer Bank", "102")

	// (c) Admin manual PAID toggle.
	reqManual := httptest.NewRequest(http.MethodPost, "/api/atur/invoice/status", bytes.NewBufferString(`{"place_slug":"tempat-1","room_number":"103","status":"PAID"}`))
	reqManual.AddCookie(superCookie)
	recManual := httptest.NewRecorder()
	h.ServeHTTP(recManual, reqManual)
	if recManual.Code != http.StatusOK {
		t.Fatalf("invoice/status PAID = %d (%s)", recManual.Code, recManual.Body.String())
	}
	waitWA("6281211111103", "Konfirmasi Admin", "103")

	// (d) Reject payment proof sends WhatsApp rejection notice with note.
	proof103, err := store.CreatePaymentProof(inv102.InvoiceID, "tempat-1", "102", db.MethodCash, "cash.jpg", now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof cash: %v", err)
	}
	reqReject := httptest.NewRequest(http.MethodPost, "/api/atur/proofs/reject", bytes.NewBufferString(`{"id":`+strconv.FormatInt(proof103.ID, 10)+`,"note":"Foto buram"}`))
	reqReject.AddCookie(superCookie)
	recReject := httptest.NewRecorder()
	h.ServeHTTP(recReject, reqReject)
	if recReject.Code != http.StatusOK {
		t.Fatalf("proofs/reject = %d (%s)", recReject.Code, recReject.Body.String())
	}
	select {
	case got := <-ch:
		if got.target != "6281211111102" || !strings.Contains(got.msg, "Ditolak") || !strings.Contains(got.msg, "Foto buram") || !strings.Contains(got.msg, "Tunai") {
			t.Fatalf("unexpected reject WA: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for reject WA notice")
	}

	// (e) Admin WhatsApp notification recipients CRUD + pending verification alert.
	reqAddNotif := httptest.NewRequest(http.MethodPost, "/api/atur/notifikasi", bytes.NewBufferString(`{"label":"Owner","phone":"081299990001"}`))
	reqAddNotif.AddCookie(superCookie)
	recAddNotif := httptest.NewRecorder()
	h.ServeHTTP(recAddNotif, reqAddNotif)
	if recAddNotif.Code != http.StatusCreated {
		t.Fatalf("POST /api/atur/notifikasi = %d (%s)", recAddNotif.Code, recAddNotif.Body.String())
	}
	srv.notifyAdminsPendingVerification(proof103, "Perlu cek manual")
	select {
	case got := <-ch:
		if got.target != "6281299990001" || !strings.Contains(got.msg, "Menunggu Verifikasi") {
			t.Fatalf("unexpected admin pending WA: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for admin pending WA")
	}

	// (f) Payment success notifies both tenant AND active admin number (deduplicated).
	reqManual104 := httptest.NewRequest(http.MethodPost, "/api/atur/invoice/status", bytes.NewBufferString(`{"place_slug":"tempat-1","room_number":"104","status":"PAID"}`))
	reqManual104.AddCookie(superCookie)
	recManual104 := httptest.NewRecorder()
	h.ServeHTTP(recManual104, reqManual104)
	if recManual104.Code != http.StatusOK {
		t.Fatalf("invoice/status 104 PAID = %d (%s)", recManual104.Code, recManual104.Body.String())
	}
	seenPaid := map[string]string{}
	for i := 0; i < 2; i++ {
		select {
		case got := <-ch:
			seenPaid[got.target] = got.msg
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for tenant+admin paid WA (got %d)", len(seenPaid))
		}
	}
	if !strings.Contains(seenPaid["6281211111104"], "LUNAS") {
		t.Fatalf("tenant paid WA missing LUNAS: %q", seenPaid["6281211111104"])
	}
	if !strings.Contains(seenPaid["6281299990001"], "LUNAS") || !strings.Contains(seenPaid["6281299990001"], "mutasi rekening") {
		t.Fatalf("admin paid WA missing LUNAS/mutasi: %q", seenPaid["6281299990001"])
	}

	// (g) Payment rejection notifies both tenant AND active admin number.
	inv104, _ := store.GetCurrentInvoice("tempat-1", "104", now.Format("2006-01"))
	proof104, err := store.CreatePaymentProof(inv104.InvoiceID, "tempat-1", "104", db.MethodBankTransfer, "bad.jpg", now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof 104: %v", err)
	}
	reqReject104 := httptest.NewRequest(http.MethodPost, "/api/atur/proofs/reject", bytes.NewBufferString(`{"id":`+strconv.FormatInt(proof104.ID, 10)+`,"note":"Nominal kurang"}`))
	reqReject104.AddCookie(superCookie)
	recReject104 := httptest.NewRecorder()
	h.ServeHTTP(recReject104, reqReject104)
	if recReject104.Code != http.StatusOK {
		t.Fatalf("proofs/reject 104 = %d (%s)", recReject104.Code, recReject104.Body.String())
	}
	seenReject := map[string]string{}
	for i := 0; i < 2; i++ {
		select {
		case got := <-ch:
			seenReject[got.target] = got.msg
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for tenant+admin reject WA (got %d)", len(seenReject))
		}
	}
	if !strings.Contains(seenReject["6281211111104"], "Nominal kurang") {
		t.Fatalf("tenant reject WA missing note: %q", seenReject["6281211111104"])
	}
	if !strings.Contains(seenReject["6281299990001"], "Ditolak") || !strings.Contains(seenReject["6281299990001"], "Nominal kurang") {
		t.Fatalf("admin reject WA missing Ditolak/note: %q", seenReject["6281299990001"])
	}

	// Confirm no duplicate receipt was queued.
	select {
	case extra := <-ch:
		t.Fatalf("unexpected duplicate WA message: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

type sandboxQRStubGateway struct {
	stubGateway
	qrImageURL string
	refID      string
}

func (g sandboxQRStubGateway) CreateQRIS(_ context.Context, invoiceID string, _ int) (*gateway.QRISResult, error) {
	return &gateway.QRISResult{
		QRISString:   "000201010212" + invoiceID,
		QRImageURL:   g.qrImageURL,
		GatewayRefID: g.refID,
		ExpiresAt:    time.Now().Add(20 * time.Minute),
	}, nil
}

func TestGenerateQRISSandboxURL(t *testing.T) {
	callQRIS := func(t *testing.T, isProd bool, gw gateway.PaymentGateway) (map[string]any, map[string]any) {
		t.Helper()
		dir := t.TempDir()
		store, err := db.Open(filepath.Join(dir, "kosan.db"))
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })
		_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
		v := vault.NewStore(dir, "sandbox-secret")
		_ = v.AssignTenant("tempat-1", "101", "081234567890", 5, time.Now())
		_, _ = store.AssignRoom("tempat-1", "101", "Budi", 5, time.Now())

		srv, err := New(Config{
			DB:                  store,
			Vault:               v,
			Gateway:             gw,
			SessionKey:          "sandbox-secret",
			PaymentIsProduction: isProd,
		})
		if err != nil {
			t.Fatalf("handlers.New: %v", err)
		}
		h := srv.Routes()

		doReq := func() map[string]any {
			req := httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/qris", bytes.NewBufferString(`{"phone":"081234567890"}`))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /qris = %d (%s), want 200", rec.Code, rec.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			return out
		}
		return doReq(), doReq()
	}

	gw := sandboxQRStubGateway{
		qrImageURL: "https://api.sandbox.midtrans.com/v4/qris/exact-midtrans-id/qr-code",
		refID:      "tx-ref-999",
	}

	// Sandbox mode: 1st call returns exact res.QRImageURL; 2nd call reuses invoice and falls back to gateway_ref_id URL.
	first, reused := callQRIS(t, false, gw)
	if first["sandbox_qr_url"] != gw.qrImageURL {
		t.Fatalf("first sandbox_qr_url = %v, want %s", first["sandbox_qr_url"], gw.qrImageURL)
	}
	if first["sandbox_simulator_url"] != "https://simulator.sandbox.midtrans.com/v2/qris/index" {
		t.Fatalf("first sandbox_simulator_url = %v", first["sandbox_simulator_url"])
	}
	wantFallback := "https://api.sandbox.midtrans.com/v4/qris/tx-ref-999/qr-code"
	if reused["sandbox_qr_url"] != wantFallback {
		t.Fatalf("reused sandbox_qr_url = %v, want %s", reused["sandbox_qr_url"], wantFallback)
	}

	// Production mode: both sandbox fields must be completely omitted.
	prodFirst, prodReused := callQRIS(t, true, gw)
	for name, body := range map[string]map[string]any{"first": prodFirst, "reused": prodReused} {
		if _, ok := body["sandbox_qr_url"]; ok {
			t.Fatalf("prod %s unexpectedly included sandbox_qr_url: %v", name, body["sandbox_qr_url"])
		}
		if _, ok := body["sandbox_simulator_url"]; ok {
			t.Fatalf("prod %s unexpectedly included sandbox_simulator_url: %v", name, body["sandbox_simulator_url"])
		}
	}

	// Order ID sanitizer strips spaces/symbols (e.g. room "Kamar Saya") and enforces Midtrans 50-char max.
	gotOrderID := sanitizeGatewayOrderID("INV-202612-TEMPAT1-Kamar Saya-ABCD", 12345)
	if gotOrderID != "INV-202612-TEMPAT1-Kamar-Saya-ABCD-12345" || len(gotOrderID) > 50 {
		t.Fatalf("sanitizeGatewayOrderID = %q (len %d)", gotOrderID, len(gotOrderID))
	}
}

func TestRecoveryMiddlewareReturnsClean500(t *testing.T) {
	panicking := withLoggingAndRecovery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/atur/test-panic", nil)
	rec := httptest.NewRecorder()
	panicking.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("unexpected panic body: %s", rec.Body.String())
	}
}

func TestBayarPageLockAndRevealDelay(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	baseNow := time.Now().In(wibZone)
	_ = store.SeedRooms([]db.Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	v := vault.NewStore(dir, "lock-secret")
	_ = v.AssignTenant("tempat-1", "101", "081234567890", 5, baseNow)
	inv, _ := store.AssignRoom("tempat-1", "101", "Budi", 5, baseNow)

	srv, err := New(Config{
		DB:         store,
		Vault:      v,
		Gateway:    stubGateway{},
		SessionKey: "lock-secret",
	})
	if err != nil {
		t.Fatalf("handlers.New: %v", err)
	}
	currentNow := baseNow
	srv.now = func() time.Time { return currentNow }
	srv.nonQRISReceiptDelay = func() time.Duration { return 5 * time.Minute }
	h := srv.Routes()

	// 1. Create pending cash proof -> /bayar/101 must be LOCKED ("Menunggu Verifikasi", no #pay-form), and QRIS blocked (409).
	proof, err := store.CreatePaymentProof(inv.InvoiceID, "tempat-1", "101", db.MethodCash, "cash.jpg", baseNow.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof: %v", err)
	}
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/tempat-1/bayar/101", nil))
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), "Menunggu Verifikasi") || strings.Contains(rec1.Body.String(), `id="pay-form"`) {
		t.Fatalf("pending /bayar/101 should be locked: status=%d", rec1.Code)
	}
	recQris := httptest.NewRecorder()
	h.ServeHTTP(recQris, httptest.NewRequest(http.MethodPost, "/api/tempat-1/bayar/101/qris", bytes.NewBufferString(`{"phone":"081234567890"}`)))
	if recQris.Code != http.StatusConflict {
		t.Fatalf("POST /qris while pending = %d, want 409", recQris.Code)
	}

	// 2. Admin approves proof immediately -> within 5-10 min reveal window, /bayar/101 STILL shows "Menunggu Verifikasi".
	_, _ = store.MarkInvoicePaid(inv.InvoiceID, "MANUAL-CASH", currentNow)
	_ = store.ReviewPaymentProof(proof.ID, db.ProofApproved, "owner", "ok")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/tempat-1/bayar/101", nil))
	if !strings.Contains(rec2.Body.String(), "Menunggu Verifikasi") {
		t.Fatalf("within reveal delay, /bayar/101 should still show Menunggu Verifikasi")
	}

	// 3. After 11 minutes, /bayar/101 shows LUNAS (cannot pay again).
	currentNow = baseNow.Add(11 * time.Minute)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/tempat-1/bayar/101", nil))
	if !strings.Contains(rec3.Body.String(), "sudah LUNAS") || strings.Contains(rec3.Body.String(), `id="pay-form"`) {
		t.Fatalf("after reveal delay on PAID, /bayar/101 should show LUNAS")
	}

	// 4. On a REJECTED proof after reveal delay, /bayar/101 unlocks #pay-form with rejection notice.
	_ = store.SetRoomInvoiceStatus("tempat-1", "101", currentNow.Format("2006-01"), "UNPAID")
	_ = store.ReviewPaymentProof(proof.ID, db.ProofRejected, "owner", "Foto buram")
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, httptest.NewRequest(http.MethodGet, "/tempat-1/bayar/101", nil))
	if !strings.Contains(rec4.Body.String(), `id="pay-form"`) || !strings.Contains(rec4.Body.String(), "Foto buram") {
		t.Fatalf("after reveal delay on REJECTED, /bayar/101 should unlock form with rejection note")
	}
}
