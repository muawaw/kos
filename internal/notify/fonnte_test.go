package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/vault"
)

type handlerTransport struct {
	h http.HandlerFunc
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h(rec, req)
	return rec.Result(), nil
}

func TestFonnteClientSendAndErrors(t *testing.T) {
	// Empty token is a clean no-op.
	noop := NewFonnteClient("")
	if noop.Enabled() {
		t.Fatal("empty token client should not be enabled")
	}
	if err := noop.Send(context.Background(), "08123456789", "hello"); err != nil {
		t.Fatalf("noop Send returned error: %v", err)
	}

	var gotAuth, gotTarget, gotMsg string
	mode := "ok"
	c := NewFonnteClient("test-fonnte-token")
	c.BaseURL = "https://fonnte.test/send"
	c.HTTPClient = &http.Client{Transport: handlerTransport{h: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		gotAuth = r.Header.Get("Authorization")
		_ = r.ParseForm()
		gotTarget = r.FormValue("target")
		gotMsg = r.FormValue("message")

		switch mode {
		case "ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":true,"detail":"success"}`))
		case "rejected":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":false,"reason":"invalid token"}`))
		case "http500":
			http.Error(w, "upstream down", http.StatusInternalServerError)
		}
	}}}

	if err := c.Send(context.Background(), "0812-3456-7890", "Halo penghuni"); err != nil {
		t.Fatalf("Send ok failed: %v", err)
	}
	if gotAuth != "test-fonnte-token" || gotTarget != "6281234567890" || gotMsg != "Halo penghuni" {
		t.Fatalf("unexpected request: auth=%q target=%q msg=%q", gotAuth, gotTarget, gotMsg)
	}

	mode = "rejected"
	if err := c.Send(context.Background(), "081234567890", "Halo"); err == nil || !strings.Contains(err.Error(), "invalid token") {
		t.Fatalf("expected rejected error, got %v", err)
	}

	mode = "http500"
	if err := c.Send(context.Background(), "081234567890", "Halo"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected http 500 error, got %v", err)
	}
}

func TestRunDueD3RemindersAndDeduplication(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "kosan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	// Seed 4 rooms:
	// 101: occupied, due_day=10, UNPAID, has PhoneEnc -> SHOULD SEND on day 7 (D-3)
	// 102: occupied, due_day=10, PAID, has PhoneEnc -> SKIP
	// 103: occupied, due_day=12, UNPAID, has PhoneEnc -> SKIP (D-5)
	// 104: occupied, due_day=10, UNPAID, legacy (no PhoneEnc) -> SKIP gracefully
	if err := store.SeedRooms([]db.Room{
		{PlaceSlug: "tempat-1", RoomNumber: "101", Floor: 1, MonthlyPrice: 1500000, DueDay: 10},
		{PlaceSlug: "tempat-1", RoomNumber: "102", Floor: 1, MonthlyPrice: 1500000, DueDay: 10},
		{PlaceSlug: "tempat-1", RoomNumber: "103", Floor: 1, MonthlyPrice: 1500000, DueDay: 12},
		{PlaceSlug: "tempat-1", RoomNumber: "104", Floor: 1, MonthlyPrice: 1500000, DueDay: 10},
	}); err != nil {
		t.Fatalf("SeedRooms: %v", err)
	}

	now := time.Date(2026, 5, 7, 9, 0, 0, 0, wibZone)
	v := vault.NewStore(dir, "due-secret")
	for _, tc := range []struct {
		room   string
		phone  string
		dueDay int
	}{
		{"101", "081200000101", 10},
		{"102", "081200000102", 10},
		{"103", "081200000103", 12},
	} {
		if err := v.AssignTenant("tempat-1", tc.room, tc.phone, tc.dueDay, now); err != nil {
			t.Fatalf("vault.AssignTenant %s: %v", tc.room, err)
		}
		if _, err := store.AssignRoom("tempat-1", tc.room, "Penghuni "+tc.room, tc.dueDay, now); err != nil {
			t.Fatalf("store.AssignRoom %s: %v", tc.room, err)
		}
	}
	// Room 102 is already PAID.
	inv102, err := store.GetCurrentInvoice("tempat-1", "102", now.Format("2006-01"))
	if err != nil {
		t.Fatalf("GetCurrentInvoice 102: %v", err)
	}
	if _, err := store.MarkInvoicePaid(inv102.InvoiceID, "REF-102", now); err != nil {
		t.Fatalf("MarkInvoicePaid 102: %v", err)
	}
	// Room 104 occupied in SQLite but has no PhoneEnc in vault (legacy).
	if _, err := store.AssignRoom("tempat-1", "104", "Legacy Tenant", 10, now); err != nil {
		t.Fatalf("store.AssignRoom 104: %v", err)
	}

	var mu sync.Mutex
	type sentMsg struct{ target, message string }
	var sent []sentMsg

	client := NewFonnteClient("tok-due")
	client.BaseURL = "https://fonnte.test/send"
	client.HTTPClient = &http.Client{Transport: handlerTransport{h: func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		sent = append(sent, sentMsg{target: r.FormValue("target"), message: r.FormValue("message")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":true}`))
	}}}

	n1, err := RunDueD3Reminders(context.Background(), store, v, client, "kosanku.duckdns.org", now)
	if err != nil {
		t.Fatalf("RunDueD3Reminders #1: %v", err)
	}
	if n1 != 1 || len(sent) != 1 {
		t.Fatalf("sent count = (%d, %d), want 1", n1, len(sent))
	}
	if sent[0].target != "6281200000101" {
		t.Fatalf("target = %q, want 6281200000101", sent[0].target)
	}
	for _, want := range []string{"101", "Mei 2026", "Rp 1.500.000", "2026-05-10", "https://kosanku.duckdns.org/tempat-1/bayar/101"} {
		if !strings.Contains(sent[0].message, want) {
			t.Fatalf("reminder message missing %q:\n%s", want, sent[0].message)
		}
	}

	// Second run on the same day must deduplicate via notification_logs.
	n2, err := RunDueD3Reminders(context.Background(), store, v, client, "kosanku.duckdns.org", now)
	if err != nil {
		t.Fatalf("RunDueD3Reminders #2: %v", err)
	}
	if n2 != 0 || len(sent) != 1 {
		t.Fatalf("second run sent = (%d, total %d), want 0 duplicates", n2, len(sent))
	}
	_ = os.RemoveAll(dir)
}
