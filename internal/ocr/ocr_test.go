package ocr

import "testing"

func TestEvaluateText(t *testing.T) {
	okText := "m-Transfer\nBERHASIL\n03/12 12:10:00\nNominal Rp 1.500.000\nKe Rekening BCA 1234567890"
	res := EvaluateText(okText, 1500000)
	if !res.Matched {
		t.Fatalf("expected OCR match, got: %+v", res)
	}

	wrongAmt := "Transfer BERHASIL Rp 1.200.000"
	if res := EvaluateText(wrongAmt, 1500000); res.Matched {
		t.Fatalf("expected mismatch for wrong amount, got: %+v", res)
	}

	noStatus := "Nominal Rp 1.500.000 menunggu konfirmasi"
	if res := EvaluateText(noStatus, 1500000); res.Matched {
		t.Fatalf("expected mismatch without success keyword, got: %+v", res)
	}
}
