package ocr

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Result struct {
	Matched bool
	Summary string
	RawText string
}

var amountPattern = regexp.MustCompile(`(?:rp\.?\s*)?(\d{1,3}(?:[.,]\d{3})+|\d{5,9})`)

var successKeywords = []string{
	"berhasil",
	"sukses",
	"lunas",
	"transfer berhasil",
	"pembayaran berhasil",
	"transaksi berhasil",
	"succeeded",
	"successful",
}

// VerifyTransferScreenshot runs local Tesseract OCR if available on the VPS.
// shortcut: shells out to tesseract CLI; if absent, flags proof for manual admin review.
func VerifyTransferScreenshot(ctx context.Context, imagePath string, expectedIDR int) Result {
	bin, err := exec.LookPath("tesseract")
	if err != nil {
		return Result{
			Matched: false,
			Summary: "Tesseract OCR belum terpasang di server; perlu konfirmasi manual admin.",
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	out, err := exec.CommandContext(runCtx, bin, imagePath, "stdout", "-l", "ind+eng").CombinedOutput()
	if err != nil {
		// Fallback to default English model if Indonesian tessdata is not installed.
		out, err = exec.CommandContext(runCtx, bin, imagePath, "stdout").CombinedOutput()
		if err != nil {
			return Result{
				Matched: false,
				Summary: "OCR gagal membaca gambar; perlu konfirmasi manual admin.",
			}
		}
	}

	return EvaluateText(string(out), expectedIDR)
}

// EvaluateText checks extracted OCR text for the exact Rupiah amount and a success marker.
func EvaluateText(text string, expectedIDR int) Result {
	lower := strings.ToLower(text)
	hasKeyword := false
	for _, kw := range successKeywords {
		if strings.Contains(lower, kw) {
			hasKeyword = true
			break
		}
	}

	foundAmount := false
	for _, m := range amountPattern.FindAllStringSubmatch(lower, -1) {
		if len(m) < 2 {
			continue
		}
		digits := strings.ReplaceAll(strings.ReplaceAll(m[1], ".", ""), ",", "")
		if val, err := strconv.Atoi(digits); err == nil && val == expectedIDR {
			foundAmount = true
			break
		}
	}

	if hasKeyword && foundAmount {
		return Result{
			Matched: true,
			Summary: fmt.Sprintf("OCR cocok: nominal Rp %d dan status berhasil terbaca.", expectedIDR),
			RawText: trimSummary(text, 400),
		}
	}
	if !foundAmount && !hasKeyword {
		return Result{
			Matched: false,
			Summary: "OCR tidak menemukan nominal maupun status berhasil; perlu cek manual.",
			RawText: trimSummary(text, 400),
		}
	}
	if !foundAmount {
		return Result{
			Matched: false,
			Summary: fmt.Sprintf("OCR menemukan status berhasil, tetapi nominal Rp %d tidak cocok; perlu cek manual.", expectedIDR),
			RawText: trimSummary(text, 400),
		}
	}
	return Result{
		Matched: false,
		Summary: "OCR menemukan nominal, tetapi status berhasil tidak terbaca; perlu cek manual.",
		RawText: trimSummary(text, 400),
	}
}

func trimSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
