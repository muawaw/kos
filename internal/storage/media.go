package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	MaxUploadBytes = 10 << 20 // 10 MB raw upload cap to protect 1 GB VPS RAM
	MaxImageDim    = 1280     // Keeps bank transfer text sharp for OCR while shrinking size
	JPEGQuality    = 72
	RetentionDays  = 180 // ~6 months
)

type MediaStore struct {
	baseDir string
}

func NewMediaStore(dataDir string) *MediaStore {
	return &MediaStore{baseDir: filepath.Join(dataDir, "uploads")}
}

// SaveCompressed decodes JPEG/PNG, resizes to <=1280px, strips EXIF, and writes compressed JPEG.
// Returns relative path under uploads/ and exact expiry timestamp (now + 180 days).
func (m *MediaStore) SaveCompressed(r io.Reader, now time.Time) (relPath string, expiresAt time.Time, err error) {
	img, _, err := image.Decode(io.LimitReader(r, MaxUploadBytes))
	if err != nil {
		return "", time.Time{}, errors.New("format gambar harus JPG atau PNG yang valid")
	}

	resized := downscaleIfNeeded(img, MaxImageDim)

	monthDir := now.Format("2006-01")
	fullDir := filepath.Join(m.baseDir, monthDir)
	if err := os.MkdirAll(fullDir, 0o750); err != nil {
		return "", time.Time{}, err
	}

	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	name := fmt.Sprintf("%d-%s.jpg", now.Unix(), hex.EncodeToString(buf))
	rel := filepath.ToSlash(filepath.Join(monthDir, name))
	abs := filepath.Join(m.baseDir, filepath.FromSlash(rel))

	f, err := os.OpenFile(abs, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := jpeg.Encode(f, resized, &jpeg.Options{Quality: JPEGQuality}); err != nil {
		_ = f.Close()
		_ = os.Remove(abs)
		return "", time.Time{}, err
	}
	if err := f.Close(); err != nil {
		return "", time.Time{}, err
	}

	return rel, now.UTC().AddDate(0, 0, RetentionDays), nil
}

func (m *MediaStore) AbsPath(relPath string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(relPath))
	if clean == "." || clean == "" || filepath.IsAbs(clean) || len(clean) >= 2 && clean[:2] == ".." {
		return "", errors.New("invalid media path")
	}
	return filepath.Join(m.baseDir, clean), nil
}

func (m *MediaStore) Delete(relPath string) error {
	if relPath == "" {
		return nil
	}
	abs, err := m.AbsPath(relPath)
	if err != nil {
		return err
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Remove parent month folder if empty.
	_ = os.Remove(filepath.Dir(abs))
	return nil
}

// downscaleIfNeeded uses bilinear-like nearest sampling with zero external deps.
func downscaleIfNeeded(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxDim && h <= maxDim {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
		return dst
	}
	var nw, nh int
	if w >= h {
		nw = maxDim
		nh = max(1, h*maxDim/w)
	} else {
		nh = maxDim
		nw = max(1, w*maxDim/h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + y*h/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + x*w/nw
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}
