package gateway

import (
	"bytes"
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var wibLoc = time.FixedZone("WIB", 7*3600)

type Midtrans struct {
	serverKey string
	baseURL   string
	client    *http.Client
}

func NewMidtrans(serverKey string, isProduction bool) *Midtrans {
	base := "https://api.sandbox.midtrans.com"
	if isProduction {
		base = "https://api.midtrans.com"
	}
	return &Midtrans{
		serverKey: strings.TrimSpace(serverKey),
		baseURL:   base,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (m *Midtrans) Name() string { return "midtrans" }

type midtransChargeReq struct {
	PaymentType        string `json:"payment_type"`
	TransactionDetails struct {
		OrderID     string `json:"order_id"`
		GrossAmount int    `json:"gross_amount"`
	} `json:"transaction_details"`
	QRIS struct {
		Acquirer string `json:"acquirer"`
	} `json:"qris"`
	CustomExpiry struct {
		ExpiryDuration int    `json:"expiry_duration"`
		Unit           string `json:"unit"`
	} `json:"custom_expiry"`
}

type midtransAction struct {
	Name   string `json:"name"`
	Method string `json:"method"`
	URL    string `json:"url"`
}

type midtransChargeResp struct {
	StatusCode    string           `json:"status_code"`
	StatusMessage string           `json:"status_message"`
	TransactionID string           `json:"transaction_id"`
	QRString      string           `json:"qr_string"`
	ExpiryTime    string           `json:"expiry_time"`
	Actions       []midtransAction `json:"actions"`
}

func (m *Midtrans) CreateQRIS(ctx context.Context, invoiceID string, amountIDR int) (*QRISResult, error) {
	if m.serverKey == "" || strings.Contains(m.serverKey, "xxxx") {
		return nil, errors.New("MIDTRANS_SERVER_KEY di .env masih placeholder; isi Sandbox Server Key asli dari dashboard.sandbox.midtrans.com")
	}

	var payload midtransChargeReq
	payload.PaymentType = "qris"
	payload.TransactionDetails.OrderID = invoiceID
	payload.TransactionDetails.GrossAmount = amountIDR
	payload.QRIS.Acquirer = "gopay"
	payload.CustomExpiry.ExpiryDuration = 30
	payload.CustomExpiry.Unit = "minute"

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/v2/charge", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(m.serverKey + ":"))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("midtrans charge HTTP %d: %s", resp.StatusCode, string(body))
	}

	var parsed midtransChargeResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if parsed.StatusCode != "" && !strings.HasPrefix(parsed.StatusCode, "2") {
		return nil, fmt.Errorf("midtrans status %s: %s", parsed.StatusCode, parsed.StatusMessage)
	}

	var qrImgURL string
	for _, act := range parsed.Actions {
		if act.Name == "generate-qr-code" || act.Name == "generate-qr-code-v2" {
			qrImgURL = act.URL
			break
		}
	}
	if parsed.QRString == "" && qrImgURL == "" {
		return nil, fmt.Errorf("midtrans tidak mengembalikan qr_string: %s", parsed.StatusMessage)
	}

	// Midtrans returns expiry_time in Asia/Jakarta (WIB, UTC+7).
	exp := time.Now().Add(30 * time.Minute)
	if parsed.ExpiryTime != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", parsed.ExpiryTime, wibLoc); err == nil {
			exp = t.UTC()
		}
	}
	return &QRISResult{
		QRISString:   parsed.QRString,
		QRImageURL:   qrImgURL,
		GatewayRefID: parsed.TransactionID,
		ExpiresAt:    exp,
	}, nil
}

// CheckStatus queries Midtrans GET /v2/{order_id}/status so localhost sandbox testing auto-settles without webhooks.
func (m *Midtrans) CheckStatus(ctx context.Context, orderID string) (*WebhookEvent, error) {
	if m.serverKey == "" || strings.Contains(m.serverKey, "xxxx") || orderID == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/v2/"+url.PathEscape(orderID)+"/status", nil)
	if err != nil {
		return nil, err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(m.serverKey + ":"))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Accept", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, nil
	}

	var p midtransWebhookPayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&p); err != nil {
		return nil, err
	}
	paid := p.TransactionStatus == "settlement" || p.TransactionStatus == "capture"
	paidAt := time.Now()
	if p.SettlementTime != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", p.SettlementTime, wibLoc); err == nil {
			paidAt = t
		}
	}
	return &WebhookEvent{
		InvoiceID:    p.OrderID,
		GatewayRefID: p.TransactionID,
		Paid:         paid,
		PaidAt:       paidAt,
	}, nil
}

type midtransWebhookPayload struct {
	OrderID           string `json:"order_id"`
	StatusCode        string `json:"status_code"`
	GrossAmount       string `json:"gross_amount"`
	SignatureKey      string `json:"signature_key"`
	TransactionStatus string `json:"transaction_status"`
	TransactionID     string `json:"transaction_id"`
	SettlementTime    string `json:"settlement_time"`
}

func (m *Midtrans) ParseWebhook(_ http.Header, body []byte) (*WebhookEvent, error) {
	var p midtransWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	if p.OrderID == "" || p.SignatureKey == "" {
		return nil, errors.New("missing order_id or signature_key")
	}
	expected := sha512.Sum512([]byte(p.OrderID + p.StatusCode + p.GrossAmount + m.serverKey))
	expectedHex := hex.EncodeToString(expected[:])
	if subtle.ConstantTimeCompare([]byte(expectedHex), []byte(p.SignatureKey)) != 1 {
		return nil, errors.New("invalid midtrans webhook signature")
	}

	paid := p.TransactionStatus == "settlement" || p.TransactionStatus == "capture"
	paidAt := time.Now()
	if p.SettlementTime != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", p.SettlementTime, wibLoc); err == nil {
			paidAt = t
		}
	}
	return &WebhookEvent{
		InvoiceID:    p.OrderID,
		GatewayRefID: p.TransactionID,
		Paid:         paid,
		PaidAt:       paidAt,
	}, nil
}
