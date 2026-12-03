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
