package db

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteLifecycleAndDaysDelta(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "kosan.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	if err := s.SeedRooms([]Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	inv, err := s.AssignRoom("tempat-1", "101", "Budi Santoso", 5, now)
	if err != nil {
		t.Fatalf("AssignRoom: %v", err)
	}
	if inv.DueDate != "2026-12-05" || inv.AmountIDR != 1500000 {
		t.Fatalf("unexpected invoice: %+v", inv)
	}
	rm, _ := s.GetRoom("tempat-1", "101")
	if rm == nil || rm.TenantName != "Budi Santoso" {
		t.Fatalf("expected TenantName=Budi Santoso, got %+v", rm)
	}

	// Paid 3 days early: days_delta must be -3.
	paidEarly := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	ok, err := s.MarkInvoicePaid(inv.InvoiceID, "gw-ref-1", paidEarly)
	if err != nil || !ok {
		t.Fatalf("MarkInvoicePaid = (%v, %v)", ok, err)
	}

	got, err := s.GetCurrentInvoice("tempat-1", "101", "2026-12")
	if err != nil || got == nil {
		t.Fatalf("GetCurrentInvoice: %v", err)
	}
	if got.Status != "PAID" || got.DaysDelta == nil || *got.DaysDelta != -3 {
		t.Fatalf("expected PAID with days_delta=-3, got status=%s delta=%v", got.Status, got.DaysDelta)
	}

	// Late delta sanity check (+4 days).
	lateDelta, err := CalculateDaysDelta("2026-12-05", time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC))
	if err != nil || lateDelta != 4 {
		t.Fatalf("CalculateDaysDelta late = (%d, %v), want 4", lateDelta, err)
	}
}

func TestRolesAndDynamicRBAC(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "kosan.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	roles, err := s.ListRoles()
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	if len(roles) != 4 {
		t.Fatalf("expected 4 default roles, got %d", len(roles))
	}
	if roles[0].Slug != RoleSuperAdmin || roles[0].Tier != 100 || roles[0].IsEditable {
		t.Fatalf("unexpected super_admin role: %+v", roles[0])
	}

	// Reject invalid tiers & system edits/deletes.
	if _, err := s.CreateRole("god", "God", 100, nil); err == nil {
		t.Fatal("expected error creating role with tier 100")
	}
	if _, err := s.CreateRole("zero", "Zero", 0, nil); err == nil {
		t.Fatal("expected error creating role with tier 0")
	}
	if _, err := s.UpdateRole(RoleSuperAdmin, "Hacked", 99, nil); err == nil {
		t.Fatal("expected error updating super_admin")
	}
	if err := s.DeleteRole(RolePIC); err == nil {
		t.Fatal("expected error deleting system role")
	}

	// Create custom role, assign user, dynamically update permissions, then delete role.
	custom, err := s.CreateRole("kasir", "Kasir", 40, []string{PermDashboardView, PermPaymentVerify})
	if err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if custom.Tier != 40 || custom.IsSystem || !custom.IsEditable {
		t.Fatalf("unexpected custom role: %+v", custom)
	}

	u, err := s.CreateUser("budi", "hash", "kasir", nil, "tempat-1", ViewKamar)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.RoleTier != 40 || u.RoleName != "Kasir" || !u.HasPermission(PermPaymentVerify) || u.HasPermission(PermRoomManage) {
		t.Fatalf("unexpected resolved user: %+v", u)
	}
	if !u.CanManageTier(25) || u.CanManageTier(40) || u.CanManageTier(50) {
		t.Fatalf("CanManageTier mismatch for tier 40")
	}

	// Update role permissions -> user dynamically reflects change.
	if _, err := s.UpdateRole("kasir", "Kasir Senior", 45, []string{PermDashboardView, PermRoomManage}); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	u2, err := s.GetUserByUsername("budi")
	if err != nil || u2 == nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	if u2.RoleTier != 45 || u2.RoleName != "Kasir Senior" || !u2.HasPermission(PermRoomManage) || u2.HasPermission(PermPaymentVerify) {
		t.Fatalf("expected dynamic role update on user, got %+v", u2)
	}

	// Delete custom role -> user reassigned to normal_user.
	if err := s.DeleteRole("kasir"); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	u3, err := s.GetUserByID(u.ID)
	if err != nil || u3 == nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if u3.Role != RoleNormalUser || u3.RoleTier != 25 {
		t.Fatalf("expected user reassigned to normal_user (tier 25), got %+v", u3)
	}

	// Creating user with nonexistent role fails.
	if _, err := s.CreateUser("bad", "hash", "nonexistent", nil, "", ViewKamar); err == nil {
		t.Fatal("expected error creating user with unknown role")
	}
}

func TestPlacesRoomsTenantsBanksAndProofsCRUD(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "kosan.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := s.CreateRoom("tempat-1", "101", 1, 1500000, 5); err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	inv, err := s.AssignRoom("tempat-1", "101", "Ani", 5, now)
	if err != nil {
		t.Fatalf("AssignRoom: %v", err)
	}
	proof, err := s.CreatePaymentProof(inv.InvoiceID, "tempat-1", "101", MethodCash, "proofs/1.jpg", now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("CreatePaymentProof: %v", err)
	}
	staff, err := s.CreateUser("staff1", "hash", RolePIC, nil, "tempat-1", ViewKamar)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// PendingProofCount populated in ListRoomStatuses.
	statuses, err := s.ListRoomStatuses("tempat-1", "2026-12")
	if err != nil || len(statuses) != 1 || statuses[0].PendingProofCount != 1 {
		t.Fatalf("expected PendingProofCount=1, got %+v (err=%v)", statuses, err)
	}

	// UpdateTenant keeps room occupied and invoice active.
	if err := s.UpdateTenant("tempat-1", "101", "Ani Wijaya", 10); err != nil {
		t.Fatalf("UpdateTenant: %v", err)
	}
	rm, _ := s.GetRoom("tempat-1", "101")
	if rm.TenantName != "Ani Wijaya" || rm.DueDay != 10 || !rm.IsOccupied {
		t.Fatalf("unexpected room after UpdateTenant: %+v", rm)
	}

	// UpdateRoom with room number rename migrates invoices & proofs.
	if err := s.UpdateRoom("tempat-1", "101", "A01", 2, 1750000, 12); err != nil {
		t.Fatalf("UpdateRoom: %v", err)
	}
	if oldRm, _ := s.GetRoom("tempat-1", "101"); oldRm != nil {
		t.Fatal("expected old room 101 to be gone")
	}
	newRm, _ := s.GetRoom("tempat-1", "A01")
	if newRm == nil || newRm.Floor != 2 || newRm.MonthlyPrice != 1750000 || newRm.DueDay != 12 {
		t.Fatalf("unexpected renamed room: %+v", newRm)
	}
	gotInv, _ := s.GetCurrentInvoice("tempat-1", "A01", "2026-12")
	if gotInv == nil || gotInv.AmountIDR != 1750000 {
		t.Fatalf("expected migrated invoice with updated price, got %+v", gotInv)
	}
	gotProof, _ := s.GetPaymentProof(proof.ID)
	if gotProof == nil || gotProof.RoomNumber != "A01" {
		t.Fatalf("expected proof room_number=A01, got %+v", gotProof)
	}

	// SetRoomInvoiceStatus PAID -> UNPAID.
	if err := s.SetRoomInvoiceStatus("tempat-1", "A01", "2026-12", "PAID"); err != nil {
		t.Fatalf("SetRoomInvoiceStatus PAID: %v", err)
	}
	if cur, _ := s.GetCurrentInvoice("tempat-1", "A01", "2026-12"); cur == nil || cur.Status != "PAID" {
		t.Fatalf("expected PAID, got %+v", cur)
	}
	if err := s.SetRoomInvoiceStatus("tempat-1", "A01", "2026-12", "UNPAID"); err != nil {
		t.Fatalf("SetRoomInvoiceStatus UNPAID: %v", err)
	}
	if cur, _ := s.GetCurrentInvoice("tempat-1", "A01", "2026-12"); cur == nil || cur.Status != "UNPAID" {
		t.Fatalf("expected UNPAID, got %+v", cur)
	}

	// UpdatePlace with slug rename cascades everywhere & passes FK check.
	if err := s.UpdatePlace("tempat-1", "kos-melati", "Kos Melati"); err != nil {
		t.Fatalf("UpdatePlace rename: %v", err)
	}
	firstSlug, err := s.FirstPlaceSlug()
	if err != nil || firstSlug != "kos-melati" {
		t.Fatalf("FirstPlaceSlug = (%q, %v), want kos-melati", firstSlug, err)
	}
	if staffAfter, _ := s.GetUserByID(staff.ID); staffAfter.PlaceSlug != "kos-melati" {
		t.Fatalf("expected staff place_slug=kos-melati, got %q", staffAfter.PlaceSlug)
	}

	// DeletePaymentProof returns file_path and removes row.
	fp, err := s.DeletePaymentProof(proof.ID)
	if err != nil || fp != "proofs/1.jpg" {
		t.Fatalf("DeletePaymentProof = (%q, %v), want proofs/1.jpg", fp, err)
	}
	if pAfter, _ := s.GetPaymentProof(proof.ID); pAfter != nil {
		t.Fatal("expected proof to be deleted")
	}

	// DeleteRoom blocks occupied, succeeds after vacate (even with invoices).
	if err := s.DeleteRoom("kos-melati", "A01"); err == nil {
		t.Fatal("expected error deleting occupied room")
	}
	if err := s.VacateRoom("kos-melati", "A01", "2026-12"); err != nil {
		t.Fatalf("VacateRoom: %v", err)
	}
	if err := s.DeleteRoom("kos-melati", "A01"); err != nil {
		t.Fatalf("DeleteRoom vacant: %v", err)
	}

	// DeletePlace clears users.place_slug and removes place.
	if err := s.DeletePlace("kos-melati"); err != nil {
		t.Fatalf("DeletePlace: %v", err)
	}
	if staffAfterDel, _ := s.GetUserByID(staff.ID); staffAfterDel.PlaceSlug != "" {
		t.Fatalf("expected cleared user place_slug, got %q", staffAfterDel.PlaceSlug)
	}

	// Bank accounts: update + delete active auto-activates next remaining bank.
	b1, err := s.CreateBankAccount("BCA", "enc1", "•••• 1111", "Owner 1", true)
	if err != nil {
		t.Fatalf("CreateBankAccount 1: %v", err)
	}
	b2, err := s.CreateBankAccount("BRI", "enc2", "•••• 2222", "Owner 2", false)
	if err != nil {
		t.Fatalf("CreateBankAccount 2: %v", err)
	}
	if err := s.UpdateBankAccount(b2.ID, "Mandiri", "", "", "Owner 2 Updated"); err != nil {
		t.Fatalf("UpdateBankAccount: %v", err)
	}
	if err := s.DeleteBankAccount(b1.ID); err != nil {
		t.Fatalf("DeleteBankAccount: %v", err)
	}
	active, err := s.GetActiveBankAccount()
	if err != nil || active == nil || active.ID != b2.ID || active.BankName != "Mandiri" || active.AccountNumberEnc != "enc2" {
		t.Fatalf("expected b2 auto-activated and updated, got %+v (err=%v)", active, err)
	}
}

func TestRepairBrokenPaymentProofsFK(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Simulate the legacy migration bug where payment_proofs references "invoices_old".
	_, _ = s.DB.Exec(`PRAGMA foreign_keys = OFF`)
	_, _ = s.DB.Exec(`DROP TABLE payment_proofs`)
	_, err = s.DB.Exec(`CREATE TABLE payment_proofs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		invoice_id TEXT NOT NULL,
		room_number TEXT NOT NULL,
		method TEXT NOT NULL,
		file_path TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'PENDING_MANUAL',
		ocr_note TEXT NOT NULL DEFAULT '',
		reviewed_by TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		expires_at DATETIME NOT NULL,
		deleted_at DATETIME,
		place_slug TEXT NOT NULL DEFAULT 'tempat-1',
		FOREIGN KEY (invoice_id) REFERENCES "invoices_old"(invoice_id)
	)`)
	if err != nil {
		t.Fatalf("create broken payment_proofs: %v", err)
	}
	_ = s.Close()

	// Re-opening must auto-repair payment_proofs FK to reference invoices(invoice_id).
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer s2.Close()

	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	_ = s2.SeedRooms([]Room{{PlaceSlug: "tempat-1", RoomNumber: "tes transfer", Floor: 1, MonthlyPrice: 1500000, DueDay: 5}})
	inv, err := s2.AssignRoom("tempat-1", "tes transfer", "Budi", 5, now)
	if err != nil {
		t.Fatalf("AssignRoom: %v", err)
	}
	if _, err := s2.CreatePaymentProof(inv.InvoiceID, "tempat-1", "tes transfer", MethodBankTransfer, "2026-12/test.jpg", now.Add(24*time.Hour)); err != nil {
		t.Fatalf("CreatePaymentProof after repair failed: %v", err)
	}
}
