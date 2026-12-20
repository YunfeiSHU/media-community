package data

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

const (
	spriteGridCols          = 5
	spriteGridRows          = 5
	spriteTileWidth         = 160
	spriteTileHeight        = 90
	spriteMaxFrames         = 200
	spriteDefaultInterval   = 5
	spriteShortDurationSec  = 25
	spriteDefaultDuration   = 60
	spriteFilePatternFormat = "sprite_%02d.jpg"
)

// computeSpritePlan returns the sampling interval in seconds for a multi-sheet
// sprite storyboard. Short clips (<25s) sample every 1s, while longer clips use
// 5s by default and expand the interval so the storyboard never exceeds 200
// frames (8 sheets of 5x5 tiles).
func computeSpritePlan(durationSec float64) int {
	if math.IsNaN(durationSec) || math.IsInf(durationSec, 0) || durationSec <= 0 {
		durationSec = spriteDefaultDuration
	}
	if durationSec < spriteShortDurationSec {
		return 1
	}
	interval := int(math.Ceil(durationSec / float64(spriteMaxFrames)))
	if interval < spriteDefaultInterval {
		interval = spriteDefaultInterval
	}
	return interval
}

func buildSpriteSheetFilter(intervalSec int) string {
	if intervalSec <= 0 {
		intervalSec = computeSpritePlan(0)
	}
	return fmt.Sprintf("fps=1/%d,scale=%d:%d,tile=%dx%d",
		intervalSec, spriteTileWidth, spriteTileHeight, spriteGridCols, spriteGridRows)
}

func formatVTTTimestamp(seconds float64) string {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		seconds = 0
	}
	totalMs := int64(math.Round(seconds * 1000))
	hours := totalMs / 3600000
	totalMs %= 3600000
	minutes := totalMs / 60000
	totalMs %= 60000
	secs := totalMs / 1000
	millis := totalMs % 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", hours, minutes, secs, millis)
}

// RenderSpriteVTT renders a standard WebVTT sprite storyboard referencing
// sprite sheets laid out in a cols x rows grid of tileW x tileH thumbnails.
func RenderSpriteVTT(durationSec float64, intervalSec int, spriteFiles []string, cols, rows, tileW, tileH int) string {
	if cols <= 0 {
		cols = spriteGridCols
	}
	if rows <= 0 {
		rows = spriteGridRows
	}
	if tileW <= 0 {
		tileW = spriteTileWidth
	}
	if tileH <= 0 {
		tileH = spriteTileHeight
	}
	if intervalSec <= 0 {
		intervalSec = spriteDefaultInterval
	}
	if math.IsNaN(durationSec) || math.IsInf(durationSec, 0) || durationSec < 0 {
		durationSec = 0
	}

	var b strings.Builder
	b.WriteString("WEBVTT\n")
	if len(spriteFiles) == 0 {
		return b.String()
	}

	framesPerSheet := cols * rows
	totalAvailable := framesPerSheet * len(spriteFiles)
	totalCues := totalAvailable
	if durationSec > 0 {
		cues := int(math.Ceil(durationSec / float64(intervalSec)))
		if cues < 1 {
			cues = 1
		}
		if cues < totalCues {
			totalCues = cues
		}
	}

	for i := 0; i < totalCues; i++ {
		page := i / framesPerSheet
		if page >= len(spriteFiles) {
			break
		}
		slot := i % framesPerSheet
		col := slot % cols
		row := slot / cols
		start := float64(i * intervalSec)
		end := float64((i + 1) * intervalSec)
		if durationSec > 0 && end > durationSec {
			end = durationSec
		}
		if end < start {
			end = start
		}
		b.WriteString("\n")
		b.WriteString(formatVTTTimestamp(start))
		b.WriteString(" --> ")
		b.WriteString(formatVTTTimestamp(end))
		b.WriteString("\n")
		fmt.Fprintf(&b, "%s#xywh=%d,%d,%d,%d\n",
			filepath.Base(spriteFiles[page]),
			col*tileW, row*tileH, tileW, tileH,
		)
	}
	return b.String()
}
