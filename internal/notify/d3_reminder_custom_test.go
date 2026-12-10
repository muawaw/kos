package notify

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/vault"
)

// Run with: go test -v -run TestCustomD3ReminderNotification ./internal/notify/...
// Optional live WhatsApp send: set TEST_LIVE_WA_PHONE=0812... and FONNTE_TOKEN=...
func TestCustomD3ReminderNotification(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 15},
		{PlaceSlug: "tempat-1", RoomNumber: "102", Floor: 1, MonthlyPrice: 1500000, DueDay: 15},
		{PlaceSlug: "tempat-1", RoomNumber: "103", Floor: 1, MonthlyPrice: 1500000, DueDay: 20},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}

	// Simulate 12 Desember 2026 09:00 WIB -> D-3 for due_day=15.
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, wibZone)
	v := vault.NewStore(dir, "custom-d3-secret")

	phone101 := strings.TrimSpace(os.Getenv("TEST_LIVE_WA_PHONE"))
	if phone101 == "" {
		phone101 = "081234567890"
	}

	for _, tc := range []struct {
		room   string
		phone  string
		dueDay int
	}{
		{"101", phone101, 15},      // UNPAID, D-3 -> SHOULD SEND
		{"102", "081200000102", 15}, // PAID, D-3   -> SKIP
		{"103", "081200000103", 20}, // UNPAID, D-8 -> SKIP
	} {
		if err := v.AssignTenant("tempat-1", tc.room, tc.phone, tc.dueDay, now); err != nil {
			t.Fatalf("vault.AssignTenant %s: %v", tc.room, err)
		}
		if _, err := store.AssignRoom("tempat-1", tc.room, "Penghuni "+tc.room, tc.dueDay, now); err != nil {
			t.Fatalf("store.AssignRoom %s: %v", tc.room, err)
		}
	}

	inv102, err := store.GetCurrentInvoice("tempat-1", "102", now.Format("2006-01"))
	if err != nil {
		t.Fatalf("GetCurrentInvoice 102: %v", err)
	}
	if _, err := store.MarkInvoicePaid(inv102.InvoiceID, "REF-102", now); err != nil {
		t.Fatalf("MarkInvoicePaid 102: %v", err)
	}

	var mu sync.Mutex
	type captured struct{ target, message string }
	var sent []captured

	liveToken := strings.TrimSpace(os.Getenv("FONNTE_TOKEN"))
	livePhone := strings.TrimSpace(os.Getenv("TEST_LIVE_WA_PHONE"))
	var client *FonnteClient
	if liveToken != "" && livePhone != "" {
		client = NewFonnteClient(liveToken)
		t.Logf("[LIVE MODE] Sending real D-3 WhatsApp reminder to %s", livePhone)
	} else {
		client = NewFonnteClient("mock-token")
		client.BaseURL = "https://fonnte.test/send"
		client.HTTPClient = &http.Client{Transport: handlerTransport{h: func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			mu.Lock()
			sent = append(sent, captured{target: r.FormValue("target"), message: r.FormValue("message")})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":true}`))
		}}}
	}

	count1, err := RunDueD3Reminders(context.Background(), store, v, client, "kos.example.com", now)
	if err != nil {
		t.Fatalf("RunDueD3Reminders #1: %v", err)
	}
	if count1 != 1 {
		t.Fatalf("first run sent = %d, want 1", count1)
	}

	if len(sent) == 1 {
		t.Logf("\n--- Captured D-3 Reminder ---\nTarget: %s\nMessage:\n%s\n-----------------------------", sent[0].target, sent[0].message)
		for _, want := range []string{"Pengingat Tagihan Kos (H-3)", "Kamar: 101", "Desember 2026", "Rp 1.500.000", "2026-12-15", "https://kos.example.com/tempat-1/bayar/101"} {
			if !strings.Contains(sent[0].message, want) {
				t.Errorf("D-3 message missing %q", want)
			}
		}
	}

	// Second run on same day must send 0 (deduplicated via notification_logs).
	count2, err := RunDueD3Reminders(context.Background(), store, v, client, "kos.example.com", now)
	if err != nil {
		t.Fatalf("RunDueD3Reminders #2: %v", err)
	}
	if count2 != 0 {
		t.Fatalf("second run sent = %d, want 0 (dedup)", count2)
	}
	t.Logf("Deduplication check passed: run #1=%d, run #2=%d", count1, count2)
}
