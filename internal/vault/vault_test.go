package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizePhoneAndHMAC(t *testing.T) {
	got, err := NormalizePhone("0812-3456-789")
	if err != nil || got != "628123456789" {
		t.Fatalf("NormalizePhone(0812-3456-789) = (%q, %v), want 628123456789", got, err)
	}
	got2, err := NormalizePhone("+62 812 3456 789")
	if err != nil || got2 != "628123456789" {
		t.Fatalf("NormalizePhone(+62...) = (%q, %v), want 628123456789", got2, err)
	}

	dir := t.TempDir()
	s := NewStore(dir, "test-secret-key")
	if err := s.AssignTenant("tempat-1", "104", "0812-3456-789", 5, time.Now()); err != nil {
		t.Fatalf("AssignTenant: %v", err)
	}

	// Ensure raw phone is never written to tenants.json (UU PDP).
	raw, err := os.ReadFile(filepath.Join(dir, "tenants.json"))
	if err != nil {
		t.Fatalf("read tenants.json: %v", err)
	}
	if strings.Contains(string(raw), "8123456789") || strings.Contains(string(raw), "0812") {
		t.Fatal("raw phone number leaked into tenants.json")
	}

	ok, err := s.VerifyTenantPhone("tempat-1", "104", "+62 812-3456-789")
	if err != nil || !ok {
		t.Fatalf("VerifyTenantPhone valid = (%v, %v), want true", ok, err)
	}
	ok, _ = s.VerifyTenantPhone("tempat-1", "104", "08129999999")
	if ok {
		t.Fatal("VerifyTenantPhone wrong number returned true")
	}

	if err := s.VacateTenant("tempat-1", "104"); err != nil {
		t.Fatalf("VacateTenant: %v", err)
	}
	ok, _ = s.VerifyTenantPhone("tempat-1", "104", "08123456789")
	if ok {
		t.Fatal("VerifyTenantPhone after vacate returned true")
	}
}

func TestArgon2idAdminAuth(t *testing.T) {
	hash, err := HashPassword("rahasia123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}

	s := NewStore(t.TempDir(), "sec")
	if err := s.SaveAdmins([]AdminUser{{Username: "owner", PasswordHash: hash}}); err != nil {
		t.Fatalf("SaveAdmins: %v", err)
	}
	if err := s.SaveAdmins([]AdminUser{{Username: "a"}, {Username: "b"}, {Username: "c"}}); err == nil {
		t.Fatal("expected error when saving > 2 admins")
	}

	ok, err := s.VerifyAdmin("owner", "rahasia123")
	if err != nil || !ok {
		t.Fatalf("VerifyAdmin valid = (%v, %v), want true", ok, err)
	}
	ok, _ = s.VerifyAdmin("owner", "salah123")
	if ok {
		t.Fatal("VerifyAdmin wrong password returned true")
	}
}

func TestRenameAndDeletePlaceAndRoom(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, "test-secret")
	now := time.Now()

	if err := s.AssignTenant("tempat-1", "101", "081200001111", 5, now); err != nil {
		t.Fatalf("AssignTenant tempat-1:101: %v", err)
	}
	if err := s.AssignTenant("tempat-2", "201", "081200002222", 5, now); err != nil {
		t.Fatalf("AssignTenant tempat-2:201: %v", err)
	}

	// Rename room within tempat-1.
	if err := s.RenameRoom("tempat-1", "101", "A01"); err != nil {
		t.Fatalf("RenameRoom: %v", err)
	}
	if ok, _ := s.VerifyTenantPhone("tempat-1", "101", "081200001111"); ok {
		t.Fatal("old room key should not verify after RenameRoom")
	}
	if ok, err := s.VerifyTenantPhone("tempat-1", "A01", "081200001111"); err != nil || !ok {
		t.Fatalf("new room key should verify after RenameRoom: (%v, %v)", ok, err)
	}

	// Rename place tempat-1 -> kos-utara.
	if err := s.RenamePlace("tempat-1", "kos-utara"); err != nil {
		t.Fatalf("RenamePlace: %v", err)
	}
	if ok, _ := s.VerifyTenantPhone("tempat-1", "A01", "081200001111"); ok {
		t.Fatal("old place key should not verify after RenamePlace")
	}
	if ok, err := s.VerifyTenantPhone("kos-utara", "A01", "081200001111"); err != nil || !ok {
		t.Fatalf("new place key should verify after RenamePlace: (%v, %v)", ok, err)
	}
	// tempat-2 unaffected.
	if ok, err := s.VerifyTenantPhone("tempat-2", "201", "081200002222"); err != nil || !ok {
		t.Fatalf("tempat-2 should remain intact: (%v, %v)", ok, err)
	}

	// DeletePlace removes kos-utara only.
	if err := s.DeletePlace("kos-utara"); err != nil {
		t.Fatalf("DeletePlace: %v", err)
	}
	if ok, _ := s.VerifyTenantPhone("kos-utara", "A01", "081200001111"); ok {
		t.Fatal("deleted place key should not verify")
	}
	if ok, err := s.VerifyTenantPhone("tempat-2", "201", "081200002222"); err != nil || !ok {
		t.Fatalf("tempat-2 should still verify after deleting kos-utara: (%v, %v)", ok, err)
	}
}

func TestPhoneEncRoundTripAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, "phone-enc-secret")
	if err := s.AssignTenant("tempat-1", "101", "0812-9988-7766", 5, time.Now()); err != nil {
		t.Fatalf("AssignTenant: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "tenants.json"))
	if err != nil {
		t.Fatalf("ReadFile tenants.json: %v", err)
	}
	if strings.Contains(string(raw), "081299887766") || strings.Contains(string(raw), "6281299887766") {
		t.Fatalf("raw phone leaked into tenants.json: %s", string(raw))
	}

	got, err := s.GetTenantPhone("tempat-1", "101")
	if err != nil || got != "6281299887766" {
		t.Fatalf("GetTenantPhone = (%q, %v), want 6281299887766", got, err)
	}

	// Simulate an older tenant assignment without PhoneEnc.
	legacyJSON := `{"hmac_salt_version":"v1","assignments":{"tempat-1:102":{"phone_hmac":"deadbeef","due_day":5,"assigned_at":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, "tenants.json"), []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("WriteFile legacy: %v", err)
	}
	legacyPhone, err := s.GetTenantPhone("tempat-1", "102")
	if err != nil || legacyPhone != "" {
		t.Fatalf("legacy GetTenantPhone = (%q, %v), want empty string with nil error", legacyPhone, err)
	}
}
