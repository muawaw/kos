package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

type QRISResult struct {
	QRISString   string
	QRImageURL   string // Optional gateway-hosted QR PNG URL (e.g. Midtrans actions[generate-qr-code])
	GatewayRefID string
	ExpiresAt    time.Time
}

type WebhookEvent struct {
	InvoiceID    string
	GatewayRefID string
	Paid         bool
	PaidAt       time.Time
}

type PaymentGateway interface {
	Name() string
	CreateQRIS(ctx context.Context, invoiceID string, amountIDR int) (*QRISResult, error)
	ParseWebhook(headers http.Header, body []byte) (*WebhookEvent, error)
	CheckStatus(ctx context.Context, orderID string) (*WebhookEvent, error)
}

type Config struct {
	Provider            string // "midtrans" or "xendit"
	IsProduction        bool
	MidtransServerKey   string
	XenditSecretKey     string
	XenditWebhookToken  string
	WebhookCallbackURL  string
}

func New(cfg Config) (PaymentGateway, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "midtrans", "":
		if cfg.MidtransServerKey == "" {
			return nil, errors.New("MIDTRANS_SERVER_KEY is required when PAYMENT_PROVIDER=midtrans")
		}
		return NewMidtrans(cfg.MidtransServerKey, cfg.IsProduction), nil
	case "xendit":
		if cfg.XenditSecretKey == "" {
			return nil, errors.New("XENDIT_SECRET_KEY is required when PAYMENT_PROVIDER=xendit")
		}
		return NewXendit(cfg.XenditSecretKey, cfg.XenditWebhookToken, cfg.WebhookCallbackURL), nil
	default:
		return nil, errors.New("PAYMENT_PROVIDER must be 'midtrans' or 'xendit'")
	}
}
