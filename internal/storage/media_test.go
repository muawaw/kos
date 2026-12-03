package storage

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"
	"time"
)

func TestSaveCompressedAndDelete(t *testing.T) {
	// Generate a 2000x1000 PNG to verify resize <= 1280 and JPEG conversion.
	img := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for y := 0; y < 1000; y += 20 {
		for x := 0; x < 2000; x += 20 {
			img.Set(x, y, color.RGBA{R: 15, G: 118, B: 110, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}

	ms := NewMediaStore(t.TempDir())
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	rel, exp, err := ms.SaveCompressed(&buf, now)
	if err != nil {
		t.Fatalf("SaveCompressed: %v", err)
	}
	if exp.Sub(now) != RetentionDays*24*time.Hour {
		t.Fatalf("expected 180-day retention, got %v", exp.Sub(now))
	}

	abs, err := ms.AbsPath(rel)
	if err != nil {
		t.Fatalf("AbsPath: %v", err)
	}
	f, err := os.Open(abs)
	if err != nil {
		t.Fatalf("open saved jpeg: %v", err)
	}
	cfg, err := jpeg.DecodeConfig(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("jpeg.DecodeConfig: %v", err)
	}
	if cfg.Width != 1280 || cfg.Height != 640 {
		t.Fatalf("got dimensions %dx%d, want 1280x640", cfg.Width, cfg.Height)
	}

	if err := ms.Delete(rel); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatal("expected deleted file to not exist")
	}
}
