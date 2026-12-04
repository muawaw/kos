package ocr

import (
	"testing"
	"time"
)

func TestEvaluateTextStrict(t *testing.T) {
	uploadNow := time.Date(2026, 12, 4, 10, 0, 0, 0, wibZone)
	exp := ExpectedTransfer{
		AmountIDR:     1500000,
		BankName:      "BCA",
		AccountNumber: "1234567890",
		AccountHolder: "Muhammad Ridwan Pratama",
		UploadTime:    uploadNow,
	}

	// 1. Legit BCA m-Transfer receipt matching bank, account, name, amount, status, and within 24h -> APPROVE.
	legit := `m-Transfer
BERHASIL
03/12 12:10:00
Ke Rekening BCA 1234567890
Penerima: MUHAMMAD RIDWAN PRATAMA
Nominal: Rp 1.500.000
No. Ref: 20261203121000ABC`
	if res := EvaluateText(legit, exp); !res.Matched || res.Decision != DecisionApprove {
		t.Fatalf("expected APPROVE for legit receipt, got: %+v", res)
	}

	// 2. Paid to partner (wrong bank, wrong account, wrong name) -> AUTO-REJECT.
	partnerWrongAll := `Livin by Mandiri
Transaksi Berhasil
04 Des 2026 09:30 WIB
Rekening Tujuan: 9876543210
Penerima: SITI AISYAH
Nominal: Rp 1.500.000
No. Ref: FT20261204999`
	if res := EvaluateText(partnerWrongAll, exp); !res.AutoReject || res.Decision != DecisionReject {
		t.Fatalf("expected AUTO-REJECT when paying partner (all 3 wrong), got: %+v", res)
	}

	// 3. Paid to partner on SAME bank (BCA) but wrong account & wrong name -> AUTO-REJECT.
	partnerSameBank := `m-Transfer
BERHASIL
04/12 09:30:00
Ke Rekening BCA 9999888877
Penerima: SITI AISYAH
Nominal: Rp 1.500.000
No. Ref: 20261204093000XYZ`
	if res := EvaluateText(partnerSameBank, exp); !res.AutoReject || res.Decision != DecisionReject {
		t.Fatalf("expected AUTO-REJECT when account & name belong to partner, got: %+v", res)
	}

	// 4. Legit receipt where long holder name was truncated (only first name visible) -> MANUAL (not auto-rejected, not auto-approved).
	truncatedName := `m-Transfer
BERHASIL
04/12 09:30:00
Ke Rekening BCA 1234567890
Penerima: MUHAMMAD R...
Nominal: Rp 1.500.000
No. Ref: 20261204093000XYZ`
	if res := EvaluateText(truncatedName, exp); res.Matched || res.AutoReject || res.Decision != DecisionManual {
		t.Fatalf("expected MANUAL for truncated long name with exact account, got: %+v", res)
	}

	// 5. Receipt cut on bank name, exact account + holder -> MANUAL.
	cutBank := `Transfer Berhasil
04/12/2026 09:30
Rekening Tujuan: 1234567890
Penerima: MUHAMMAD RIDWAN PRATAMA
Nominal: Rp 1.500.000
No. Ref: TRX202612040930`
	if res := EvaluateText(cutBank, exp); res.Matched || res.AutoReject || res.Decision != DecisionManual {
		t.Fatalf("expected MANUAL when bank name is cut, got: %+v", res)
	}

	// 6. Notes-app spoof (has keywords, bank, account, name, amount, date, but NO receipt structure) -> MANUAL, NEVER APPROVE.
	notesSpoof := `BCA 1234567890 Muhammad Ridwan Pratama
BERHASIL Rp 1.500.000 04/12/2026 09:00`
	if res := EvaluateText(notesSpoof, exp); res.Matched || res.Decision != DecisionManual {
		t.Fatalf("Notes spoof must NEVER auto-approve, got: %+v", res)
	}

	// 7. Receipt older than 24 hours -> MANUAL.
	oldReceipt := `m-Transfer
BERHASIL
02/12 08:00:00
Ke Rekening BCA 1234567890
Penerima: MUHAMMAD RIDWAN PRATAMA
Nominal: Rp 1.500.000
No. Ref: 20261202080000ABC`
	if res := EvaluateText(oldReceipt, exp); res.Matched || res.AutoReject || res.Decision != DecisionManual {
		t.Fatalf("expected MANUAL for >24h receipt, got: %+v", res)
	}

	// 8. Wrong amount -> MANUAL.
	wrongAmt := `m-Transfer
BERHASIL
04/12 09:30:00
Ke Rekening BCA 1234567890
Penerima: MUHAMMAD RIDWAN PRATAMA
Nominal: Rp 1.200.000
No. Ref: 20261204093000ABC`
	if res := EvaluateText(wrongAmt, exp); res.Matched || res.AutoReject || res.Decision != DecisionManual {
		t.Fatalf("expected MANUAL for wrong amount, got: %+v", res)
	}
}
