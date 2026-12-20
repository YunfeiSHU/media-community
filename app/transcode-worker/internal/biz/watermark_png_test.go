package biz

import (
	"bytes"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestRenderBlindWatermarkPNG(t *testing.T) {
	if _, err := RenderBlindWatermarkPNG(""); err == nil {
		t.Fatalf("empty tag must return an error")
	}
	if _, err := RenderBlindWatermarkPNG("   \t\n"); err == nil {
		t.Fatalf("whitespace-only tag must return an error")
	}

	tag := EncodeForensicTag("seed-3050", DefaultForensicBatchID)
	data, err := RenderBlindWatermarkPNG(tag)
	if err != nil {
		t.Fatalf("RenderBlindWatermarkPNG failed: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("expected non-empty PNG bytes")
	}
	if len(data) > 2048 {
		t.Fatalf("expected lightweight watermark PNG < 2KB, got %d bytes", len(data))
	}

	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("output is not a valid PNG: %v", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		t.Fatalf("invalid watermark bounds: %v", bounds)
	}
	if bounds.Dx()%2 != 0 || bounds.Dy()%2 != 0 {
		t.Fatalf("watermark dimensions must both be even, got %dx%d", bounds.Dx(), bounds.Dy())
	}
	if bounds.Dy() < 16 || bounds.Dy() > 20 {
		t.Fatalf("watermark height must be in 16..20px, got %d", bounds.Dy())
	}

	// Top-left corner must remain fully transparent background.
	corner := color.NRGBAModel.Convert(img.At(bounds.Min.X, bounds.Min.Y)).(color.NRGBA)
	if corner.A != 0 {
		t.Fatalf("expected transparent background at corner, got %+v", corner)
	}

	// At least one glyph pixel must be low-visibility white with alpha=12.
	foundGlyphPixel := false
	for y := bounds.Min.Y; y < bounds.Max.Y && !foundGlyphPixel; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A != 0 {
				if c.R != 255 || c.G != 255 || c.B != 255 || c.A != 12 {
					t.Fatalf("unexpected foreground pixel (%d,%d): %+v", x, y, c)
				}
				foundGlyphPixel = true
				break
			}
		}
	}
	if !foundGlyphPixel {
		t.Fatalf("expected rendered watermark glyph pixels")
	}

	// Verify lowercase, uppercase and common ASCII characters render without error.
	for _, sample := range []string{"deadBEEF0123456789", "abcXYZ-_.:/+@"} {
		if _, err := RenderBlindWatermarkPNG(sample); err != nil {
			t.Fatalf("RenderBlindWatermarkPNG(%q) failed: %v", sample, err)
		}
	}
}

func TestWriteBlindWatermarkPNG(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "watermark.png")

	tag := EncodeForensicTag("seed-write", DefaultForensicBatchID)
	if err := WriteBlindWatermarkPNG(tag, outPath); err != nil {
		t.Fatalf("WriteBlindWatermarkPNG failed: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read watermark png: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("written file is not a valid PNG: %v", err)
	}
	if err := WriteBlindWatermarkPNG("", outPath); err == nil {
		t.Fatalf("empty tag must fail")
	}
	if err := WriteBlindWatermarkPNG(tag, ""); err == nil {
		t.Fatalf("empty output path must fail")
	}
}
