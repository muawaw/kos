package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

func deriveBankKey(secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("kosan-bank-vault-v1"))
	return mac.Sum(nil) // 32 bytes for AES-256
}

// EncryptBankAccount encrypts a bank account number at rest using AES-256-GCM.
func (s *Store) EncryptBankAccount(accountNumber string) (string, error) {
	if len(s.hmacSecret) == 0 {
		return "", errors.New("APP_HMAC_SECRET is empty")
	}
	clean := strings.TrimSpace(accountNumber)
	if clean == "" {
		return "", errors.New("nomor rekening tidak boleh kosong")
	}
	block, err := aes.NewCipher(deriveBankKey(s.hmacSecret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(clean), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

// DecryptBankAccount decrypts an AES-256-GCM encrypted bank account number server-side only.
func (s *Store) DecryptBankAccount(encoded string) (string, error) {
	if len(s.hmacSecret) == 0 {
		return "", errors.New("APP_HMAC_SECRET is empty")
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(deriveBankKey(s.hmacSecret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext truncated")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// EncryptPhone normalizes and encrypts a tenant phone number with AES-256-GCM for server-side notifications.
func (s *Store) EncryptPhone(rawPhone string) (string, error) {
	normalized, err := NormalizePhone(rawPhone)
	if err != nil {
		return "", err
	}
	return s.EncryptBankAccount(normalized)
}

// DecryptPhone decrypts an AES-256-GCM encrypted tenant phone number in memory only.
func (s *Store) DecryptPhone(encoded string) (string, error) {
	if strings.TrimSpace(encoded) == "" {
		return "", nil
	}
	return s.DecryptBankAccount(encoded)
}

// MaskAccountNumber keeps only the last 4 digits visible for safe admin lists.
func MaskAccountNumber(raw string) string {
	clean := strings.TrimSpace(raw)
	if len(clean) <= 4 {
		return "••••"
	}
	return "•••• " + clean[len(clean)-4:]
}
