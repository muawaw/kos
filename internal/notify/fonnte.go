package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/vault"
)

const (
	defaultFonnteURL = "https://api.fonnte.com/send"
	sendTimeout      = 10 * time.Second
)

var wibZone = time.FixedZone("WIB", 7*3600)

var indoMonths = [12]string{
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

// FonnteClient sends WhatsApp messages through Fonnte's HTTP API using only the Go standard library.
type FonnteClient struct {
	Token      string
	BaseURL    string
	HTTPClient *http.Client
}

func NewFonnteClient(token string) *FonnteClient {
	return &FonnteClient{
		Token:      strings.TrimSpace(token),
		BaseURL:    defaultFonnteURL,
		HTTPClient: &http.Client{Timeout: sendTimeout},
	}
}

func (c *FonnteClient) Enabled() bool {
	return c != nil && c.Token != ""
}

// Send posts a WhatsApp message to Fonnte synchronously with a 10s timeout.
// No-op when FONNTE_TOKEN is empty.
func (c *FonnteClient) Send(ctx context.Context, targetPhone, message string) error {
	if !c.Enabled() {
		return nil
	}
	target, err := vault.NormalizePhone(targetPhone)
	if err != nil {
		return fmt.Errorf("invalid target phone: %w", err)
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("message is empty")
	}

	reqCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	form := url.Values{}
	form.Set("target", target)
	form.Set("message", message)

	endpoint := c.BaseURL
	if endpoint == "" {
		endpoint = defaultFonnteURL
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.Token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: sendTimeout}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("fonnte http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Status bool   `json:"status"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && !parsed.Status {
		if parsed.Reason != "" {
			return fmt.Errorf("fonnte rejected: %s", parsed.Reason)
		}
		return errors.New("fonnte returned status=false")
	}
	return nil
}

// SendAsync dispatches a WhatsApp message in a background goroutine with a 10s timeout.
func (c *FonnteClient) SendAsync(targetPhone, message string, onDone func(error)) {
	c.SendAsyncDelayed(targetPhone, message, 0, onDone)
}

// SendAsyncDelayed dispatches a WhatsApp message after delay (0 = immediate).
func (c *FonnteClient) SendAsyncDelayed(targetPhone, message string, delay time.Duration, onDone func(error)) {
	if !c.Enabled() {
		return
	}
	run := func() {
		err := c.Send(context.Background(), targetPhone, message)
		if err != nil {
			log.Printf("fonnte send failed: %v", err)
		}
		if onDone != nil {
			onDone(err)
		}
	}
	if delay > 0 {
		time.AfterFunc(delay, run)
		return
	}
	go run()
}

// FormatDueD3Message builds the D-3 payment reminder text.
func FormatDueD3Message(placeName, roomNumber, period string, amountIDR int, dueDate, payURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Pengingat Tagihan Kos (H-3)\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	fmt.Fprintf(&b, "Periode: %s\n", formatPeriodID(period))
	fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	fmt.Fprintf(&b, "Jatuh Tempo: %s\n", dueDate)
	if payURL != "" {
		fmt.Fprintf(&b, "\nBayar di sini:\n%s\n", payURL)
	}
	b.WriteString("\nTerima kasih.")
	return b.String()
}

// FormatPaidReceiptMessage builds the payment success receipt text.
func FormatPaidReceiptMessage(placeName, roomNumber, period string, amountIDR int, method string, paidAt time.Time, invoiceID, kwitansiURL string) string {
	paidWIB := paidAt.In(wibZone)
	paidStr := fmt.Sprintf("%02d %s %d, %02d:%02d WIB",
		paidWIB.Day(), indoMonths[paidWIB.Month()-1], paidWIB.Year(), paidWIB.Hour(), paidWIB.Minute())
	var b strings.Builder
	fmt.Fprintf(&b, "Kwitansi Pembayaran Kos (LUNAS)\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	fmt.Fprintf(&b, "Periode: %s\n", formatPeriodID(period))
	fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	fmt.Fprintf(&b, "Metode: %s\n", method)
	fmt.Fprintf(&b, "Waktu Bayar: %s\n", paidStr)
	fmt.Fprintf(&b, "No. Invoice: %s\n", invoiceID)
	if strings.TrimSpace(kwitansiURL) != "" {
		fmt.Fprintf(&b, "\nKwitansi PDF (berlaku 7 hari):\n%s\n", strings.TrimSpace(kwitansiURL))
	}
	b.WriteString("\nTerima kasih atas pembayarannya.")
	return b.String()
}

// FormatPaymentRejectedMessage builds the WhatsApp notice sent when an admin rejects a payment proof.
func FormatPaymentRejectedMessage(placeName, roomNumber, period string, amountIDR int, method, reason, payURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Bukti Pembayaran Kos Ditolak\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	if period != "" {
		fmt.Fprintf(&b, "Periode: %s\n", formatPeriodID(period))
	}
	if amountIDR > 0 {
		fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	}
	fmt.Fprintf(&b, "Metode: %s\n", method)
	if strings.TrimSpace(reason) != "" {
		fmt.Fprintf(&b, "Catatan: %s\n", strings.TrimSpace(reason))
	}
	if payURL != "" {
		fmt.Fprintf(&b, "\nSilakan unggah ulang bukti di sini:\n%s\n", payURL)
	}
	b.WriteString("\nHubungi pengurus kos jika ada kendala.")
	return b.String()
}

// FormatAdminPendingProofMessage alerts admins when a payment proof needs manual verification.
func FormatAdminPendingProofMessage(placeName, roomNumber, tenantName string, amountIDR int, method, note, verifyURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Pembayaran Menunggu Verifikasi\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	if tenantName != "" {
		fmt.Fprintf(&b, "Kamar: %s (%s)\n", roomNumber, tenantName)
	} else {
		fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	}
	if amountIDR > 0 {
		fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	}
	fmt.Fprintf(&b, "Metode: %s\n", method)
	if strings.TrimSpace(note) != "" {
		fmt.Fprintf(&b, "Info: %s\n", strings.TrimSpace(note))
	}
	if verifyURL != "" {
		fmt.Fprintf(&b, "\nCek & verifikasi di sini:\n%s", verifyURL)
	}
	return b.String()
}

// FormatAdminPaidMessage alerts admins immediately when a payment transaction succeeds.
func FormatAdminPaidMessage(placeName, roomNumber, tenantName, period string, amountIDR int, method string, paidAt time.Time, invoiceID string) string {
	paidWIB := paidAt.In(wibZone)
	paidStr := fmt.Sprintf("%02d %s %d, %02d:%02d WIB",
		paidWIB.Day(), indoMonths[paidWIB.Month()-1], paidWIB.Year(), paidWIB.Hour(), paidWIB.Minute())
	var b strings.Builder
	fmt.Fprintf(&b, "Notifikasi Pembayaran Masuk (LUNAS)\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	if tenantName != "" {
		fmt.Fprintf(&b, "Kamar: %s (%s)\n", roomNumber, tenantName)
	} else {
		fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	}
	fmt.Fprintf(&b, "Periode: %s\n", formatPeriodID(period))
	fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	fmt.Fprintf(&b, "Metode: %s\n", method)
	fmt.Fprintf(&b, "Waktu Bayar: %s\n", paidStr)
	fmt.Fprintf(&b, "No. Invoice: %s\n", invoiceID)
	b.WriteString("\nSilakan cek mutasi rekening bank untuk memastikan dana masuk.")
	return b.String()
}

// FormatAdminRejectedMessage alerts admins when a payment proof is rejected or fails verification.
func FormatAdminRejectedMessage(placeName, roomNumber, tenantName, period string, amountIDR int, method, reason, verifyURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Notifikasi Pembayaran Ditolak / Gagal\n\n")
	fmt.Fprintf(&b, "Lokasi: %s\n", placeName)
	if tenantName != "" {
		fmt.Fprintf(&b, "Kamar: %s (%s)\n", roomNumber, tenantName)
	} else {
		fmt.Fprintf(&b, "Kamar: %s\n", roomNumber)
	}
	if period != "" {
		fmt.Fprintf(&b, "Periode: %s\n", formatPeriodID(period))
	}
	if amountIDR > 0 {
		fmt.Fprintf(&b, "Nominal: %s\n", formatIDR(amountIDR))
	}
	fmt.Fprintf(&b, "Metode: %s\n", method)
	if strings.TrimSpace(reason) != "" {
		fmt.Fprintf(&b, "Catatan: %s\n", strings.TrimSpace(reason))
	}
	if verifyURL != "" {
		fmt.Fprintf(&b, "\nDetail verifikasi:\n%s", verifyURL)
	}
	return b.String()
}

// RunDueD3Reminders scans occupied rooms with UNPAID current-month invoices where daysUntilDue == 3
// and sends deduplicated WhatsApp reminders via Fonnte.
func RunDueD3Reminders(ctx context.Context, store *db.Store, v *vault.Store, client *FonnteClient, domain string, now time.Time) (int, error) {
	if client == nil || !client.Enabled() {
		return 0, nil
	}
	nowWIB := now.In(wibZone)
	period := nowWIB.Format("2006-01")
	today := time.Date(nowWIB.Year(), nowWIB.Month(), nowWIB.Day(), 0, 0, 0, 0, time.UTC)

	places, err := store.ListPlaces()
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, place := range places {
		rooms, err := store.ListRoomStatuses(place.Slug, period)
		if err != nil {
			log.Printf("due reminder scan place=%s error: %v", place.Slug, err)
			continue
		}
		for _, r := range rooms {
			if !r.IsOccupied || r.InvoiceStatus == "PAID" {
				continue
			}
			dueDateStr := fmt.Sprintf("%s-%02d", period, r.DueDay)
			dueDayTime, err := time.Parse("2006-01-02", dueDateStr)
			if err != nil {
				continue
			}
			daysUntilDue := int(dueDayTime.Sub(today).Hours() / 24)
			if daysUntilDue != 3 {
				continue
			}
			phone, err := v.GetTenantPhone(place.Slug, r.RoomNumber)
			if err != nil || phone == "" {
				continue
			}
			inv, err := store.GetOrCreateInvoice(&r.Room, nowWIB)
			if err != nil || inv == nil || inv.Status != "UNPAID" {
				continue
			}
			claimed, err := store.ClaimNotification(inv.InvoiceID, db.NotifKindDueD3, nowWIB)
			if err != nil || !claimed {
				continue
			}
			payURL := BuildPayURL(domain, place.Slug, r.RoomNumber)
			msg := FormatDueD3Message(place.Name, r.RoomNumber, inv.BillingPeriod, inv.AmountIDR, inv.DueDate, payURL)
			if err := client.Send(ctx, phone, msg); err != nil {
				log.Printf("due reminder send failed invoice=%s: %v", inv.InvoiceID, err)
				_ = store.ReleaseNotification(inv.InvoiceID, db.NotifKindDueD3)
				continue
			}
			sent++
		}
	}
	return sent, nil
}

func BuildPayURL(domain, placeSlug, roomNumber string) string {
	d := strings.TrimRight(strings.TrimSpace(domain), "/")
	if d == "" {
		return ""
	}
	if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
		d = "https://" + d
	}
	return fmt.Sprintf("%s/%s/bayar/%s", d, placeSlug, roomNumber)
}

func formatPeriodID(period string) string {
	t, err := time.Parse("2006-01", period)
	if err != nil {
		return period
	}
	return fmt.Sprintf("%s %d", indoMonths[t.Month()-1], t.Year())
}

func formatIDR(n int) string {
	if n < 0 {
		return "-Rp " + formatIDR(-n)[3:]
	}
	s := fmt.Sprintf("%d", n)
	var out []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, '.')
		}
		out = append(out, byte(c))
	}
	return "Rp " + string(out)
}
