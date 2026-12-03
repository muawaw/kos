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
