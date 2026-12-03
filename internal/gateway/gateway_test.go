package gateway

import (
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
)

func TestMidtransWebhookVerification(t *testing.T) {
	serverKey := "SB-Mid-server-test"
	m := NewMidtrans(serverKey, false)

	orderID := "INV-202612-104-A9F2"
	statusCode := "200"
	gross := "1500000.00"
	sum := sha512.Sum512([]byte(orderID + statusCode + gross + serverKey))
	sig := hex.EncodeToString(sum[:])

	body := []byte(fmt.Sprintf(`{
		"order_id": %q,
		"status_code": %q,
		"gross_amount": %q,
		"signature_key": %q,
		"transaction_status": "settlement",
		"transaction_id": "tx-123",
		"settlement_time": "2026-12-02 10:15:00"
	}`, orderID, statusCode, gross, sig))

	ev, err := m.ParseWebhook(http.Header{}, body)
	if err != nil {
		t.Fatalf("ParseWebhook valid: %v", err)
	}
	if !ev.Paid || ev.InvoiceID != orderID {
		t.Fatalf("unexpected event: %+v", ev)
	}

	badBody := []byte(`{"order_id":"INV-1","status_code":"200","gross_amount":"1500000.00","signature_key":"bad","transaction_status":"settlement"}`)
	if _, err := m.ParseWebhook(http.Header{}, badBody); err == nil {
		t.Fatal("expected error for invalid midtrans signature")
	}
}

func TestXenditWebhookVerification(t *testing.T) {
	x := NewXendit("xnd_test", "verify-tok-123", "")
	h := http.Header{}
	h.Set("x-callback-token", "verify-tok-123")
	body := []byte(`{"event":"qr.payment","data":{"id":"qr_1","reference_id":"INV-202612-101-ABCD","status":"SUCCEEDED","updated":"2026-12-03T10:00:00Z"}}`)

	ev, err := x.ParseWebhook(h, body)
	if err != nil {
		t.Fatalf("ParseWebhook valid: %v", err)
	}
	if !ev.Paid || ev.InvoiceID != "INV-202612-101-ABCD" {
		t.Fatalf("unexpected event: %+v", ev)
	}

	h.Set("x-callback-token", "wrong")
	if _, err := x.ParseWebhook(h, body); err == nil {
		t.Fatal("expected error for invalid xendit callback token")
	}
}
