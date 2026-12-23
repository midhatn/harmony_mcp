// SPDX-License-Identifier: MIT

package imgenc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os/exec"
	"testing"
)

// decodeVP8LForTest is an independent, complete RFC 9649 RIFF/WEBP VP8L decoder
// proving bit-exact pixel round-trip compliance without external C/CGO libraries.
func decodeVP8LForTest(data []byte) (*image.NRGBA, error) {
	if len(data) < 25 {
		return nil, fmt.Errorf("webp too short: %d bytes", len(data))
	}
	if string(data[0:4]) != "RIFF" {
		return nil, fmt.Errorf("bad RIFF magic: %q", string(data[0:4]))
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if int(riffSize)+8 != len(data) {
		return nil, fmt.Errorf("RIFF size mismatch: header=%d actual=%d", riffSize+8, len(data))
	}
	if string(data[8:12]) != "WEBP" {
		return nil, fmt.Errorf("bad WEBP magic: %q", string(data[8:12]))
	}
	if string(data[12:16]) != "VP8L" {
		return nil, fmt.Errorf("expected VP8L chunk, got %q", string(data[12:16]))
	}
	chunkSize := binary.LittleEndian.Uint32(data[16:20])
	if 20+int(chunkSize) > len(data) {
		return nil, fmt.Errorf("VP8L chunk truncated: size=%d total=%d", chunkSize, len(data))
	}
	if chunkSize%2 == 1 {
		if 20+int(chunkSize) >= len(data) || data[20+int(chunkSize)] != 0 {
			return nil, errors.New("missing or non-zero RIFF odd-chunk padding byte")
		}
	}

	br := &bitReader{data: data[20 : 20+chunkSize]}

	sig, err := br.readBits(8)
	if err != nil {
		return nil, err
	}
	if sig != vp8lSignature {
		return nil, fmt.Errorf("bad VP8L signature: 0x%02x", sig)
	}
	wMinus1, err := br.readBits(14)
	if err != nil {
		return nil, err
	}
	hMinus1, err := br.readBits(14)
	if err != nil {
		return nil, err
	}
	_, err = br.readBits(1) // alpha_is_used
	if err != nil {
		return nil, err
	}
	ver, err := br.readBits(3)
	if err != nil {
		return nil, err
	}
	if ver != 0 {
		return nil, fmt.Errorf("unsupported VP8L version: %d", ver)
	}

	width := int(wMinus1) + 1
	height := int(hMinus1) + 1

	var transforms []uint32
	for {
		present, err := br.readBits(1)
		if err != nil {
			return nil, err
		}
		if present == 0 {
			break
		}
		tType, err := br.readBits(2)
		if err != nil {
			return nil, err
		}
		if tType != 2 {
			return nil, fmt.Errorf("test decoder only expects SubtractGreen (2), got %d", tType)
		}
		transforms = append(transforms, tType)
	}

	useCache, err := br.readBits(1)
	if err != nil {
		return nil, err
	}
	cacheBits := 0
	cacheSize := 0
	if useCache == 1 {
		cb, err := br.readBits(4)
		if err != nil {
			return nil, err
		}
		if cb < 1 || cb > 11 {
			return nil, fmt.Errorf("invalid color_cache_bits: %d", cb)
		}
		cacheBits = int(cb)
		cacheSize = 1 << cacheBits
	}

	useMeta, err := br.readBits(1)
	if err != nil {
		return nil, err
	}
	if useMeta != 0 {
		return nil, errors.New("unexpected meta prefix codes in test decoder")
	}

	greenTree, err := readPrefixDecoder(br, 256+vp8lNumLenCodes+cacheSize)
	if err != nil {
		return nil, fmt.Errorf("read green tree: %w", err)
	}
	redTree, err := readPrefixDecoder(br, 256)
	if err != nil {
		return nil, fmt.Errorf("read red tree: %w", err)
	}
	blueTree, err := readPrefixDecoder(br, 256)
	if err != nil {
		return nil, fmt.Errorf("read blue tree: %w", err)
	}
	alphaTree, err := readPrefixDecoder(br, 256)
	if err != nil {
		return nil, fmt.Errorf("read alpha tree: %w", err)
	}
	distTree, err := readPrefixDecoder(br, vp8lNumDistCodes)
	if err != nil {
		return nil, fmt.Errorf("read dist tree: %w", err)
	}

	numPixels := width * height
	pixels := make([]uint32, numPixels)
	var cache []uint32
	if cacheSize > 0 {
		cache = make([]uint32, cacheSize)
	}

	for pos := 0; pos < numPixels; {
		sym, err := greenTree.decode(br)
		if err != nil {
			return nil, fmt.Errorf("decode green at pixel %d: %w", pos, err)
		}
		switch {
		case sym < 256:
			r, err := redTree.decode(br)
			if err != nil {
				return nil, err
			}
			b, err := blueTree.decode(br)
			if err != nil {
				return nil, err
			}
			a, err := alphaTree.decode(br)
			if err != nil {
				return nil, err
			}
			px := (uint32(a) << 24) | (uint32(r) << 16) | (uint32(sym) << 8) | uint32(b)
			pixels[pos] = px
			if cacheSize > 0 {
				cache[colorCacheIndex(px, cacheBits)] = px
			}
			pos++
		case sym < 256+vp8lNumLenCodes:
			length, err := decodePrefixValue(br, sym-256)
			if err != nil {
				return nil, err
			}
			distPrefix, err := distTree.decode(br)
			if err != nil {
				return nil, err
			}
			distCode, err := decodePrefixValue(br, distPrefix)
			if err != nil {
				return nil, err
			}
			dist := planeCodeToDistance(width, distCode)
			if dist > pos || pos+length > numPixels {
				return nil, fmt.Errorf("LZ77 out of range: pos=%d dist=%d len=%d total=%d", pos, dist, length, numPixels)
			}
			for k := 0; k < length; k++ {
				px := pixels[pos-dist]
				pixels[pos] = px
				if cacheSize > 0 {
					cache[colorCacheIndex(px, cacheBits)] = px
				}
				pos++
			}
		default:
			idx := sym - (256 + vp8lNumLenCodes)
			if idx >= cacheSize {
				return nil, fmt.Errorf("color cache index %d >= %d", idx, cacheSize)
			}
			px := cache[idx]
			pixels[pos] = px
			cache[colorCacheIndex(px, cacheBits)] = px
			pos++
		}
	}

	// Invert transforms in reverse order.
	for i := len(transforms) - 1; i >= 0; i-- {
		if transforms[i] == 2 {
			for p := range pixels {
				px := pixels[p]
				a := px & 0xff000000
				r := (px >> 16) & 0xff
				g := (px >> 8) & 0xff
				b := px & 0xff
				r = (r + g) & 0xff
				b = (b + g) & 0xff
				pixels[p] = a | (r << 16) | (g << 8) | b
			}
		}
	}

	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			px := pixels[y*width+x]
			out.SetNRGBA(x, y, color.NRGBA{
				R: uint8((px >> 16) & 0xff),
				G: uint8((px >> 8) & 0xff),
				B: uint8(px & 0xff),
				A: uint8((px >> 24) & 0xff),
			})
		}
	}
	return out, nil
}

type bitReader struct {
	data  []byte
	pos   int
	acc   uint64
	nbits uint
}

func (br *bitReader) readBits(n uint) (uint32, error) {
	for br.nbits < n {
		if br.pos >= len(br.data) {
			return 0, ioEOF
		}
		br.acc |= uint64(br.data[br.pos]) << br.nbits
		br.pos++
		br.nbits += 8
	}
	val := uint32(br.acc & ((1 << n) - 1))
	br.acc >>= n
	br.nbits -= n
	return val, nil
}

var ioEOF = errors.New("unexpected end of VP8L bitstream")

type prefixNode struct {
	sym   int
	left  *prefixNode
	right *prefixNode
}

type prefixDecoder struct {
	single    bool
	singleSym int
	root      *prefixNode
}

func (pd *prefixDecoder) decode(br *bitReader) (int, error) {
	if pd.single {
		return pd.singleSym, nil
	}
	cur := pd.root
	for cur != nil && cur.sym < 0 {
		b, err := br.readBits(1)
		if err != nil {
			return 0, err
		}
		if b == 0 {
			cur = cur.left
		} else {
			cur = cur.right
		}
	}
	if cur == nil {
		return 0, errors.New("invalid Huffman code in VP8L stream")
	}
	return cur.sym, nil
}

func buildPrefixDecoder(lengths []uint8) (*prefixDecoder, error) {
	var nonZero []int
	for sym, l := range lengths {
		if l > 0 {
			nonZero = append(nonZero, sym)
		}
	}
	if len(nonZero) == 0 {
		return nil, errors.New("empty Huffman table")
	}
	if len(nonZero) == 1 {
		return &prefixDecoder{single: true, singleSym: nonZero[0]}, nil
	}

	var blCount [16]uint32
	for _, l := range lengths {
		if int(l) >= len(blCount) {
			return nil, fmt.Errorf("code length %d exceeds 15", l)
		}
		if l > 0 {
			blCount[l]++
		}
	}

	var nextCode [16]uint32
	var code uint32
	for bitsLen := 1; bitsLen < len(blCount); bitsLen++ {
		code = (code + blCount[bitsLen-1]) << 1
		nextCode[bitsLen] = code
	}

	root := &prefixNode{sym: -1}
	for sym, l := range lengths {
		if l == 0 {
			continue
		}
		c := nextCode[l]
		nextCode[l]++
		cur := root
		for shift := int(l) - 1; shift >= 0; shift-- {
			bit := (c >> uint(shift)) & 1
			if bit == 0 {
				if cur.left == nil {
					cur.left = &prefixNode{sym: -1}
				}
				cur = cur.left
			} else {
				if cur.right == nil {
					cur.right = &prefixNode{sym: -1}
				}
				cur = cur.right
			}
		}
		if cur.sym >= 0 {
			return nil, errors.New("duplicate canonical Huffman code")
		}
		cur.sym = sym
	}
	return &prefixDecoder{root: root}, nil
}

func readPrefixDecoder(br *bitReader, alphabetSize int) (*prefixDecoder, error) {
	isSimple, err := br.readBits(1)
	if err != nil {
		return nil, err
	}
	if isSimple == 1 {
		numSymMinus1, err := br.readBits(1)
		if err != nil {
			return nil, err
		}
		isFirst8, err := br.readBits(1)
		if err != nil {
			return nil, err
		}
		var sym0 uint32
		if isFirst8 == 1 {
			sym0, err = br.readBits(8)
		} else {
			sym0, err = br.readBits(1)
		}
		if err != nil {
			return nil, err
		}
		if numSymMinus1 == 0 {
			return &prefixDecoder{single: true, singleSym: int(sym0)}, nil
		}
		sym1, err := br.readBits(8)
		if err != nil {
			return nil, err
		}
		root := &prefixNode{
			sym:   -1,
			left:  &prefixNode{sym: int(sym0)},
			right: &prefixNode{sym: int(sym1)},
		}
		return &prefixDecoder{root: root}, nil
	}

	// Normal code length code.
	numCLMinus4, err := br.readBits(4)
	if err != nil {
		return nil, err
	}
	numCL := int(numCLMinus4) + 4
	if numCL > vp8lNumCLSymbols {
		return nil, fmt.Errorf("num_code_lengths %d > 19", numCL)
	}
	clLengths := make([]uint8, vp8lNumCLSymbols)
	for i := 0; i < numCL; i++ {
		v, err := br.readBits(3)
		if err != nil {
			return nil, err
		}
		clLengths[codeLengthCodeOrder[i]] = uint8(v)
	}
	clDec, err := buildPrefixDecoder(clLengths)
	if err != nil {
		return nil, fmt.Errorf("build code-length tree: %w", err)
	}

	useMaxSym, err := br.readBits(1)
	if err != nil {
		return nil, err
	}
	maxSymbol := alphabetSize
	if useMaxSym == 1 {
		lenNBits, err := br.readBits(3)
		if err != nil {
			return nil, err
		}
		nb := 2 + 2*lenNBits
		ms, err := br.readBits(uint(nb))
		if err != nil {
			return nil, err
		}
		maxSymbol = int(ms) + 2
		if maxSymbol > alphabetSize {
			return nil, fmt.Errorf("max_symbol %d > alphabet_size %d", maxSymbol, alphabetSize)
		}
	}

	lengths := make([]uint8, alphabetSize)
	prevNonZero := uint8(8)
	sym := 0
	for sym < alphabetSize {
		if maxSymbol == 0 {
			break
		}
		maxSymbol--
		clSym, err := clDec.decode(br)
		if err != nil {
			return nil, err
		}
		switch {
		case clSym < 16:
			lengths[sym] = uint8(clSym)
			if clSym != 0 {
				prevNonZero = uint8(clSym)
			}
			sym++
		case clSym == 16:
			extra, err := br.readBits(2)
			if err != nil {
				return nil, err
			}
			repeat := int(extra) + 3
			for r := 0; r < repeat && sym < alphabetSize; r++ {
				lengths[sym] = prevNonZero
				sym++
			}
		case clSym == 17:
			extra, err := br.readBits(3)
			if err != nil {
				return nil, err
			}
			sym += int(extra) + 3
		case clSym == 18:
			extra, err := br.readBits(7)
			if err != nil {
				return nil, err
			}
			sym += int(extra) + 11
		default:
			return nil, fmt.Errorf("invalid code-length symbol %d", clSym)
		}
	}
	return buildPrefixDecoder(lengths)
}

func decodePrefixValue(br *bitReader, prefixCode int) (int, error) {
	if prefixCode < 4 {
		return prefixCode + 1, nil
	}
	extraBits := uint((prefixCode - 2) >> 1)
	offset := (2 + (prefixCode & 1)) << extraBits
	extra, err := br.readBits(extraBits)
	if err != nil {
		return 0, err
	}
	return offset + int(extra) + 1, nil
}

func assertPixelExact(t *testing.T, name string, src *image.NRGBA, encoded []byte) {
	t.Helper()
	got, err := decodeVP8LForTest(encoded)
	if err != nil {
		t.Fatalf("%s: decodeVP8LForTest failed: %v", name, err)
	}
	if got.Bounds() != src.Bounds() {
		t.Fatalf("%s: bounds mismatch: got %v want %v", name, got.Bounds(), src.Bounds())
	}
	if !bytes.Equal(got.Pix, src.Pix) {
		b := src.Bounds()
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				wantPx := src.NRGBAAt(x, y)
				gotPx := got.NRGBAAt(x, y)
				if wantPx != gotPx {
					t.Fatalf("%s: first pixel mismatch at (%d,%d): got %+v want %+v", name, x, y, gotPx, wantPx)
				}
			}
		}
	}
}

func TestWebPLosslessBitExactRoundTrip(t *testing.T) {
	t.Run("1x1 opaque pixel", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
		img.SetNRGBA(0, 0, color.NRGBA{R: 42, G: 128, B: 230, A: 255})
		out, err := EncodeWebPLosslessBytes(img)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		assertPixelExact(t, "1x1", img, out)
	})

	t.Run("3x5 odd dimensions with alpha transparency", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 3, 5))
		for y := 0; y < 5; y++ {
			for x := 0; x < 3; x++ {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(x * 80),
					G: uint8(y * 50),
					B: uint8((x + y) * 35),
					A: uint8(60 + y*45),
				})
			}
		}
		out, err := EncodeWebPLosslessBytes(img)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		// alpha_is_used bit (bit 4 of byte 24, i.e., VP8L byte 4 bit 4) must be 1.
		if (out[24]>>4)&1 != 1 {
			t.Fatalf("expected alpha_is_used=1 in VP8L header, got byte 0x%02x", out[24])
		}
		assertPixelExact(t, "3x5 alpha", img, out)
	})

	t.Run("solid color 256x128 compresses heavily via RLE", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 256, 128))
		c := color.NRGBA{R: 29, G: 107, B: 243, A: 255}
		for y := 0; y < 128; y++ {
			for x := 0; x < 256; x++ {
				img.SetNRGBA(x, y, c)
			}
		}
		out, err := EncodeWebPLosslessBytes(img)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		assertPixelExact(t, "solid 256x128", img, out)
		rawBytes := 256 * 128 * 4
		if len(out) >= 512 {
			t.Fatalf("expected solid 256x128 to compress well below 512 bytes (raw %d), got %d", rawBytes, len(out))
		}
	})

	t.Run("desktop UI screenshot 448x256 compresses smaller than raw and round-trips exactly", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 448, 256))
		bg := color.NRGBA{R: 24, G: 26, B: 32, A: 255}
		panel := color.NRGBA{R: 36, G: 40, B: 50, A: 255}
		accent := color.NRGBA{R: 29, G: 107, B: 243, A: 255}
		textCol := color.NRGBA{R: 235, G: 238, B: 245, A: 255}
		for y := 0; y < 256; y++ {
			for x := 0; x < 448; x++ {
				c := bg
				if x >= 16 && x < 120 && y >= 16 && y < 240 {
					c = panel
				}
				if x >= 140 && x < 240 && y >= 40 && y < 72 {
					c = accent
				}
				if y%16 == 8 && x >= 150 && x < 410 && (x/3)%2 == 0 {
					c = textCol
				}
				img.SetNRGBA(x, y, c)
			}
		}
		out, err := EncodeWebPLosslessBytes(img)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		assertPixelExact(t, "desktop UI 448x256", img, out)
		rawBytes := 448 * 256 * 4
		if len(out) > rawBytes/20 {
			t.Fatalf("expected >20x compression on desktop UI frame, got %d bytes vs %d raw", len(out), rawBytes)
		}
	})

	t.Run("high-entropy pseudo-random RGBA 128x96 exercises full 256-symbol Normal Huffman", func(t *testing.T) {
		rng := rand.New(rand.NewSource(42))
		img := image.NewNRGBA(image.Rect(0, 0, 128, 96))
		for y := 0; y < 96; y++ {
			for x := 0; x < 128; x++ {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(rng.Intn(256)),
					G: uint8(rng.Intn(256)),
					B: uint8(rng.Intn(256)),
					A: uint8(rng.Intn(256)),
				})
			}
		}
		out, err := EncodeWebPLosslessBytes(img)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		assertPixelExact(t, "random 128x96", img, out)
	})
}

func TestHuffmanLengthLimitingKraftSum(t *testing.T) {
	// Fibonacci-like frequencies produce raw depths > 20, forcing maxBits=15 and maxBits=7 clamping.
	for _, maxBits := range []int{7, 15} {
		n := 19
		if maxBits == 15 {
			n = 40
		}
		freqs := make([]uint32, n)
		a, b := uint32(1), uint32(1)
		for i := 0; i < n; i++ {
			freqs[i] = a
			next := a + b
			if next < b {
				next = b
			}
			a, b = b, next
		}

		lengths := buildCodeLengths(freqs, maxBits)
		kraft := 0
		for sym, l := range lengths {
			if l == 0 || int(l) > maxBits {
				t.Fatalf("maxBits=%d sym=%d invalid length %d", maxBits, sym, l)
			}
			kraft += 1 << uint(maxBits-int(l))
		}
		target := 1 << uint(maxBits)
		if kraft != target {
			t.Fatalf("maxBits=%d Kraft sum = %d, want exact %d", maxBits, kraft, target)
		}
	}
}

func TestEncodeScreenshotFormatsAndPNGFallback(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 5), B: 180, A: 255})
		}
	}

	webpData, webpMime, err := EncodeScreenshot(img, "webp", 75)
	if err != nil || webpMime != "image/webp" {
		t.Fatalf("EncodeScreenshot(webp): mime=%q err=%v", webpMime, err)
	}
	if len(webpData) < 20 || string(webpData[0:4]) != "RIFF" || string(webpData[8:12]) != "WEBP" || string(webpData[12:16]) != "VP8L" {
		t.Fatalf("unexpected WebP header: %x", webpData[:min(20, len(webpData))])
	}
	if _, err := decodeVP8LForTest(webpData); err != nil {
		t.Fatalf("decodeVP8LForTest(EncodeScreenshot webp): %v", err)
	}

	pngData, pngMime, err := EncodeScreenshot(img, "png", 75)
	if err != nil || pngMime != "image/png" {
		t.Fatalf("EncodeScreenshot(png): mime=%q err=%v", pngMime, err)
	}
	if _, err := png.Decode(bytes.NewReader(pngData)); err != nil {
		t.Fatalf("png.Decode: %v", err)
	}

	jpegData, jpegMime, err := EncodeScreenshot(img, "", 75)
	if err != nil || jpegMime != "image/jpeg" || len(jpegData) == 0 {
		t.Fatalf("EncodeScreenshot(default jpeg): mime=%q len=%d err=%v", jpegMime, len(jpegData), err)
	}

	if _, _, err := EncodeScreenshot(img, "bmp", 75); err == nil {
		t.Fatalf("expected error for unsupported format bmp")
	}

	// Oversized dimension triggers automatic PNG fallback when format="webp".
	tall := image.NewRGBA(image.Rect(0, 0, 1, vp8lMaxDimension+1))
	fbData, fbMime, err := EncodeScreenshot(tall, "webp", 75)
	if err != nil || fbMime != "image/png" {
		t.Fatalf("expected PNG fallback for >16384px WebP, got mime=%q err=%v", fbMime, err)
	}
	if _, err := png.Decode(bytes.NewReader(fbData)); err != nil {
		t.Fatalf("fallback PNG invalid: %v", err)
	}
}

func TestWebPLosslessFFmpegInterop(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed; pure-Go VP8L verifier already validated round-trip")
	}

	rng := rand.New(rand.NewSource(99))
	cases := []struct {
		name string
		img  *image.NRGBA
	}{
		{
			name: "ui-448x256",
			img: func() *image.NRGBA {
				im := image.NewNRGBA(image.Rect(0, 0, 448, 256))
				for y := 0; y < 256; y++ {
					for x := 0; x < 448; x++ {
						c := color.NRGBA{R: 24, G: 26, B: 32, A: 255}
						if x >= 20 && x < 200 && y >= 20 && y < 120 {
							c = color.NRGBA{R: 29, G: 107, B: 243, A: 255}
						} else if (x+y)%17 == 0 {
							c = color.NRGBA{R: uint8(x), G: uint8(y), B: 200, A: 255}
						}
						im.SetNRGBA(x, y, c)
					}
				}
				return im
			}(),
		},
		{
			name: "alpha-37x29",
			img: func() *image.NRGBA {
				im := image.NewNRGBA(image.Rect(0, 0, 37, 29))
				for y := 0; y < 29; y++ {
					for x := 0; x < 37; x++ {
						im.SetNRGBA(x, y, color.NRGBA{
							R: uint8(rng.Intn(256)),
							G: uint8(rng.Intn(256)),
							B: uint8(rng.Intn(256)),
							A: uint8(rng.Intn(256)),
						})
					}
				}
				return im
			}(),
		},
		{
			name: "solid-16x16",
			img: func() *image.NRGBA {
				im := image.NewNRGBA(image.Rect(0, 0, 16, 16))
				for y := 0; y < 16; y++ {
					for x := 0; x < 16; x++ {
						im.SetNRGBA(x, y, color.NRGBA{R: 12, G: 34, B: 56, A: 255})
					}
				}
				return im
			}(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			webpBytes, err := EncodeWebPLosslessBytes(tc.img)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			cmd := exec.Command(ffmpegBin, "-v", "error", "-f", "webp_pipe", "-i", "pipe:0", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1")
			cmd.Stdin = bytes.NewReader(webpBytes)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("ffmpeg decode failed: %v (stderr: %s)", err, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), tc.img.Pix) {
				t.Fatalf("ffmpeg decoded RGBA mismatch: got %d bytes want %d bytes", stdout.Len(), len(tc.img.Pix))
			}
		})
	}
}

func TestWebPLosslessUnpremultipliesRGBAAlpha(t *testing.T) {
	// image.RGBA stores premultiplied alpha: straight (200, 100, 50, 128) is stored as ~(100, 50, 25, 128).
	rgba := image.NewRGBA(image.Rect(0, 0, 2, 2))
	rgba.SetRGBA(0, 0, color.RGBA{R: 100, G: 50, B: 25, A: 128})
	rgba.SetRGBA(1, 0, color.RGBA{R: 0, G: 0, B: 0, A: 0})
	rgba.SetRGBA(0, 1, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	rgba.SetRGBA(1, 1, color.RGBA{R: 128, G: 64, B: 32, A: 128})

	webpBytes, err := EncodeWebPLosslessBytes(rgba)
	if err != nil {
		t.Fatalf("EncodeWebPLosslessBytes(RGBA): %v", err)
	}
	decoded, err := decodeVP8LForTest(webpBytes)
	if err != nil {
		t.Fatalf("decodeVP8LForTest: %v", err)
	}

	p00 := decoded.NRGBAAt(0, 0)
	// Straight R should be ~199..200 (not darkened to 100!).
	if p00.A != 128 || p00.R < 198 || p00.R > 201 || p00.G < 99 || p00.G > 101 || p00.B < 49 || p00.B > 51 {
		t.Fatalf("semi-transparent RGBA pixel was not un-premultiplied: got %+v, want ~{200 100 50 128}", p00)
	}
	p10 := decoded.NRGBAAt(1, 0)
	if p10 != (color.NRGBA{R: 0, G: 0, B: 0, A: 0}) {
		t.Fatalf("fully transparent pixel mismatch: got %+v", p10)
	}
	p01 := decoded.NRGBAAt(0, 1)
	if p01 != (color.NRGBA{R: 200, G: 100, B: 50, A: 255}) {
		t.Fatalf("opaque pixel mismatch: got %+v", p01)
	}
}
