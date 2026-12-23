package platform

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"math/bits"
	"strconv"

	"github.com/midhatn/harmony_mcp/internal/imgenc"
)

// VisualTokenCount returns the number of 32x32 visual patches (Qwen4 Q4V1 grid) for an image.
func VisualTokenCount(w, h int) int {
	if w <= 0 || h <= 0 {
		return 0
	}
	return ((w + 31) / 32) * ((h + 31) / 32)
}

// ComputeTargetDimensions calculates target output image dimensions preserving aspect ratio.
// When targetTokens > 0, picks 32px-aligned dimensions fitting within targetTokens (32x32 px/token)
// without upscaling small native crops.
func ComputeTargetDimensions(srcW, srcH, maxW, targetTokens int, align32 bool) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		return 32, 32
	}
	if maxW > 3840 {
		maxW = 3840
	}

	if targetTokens > 0 {
		// Keep native 1:1 resolution when the capture already fits within the visual-token budget
		// (ideal for 1:1 ROI zoom crops and Waraqa OCR), never upscaling or exceeding maxW.
		if VisualTokenCount(srcW, srcH) <= targetTokens && (maxW <= 0 || srcW <= maxW) {
			if align32 {
				wLim := srcW
				if maxW > 0 && maxW < wLim {
					wLim = maxW
				}
				return floor32(wLim), floor32(srcH)
			}
			return srcW, srcH
		}

		aspect := float64(srcW) / float64(srcH)
		maxTW := max(1, (srcW+16)/32)
		maxTH := max(1, (srcH+16)/32)
		if maxW > 0 {
			if capTW := max(1, maxW/32); capTW < maxTW {
				maxTW = capTW
			}
		}

		bestTW, bestTH := 1, 1
		bestScore := math.MaxFloat64
		for th := 1; th <= maxTH && th <= targetTokens; th++ {
			tw := targetTokens / th
			if tw > maxTW {
				tw = maxTW
			}
			if tw < 1 {
				continue
			}
			// Also test nearby widths around ideal aspect ratio for this th.
			idealTW := int(math.Round(float64(th) * aspect))
			candidates := []int{tw}
			for d := -1; d <= 1; d++ {
				c := idealTW + d
				if c >= 1 && c <= tw {
					candidates = append(candidates, c)
				}
			}
			for _, ctw := range candidates {
				candAspect := float64(ctw) / float64(th)
				aspectErr := math.Abs(candAspect-aspect) / aspect
				util := float64(ctw*th) / float64(targetTokens)
				score := aspectErr*1.2 - 0.35*util
				if score < bestScore {
					bestScore = score
					bestTW, bestTH = ctw, th
				}
			}
		}
		return bestTW * 32, bestTH * 32
	}

	if maxW <= 0 {
		maxW = 1280
	}
	dstW, dstH := srcW, srcH
	if srcW > maxW {
		dstW = maxW
		dstH = int(math.Round(float64(srcH) * (float64(maxW) / float64(srcW))))
		if dstH < 1 {
			dstH = 1
		}
	}
	if align32 {
		wLim := srcW
		if maxW > 0 && maxW < wLim {
			wLim = maxW
		}
		dstW = snap32Bounded(dstW, wLim)
		dstH = snap32Bounded(dstH, srcH)
	}
	return dstW, dstH
}

func floor32(v int) int {
	if v < 32 {
		if v < 1 {
			return 1
		}
		return v
	}
	return (v / 32) * 32
}

func snap32Bounded(v, upper int) int {
	n := snap32(v)
	if upper > 0 && n > upper {
		return floor32(upper)
	}
	return n
}

func snap32(v int) int {
	n := ((v + 16) / 32) * 32
	if n < 32 {
		return 32
	}
	return n
}

// ComputeDHash computes a 64-bit difference hash (9x8 grayscale horizontal gradient) in pure Go.
func ComputeDHash(img *image.RGBA) uint64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	var gray [8][9]uint8
	for gy := 0; gy < 8; gy++ {
		sy := b.Min.Y + (gy*h)/8
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for gx := 0; gx < 9; gx++ {
			sx := b.Min.X + (gx*w)/9
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			off := (sy-b.Min.Y)*img.Stride + (sx-b.Min.X)*4
			r := uint32(img.Pix[off])
			g := uint32(img.Pix[off+1])
			bl := uint32(img.Pix[off+2])
			// ITU-R BT.601 luma approximation
			gray[gy][gx] = uint8((299*r + 587*g + 114*bl) / 1000)
		}
	}

	var hash uint64
	var bit uint
	for gy := 0; gy < 8; gy++ {
		for gx := 0; gx < 8; gx++ {
			if gray[gy][gx] > gray[gy][gx+1] {
				hash |= 1 << bit
			}
			bit++
		}
	}
	return hash
}

// FormatDHash formats a 64-bit dHash as 16 lowercase hex characters.
func FormatDHash(h uint64) string {
	return fmt.Sprintf("%016x", h)
}

// ParseDHash parses a 16-hex-char dHash string.
func ParseDHash(s string) (uint64, error) {
	return strconv.ParseUint(s, 16, 64)
}

// HammingDistance64 returns the bit distance between two 64-bit dHashes.
func HammingDistance64(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// ProcessCapturedFrame runs the complete post-capture perception pipeline:
// 1. Resize to 32px-aligned / target_tokens dimensions (bilinear)
// 2. Compute 64-bit dHash and short-circuit with 0 image bytes if SkipIfUnchanged matches
// 3. Draw crisp post-downscale Set-of-Mark [1]..[N] badges directly on the downscaled RGBA frame
// 4. Encode JPEG and return coordinate-mapping + SoM metadata
func ProcessCapturedFrame(src *image.RGBA, originX, originY int, opts ScreenCaptureOptions) (*ScreenCaptureResult, error) {
	if src == nil || src.Bounds().Dx() <= 0 || src.Bounds().Dy() <= 0 {
		return nil, fmt.Errorf("empty capture image")
	}
	srcW := src.Bounds().Dx()
	srcH := src.Bounds().Dy()

	quality := opts.Quality
	if quality <= 0 {
		quality = 75
	}
	if quality > 95 {
		quality = 95
	}

	dstW, dstH := ComputeTargetDimensions(srcW, srcH, opts.MaxWidth, opts.TargetTokens, opts.Align32)
	finalImg := src
	if dstW != srcW || dstH != srcH {
		finalImg = ResizeBilinear(src, dstW, dstH)
	} else if len(opts.SoMElements) > 0 {
		// Copy before mutating pixels with SoM overlays.
		cp := image.NewRGBA(finalImg.Bounds())
		copy(cp.Pix, finalImg.Pix)
		finalImg = cp
	}

	// Compute dHash BEFORE drawing SoM overlays so identical screens dedup cleanly.
	curHash := ComputeDHash(finalImg)
	curHashHex := FormatDHash(curHash)

	scaleX := math.Round(float64(srcW)/float64(dstW)*10000) / 10000
	scaleY := math.Round(float64(srcH)/float64(dstH)*10000) / 10000

	if opts.SkipIfUnchanged && opts.PrevFrameHash != "" {
		if prevHash, err := ParseDHash(opts.PrevFrameHash); err == nil {
			dist := HammingDistance64(prevHash, curHash)
			thresh := opts.DiffThreshold
			if thresh < 0 {
				thresh = 0
			}
			if dist <= thresh {
				return &ScreenCaptureResult{
					ImageWidth:      dstW,
					ImageHeight:     dstH,
					OriginX:         originX,
					OriginY:         originY,
					SourceWidth:     srcW,
					SourceHeight:    srcH,
					ScaleX:          scaleX,
					ScaleY:          scaleY,
					VisualTokens:    VisualTokenCount(dstW, dstH),
					FrameHash:       curHashHex,
					Unchanged:       true,
					HammingDistance: dist,
				}, nil
			}
		}
	}

	var drawnSoM []SoMElement
	if len(opts.SoMElements) > 0 {
		maxBadges := opts.SoMMaxElements
		if maxBadges <= 0 {
			maxBadges = 60
		}
		if maxBadges > 120 {
			maxBadges = 120
		}
		drawnSoM = DrawSetOfMark(finalImg, originX, originY, srcW, srcH, opts.SoMElements, maxBadges)
	}

	encoded, mimeType, err := imgenc.EncodeScreenshot(finalImg, opts.Format, quality)
	if err != nil {
		return nil, err
	}

	return &ScreenCaptureResult{
		JPEG:         encoded,
		MIMEType:     mimeType,
		ImageWidth:   dstW,
		ImageHeight:  dstH,
		OriginX:      originX,
		OriginY:      originY,
		SourceWidth:  srcW,
		SourceHeight: srcH,
		ScaleX:       scaleX,
		ScaleY:       scaleY,
		VisualTokens: VisualTokenCount(dstW, dstH),
		FrameHash:    curHashHex,
		SoM:          drawnSoM,
	}, nil
}

// ResizeBilinear resizes src RGBA image to dstW x dstH using bilinear interpolation.
func ResizeBilinear(src *image.RGBA, dstW, dstH int) *image.RGBA {
	srcB := src.Bounds()
	srcW, srcH := srcB.Dx(), srcB.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	xRatio := float64(srcW-1) / float64(max(dstW-1, 1))
	yRatio := float64(srcH-1) / float64(max(dstH-1, 1))

	for y := 0; y < dstH; y++ {
		sy := float64(y) * yRatio
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		wy := sy - float64(y0)

		for x := 0; x < dstW; x++ {
			sx := float64(x) * xRatio
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			wx := sx - float64(x0)

			i00 := y0*src.Stride + x0*4
			i10 := y0*src.Stride + x1*4
			i01 := y1*src.Stride + x0*4
			i11 := y1*src.Stride + x1*4

			di := y*dst.Stride + x*4
			for c := 0; c < 3; c++ {
				top := float64(src.Pix[i00+c])*(1-wx) + float64(src.Pix[i10+c])*wx
				bot := float64(src.Pix[i01+c])*(1-wx) + float64(src.Pix[i11+c])*wx
				dst.Pix[di+c] = uint8(top*(1-wy) + bot*wy + 0.5)
			}
			dst.Pix[di+3] = 255
		}
	}
	return dst
}

// High-contrast color palette for post-downscale Set-of-Mark boxes and pill badges.
var somPalette = []color.RGBA{
	{R: 220, G: 38, B: 38, A: 255},  // crimson
	{R: 29, G: 107, B: 243, A: 255}, // cobalt
	{R: 5, G: 150, B: 105, A: 255},  // emerald
	{R: 217, G: 119, B: 6, A: 255},  // amber
	{R: 124, G: 58, B: 237, A: 255}, // violet
	{R: 8, G: 145, B: 178, A: 255},  // cyan
}

// 5x7 crisp bitmap font for digits 0-9 (each byte holds 5 bits MSB-first in bits 4..0).
var digitFont5x7 = [10][7]byte{
	{0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E}, // 0
	{0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E}, // 1
	{0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F}, // 2
	{0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E}, // 3
	{0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02}, // 4
	{0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E}, // 5
	{0x0E, 0x10, 0x10, 0x1E, 0x11, 0x11, 0x0E}, // 6
	{0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08}, // 7
	{0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E}, // 8
	{0x0E, 0x11, 0x11, 0x0F, 0x01, 0x01, 0x0E}, // 9
}

// DrawSetOfMark draws crisp post-downscale bounding boxes and numbered [1]..[N] badges directly
// onto img (in output pixel space) and returns the mapped SoMElement slice.
func DrawSetOfMark(img *image.RGBA, originX, originY, srcW, srcH int, elems []UIElement, maxBadges int) []SoMElement {
	dstW := img.Bounds().Dx()
	dstH := img.Bounds().Dy()
	if dstW <= 0 || dstH <= 0 || srcW <= 0 || srcH <= 0 || maxBadges <= 0 {
		return nil
	}
	invScaleX := float64(dstW) / float64(srcW)
	invScaleY := float64(dstH) / float64(srcH)

	var placedBadges []image.Rectangle
	var out []SoMElement

	for _, el := range elems {
		if len(out) >= maxBadges {
			break
		}
		if el.Width <= 1 || el.Height <= 1 {
			continue
		}
		// Skip elements outside the captured physical rectangle.
		if el.X+el.Width <= originX || el.X >= originX+srcW ||
			el.Y+el.Height <= originY || el.Y >= originY+srcH {
			continue
		}

		x0 := clampInt(int(math.Round(float64(el.X-originX)*invScaleX)), 0, dstW-1)
		y0 := clampInt(int(math.Round(float64(el.Y-originY)*invScaleY)), 0, dstH-1)
		x1 := clampInt(int(math.Round(float64(el.X+el.Width-originX)*invScaleX)), 0, dstW-1)
		y1 := clampInt(int(math.Round(float64(el.Y+el.Height-originY)*invScaleY)), 0, dstH-1)
		if x1-x0 < 2 || y1-y0 < 2 {
			continue
		}

		id := len(out) + 1
		col := somPalette[(id-1)%len(somPalette)]
		drawRectOutline(img, x0, y0, x1, y1, col)

		label := strconv.Itoa(id)
		badgeW := len(label)*6 + 3
		badgeH := 11
		bx := clampInt(x0, 0, max(0, dstW-badgeW))
		by := clampInt(y0, 0, max(0, dstH-badgeH))
		rect := image.Rect(bx, by, bx+badgeW, by+badgeH)

		// Gently nudge overlapping badges so adjacent toolbar buttons stay readable.
		for tries := 0; tries < 4 && overlapsAny(rect, placedBadges); tries++ {
			if by+badgeH+2 < dstH {
				by += badgeH + 1
			} else if bx+badgeW+2 < dstW {
				bx += badgeW + 1
			} else {
				break
			}
			rect = image.Rect(bx, by, bx+badgeW, by+badgeH)
		}
		placedBadges = append(placedBadges, rect)
		drawBadge(img, bx, by, badgeW, badgeH, label, col)

		out = append(out, SoMElement{ID: id, Element: el})
	}
	return out
}

func overlapsAny(r image.Rectangle, list []image.Rectangle) bool {
	for _, other := range list {
		if r.Overlaps(other) {
			return true
		}
	}
	return false
}

func drawRectOutline(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	for x := x0; x <= x1; x++ {
		img.SetRGBA(x, y0, c)
		img.SetRGBA(x, y1, c)
	}
	for y := y0; y <= y1; y++ {
		img.SetRGBA(x0, y, c)
		img.SetRGBA(x1, y, c)
	}
}

func drawBadge(img *image.RGBA, bx, by, bw, bh int, digits string, bg color.RGBA) {
	b := img.Bounds()
	border := color.RGBA{R: 12, G: 12, B: 16, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := by; y < by+bh && y < b.Max.Y; y++ {
		for x := bx; x < bx+bw && x < b.Max.X; x++ {
			if x == bx || y == by || x == bx+bw-1 || y == by+bh-1 {
				img.SetRGBA(x, y, border)
			} else {
				img.SetRGBA(x, y, bg)
			}
		}
	}
	for idx := 0; idx < len(digits); idx++ {
		ch := digits[idx]
		if ch < '0' || ch > '9' {
			continue
		}
		glyph := digitFont5x7[ch-'0']
		gx0 := bx + 2 + idx*6
		gy0 := by + 2
		for row := 0; row < 7; row++ {
			bitsRow := glyph[row]
			for col := 0; col < 5; col++ {
				if bitsRow&(1<<(4-col)) != 0 {
					px, py := gx0+col, gy0+row
					if px < b.Max.X && py < b.Max.Y {
						img.SetRGBA(px, py, white)
					}
				}
			}
		}
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
