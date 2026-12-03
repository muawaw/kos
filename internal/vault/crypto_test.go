package vault

import (
	"strings"
	"testing"
)

func TestBankAccountEncryptionAndMasking(t *testing.T) {
	s := NewStore(t.TempDir(), "super-secret-hmac-key")
	plain := "1234567890"

	enc, err := s.EncryptBankAccount(plain)
	if err != nil {
		t.Fatalf("EncryptBankAccount: %v", err)
	}
	if strings.Contains(enc, plain) || strings.Contains(enc, "7890") {
		t.Fatal("plaintext account number leaked in ciphertext")
	}

	got, err := s.DecryptBankAccount(enc)
	if err != nil {
		t.Fatalf("DecryptBankAccount: %v", err)
	}
	if got != plain {
		t.Fatalf("DecryptBankAccount = %q, want %q", got, plain)
	}

	if m := MaskAccountNumber(plain); m != "•••• 7890" {
		t.Fatalf("MaskAccountNumber = %q, want •••• 7890", m)
	}
}
