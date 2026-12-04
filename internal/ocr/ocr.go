package ocr

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Decision string

const (
	DecisionApprove Decision = "APPROVE"
	DecisionManual  Decision = "MANUAL"
	DecisionReject  Decision = "REJECT"
)

type ExpectedTransfer struct {
	AmountIDR     int
	BankName      string
	AccountNumber string
	AccountHolder string
	UploadTime    time.Time
}

type Result struct {
	Matched    bool
	AutoReject bool
	Decision   Decision
	Summary    string
	RawText    string
}

const maxReceiptAge = 24 * time.Hour

var (
	wibZone       = time.FixedZone("WIB", 7*3600)
	amountPattern = regexp.MustCompile(`(?:rp\.?\s*)?(\d{1,3}(?:[.,]\d{3})+|\d{5,9})`)
	refIDPattern  = regexp.MustCompile(`(?i)(?:no\.?\s*ref(?:erensi)?|nomor\s+referensi|id\s*transaksi|kode\s*referensi|ref\s*id|rrn|no\.?\s*transaksi)\s*[:#]?\s*[a-z0-9-]{6,}`)

	// Common Indonesian bank transfer receipt timestamps (BCA, Mandiri, BNI, BRI, SeaBank, e-wallets).
	reYMDTime   = regexp.MustCompile(`(\d{4})[-/](\d{1,2})[-/](\d{1,2})[T\s,]+(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?`)
	reDMYTime   = regexp.MustCompile(`(\d{1,2})[-/](\d{1,2})[-/](\d{4})[\s,]+(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?`)
	reDMonYTime = regexp.MustCompile(`(\d{1,2})\s+([a-z]{3,9})\s+(\d{4})(?:[\s,]+(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?)?`)
	reDMTime    = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})\s+(\d{1,2}):(\d{2})(?::(\d{2}))?\b`)
	reDMYDate   = regexp.MustCompile(`\b(\d{1,2})[-/](\d{1,2})[-/](\d{4})\b`)
	reYMDDate   = regexp.MustCompile(`\b(\d{4})[-/](\d{1,2})[-/](\d{1,2})\b`)
)

var monthNames = map[string]time.Month{
	"jan": time.January, "januari": time.January, "january": time.January,
	"feb": time.February, "februari": time.February, "february": time.February,
	"mar": time.March, "maret": time.March, "march": time.March,
	"apr": time.April, "april": time.April,
	"mei": time.May, "may": time.May,
	"jun": time.June, "juni": time.June, "june": time.June,
	"jul": time.July, "juli": time.July, "july": time.July,
	"agu": time.August, "agt": time.August, "aug": time.August, "agustus": time.August, "august": time.August,
	"sep": time.September, "sept": time.September, "september": time.September,
	"okt": time.October, "oct": time.October, "oktober": time.October, "october": time.October,
	"nov": time.November, "november": time.November,
	"des": time.December, "dec": time.December, "desember": time.December, "december": time.December,
}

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

// Known Indonesian bank and e-wallet receipt header markers to reject plain-text spoofs.
var receiptAppMarkers = []string{
	"m-transfer", "mybca", "bca mobile", "klikbca",
	"livin", "brimo", "bni mobile", "wondr", "bsi mobile",
	"seabank", "bank jago", "blu by bca", "octo mobile", "cimb niaga",
	"permata", "danamon", "jenius", "flip", "bank mandiri", "bank bri", "bank bni", "bank bca",
	"gopay", "ovo", "dana", "shopeepay", "linkaja",
	"bi-fast", "bifast", "transfer antar bank", "transfer sesama", "kirim uang",
}

var receiptFieldLabels = []string{
	"penerima", "rekening tujuan", "ke rekening", "tujuan",
	"pengirim", "sumber dana", "dari rekening",
	"nominal", "jumlah transfer", "total transaksi", "total bayar",
	"biaya admin", "biaya transaksi", "metode transfer", "jenis transaksi",
	"status transaksi", "detail transaksi", "bukti transaksi",
}

var bankAliases = map[string][]string{
	"bca":       {"bca", "bank central asia", "m-transfer", "mybca"},
	"mandiri":   {"mandiri", "bank mandiri", "livin"},
	"bni":       {"bni", "bank negara indonesia", "wondr"},
	"bri":       {"bri", "bank rakyat indonesia", "brimo"},
	"bsi":       {"bsi", "bank syariah indonesia"},
	"seabank":   {"seabank", "sea bank"},
	"jago":      {"jago", "bank jago"},
	"cimb":      {"cimb", "cimb niaga", "octo"},
	"permata":   {"permata", "bank permata"},
	"danamon":   {"danamon", "bank danamon"},
	"blu":       {"blu", "bca digital"},
	"gopay":     {"gopay"},
	"ovo":       {"ovo"},
	"dana":      {"dana"},
	"shopeepay": {"shopeepay"},
}

func findTesseract() (string, error) {
	if bin, err := exec.LookPath("tesseract"); err == nil {
		return bin, nil
	}
	for _, candidate := range []string{
		`C:\Program Files\Tesseract-OCR\tesseract.exe`,
		`C:\Program Files (x86)\Tesseract-OCR\tesseract.exe`,
	} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

// VerifyTransferScreenshot runs local Tesseract OCR if available on the server.
// shortcut: shells out to tesseract CLI; if absent, flags proof for manual admin review.
func VerifyTransferScreenshot(ctx context.Context, imagePath string, exp ExpectedTransfer) Result {
	bin, err := findTesseract()
	if err != nil {
		return Result{
			Decision: DecisionManual,
			Summary:  "Tesseract OCR belum terpasang di server; perlu konfirmasi manual admin.",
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
				Decision: DecisionManual,
				Summary:  "OCR gagal membaca gambar; perlu konfirmasi manual admin.",
			}
		}
	}

	return EvaluateText(string(out), exp)
}

// EvaluateText strictly validates destination (bank, account, holder), receipt authenticity, amount, status, and 24h freshness.
func EvaluateText(text string, exp ExpectedTransfer) Result {
	rawTrim := trimSummary(text, 400)
	lower := strings.ToLower(text)

	if strings.TrimSpace(exp.AccountNumber) == "" || strings.TrimSpace(exp.AccountHolder) == "" {
		return Result{
			Decision: DecisionManual,
			Summary:  "Rekening tujuan kos belum lengkap; perlu konfirmasi manual admin.",
			RawText:  rawTrim,
		}
	}

	// 1. Crucial destination check: Bank Name, Bank Account, Recipient Name.
	acctFull, acctMasked := matchAccountNumber(text, exp.AccountNumber)
	acctMatch := acctFull || acctMasked
	bankMatch := matchBankName(lower, exp.BankName)
	nameFull, namePartial := matchHolderName(lower, exp.AccountHolder)

	// None of the 3 match -> auto-reject immediately.
	if !acctMatch && !bankMatch && !nameFull && !namePartial {
		return Result{
			AutoReject: true,
			Decision:   DecisionReject,
			Summary:    "Ditolak otomatis: nama bank, nomor rekening, dan nama penerima tidak cocok dengan rekening kos.",
			RawText:    rawTrim,
		}
	}

	// Account number does not match AND holder name does not match -> paid to someone else (auto-reject).
	if !acctMatch && !nameFull && !namePartial {
		return Result{
			AutoReject: true,
			Decision:   DecisionReject,
			Summary:    "Ditolak otomatis: nomor rekening dan nama penerima tidak cocok dengan rekening tujuan kos.",
			RawText:    rawTrim,
		}
	}

	// Account number missing/unreadable even though name matched -> manual check.
	if !acctMatch {
		return Result{
			Decision: DecisionManual,
			Summary:  "Nomor rekening tujuan tidak terbaca cocok pada bukti transfer; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}

	// 2. Anti-spoofing structure check: require genuine Indonesian bank/e-wallet receipt markers.
	if !hasLegitReceiptStructure(lower) {
		return Result{
			Decision: DecisionManual,
			Summary:  "Struktur bukti tidak dikenali sebagai struk bank/e-wallet Indonesia resmi; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}

	// 3. Account matched, but bank name or long recipient name was cut/missing -> notify admin for manual check.
	if !bankMatch {
		return Result{
			Decision: DecisionManual,
			Summary:  "Nomor rekening cocok, tetapi nama bank tujuan tidak terbaca/terpotong; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}
	if !nameFull {
		if namePartial {
			return Result{
				Decision: DecisionManual,
				Summary:  "Nomor rekening dan bank cocok, tetapi nama penerima terpotong sebagian; perlu cek manual admin.",
				RawText:  rawTrim,
			}
		}
		return Result{
			Decision: DecisionManual,
			Summary:  "Nomor rekening cocok, tetapi nama penerima tidak cocok; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}
	// If only masked last-4 account matched (no full account digits), require manual confirmation to prevent spoofing.
	if !acctFull {
		return Result{
			Decision: DecisionManual,
			Summary:  "Hanya 4 digit terakhir rekening yang terlihat (tersensor); perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}

	// 4. Success status + exact amount.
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
		if val, err := strconv.Atoi(digits); err == nil && val == exp.AmountIDR {
			foundAmount = true
			break
		}
	}
	if !foundAmount {
		return Result{
			Decision: DecisionManual,
			Summary:  fmt.Sprintf("Rekening tujuan cocok, tetapi nominal Rp %d tidak cocok; perlu cek manual admin.", exp.AmountIDR),
			RawText:  rawTrim,
		}
	}
	if !hasKeyword {
		return Result{
			Decision: DecisionManual,
			Summary:  "Rekening dan nominal cocok, tetapi status transaksi berhasil tidak terbaca; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}

	// 5. Receipt timestamp within 24 hours of upload.
	upWIB := exp.UploadTime.In(wibZone)
	receiptTime, dateOnly, ok := extractReceiptTime(lower, upWIB)
	if !ok {
		return Result{
			Decision: DecisionManual,
			Summary:  "OCR tidak menemukan tanggal transaksi pada bukti transfer; perlu cek manual admin.",
			RawText:  rawTrim,
		}
	}
	if !isWithin24Hours(receiptTime, dateOnly, upWIB) {
		return Result{
			Decision: DecisionManual,
			Summary:  fmt.Sprintf("Tanggal bukti transfer (%s) lebih dari 24 jam dari waktu upload; perlu cek manual admin.", receiptTime.Format("02/01/2006 15:04")),
			RawText:  rawTrim,
		}
	}

	return Result{
		Matched:  true,
		Decision: DecisionApprove,
		Summary:  fmt.Sprintf("OCR cocok penuh: bank, rekening, nama, nominal Rp %d, status berhasil, dan waktu dalam 24 jam (%s).", exp.AmountIDR, receiptTime.Format("02/01/2006 15:04")),
		RawText:  rawTrim,
	}
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchAccountNumber(text, expectedAcct string) (fullMatch, maskedMatch bool) {
	want := digitsOnly(expectedAcct)
	if len(want) < 6 {
		return false, false
	}
	// Strip spaces/dashes/dots between digits inside each line so "1234 5678 90" matches "1234567890".
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(digitsOnly(line), want) {
			return true, true
		}
	}
	if strings.Contains(digitsOnly(text), want) {
		return true, true
	}
	// Check masked destination like ****7890, ••••7890, xxxx7890.
	last4 := want[len(want)-4:]
	maskRe := regexp.MustCompile(`(?i)(?:[\*•x\.]{3,})\s*` + regexp.QuoteMeta(last4) + `\b`)
	if maskRe.MatchString(text) {
		return false, true
	}
	return false, false
}

func matchBankName(lowerText, expectedBank string) bool {
	b := strings.ToLower(strings.TrimSpace(expectedBank))
	if b == "" {
		return false
	}
	if strings.Contains(lowerText, b) {
		return true
	}
	for key, aliases := range bankAliases {
		if strings.Contains(b, key) {
			for _, alias := range aliases {
				if strings.Contains(lowerText, alias) {
					return true
				}
			}
		}
	}
	return false
}

func matchHolderName(lowerText, expectedHolder string) (fullMatch, partialMatch bool) {
	clean := regexp.MustCompile(`[^a-z\s]`).ReplaceAllString(strings.ToLower(expectedHolder), " ")
	rawTokens := strings.Fields(clean)
	var tokens []string
	for _, tok := range rawTokens {
		if len(tok) >= 2 {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		return false, false
	}
	matched := 0
	for _, tok := range tokens {
		if strings.Contains(lowerText, tok) {
			matched++
		}
	}
	if len(tokens) == 1 {
		return matched == 1, matched == 1
	}
	// Full match: at least 75% of name tokens (min 2) appear; handles minor middle-initial truncation safely.
	neededFull := (len(tokens)*3 + 3) / 4
	if neededFull < 2 {
		neededFull = 2
	}
	if matched >= neededFull {
		return true, true
	}
	// Partial match: first token + at least 1 other, or >=50% of tokens (long name truncated on receipt).
	if matched >= 1 && (matched*2 >= len(tokens) || strings.Contains(lowerText, tokens[0])) {
		return false, true
	}
	return false, false
}

// hasLegitReceiptStructure requires multiple signals of a real Indonesian bank/e-wallet receipt
// (app/bank header, transaction reference ID, and multi-field receipt layout) to resist Notes-app spoofing.
func hasLegitReceiptStructure(lowerText string) bool {
	signals := 0

	for _, marker := range receiptAppMarkers {
		if strings.Contains(lowerText, marker) {
			signals++
			break
		}
	}
	if refIDPattern.MatchString(lowerText) {
		signals++
	}
	fieldHits := 0
	for _, lbl := range receiptFieldLabels {
		if strings.Contains(lowerText, lbl) {
			fieldHits++
			if fieldHits >= 2 {
				signals++
				break
			}
		}
	}
	// Require at least 2 distinct structural signals AND non-trivial line count (>=5 lines).
	nonEmptyLines := 0
	for _, line := range strings.Split(lowerText, "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmptyLines++
		}
	}
	return signals >= 2 && nonEmptyLines >= 5
}

func isWithin24Hours(receiptTime time.Time, dateOnly bool, uploadWIB time.Time) bool {
	if dateOnly {
		upDay := time.Date(uploadWIB.Year(), uploadWIB.Month(), uploadWIB.Day(), 0, 0, 0, 0, wibZone)
		rcDay := time.Date(receiptTime.Year(), receiptTime.Month(), receiptTime.Day(), 0, 0, 0, 0, wibZone)
		diffDays := int(upDay.Sub(rcDay).Hours() / 24)
		return diffDays >= 0 && diffDays <= 1
	}
	age := uploadWIB.Sub(receiptTime)
	return age <= maxReceiptAge && age >= -2*time.Hour
}

func extractReceiptTime(lower string, refWIB time.Time) (time.Time, bool, bool) {
	if m := reYMDTime.FindStringSubmatch(lower); len(m) >= 6 {
		if t, ok := buildWIBTime(m[1], m[2], m[3], m[4], m[5], m[6]); ok {
			return t, false, true
		}
	}
	if m := reDMYTime.FindStringSubmatch(lower); len(m) >= 6 {
		if t, ok := buildWIBTime(m[3], m[2], m[1], m[4], m[5], m[6]); ok {
			return t, false, true
		}
	}
	if m := reDMonYTime.FindStringSubmatch(lower); len(m) >= 4 {
		if mon, ok := monthNames[m[2]]; ok {
			day, _ := strconv.Atoi(m[1])
			yr, _ := strconv.Atoi(m[3])
			if m[4] != "" && m[5] != "" {
				hr, _ := strconv.Atoi(m[4])
				mn, _ := strconv.Atoi(m[5])
				sc, _ := strconv.Atoi(m[6])
				if validDateTime(yr, int(mon), day, hr, mn, sc) {
					return time.Date(yr, mon, day, hr, mn, sc, 0, wibZone), false, true
				}
			} else if validDateTime(yr, int(mon), day, 0, 0, 0) {
				return time.Date(yr, mon, day, 0, 0, 0, 0, wibZone), true, true
			}
		}
	}
	if m := reDMTime.FindStringSubmatch(lower); len(m) >= 5 {
		day, _ := strconv.Atoi(m[1])
		mon, _ := strconv.Atoi(m[2])
		hr, _ := strconv.Atoi(m[3])
		mn, _ := strconv.Atoi(m[4])
		sc, _ := strconv.Atoi(m[5])
		yr := refWIB.Year()
		if validDateTime(yr, mon, day, hr, mn, sc) {
			t := time.Date(yr, time.Month(mon), day, hr, mn, sc, 0, wibZone)
			if t.Sub(refWIB) > 7*24*time.Hour {
				t = time.Date(yr-1, time.Month(mon), day, hr, mn, sc, 0, wibZone)
			}
			return t, false, true
		}
	}
	if m := reDMYDate.FindStringSubmatch(lower); len(m) >= 4 {
		if t, ok := buildWIBTime(m[3], m[2], m[1], "0", "0", "0"); ok {
			return t, true, true
		}
	}
	if m := reYMDDate.FindStringSubmatch(lower); len(m) >= 4 {
		if t, ok := buildWIBTime(m[1], m[2], m[3], "0", "0", "0"); ok {
			return t, true, true
		}
	}
	return time.Time{}, false, false
}

func buildWIBTime(yrS, monS, dayS, hrS, minS, secS string) (time.Time, bool) {
	yr, err1 := strconv.Atoi(yrS)
	mon, err2 := strconv.Atoi(monS)
	day, err3 := strconv.Atoi(dayS)
	hr, err4 := strconv.Atoi(hrS)
	mn, err5 := strconv.Atoi(minS)
	sc := 0
	if secS != "" {
		sc, _ = strconv.Atoi(secS)
	}
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		return time.Time{}, false
	}
	if !validDateTime(yr, mon, day, hr, mn, sc) {
		return time.Time{}, false
	}
	return time.Date(yr, time.Month(mon), day, hr, mn, sc, 0, wibZone), true
}

func validDateTime(yr, mon, day, hr, mn, sc int) bool {
	if yr < 2020 || yr > 2100 || mon < 1 || mon > 12 || day < 1 || day > 31 {
		return false
	}
	if hr < 0 || hr > 23 || mn < 0 || mn > 59 || sc < 0 || sc > 59 {
		return false
	}
	t := time.Date(yr, time.Month(mon), day, hr, mn, sc, 0, wibZone)
	return t.Year() == yr && int(t.Month()) == mon && t.Day() == day
}

func trimSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
