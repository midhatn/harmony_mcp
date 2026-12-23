// SPDX-License-Identifier: MIT

package imgenc

import (
	"bytes"
	"container/heap"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math/bits"
	"sort"
	"strings"
)

const (
	vp8lSignature      = 0x2f
	vp8lMaxDimension   = 16384
	vp8lMaxLZ77Length  = 4096
	vp8lMaxDistCode    = 1 << 20
	vp8lMaxDistance    = vp8lMaxDistCode - 120
	vp8lNumLenCodes    = 24
	vp8lNumDistCodes   = 40
	vp8lNumCLSymbols   = 19
	vp8lColorCacheHash = 0x1e35a7bd
)

// codeLengthCodeOrder is the fixed RFC 9649 Section 3.6.2.2 ordering of the
// 19 code-length-code alphabet symbols.
var codeLengthCodeOrder = [vp8lNumCLSymbols]int{
	17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
}

// distanceMap is the 120-entry 2D spatial neighbor lookup table from
// RFC 9649 Section 3.5.2.2 (each entry is {xi, yi}).
var distanceMap = [120][2]int8{
	{0, 1}, {1, 0}, {1, 1}, {-1, 1}, {0, 2}, {2, 0}, {1, 2}, {-1, 2},
	{2, 1}, {-2, 1}, {2, 2}, {-2, 2}, {0, 3}, {3, 0}, {1, 3}, {-1, 3},
	{3, 1}, {-3, 1}, {2, 3}, {-2, 3}, {3, 2}, {-3, 2}, {0, 4}, {4, 0},
	{1, 4}, {-1, 4}, {4, 1}, {-4, 1}, {3, 3}, {-3, 3}, {2, 4}, {-2, 4},
	{4, 2}, {-4, 2}, {0, 5}, {3, 4}, {-3, 4}, {4, 3}, {-4, 3}, {5, 0},
	{1, 5}, {-1, 5}, {5, 1}, {-5, 1}, {2, 5}, {-2, 5}, {5, 2}, {-5, 2},
	{4, 4}, {-4, 4}, {3, 5}, {-3, 5}, {5, 3}, {-5, 3}, {0, 6}, {6, 0},
	{1, 6}, {-1, 6}, {6, 1}, {-6, 1}, {2, 6}, {-2, 6}, {6, 2}, {-6, 2},
	{4, 5}, {-4, 5}, {5, 4}, {-5, 4}, {3, 6}, {-3, 6}, {6, 3}, {-6, 3},
	{0, 7}, {7, 0}, {1, 7}, {-1, 7}, {5, 5}, {-5, 5}, {7, 1}, {-7, 1},
	{4, 6}, {-4, 6}, {6, 4}, {-6, 4}, {2, 7}, {-2, 7}, {7, 2}, {-7, 2},
	{3, 7}, {-3, 7}, {7, 3}, {-7, 3}, {5, 6}, {-5, 6}, {6, 5}, {-6, 5},
	{8, 0}, {4, 7}, {-4, 7}, {7, 4}, {-7, 4}, {8, 1}, {8, 2}, {6, 6},
	{-6, 6}, {8, 3}, {5, 7}, {-5, 7}, {7, 5}, {-7, 5}, {8, 4}, {6, 7},
	{-6, 7}, {7, 6}, {-7, 6}, {8, 5}, {7, 7}, {-7, 7}, {8, 6}, {8, 7},
}

// planeCodeLookup maps (yi in 0..7, xi+7 in 0..15) -> 1-based distance code (0 if unmapped).
var planeCodeLookup [8][16]uint8

func init() {
	for i, d := range distanceMap {
		xi := int(d[0])
		yi := int(d[1])
		if yi >= 0 && yi < 8 && xi >= -7 && xi <= 8 {
			planeCodeLookup[yi][xi+7] = uint8(i + 1)
		}
	}
}

// EncodeScreenshot encodes img into the requested screenshot format ("jpeg", "webp", or "png").
// If format is empty, defaults to "jpeg". When "webp" is requested and cannot be encoded
// (for example, dimensions exceeding VP8L's 16384px limit), it automatically falls back to PNG.
func EncodeScreenshot(img image.Image, format string, jpegQuality int) (data []byte, mimeType string, err error) {
	if img == nil {
		return nil, "", errors.New("nil image")
	}
	fmtNorm := strings.ToLower(strings.TrimSpace(format))
	switch fmtNorm {
	case "", "jpeg", "jpg":
		if jpegQuality <= 0 {
			jpegQuality = 75
		}
		if jpegQuality > 95 {
			jpegQuality = 95
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, "", fmt.Errorf("jpeg encode: %w", err)
		}
		return buf.Bytes(), "image/jpeg", nil
	case "webp":
		b, webpErr := EncodeWebPLosslessBytes(img)
		if webpErr == nil {
			return b, "image/webp", nil
		}
		// Automatic PNG fallback when WebP lossless constraints cannot be met.
		pngBytes, pngErr := EncodePNGBytes(img)
		if pngErr != nil {
			return nil, "", fmt.Errorf("webp encode (%v) and png fallback (%w)", webpErr, pngErr)
		}
		return pngBytes, "image/png", nil
	case "png":
		pngBytes, err := EncodePNGBytes(img)
		if err != nil {
			return nil, "", fmt.Errorf("png encode: %w", err)
		}
		return pngBytes, "image/png", nil
	default:
		return nil, "", fmt.Errorf("unsupported screenshot format %q (use jpeg, webp, or png)", format)
	}
}

// EncodePNGBytes encodes img as a fast PNG suitable for screenshots.
func EncodePNGBytes(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, errors.New("nil image")
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EncodeWebPLosslessBytes encodes img into a complete RFC 9649 RIFF/WEBP lossless VP8L byte slice.
func EncodeWebPLosslessBytes(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := EncodeWebPLossless(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EncodeWebPLossless writes an RFC 9649 compliant lossless WebP (RIFF....WEBPVP8L)
// bitstream of img to w using SubtractGreen transform, LZ77 backward references
// with 2D distance mapping, 64-entry color cache, and canonical Huffman prefix codes.
func EncodeWebPLossless(w io.Writer, img image.Image) error {
	if img == nil {
		return errors.New("imgenc: nil image")
	}
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width <= 0 || height <= 0 {
		return fmt.Errorf("imgenc: invalid image dimensions %dx%d", width, height)
	}
	if width > vp8lMaxDimension || height > vp8lMaxDimension {
		return fmt.Errorf("imgenc: image dimensions %dx%d exceed VP8L maximum %d", width, height, vp8lMaxDimension)
	}

	pixels, alphaIsUsed := extractARGB(img)
	applySubtractGreen(pixels)

	vp8lPayload := encodeVP8LBitstream(width, height, alphaIsUsed, pixels)

	pad := len(vp8lPayload) & 1
	riffSize := uint32(4 + 8 + len(vp8lPayload) + pad)

	var header [20]byte
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], riffSize)
	copy(header[8:12], "WEBP")
	copy(header[12:16], "VP8L")
	binary.LittleEndian.PutUint32(header[16:20], uint32(len(vp8lPayload)))

	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if _, err := w.Write(vp8lPayload); err != nil {
		return err
	}
	if pad == 1 {
		if _, err := w.Write([]byte{0}); err != nil {
			return err
		}
	}
	return nil
}

// extractARGB converts img into packed 0xAARRGGBB pixels in row-major order and reports
// whether any pixel has alpha != 255.
func extractARGB(img image.Image) ([]uint32, bool) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	pixels := make([]uint32, w*h)
	alphaUsed := false

	switch src := img.(type) {
	case *image.RGBA:
		// image.RGBA stores alpha-premultiplied RGB; VP8L expects straight (non-premultiplied) ARGB.
		for y := 0; y < h; y++ {
			rowOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			dstOff := y * w
			for x := 0; x < w; x++ {
				off := rowOff + x*4
				r := uint32(src.Pix[off])
				g := uint32(src.Pix[off+1])
				bl := uint32(src.Pix[off+2])
				a := uint32(src.Pix[off+3])
				if a != 255 {
					alphaUsed = true
					if a == 0 {
						r, g, bl = 0, 0, 0
					} else {
						r = min(255, (r*255+a/2)/a)
						g = min(255, (g*255+a/2)/a)
						bl = min(255, (bl*255+a/2)/a)
					}
				}
				pixels[dstOff+x] = (a << 24) | (r << 16) | (g << 8) | bl
			}
		}
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			rowOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			dstOff := y * w
			for x := 0; x < w; x++ {
				off := rowOff + x*4
				r := uint32(src.Pix[off])
				g := uint32(src.Pix[off+1])
				bl := uint32(src.Pix[off+2])
				a := uint32(src.Pix[off+3])
				if a != 255 {
					alphaUsed = true
				}
				pixels[dstOff+x] = (a << 24) | (r << 16) | (g << 8) | bl
			}
		}
	default:
		// color.Color.RGBA() returns alpha-premultiplied 16-bit channels; un-premultiply into straight ARGB.
		for y := 0; y < h; y++ {
			dstOff := y * w
			for x := 0; x < w; x++ {
				r16, g16, b16, a16 := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				var r, g, bl uint32
				a := a16 >> 8
				if a16 != 0xffff {
					alphaUsed = true
					if a16 > 0 {
						r = min(255, ((r16*0xffff+a16/2)/a16)>>8)
						g = min(255, ((g16*0xffff+a16/2)/a16)>>8)
						bl = min(255, ((b16*0xffff+a16/2)/a16)>>8)
					}
				} else {
					r = r16 >> 8
					g = g16 >> 8
					bl = b16 >> 8
				}
				pixels[dstOff+x] = (a << 24) | (r << 16) | (g << 8) | bl
			}
		}
	}
	return pixels, alphaUsed
}

// applySubtractGreen applies RFC 9649 Section 3.4.3 forward SubtractGreen in place.
func applySubtractGreen(pixels []uint32) {
	for i, px := range pixels {
		a := px & 0xff000000
		r := (px >> 16) & 0xff
		g := (px >> 8) & 0xff
		b := px & 0xff
		r = (r - g) & 0xff
		b = (b - g) & 0xff
		pixels[i] = a | (r << 16) | (g << 8) | b
	}
}

type tokenKind uint8

const (
	tokLiteral tokenKind = iota
	tokCache
	tokCopy
)

type lzToken struct {
	kind     tokenKind
	argb     uint32 // tokLiteral
	cacheIdx uint16 // tokCache
	length   uint16 // tokCopy (1..4096)
	distCode uint32 // tokCopy (1..1048576)
}

func encodeVP8LBitstream(width, height int, alphaIsUsed bool, pixels []uint32) []byte {
	numPixels := len(pixels)

	colorCacheBits := 0
	if numPixels >= 64 {
		colorCacheBits = 6 // 64-entry color cache
	}
	cacheSize := 0
	if colorCacheBits > 0 {
		cacheSize = 1 << colorCacheBits
	}

	tokens := tokenizeLZ77AndCache(width, pixels, colorCacheBits)

	greenSize := 256 + vp8lNumLenCodes + cacheSize
	greenFreq := make([]uint32, greenSize)
	redFreq := make([]uint32, 256)
	blueFreq := make([]uint32, 256)
	alphaFreq := make([]uint32, 256)
	distFreq := make([]uint32, vp8lNumDistCodes)

	for _, t := range tokens {
		switch t.kind {
		case tokLiteral:
			a := (t.argb >> 24) & 0xff
			r := (t.argb >> 16) & 0xff
			g := (t.argb >> 8) & 0xff
			b := t.argb & 0xff
			greenFreq[g]++
			redFreq[r]++
			blueFreq[b]++
			alphaFreq[a]++
		case tokCache:
			greenFreq[256+vp8lNumLenCodes+int(t.cacheIdx)]++
		case tokCopy:
			lenSym, _, _ := encodePrefixCode(int(t.length))
			distSym, _, _ := encodePrefixCode(int(t.distCode))
			greenFreq[256+lenSym]++
			distFreq[distSym]++
		}
	}

	var bw bitWriter
	bw.buf = make([]byte, 0, max(64, numPixels/2))

	// 1. VP8L 5-byte header (RFC 9649 Section 3.3).
	bw.writeBits(vp8lSignature, 8)
	bw.writeBits(uint32(width-1), 14)
	bw.writeBits(uint32(height-1), 14)
	if alphaIsUsed {
		bw.writeBits(1, 1)
	} else {
		bw.writeBits(0, 1)
	}
	bw.writeBits(0, 3) // version_number = 0

	// 2. Transforms: SubtractGreen (transform_type = 2), then no more transforms.
	bw.writeBits(1, 1) // transform_present = 1
	bw.writeBits(2, 2) // SUBTRACT_GREEN_TRANSFORM
	bw.writeBits(0, 1) // no more transforms

	// 3. Color cache header (RFC 9649 Section 3.5.2.3).
	if colorCacheBits > 0 {
		bw.writeBits(1, 1)
		bw.writeBits(uint32(colorCacheBits), 4)
	} else {
		bw.writeBits(0, 1)
	}

	// 4. Meta prefix codes: single group (use_meta = 0).
	bw.writeBits(0, 1)

	// 5. Write the 5 canonical prefix codes in spec order:
	//    Green+Length+Cache, Red, Blue, Alpha, Distance.
	greenCode := writePrefixCode(&bw, greenFreq)
	redCode := writePrefixCode(&bw, redFreq)
	blueCode := writePrefixCode(&bw, blueFreq)
	alphaCode := writePrefixCode(&bw, alphaFreq)
	distCode := writePrefixCode(&bw, distFreq)

	// 6. Entropy-coded image tokens.
	for _, t := range tokens {
		switch t.kind {
		case tokLiteral:
			a := (t.argb >> 24) & 0xff
			r := (t.argb >> 16) & 0xff
			g := (t.argb >> 8) & 0xff
			b := t.argb & 0xff
			greenCode.write(&bw, int(g))
			redCode.write(&bw, int(r))
			blueCode.write(&bw, int(b))
			alphaCode.write(&bw, int(a))
		case tokCache:
			greenCode.write(&bw, 256+vp8lNumLenCodes+int(t.cacheIdx))
		case tokCopy:
			lenSym, lenEB, lenEV := encodePrefixCode(int(t.length))
			greenCode.write(&bw, 256+lenSym)
			if lenEB > 0 {
				bw.writeBits(lenEV, lenEB)
			}
			distSym, distEB, distEV := encodePrefixCode(int(t.distCode))
			distCode.write(&bw, distSym)
			if distEB > 0 {
				bw.writeBits(distEV, distEB)
			}
		}
	}

	bw.flush()
	return bw.buf
}

func colorCacheIndex(argb uint32, cacheBits int) int {
	return int((argb * vp8lColorCacheHash) >> uint(32-cacheBits))
}

func tokenizeLZ77AndCache(width int, pixels []uint32, colorCacheBits int) []lzToken {
	n := len(pixels)
	tokens := make([]lzToken, 0, n/2+16)

	var cache []uint32
	var cacheValid []bool
	if colorCacheBits > 0 {
		size := 1 << colorCacheBits
		cache = make([]uint32, size)
		cacheValid = make([]bool, size)
	}

	const hashBits = 15
	const hashSize = 1 << hashBits
	hashTable := make([]int32, hashSize)
	for i := range hashTable {
		hashTable[i] = -1
	}

	hash2 := func(pos int) uint32 {
		p0 := pixels[pos]
		p1 := pixels[pos+1]
		return ((p0 * 0x1e35a7bd) ^ (p1 * 0x9e3779b1)) >> (32 - hashBits)
	}

	matchLen := func(a, b, limit int) int {
		l := 0
		for l < limit && pixels[a+l] == pixels[b+l] {
			l++
		}
		return l
	}

	insertPos := func(pos int) {
		if colorCacheBits > 0 {
			px := pixels[pos]
			idx := colorCacheIndex(px, colorCacheBits)
			cache[idx] = px
			cacheValid[idx] = true
		}
		if pos+1 < n {
			hashTable[hash2(pos)] = int32(pos)
		}
	}

	for i := 0; i < n; {
		rem := n - i
		maxLen := rem
		if maxLen > vp8lMaxLZ77Length {
			maxLen = vp8lMaxLZ77Length
		}

		bestLen := 0
		bestDist := 0

		// 1. Horizontal RLE (dist = 1) — extremely common in desktop UI screenshots.
		if i >= 1 && pixels[i] == pixels[i-1] {
			l := matchLen(i-1, i, maxLen)
			if l >= 2 {
				bestLen = l
				bestDist = 1
			}
		}

		// 2. Direct vertical copy from previous scanline (dist = width).
		if bestLen < maxLen && i >= width && width <= vp8lMaxDistance && pixels[i] == pixels[i-width] {
			l := matchLen(i-width, i, maxLen)
			if l > bestLen && l >= 2 {
				bestLen = l
				bestDist = width
			}
		}

		// 3. Hash-table LZ77 match lookup.
		if bestLen < maxLen && i+1 < n {
			cand := int(hashTable[hash2(i)])
			if cand >= 0 {
				dist := i - cand
				if dist >= 1 && dist <= vp8lMaxDistance && pixels[cand] == pixels[i] {
					l := matchLen(cand, i, maxLen)
					if l >= 3 && l > bestLen {
						bestLen = l
						bestDist = dist
					}
				}
			}
		}

		if bestLen >= 2 {
			dc := distanceToPlaneCode(width, bestDist)
			tokens = append(tokens, lzToken{
				kind:     tokCopy,
				length:   uint16(bestLen),
				distCode: uint32(dc),
			})
			for k := 0; k < bestLen; k++ {
				insertPos(i + k)
			}
			i += bestLen
			continue
		}

		px := pixels[i]
		if colorCacheBits > 0 {
			idx := colorCacheIndex(px, colorCacheBits)
			if cacheValid[idx] && cache[idx] == px {
				tokens = append(tokens, lzToken{
					kind:     tokCache,
					cacheIdx: uint16(idx),
				})
				insertPos(i)
				i++
				continue
			}
		}

		tokens = append(tokens, lzToken{
			kind: tokLiteral,
			argb: px,
		})
		insertPos(i)
		i++
	}

	return tokens
}

// planeCodeToDistance decodes a 1-based VP8L distance code to a 1-based scanline pixel distance.
func planeCodeToDistance(width, planeCode int) int {
	if planeCode > 120 {
		return planeCode - 120
	}
	d := distanceMap[planeCode-1]
	dist := int(d[0]) + int(d[1])*width
	if dist < 1 {
		return 1
	}
	return dist
}

// distanceToPlaneCode maps a 1-based scanline pixel distance to its most compact 1-based VP8L distance code.
func distanceToPlaneCode(width, dist int) int {
	if width > 0 && dist <= 8*width+8 {
		yOffset := dist / width
		xOffset := dist - yOffset*width
		if xOffset > 8 && yOffset < 7 {
			yOffset++
			xOffset -= width
		}
		if yOffset >= 0 && yOffset < 8 && xOffset >= -7 && xOffset <= 8 {
			if code := int(planeCodeLookup[yOffset][xOffset+7]); code > 0 {
				if planeCodeToDistance(width, code) == dist {
					return code
				}
			}
		}
	}
	return dist + 120
}

// encodePrefixCode encodes a positive integer val >= 1 into RFC 9649 Section 3.5.2.2
// prefix symbol + extra bits.
func encodePrefixCode(val int) (symbol int, extraBits uint, extraVal uint32) {
	if val <= 4 {
		return val - 1, 0, 0
	}
	v := uint32(val - 1)
	highestBit := bits.Len32(v) - 1
	secondBit := int((v >> uint(highestBit-1)) & 1)
	extraBits = uint(highestBit - 1)
	symbol = 2*highestBit + secondBit
	extraVal = v & ((1 << extraBits) - 1)
	return symbol, extraBits, extraVal
}

type bitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (bw *bitWriter) writeBits(val uint32, n uint) {
	if n == 0 {
		return
	}
	bw.acc |= uint64(val&((1<<n)-1)) << bw.nbits
	bw.nbits += n
	for bw.nbits >= 8 {
		bw.buf = append(bw.buf, byte(bw.acc))
		bw.acc >>= 8
		bw.nbits -= 8
	}
}

func (bw *bitWriter) flush() {
	if bw.nbits > 0 {
		bw.buf = append(bw.buf, byte(bw.acc))
		bw.acc = 0
		bw.nbits = 0
	}
}

type prefixEncoder struct {
	lengths []uint8
	codes   []uint32 // already bit-reversed for LSB-first emission
}

func (p *prefixEncoder) write(bw *bitWriter, sym int) {
	if n := uint(p.lengths[sym]); n > 0 {
		bw.writeBits(p.codes[sym], n)
	}
}

func writePrefixCode(bw *bitWriter, freqs []uint32) prefixEncoder {
	alphabetSize := len(freqs)
	var active []int
	for sym, f := range freqs {
		if f > 0 {
			active = append(active, sym)
		}
	}

	// Case 0: unused alphabet -> emit minimal 1-symbol simple code for symbol 0.
	if len(active) == 0 {
		bw.writeBits(1, 1) // is_simple_code = 1
		bw.writeBits(0, 1) // num_symbols - 1 = 0 (1 symbol)
		bw.writeBits(0, 1) // is_first_8bits = 0
		bw.writeBits(0, 1) // symbol0 = 0
		return prefixEncoder{
			lengths: make([]uint8, alphabetSize),
			codes:   make([]uint32, alphabetSize),
		}
	}

	// Case 1: 1 symbol < 256 -> Simple 1-symbol code (0 bits per symbol!).
	if len(active) == 1 && active[0] < 256 {
		sym0 := active[0]
		bw.writeBits(1, 1) // is_simple_code = 1
		bw.writeBits(0, 1) // num_symbols - 1 = 0 (1 symbol)
		if sym0 <= 1 {
			bw.writeBits(0, 1)
			bw.writeBits(uint32(sym0), 1)
		} else {
			bw.writeBits(1, 1)
			bw.writeBits(uint32(sym0), 8)
		}
		return prefixEncoder{
			lengths: make([]uint8, alphabetSize),
			codes:   make([]uint32, alphabetSize),
		}
	}

	// Case 2: 2 symbols both < 256 -> Simple 2-symbol code (1 bit per symbol).
	if len(active) == 2 && active[0] < 256 && active[1] < 256 {
		sym0, sym1 := active[0], active[1]
		bw.writeBits(1, 1) // is_simple_code = 1
		bw.writeBits(1, 1) // num_symbols - 1 = 1 (2 symbols)
		if sym0 <= 1 {
			bw.writeBits(0, 1)
			bw.writeBits(uint32(sym0), 1)
		} else {
			bw.writeBits(1, 1)
			bw.writeBits(uint32(sym0), 8)
		}
		bw.writeBits(uint32(sym1), 8)

		lengths := make([]uint8, alphabetSize)
		codes := make([]uint32, alphabetSize)
		lengths[sym0] = 1
		codes[sym0] = 0
		lengths[sym1] = 1
		codes[sym1] = 1
		return prefixEncoder{lengths: lengths, codes: codes}
	}

	// Case 3: Normal canonical Huffman prefix code (RFC 9649 Section 3.6.2.2).
	workFreqs := freqs
	if len(active) == 1 {
		// Single symbol >= 256 cannot use Simple code; pair with dummy symbol 0
		// so the Normal prefix tree has exact Kraft sum == 1.
		workFreqs = append([]uint32(nil), freqs...)
		workFreqs[0] = 1
	}

	lengths := buildCodeLengths(workFreqs, 15)
	codes := buildCanonicalCodes(lengths)

	bw.writeBits(0, 1) // is_simple_code = 0

	// RLE-encode lengths[0..alphabetSize-1] using code-length symbols 0..18.
	clTokens := encodeCodeLengthsRLE(lengths)

	var clFreqs [vp8lNumCLSymbols]uint32
	clActiveCount := 0
	lastCLSym := 0
	for _, tok := range clTokens {
		if clFreqs[tok.sym] == 0 {
			clActiveCount++
			lastCLSym = int(tok.sym)
		}
		clFreqs[tok.sym]++
	}
	if clActiveCount == 1 {
		// Guarantee complete Kraft-sum == 1 tree for the 19-symbol code-length alphabet.
		dummy := (lastCLSym + 1) % vp8lNumCLSymbols
		clFreqs[dummy] = 1
	}

	clLengths := buildCodeLengths(clFreqs[:], 7)
	clCodes := buildCanonicalCodes(clLengths)

	numCL := 4
	for i := vp8lNumCLSymbols - 1; i >= 4; i-- {
		if clLengths[codeLengthCodeOrder[i]] > 0 {
			numCL = i + 1
			break
		}
	}

	bw.writeBits(uint32(numCL-4), 4)
	for i := 0; i < numCL; i++ {
		bw.writeBits(uint32(clLengths[codeLengthCodeOrder[i]]), 3)
	}
	bw.writeBits(0, 1) // use_max_symbol = 0 (decode full alphabetSize)

	for _, tok := range clTokens {
		bw.writeBits(clCodes[tok.sym], uint(clLengths[tok.sym]))
		if tok.extraBits > 0 {
			bw.writeBits(uint32(tok.extraVal), uint(tok.extraBits))
		}
	}

	return prefixEncoder{lengths: lengths, codes: codes}
}

type clToken struct {
	sym       uint8
	extraBits uint8
	extraVal  uint8
}

func encodeCodeLengthsRLE(lengths []uint8) []clToken {
	tokens := make([]clToken, 0, len(lengths))
	prevNonZero := uint8(8) // RFC 9649 Section 3.6.2.2 default previous non-zero length
	n := len(lengths)

	for i := 0; i < n; {
		v := lengths[i]
		run := 1
		for i+run < n && lengths[i+run] == v {
			run++
		}

		if v == 0 {
			rem := run
			for rem >= 11 {
				chunk := min(rem, 138)
				tokens = append(tokens, clToken{sym: 18, extraBits: 7, extraVal: uint8(chunk - 11)})
				rem -= chunk
			}
			for rem >= 3 {
				chunk := min(rem, 10)
				tokens = append(tokens, clToken{sym: 17, extraBits: 3, extraVal: uint8(chunk - 3)})
				rem -= chunk
			}
			for rem > 0 {
				tokens = append(tokens, clToken{sym: 0})
				rem--
			}
		} else {
			rem := run
			if v != prevNonZero {
				tokens = append(tokens, clToken{sym: v})
				prevNonZero = v
				rem--
			}
			for rem >= 3 {
				chunk := min(rem, 6)
				tokens = append(tokens, clToken{sym: 16, extraBits: 2, extraVal: uint8(chunk - 3)})
				rem -= chunk
			}
			for rem > 0 {
				tokens = append(tokens, clToken{sym: v})
				rem--
			}
		}
		i += run
	}
	return tokens
}

type huffNode struct {
	freq  uint64
	sym   int
	left  *huffNode
	right *huffNode
}

type huffHeap []*huffNode

func (h huffHeap) Len() int { return len(h) }
func (h huffHeap) Less(i, j int) bool {
	if h[i].freq != h[j].freq {
		return h[i].freq < h[j].freq
	}
	return h[i].sym < h[j].sym
}
func (h huffHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *huffHeap) Push(x any)   { *h = append(*h, x.(*huffNode)) }
func (h *huffHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return item
}

type symFreq struct {
	sym   int
	freq  uint32
	depth int
}

// buildCodeLengths constructs length-limited canonical Huffman code lengths (1..maxBits)
// guaranteeing an exact complete Kraft sum of 2^maxBits whenever >= 2 symbols are active.
func buildCodeLengths(freqs []uint32, maxBits int) []uint8 {
	lengths := make([]uint8, len(freqs))
	var active []symFreq
	for sym, f := range freqs {
		if f > 0 {
			active = append(active, symFreq{sym: sym, freq: f})
		}
	}
	if len(active) == 0 {
		return lengths
	}
	if len(active) == 1 {
		lengths[active[0].sym] = 1
		return lengths
	}

	// Build optimal unconstrained Huffman tree using deterministic min-heap.
	h := make(huffHeap, len(active))
	for i, sf := range active {
		h[i] = &huffNode{freq: uint64(sf.freq), sym: sf.sym}
	}
	heap.Init(&h)
	for h.Len() > 1 {
		a := heap.Pop(&h).(*huffNode)
		b := heap.Pop(&h).(*huffNode)
		heap.Push(&h, &huffNode{
			freq:  a.freq + b.freq,
			sym:   min(a.sym, b.sym),
			left:  a,
			right: b,
		})
	}

	root := h[0]
	depthBySym := make(map[int]int, len(active))
	var walk func(node *huffNode, d int)
	walk = func(node *huffNode, d int) {
		if node.left == nil && node.right == nil {
			depthBySym[node.sym] = d
			return
		}
		walk(node.left, d+1)
		walk(node.right, d+1)
	}
	walk(root, 0)

	// Sort active symbols by frequency descending (ties by symbol ascending).
	sort.Slice(active, func(i, j int) bool {
		if active[i].freq != active[j].freq {
			return active[i].freq > active[j].freq
		}
		return active[i].sym < active[j].sym
	})

	target := 1 << uint(maxBits)
	kraft := 0
	clamped := false
	for i := range active {
		d := depthBySym[active[i].sym]
		if d < 1 {
			d = 1
		}
		if d > maxBits {
			d = maxBits
			clamped = true
		}
		active[i].depth = d
		kraft += 1 << uint(maxBits-d)
	}

	if clamped || kraft != target {
		// Phase 1: push deepest non-max symbols deeper until Kraft sum <= target.
		for kraft > target {
			bestIdx := -1
			bestDepth := -1
			for i := len(active) - 1; i >= 0; i-- {
				if active[i].depth < maxBits && active[i].depth > bestDepth {
					bestDepth = active[i].depth
					bestIdx = i
				}
			}
			if bestIdx < 0 {
				break
			}
			active[bestIdx].depth++
			kraft -= 1 << uint(maxBits-active[bestIdx].depth)
		}
		// Phase 2: pull most frequent symbols shallower until Kraft sum == target.
		for kraft < target {
			deficit := target - kraft
			progressed := false
			for i := 0; i < len(active); i++ {
				if active[i].depth > 1 {
					gain := 1 << uint(maxBits-active[i].depth)
					if gain <= deficit {
						active[i].depth--
						kraft += gain
						deficit -= gain
						progressed = true
						if deficit == 0 {
							break
						}
					}
				}
			}
			if !progressed {
				break
			}
		}
	}

	for _, sf := range active {
		lengths[sf.sym] = uint8(sf.depth)
	}
	return lengths
}

// buildCanonicalCodes assigns RFC 9649 canonical Huffman codes and returns them
// bit-reversed for direct LSB-first writing into the VP8L bitstream.
func buildCanonicalCodes(lengths []uint8) []uint32 {
	var blCount [16]uint32
	for _, l := range lengths {
		if l > 0 && int(l) < len(blCount) {
			blCount[l]++
		}
	}

	var nextCode [16]uint32
	var code uint32
	for bitsLen := 1; bitsLen < len(blCount); bitsLen++ {
		code = (code + blCount[bitsLen-1]) << 1
		nextCode[bitsLen] = code
	}

	codes := make([]uint32, len(lengths))
	for sym, l := range lengths {
		if l > 0 {
			c := nextCode[l]
			nextCode[l]++
			codes[sym] = reverseBits(c, uint(l))
		}
	}
	return codes
}

func reverseBits(code uint32, length uint) uint32 {
	return bits.Reverse32(code) >> (32 - length)
}
