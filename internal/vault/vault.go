package vault

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	MaxAdmins     = 2
	argonTime     = 3
	argonMemory   = 65536
	argonThreads  = 2
	argonKeyLen   = 32
	argonSaltLen  = 16
	vaultFilePerm = 0o600
)

type AdminUser struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
}

type AdminsFile struct {
	Admins []AdminUser `json:"admins"`
}

type TenantAssignment struct {
	PhoneHMAC  string `json:"phone_hmac"`
	PhoneEnc   string `json:"phone_enc,omitempty"`
	DueDay     int    `json:"due_day"`
	AssignedAt string `json:"assigned_at"`
}

type TenantsFile struct {
	HMACSaltVersion string                       `json:"hmac_salt_version"`
	Assignments     map[string]*TenantAssignment `json:"assignments"`
}

type Store struct {
	mu          sync.RWMutex
	adminsPath  string
	tenantsPath string
	hmacSecret  []byte
}

func NewStore(dataDir, hmacSecret string) *Store {
	return &Store{
		adminsPath:  filepath.Join(dataDir, "admins.json"),
		tenantsPath: filepath.Join(dataDir, "tenants.json"),
		hmacSecret:  []byte(hmacSecret),
	}
}

// NormalizePhone strips non-digits and converts Indonesian leading 0 to 62.
func NormalizePhone(raw string) (string, error) {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if strings.HasPrefix(digits, "0") {
		digits = "62" + digits[1:]
	}
	if len(digits) < 9 || len(digits) > 15 {
		return "", errors.New("invalid phone length")
	}
	return digits, nil
}

func (s *Store) HashPhone(raw string) (string, error) {
	if len(s.hmacSecret) == 0 {
		return "", errors.New("APP_HMAC_SECRET is empty")
	}
	normalized, err := NormalizePhone(raw)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.hmacSecret)
	mac.Write([]byte(normalized))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Hash), nil
}

func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem, iters uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &iters, &threads); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, iters, mem, threads, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func (s *Store) SaveAdmins(admins []AdminUser) error {
	if len(admins) == 0 || len(admins) > MaxAdmins {
		return fmt.Errorf("admin count must be between 1 and %d", MaxAdmins)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSONAtomic(s.adminsPath, AdminsFile{Admins: admins})
}

func (s *Store) ListAdmins() ([]AdminUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, err := os.ReadFile(s.adminsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var af AdminsFile
	if err := json.Unmarshal(raw, &af); err != nil {
		return nil, err
	}
	return af.Admins, nil
}

func (s *Store) VerifyAdmin(username, password string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, err := os.ReadFile(s.adminsPath)
	if err != nil {
		return false, err
	}
	var af AdminsFile
	if err := json.Unmarshal(raw, &af); err != nil {
		return false, err
	}
	for _, a := range af.Admins {
		if a.Username == username {
			return VerifyPassword(password, a.PasswordHash), nil
		}
	}
	return false, nil
}

func (s *Store) EnsureTenantsFile(roomNumbers []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		tf = &TenantsFile{
			HMACSaltVersion: "v1",
			Assignments:     make(map[string]*TenantAssignment, len(roomNumbers)),
		}
	}
	for _, rn := range roomNumbers {
		if _, exists := tf.Assignments[rn]; !exists {
			tf.Assignments[rn] = nil
		}
	}
	return writeJSONAtomic(s.tenantsPath, tf)
}

func tenantSlotKey(placeSlug, roomNumber string) string {
	p := strings.TrimSpace(placeSlug)
	if p == "" {
		p = "tempat-1"
	}
	return p + ":" + roomNumber
}

func (s *Store) AssignTenant(placeSlug, roomNumber, rawPhone string, dueDay int, now time.Time) error {
	phoneHMAC, err := s.HashPhone(rawPhone)
	if err != nil {
		return err
	}
	phoneEnc, err := s.EncryptPhone(rawPhone)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		tf = &TenantsFile{
			HMACSaltVersion: "v1",
			Assignments:     make(map[string]*TenantAssignment),
		}
	}
	tf.Assignments[tenantSlotKey(placeSlug, roomNumber)] = &TenantAssignment{
		PhoneHMAC:  phoneHMAC,
		PhoneEnc:   phoneEnc,
		DueDay:     dueDay,
		AssignedAt: now.Format(time.RFC3339),
	}
	return writeJSONAtomic(s.tenantsPath, tf)
}

func (s *Store) VacateTenant(placeSlug, roomNumber string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	tf.Assignments[tenantSlotKey(placeSlug, roomNumber)] = nil
	if placeSlug == "" || placeSlug == "tempat-1" {
		delete(tf.Assignments, roomNumber)
	}
	return writeJSONAtomic(s.tenantsPath, tf)
}

func (s *Store) VerifyTenantPhone(placeSlug, roomNumber, rawPhone string) (bool, error) {
	candidate, err := s.HashPhone(rawPhone)
	if err != nil {
		return false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		return false, err
	}
	a := tf.Assignments[tenantSlotKey(placeSlug, roomNumber)]
	// Fallback for legacy single-place keys under tempat-1.
	if a == nil && (placeSlug == "" || placeSlug == "tempat-1") {
		a = tf.Assignments[roomNumber]
	}
	if a == nil || a.PhoneHMAC == "" {
		return false, nil
	}
	return hmac.Equal([]byte(candidate), []byte(a.PhoneHMAC)), nil
}

// GetTenantPhone decrypts and returns a tenant's normalized phone (628...) in memory only.
// Returns ("", nil) when no assignment exists or an older assignment has no PhoneEnc yet.
func (s *Store) GetTenantPhone(placeSlug, roomNumber string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	a := tf.Assignments[tenantSlotKey(placeSlug, roomNumber)]
	if a == nil && (placeSlug == "" || placeSlug == "tempat-1") {
		a = tf.Assignments[roomNumber]
	}
	if a == nil || a.PhoneEnc == "" {
		return "", nil
	}
	return s.DecryptPhone(a.PhoneEnc)
}

func (s *Store) RenamePlace(oldSlug, newSlug string) error {
	oldSlug = strings.TrimSpace(oldSlug)
	newSlug = strings.TrimSpace(newSlug)
	if oldSlug == "" || newSlug == "" || oldSlug == newSlug {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	oldPrefix := oldSlug + ":"
	migrated := make(map[string]*TenantAssignment, len(tf.Assignments))
	// First pass: copy non-matching keys and migrate prefixed keys.
	for k, v := range tf.Assignments {
		if strings.HasPrefix(k, oldPrefix) {
			room := strings.TrimPrefix(k, oldPrefix)
			migrated[newSlug+":"+room] = v
			continue
		}
		if oldSlug == "tempat-1" && !strings.Contains(k, ":") {
			// Handle legacy bare room keys in second pass so prefixed keys win if both exist.
			continue
		}
		migrated[k] = v
	}
	if oldSlug == "tempat-1" {
		for k, v := range tf.Assignments {
			if !strings.Contains(k, ":") {
				newKey := newSlug + ":" + k
				if existing, ok := migrated[newKey]; !ok || existing == nil {
					migrated[newKey] = v
				}
			}
		}
	}
	tf.Assignments = migrated
	return writeJSONAtomic(s.tenantsPath, tf)
}

func (s *Store) DeletePlace(slug string) error {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	prefix := slug + ":"
	for k := range tf.Assignments {
		if strings.HasPrefix(k, prefix) {
			delete(tf.Assignments, k)
		} else if slug == "tempat-1" && !strings.Contains(k, ":") {
			delete(tf.Assignments, k)
		}
	}
	return writeJSONAtomic(s.tenantsPath, tf)
}

func (s *Store) RenameRoom(placeSlug, oldRoom, newRoom string) error {
	oldRoom = strings.TrimSpace(oldRoom)
	newRoom = strings.TrimSpace(newRoom)
	if oldRoom == "" || newRoom == "" || oldRoom == newRoom {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTenantsLocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	oldKey := tenantSlotKey(placeSlug, oldRoom)
	newKey := tenantSlotKey(placeSlug, newRoom)
	val, hasOld := tf.Assignments[oldKey]
	if hasOld {
		delete(tf.Assignments, oldKey)
	}
	if placeSlug == "" || placeSlug == "tempat-1" {
		if legacyVal, hasLegacy := tf.Assignments[oldRoom]; hasLegacy {
			if val == nil {
				val = legacyVal
			}
			delete(tf.Assignments, oldRoom)
		}
	}
	if val != nil {
		tf.Assignments[newKey] = val
	}
	return writeJSONAtomic(s.tenantsPath, tf)
}

func (s *Store) readTenantsLocked() (*TenantsFile, error) {
	raw, err := os.ReadFile(s.tenantsPath)
	if err != nil {
		return nil, err
	}
	var tf TenantsFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		return nil, err
	}
	if tf.Assignments == nil {
		tf.Assignments = make(map[string]*TenantAssignment)
	}
	return &tf, nil
}

// Atomic temp-file rename prevents partial JSON writes on power loss.
func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, vaultFilePerm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
