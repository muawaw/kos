package db

import (
	"path/filepath"
	"testing"
	"time"
)

func TestCalculateProrateFlat30(t *testing.T) {
	// 1,500,000 / 30 = 50,000/day; check-in 2026-05-05, dueDay 15 -> 10 days = 500,000.
	amt, days, daily, prorated := CalculateProrate(1500000, 15, "2026-05-05", "2026-05")
	if !prorated || days != 10 || daily != 50000 || amt != 500000 {
		t.Fatalf("got (%d, %d, %d, %v), want (500000, 10, 50000, true)", amt, days, daily, prorated)
	}
	// Next billing month returns full monthly price.
	amt2, days2, _, prorated2 := CalculateProrate(1500000, 15, "2026-05-05", "2026-06")
	if prorated2 || days2 != 30 || amt2 != 1500000 {
		t.Fatalf("next month got (%d, %d, %v), want (1500000, 30, false)", amt2, days2, prorated2)
	}
	// Check-in after dueDay wraps to next month's dueDay (2026-05-20 -> 2026-06-05 = 16 days).
	amt3, days3, _, prorated3 := CalculateProrate(1500000, 5, "2026-05-20", "2026-05")
	if !prorated3 || days3 != 16 || amt3 != 800000 {
		t.Fatalf("wrap got (%d, %d, %v), want (800000, 16, true)", amt3, days3, prorated3)
	}
}

func TestCashflowAutoInjectAndCRUD(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "kosan.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	_ = store.SeedRooms([]Room{{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 15}})
	now := time.Date(2026, 5, 5, 10, 0, 0, 0, time.FixedZone("WIB", 7*3600))
	inv, err := store.AssignRoomWithCheckIn("tempat-1", "101", "Budi", 15, "2026-05-05", now)
	if err != nil {
		t.Fatalf("AssignRoomWithCheckIn: %v", err)
	}
	if inv.AmountIDR != 500000 {
		t.Fatalf("prorated invoice amount = %d, want 500000", inv.AmountIDR)
	}

	// Paying invoice auto-injects into cashflow_entries.
	if ok, err := store.MarkInvoicePaid(inv.InvoiceID, "REF-1", now); err != nil || !ok {
		t.Fatalf("MarkInvoicePaid: ok=%v err=%v", ok, err)
	}

	// Add manual Commitment Fee (IN) and Operational Cost (OUT).
	cfInID, err := store.CreateCashflowEntry(CashflowEntry{
		EntryDate: "2026-05-06", PlaceSlug: "tempat-1", Kind: CashflowIn,
		Category: "Commitment Fee", AmountIDR: 200000, Description: "DP booking", CreatedBy: "owner",
	})
	if err != nil {
		t.Fatalf("CreateCashflowEntry IN: %v", err)
	}
	cfOutID, err := store.CreateCashflowEntry(CashflowEntry{
		EntryDate: "2026-05-07", PlaceSlug: "", Kind: CashflowOut,
		Category: "Operasional", AmountIDR: 150000, Description: "Listrik", CreatedBy: "owner",
	})
	if err != nil {
		t.Fatalf("CreateCashflowEntry OUT: %v", err)
	}

	// All-locations aggregate: IN = 500k + 200k = 700k, OUT = 150k, Net = 550k.
	allEntries, sumAll, err := store.ListCashflowEntries("", "2026-05", "")
	if err != nil {
		t.Fatalf("ListCashflowEntries all: %v", err)
	}
	if len(allEntries) != 3 || sumAll.TotalIn != 700000 || sumAll.TotalOut != 150000 || sumAll.Net != 550000 {
		t.Fatalf("all summary = %+v (len %d), want 700k/150k/550k (len 3)", sumAll, len(allEntries))
	}

	// Filtered by tempat-1: IN = 700k, OUT = 0, Net = 700k.
	p1Entries, sumP1, err := store.ListCashflowEntries("tempat-1", "2026-05", "")
	if err != nil {
		t.Fatalf("ListCashflowEntries tempat-1: %v", err)
	}
	if len(p1Entries) != 2 || sumP1.TotalIn != 700000 || sumP1.TotalOut != 0 {
		t.Fatalf("tempat-1 summary = %+v (len %d)", sumP1, len(p1Entries))
	}

	// Update & delete manual entry.
	if err := store.UpdateCashflowEntry(CashflowEntry{
		ID: cfInID, EntryDate: "2026-05-06", PlaceSlug: "tempat-1", Kind: CashflowIn,
		Category: "Commitment Fee", AmountIDR: 250000, Description: "DP updated",
	}); err != nil {
		t.Fatalf("UpdateCashflowEntry: %v", err)
	}
	if err := store.DeleteCashflowEntry(cfOutID); err != nil {
		t.Fatalf("DeleteCashflowEntry: %v", err)
	}
}
