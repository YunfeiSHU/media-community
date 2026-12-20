package biz

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
)

const (
	// blindWatermarkScale scales the built-in 5x7 bitmap font to a 10x14 glyph
	// so the generated transparent PNG fits the 16~20px target height.
	blindWatermarkScale = 2

	blindWatermarkGlyphCols = 5
	blindWatermarkGlyphRows = 7

	// Padding and spacing are expressed in unscaled font pixels and multiplied
	// by blindWatermarkScale when laying out the canvas.
	blindWatermarkGap  = 1
	blindWatermarkPadX = 2
	blindWatermarkPadY = 1

	// blindWatermarkAlpha is the low-visibility white alpha (~12/255).
	blindWatermarkAlpha = 12
)

// blindWatermarkFont is a minimal built-in 5x7 bitmap pixel font covering hex
// characters and common printable ASCII punctuation. Lowercase letters are
// rendered using their uppercase glyphs.
var blindWatermarkFont = map[byte][blindWatermarkGlyphRows]string{
	'0': {".###.", "#...#", "#..##", "#.#.#", "##..#", "#...#", ".###."},
	'1': {"..#..", ".##..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'2': {".###.", "#...#", "....#", "...#.", "..#..", ".#...", "#####"},
	'3': {"####.", "....#", "....#", ".###.", "....#", "....#", "####."},
	'4': {"...#.", "..##.", ".#.#.", "#..#.", "#####", "...#.", "...#."},
	'5': {"#####", "#....", "####.", "....#", "....#", "#...#", ".###."},
	'6': {".###.", "#....", "#....", "####.", "#...#", "#...#", ".###."},
	'7': {"#####", "....#", "...#.", "..#..", ".#...", ".#...", ".#..."},
	'8': {".###.", "#...#", "#...#", ".###.", "#...#", "#...#", ".###."},
	'9': {".###.", "#...#", "#...#", ".####", "....#", "....#", ".###."},

	'A': {".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'B': {"####.", "#...#", "#...#", "####.", "#...#", "#...#", "####."},
	'C': {".###.", "#...#", "#....", "#....", "#....", "#...#", ".###."},
	'D': {"####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."},
	'E': {"#####", "#....", "#....", "####.", "#....", "#....", "#####"},
	'F': {"#####", "#....", "#....", "####.", "#....", "#....", "#...."},
	'G': {".###.", "#...#", "#....", "#.###", "#...#", "#...#", ".###."},
	'H': {"#...#", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'I': {".###.", "..#..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'J': {"..###", "...#.", "...#.", "...#.", "...#.", "#..#.", ".##.."},
	'K': {"#...#", "#..#.", "#.#..", "##...", "#.#..", "#..#.", "#...#"},
	'L': {"#....", "#....", "#....", "#....", "#....", "#....", "#####"},
	'M': {"#...#", "##.##", "#.#.#", "#.#.#", "#...#", "#...#", "#...#"},
	'N': {"#...#", "##..#", "#.#.#", "#..##", "#...#", "#...#", "#...#"},
	'O': {".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'P': {"####.", "#...#", "#...#", "####.", "#....", "#....", "#...."},
	'Q': {".###.", "#...#", "#...#", "#...#", "#.#.#", "#..#.", ".##.#"},
	'R': {"####.", "#...#", "#...#", "####.", "#.#..", "#..#.", "#...#"},
	'S': {".####", "#....", "#....", ".###.", "....#", "....#", "####."},
	'T': {"#####", "..#..", "..#..", "..#..", "..#..", "..#..", "..#.."},
	'U': {"#...#", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'V': {"#...#", "#...#", "#...#", "#...#", "#...#", ".#.#.", "..#.."},
	'W': {"#...#", "#...#", "#...#", "#.#.#", "#.#.#", "##.##", "#...#"},
	'X': {"#...#", "#...#", ".#.#.", "..#..", ".#.#.", "#...#", "#...#"},
	'Y': {"#...#", "#...#", ".#.#.", "..#..", "..#..", "..#..", "..#.."},
	'Z': {"#####", "....#", "...#.", "..#..", ".#...", "#....", "#####"},

	' ': {".....", ".....", ".....", ".....", ".....", ".....", "....."},
	'-': {".....", ".....", ".....", "#####", ".....", ".....", "....."},
	'_': {".....", ".....", ".....", ".....", ".....", ".....", "#####"},
	'.': {".....", ".....", ".....", ".....", ".....", "..#..", "..#.."},
	',': {".....", ".....", ".....", ".....", "..#..", "..#..", ".#..."},
	':': {".....", "..#..", "..#..", ".....", "..#..", "..#..", "....."},
	'/': {"....#", "...#.", "...#.", "..#..", ".#...", ".#...", "#...."},
	'?': {".###.", "#...#", "....#", "...#.", "..#..", ".....", "..#.."},
	'!': {"..#..", "..#..", "..#..", "..#..", "..#..", ".....", "..#.."},
	'(': {"...#.", "..#..", ".#...", ".#...", ".#...", "..#..", "...#."},
	')': {".#...", "..#..", "...#.", "...#.", "...#.", "..#..", ".#..."},
	'+': {".....", "..#..", "..#..", "#####", "..#..", "..#..", "....."},
	'=': {".....", ".....", "#####", ".....", "#####", ".....", "....."},
	'#': {".#.#.", ".#.#.", "#####", ".#.#.", "#####", ".#.#.", ".#.#."},
	'@': {".###.", "#...#", "#.###", "#.#.#", "#.###", "#...#", ".###."},
}

func blindWatermarkGlyph(r rune) [blindWatermarkGlyphRows]string {
	if r >= 'a' && r <= 'z' {
		r -= 'a' - 'A'
	}
	if r >= 0 && r <= 127 {
		if glyph, ok := blindWatermarkFont[byte(r)]; ok {
			return glyph
		}
	}
	return blindWatermarkFont['?']
}

// RenderBlindWatermarkPNG renders tag onto a transparent image.NRGBA canvas
// using the built-in 5x7 bitmap pixel font with low-visibility white
// (alpha=12) pixels and returns the encoded PNG bytes. Both width and height
// are guaranteed to be even for hardware overlay alignment.
func RenderBlindWatermarkPNG(tag string) ([]byte, error) {
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" {
		return nil, errors.New("blind watermark tag is empty")
	}
	runes := []rune(trimmed)

	glyphW := blindWatermarkGlyphCols * blindWatermarkScale
	glyphH := blindWatermarkGlyphRows * blindWatermarkScale
	gap := blindWatermarkGap * blindWatermarkScale
	padX := blindWatermarkPadX * blindWatermarkScale
	padY := blindWatermarkPadY * blindWatermarkScale

	width := padX*2 + len(runes)*glyphW + (len(runes)-1)*gap
	height := padY*2 + glyphH
	if width < 2 {
		width = 2
	}
	if width%2 != 0 {
		width++
	}
	if height%2 != 0 {
		height++
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	fg := color.NRGBA{R: 255, G: 255, B: 255, A: blindWatermarkAlpha}
	for i, r := range runes {
		glyph := blindWatermarkGlyph(r)
		originX := padX + i*(glyphW+gap)
		for row := 0; row < blindWatermarkGlyphRows; row++ {
			line := glyph[row]
			for col := 0; col < blindWatermarkGlyphCols && col < len(line); col++ {
				if line[col] != '#' {
					continue
				}
				baseX := originX + col*blindWatermarkScale
				baseY := padY + row*blindWatermarkScale
				for sy := 0; sy < blindWatermarkScale; sy++ {
					for sx := 0; sx < blindWatermarkScale; sx++ {
						img.SetNRGBA(baseX+sx, baseY+sy, fg)
					}
				}
			}
		}
	}

	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode blind watermark png: %w", err)
	}
	return buf.Bytes(), nil
}

// WriteBlindWatermarkPNG renders tag and writes the transparent PNG to outPath.
func WriteBlindWatermarkPNG(tag, outPath string) error {
	if strings.TrimSpace(outPath) == "" {
		return errors.New("blind watermark output path is empty")
	}
	data, err := RenderBlindWatermarkPNG(tag)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return fmt.Errorf("write blind watermark png %s: %w", outPath, err)
	}
	return nil
}
