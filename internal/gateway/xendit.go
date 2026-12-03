package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Xendit struct {
	secretKey    string
	webhookToken string
	callbackURL  string
	baseURL      string
	client       *http.Client
}

func NewXendit(secretKey, webhookToken, callbackURL string) *Xendit {
	return &Xendit{
		secretKey:    secretKey,
		webhookToken: webhookToken,
		callbackURL:  callbackURL,
		baseURL:      "https://api.xendit.co",
		client:       &http.Client{Timeout: 15 * time.Second},
	}
}

func (x *Xendit) Name() string { return "xendit" }

func (x *Xendit) CheckStatus(_ context.Context, _ string) (*WebhookEvent, error) {
	return nil, nil
}

type xenditQRReq struct {
	ReferenceID string `json:"reference_id"`
	Type        string `json:"type"`
	Currency    string `json:"currency"`
	Amount      int    `json:"amount"`
	ExpiresAt   string `json:"expires_at"`
	CallbackURL string `json:"callback_url,omitempty"`
}

type xenditQRResp struct {
	ID        string `json:"id"`
	QRString  string `json:"qr_string"`
	ExpiresAt string `json:"expires_at"`
}

func (x *Xendit) CreateQRIS(ctx context.Context, invoiceID string, amountIDR int) (*QRISResult, error) {
	exp := time.Now().UTC().Add(30 * time.Minute)
	payload := xenditQRReq{
		ReferenceID: invoiceID,
		Type:        "DYNAMIC",
		Currency:    "IDR",
		Amount:      amountIDR,
		ExpiresAt:   exp.Format(time.RFC3339),
		CallbackURL: x.callbackURL,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.baseURL+"/qr_codes", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(x.secretKey + ":"))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("api-version", "2022-07-31")
	req.Header.Set("Content-Type", "application/json")

	resp, err := x.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("xendit qr_codes HTTP %d: %s", resp.StatusCode, string(body))
	}

	var parsed xenditQRResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if parsed.QRString == "" {
		return nil, errors.New("xendit response missing qr_string")
	}
	if parsed.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, parsed.ExpiresAt); err == nil {
			exp = t
		}
	}
	return &QRISResult{
		QRISString:   parsed.QRString,
		GatewayRefID: parsed.ID,
		ExpiresAt:    exp,
	}, nil
}

type xenditWebhookPayload struct {
	Event string `json:"event"`
	Data  struct {
		ID          string `json:"id"`
		ReferenceID string `json:"reference_id"`
		Status      string `json:"status"`
		Updated     string `json:"updated"`
	} `json:"data"`
}

func (x *Xendit) ParseWebhook(headers http.Header, body []byte) (*WebhookEvent, error) {
	if x.webhookToken == "" {
		return nil, errors.New("XENDIT_WEBHOOK_TOKEN is not configured")
	}
	got := headers.Get("x-callback-token")
	if subtle.ConstantTimeCompare([]byte(got), []byte(x.webhookToken)) != 1 {
		return nil, errors.New("invalid xendit callback token")
	}
	var p xenditWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	if p.Data.ReferenceID == "" {
		return nil, errors.New("missing data.reference_id")
	}
	paid := p.Event == "qr.payment" && p.Data.Status == "SUCCEEDED"
	paidAt := time.Now()
	if p.Data.Updated != "" {
		if t, err := time.Parse(time.RFC3339, p.Data.Updated); err == nil {
			paidAt = t
		}
	}
	return &WebhookEvent{
		InvoiceID:    p.Data.ReferenceID,
		GatewayRefID: p.Data.ID,
		Paid:         paid,
		PaidAt:       paidAt,
	}, nil
}
