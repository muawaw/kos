package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/muawaw/kos/internal/db"
)

const kwitansiTTL = 7 * 24 * time.Hour

func (s *Server) signKwitansi(invoiceID string, exp int64) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("kwitansi:" + invoiceID + ":" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyKwitansiSig(invoiceID string, exp int64, sigHex string) bool {
	if invoiceID == "" || exp <= 0 || sigHex == "" {
		return false
	}
	if s.now().Unix() > exp {
		return false
	}
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("kwitansi:" + invoiceID + ":" + strconv.FormatInt(exp, 10)))
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

func isDevPlaceholderDomain(raw string) bool {
	d := strings.TrimSpace(raw)
	if d == "" {
		return true
	}
	if !strings.Contains(d, "://") {
		d = "http://" + d
	}
	u, err := url.Parse(d)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "example.com" || strings.HasSuffix(h, ".example.com")
}

// PublicBaseURL returns the externally reachable base URL for outbound links.
// In dev mode, placeholder/loopback domains resolve to the machine's LAN IPv4 so phones on the same Wi-Fi can open them.
func (s *Server) PublicBaseURL() string {
	d := strings.TrimRight(strings.TrimSpace(s.domain), "/")
	if !s.secureCookie && s.listenAddr != "" && isDevPlaceholderDomain(d) {
		if lanIP := detectLANIPv4(); lanIP != "" {
			_, port, err := net.SplitHostPort(s.listenAddr)
			if err != nil || port == "" {
				port = "8080"
			}
			return "http://" + net.JoinHostPort(lanIP, port)
		}
	}
	if d == "" {
		return ""
	}
	if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
		d = "https://" + d
	}
	return d
}

// kwitansiWatermarkCode returns a deterministic, zero-PII 8-hex HMAC tag ("XXXX-XXXX") bound to the paid receipt.
func (s *Server) kwitansiWatermarkCode(invoiceID string, paidAt time.Time) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte("kwitansi-wm:" + invoiceID + ":" + strconv.FormatInt(paidAt.UTC().Unix(), 10)))
	sum := strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
	return sum[:4] + "-" + sum[4:8]
}

func (s *Server) buildKwitansiURL(invoiceID string) string {
	base := s.PublicBaseURL()
	id := strings.TrimSpace(invoiceID)
	if base == "" || id == "" {
		return ""
	}
	exp := s.now().Add(kwitansiTTL).Unix()
	sig := s.signKwitansi(id, exp)
	return fmt.Sprintf("%s/kwitansi/%s?exp=%d&sig=%s", base, url.PathEscape(id), exp, sig)
}

func formatPeriodIndo(period string) string {
	parts := strings.Split(period, "-")
	if len(parts) != 2 {
		return period
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 1 || m > 12 {
		return period
	}
	return indoMonths[m-1] + " " + parts[0]
}

func (s *Server) handleKwitansiPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")

	invoiceID := strings.TrimSpace(r.PathValue("invoice_id"))
	expStr := strings.TrimSpace(r.URL.Query().Get("exp"))
	sig := strings.TrimSpace(r.URL.Query().Get("sig"))
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || !s.verifyKwitansiSig(invoiceID, exp, sig) {
		s.render(w, http.StatusForbidden, "kwitansi.html", map[string]any{
			"Title":   "Kwitansi Tidak Valid",
			"Invalid": true,
		})
		return
	}

	receipt, err := s.db.GetPaidReceipt(invoiceID)
	if err != nil {
		http.Error(w, "Gagal memuat kwitansi.", http.StatusInternalServerError)
		return
	}
	if receipt == nil {
		s.render(w, http.StatusNotFound, "kwitansi.html", map[string]any{
			"Title":   "Kwitansi Tidak Valid",
			"Invalid": true,
		})
		return
	}

	s.render(w, http.StatusOK, "kwitansi.html", map[string]any{
		"Title":         "Kwitansi " + receipt.InvoiceID,
		"Invalid":       false,
		"Receipt":       receipt,
		"PeriodLabel":   formatPeriodIndo(receipt.BillingPeriod),
		"WatermarkCode": s.kwitansiWatermarkCode(receipt.InvoiceID, receipt.PaidAt),
	})
}

func (s *Server) handleAdminInvoiceCheck(w http.ResponseWriter, r *http.Request) {
	u, ok := s.authenticatedUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Silakan login dulu."})
		return
	}
	if !u.HasPermission(db.PermPaymentVerify) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Akun ini tidak punya izin cek invoice."})
		return
	}

	invoiceID := strings.TrimSpace(r.URL.Query().Get("invoice_id"))
	if invoiceID == "" {
		writeJSON(w, http.StatusOK, map[string]bool{"match": false})
		return
	}

	placeScope := ""
	if !u.IsSuperAdmin() && strings.TrimSpace(u.PlaceSlug) != "" {
		placeScope = strings.TrimSpace(u.PlaceSlug)
	}
	matched, err := s.db.CheckPaidInvoice(invoiceID, placeScope)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Gagal mengecek nomor invoice."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"match": matched})
}
