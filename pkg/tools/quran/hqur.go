// SPDX-License-Identifier: MIT

package quran

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"unicode/utf8"
)

const (
	hqurMagic        = "HQUR"
	hqurVersion      = 1
	hqurFlagZlib     = 0x0001
	hqurHeaderSize   = 64
	hqurMaxRawBytes  = 16 * 1024 * 1024
	hqurSurahRecSize = 64
	hqurPageRecSize  = 4
	hqurSajdahSize   = 6
	hqurJuzRecSize   = 4
	hqurAyahRecSize  = 16
)

// hqurParsed holds raw records decoded from a SHA-256 verified HQUR v1 binary pack.
type hqurParsed struct {
	SurahCount  int
	AyahCount   int
	PageCount   int
	SajdahCount int
	JuzCount    int
	Attribution string
	PayloadSHA  string
	Ayahs       []rawAyahRecord
}

type rawAyahRecord struct {
	Surah     int
	Ayah      int
	Page      int
	Juz       int
	HasSajdah bool
	Text      string
}

// ParseHQURv1 decodes and cryptographically verifies a Harmony HQUR v1 (.q4qr) binary pack
// (exact wire-compatible layout shared with harmony-hexagon-v81's C11 engine and builder).
func parseHQURv1(data []byte) (*hqurParsed, error) {
	if len(data) < hqurHeaderSize {
		return nil, fmt.Errorf("HQUR pack truncated: %d bytes < %d-byte header", len(data), hqurHeaderSize)
	}
	if string(data[0:4]) != hqurMagic {
		return nil, fmt.Errorf("invalid HQUR magic %q", string(data[0:4]))
	}
	version := binary.LittleEndian.Uint16(data[4:6])
	if version != hqurVersion {
		return nil, fmt.Errorf("unsupported HQUR version %d (expected %d)", version, hqurVersion)
	}
	flags := binary.LittleEndian.Uint16(data[6:8])
	if flags & ^uint16(hqurFlagZlib) != 0 {
		return nil, fmt.Errorf("unsupported HQUR header flags 0x%04x", flags)
	}
	rawLen := binary.LittleEndian.Uint32(data[8:12])
	storedLen := binary.LittleEndian.Uint32(data[12:16])
	surahCount := binary.LittleEndian.Uint16(data[16:18])
	ayahCount := binary.LittleEndian.Uint32(data[18:22])
	pageCount := binary.LittleEndian.Uint16(data[22:24])
	sajdahCount := binary.LittleEndian.Uint16(data[24:26])
	juzCount := binary.LittleEndian.Uint16(data[26:28])
	reserved := binary.LittleEndian.Uint32(data[28:32])
	expectedSHA := data[32:64]

	if reserved != 0 {
		return nil, fmt.Errorf("invalid HQUR reserved field %d (must be 0)", reserved)
	}
	if rawLen == 0 || rawLen > hqurMaxRawBytes {
		return nil, fmt.Errorf("invalid HQUR raw_payload_len %d (cap %d)", rawLen, hqurMaxRawBytes)
	}
	if int64(storedLen) != int64(len(data)-hqurHeaderSize) {
		return nil, fmt.Errorf("HQUR stored_payload_len mismatch: header=%d actual=%d", storedLen, len(data)-hqurHeaderSize)
	}

	stored := data[hqurHeaderSize:]
	var rawPayload []byte
	if flags&hqurFlagZlib != 0 {
		zr, err := zlib.NewReader(bytes.NewReader(stored))
		if err != nil {
			return nil, fmt.Errorf("HQUR zlib init failed: %w", err)
		}
		defer zr.Close()
		// Read rawLen+1 bytes to enforce strict zip-bomb limit and exact size match.
		limited, err := io.ReadAll(io.LimitReader(zr, int64(rawLen)+1))
		if err != nil {
			return nil, fmt.Errorf("HQUR zlib decompress failed: %w", err)
		}
		if uint64(len(limited)) != uint64(rawLen) {
			return nil, fmt.Errorf("HQUR decompressed size mismatch: got %d, header raw_payload_len=%d", len(limited), rawLen)
		}
		rawPayload = limited
	} else {
		if uint64(len(stored)) != uint64(rawLen) {
			return nil, fmt.Errorf("HQUR raw payload size mismatch: got %d, header raw_payload_len=%d", len(stored), rawLen)
		}
		rawPayload = stored
	}

	actualSHA := sha256.Sum256(rawPayload)
	if subtle.ConstantTimeCompare(actualSHA[:], expectedSHA) != 1 {
		return nil, fmt.Errorf("HQUR SHA-256 verification failed: pack payload is corrupted or tampered")
	}

	// Validate section bounds using uint64 arithmetic to prevent overflow.
	sec1Bytes := uint64(surahCount) * hqurSurahRecSize
	sec2Bytes := uint64(pageCount) * hqurPageRecSize
	sec3Bytes := uint64(sajdahCount) * hqurSajdahSize
	sec4Bytes := uint64(juzCount) * hqurJuzRecSize
	sec5Bytes := uint64(ayahCount) * hqurAyahRecSize
	sec5Offset := sec1Bytes + sec2Bytes + sec3Bytes + sec4Bytes
	sec6Offset := sec5Offset + sec5Bytes
	if sec6Offset+4 > uint64(len(rawPayload)) {
		return nil, fmt.Errorf("HQUR sections exceed payload bounds (%d > %d)", sec6Offset+4, len(rawPayload))
	}

	pool := rawPayload[sec6Offset:]
	attrLen := binary.LittleEndian.Uint32(pool[0:4])
	if uint64(4)+uint64(attrLen)+1 > uint64(len(pool)) {
		return nil, fmt.Errorf("HQUR attribution exceeds string pool bounds")
	}
	if pool[4+attrLen] != 0 {
		return nil, fmt.Errorf("HQUR attribution string missing NUL terminator")
	}
	attrBytes := pool[4 : 4+attrLen]
	if !utf8.Valid(attrBytes) {
		return nil, fmt.Errorf("HQUR attribution is invalid UTF-8")
	}

	ayahs := make([]rawAyahRecord, 0, ayahCount)
	for i := uint32(0); i < ayahCount; i++ {
		off := sec5Offset + uint64(i)*hqurAyahRecSize
		surah := int(binary.LittleEndian.Uint16(rawPayload[off : off+2]))
		ayah := int(binary.LittleEndian.Uint16(rawPayload[off+2 : off+4]))
		page := int(binary.LittleEndian.Uint16(rawPayload[off+4 : off+6]))
		juz := int(rawPayload[off+6])
		aFlags := rawPayload[off+7]
		textOff := binary.LittleEndian.Uint32(rawPayload[off+8 : off+12])
		textLen := binary.LittleEndian.Uint32(rawPayload[off+12 : off+16])

		if uint64(textOff)+uint64(textLen)+1 > uint64(len(pool)) {
			return nil, fmt.Errorf("HQUR ayah %d:%d text span [%d:%d] out of string pool bounds", surah, ayah, textOff, uint64(textOff)+uint64(textLen))
		}
		if pool[uint64(textOff)+uint64(textLen)] != 0 {
			return nil, fmt.Errorf("HQUR ayah %d:%d missing NUL terminator", surah, ayah)
		}
		txtBytes := pool[textOff : textOff+textLen]
		if !utf8.Valid(txtBytes) {
			return nil, fmt.Errorf("HQUR ayah %d:%d contains invalid UTF-8", surah, ayah)
		}
		ayahs = append(ayahs, rawAyahRecord{
			Surah:     surah,
			Ayah:      ayah,
			Page:      page,
			Juz:       juz,
			HasSajdah: (aFlags & 0x01) != 0,
			Text:      string(txtBytes),
		})
	}

	return &hqurParsed{
		SurahCount:  int(surahCount),
		AyahCount:   int(ayahCount),
		PageCount:   int(pageCount),
		SajdahCount: int(sajdahCount),
		JuzCount:    int(juzCount),
		Attribution: string(attrBytes),
		PayloadSHA:  hex.EncodeToString(actualSHA[:]),
		Ayahs:       ayahs,
	}, nil
}

// EncodeHQURv1 serializes a list of ayahs (sorted by canonical surah:ayah) into an exact
// HQUR v1 binary pack matching harmony-hexagon-v81's C11/Python builder format.
func EncodeHQURv1(ayahs []rawAyahRecord, attribution string, compress bool) ([]byte, error) {
	if attribution == "" {
		attribution = "Tanzil Quran Text (Uthmani, CC BY 3.0, verbatim) - https://tanzil.net"
	}

	// Build Section 1 (114 Surahs), Section 2 (604 Madani pages), Section 3 (15 Sajdahs), Section 4 (30 Juz).
	firstIdxBySurah := make(map[int]uint32, TotalSurahs)
	countBySurah := make(map[int]uint16, TotalSurahs)
	for i, a := range ayahs {
		if _, exists := firstIdxBySurah[a.Surah]; !exists {
			firstIdxBySurah[a.Surah] = uint32(i)
		}
		countBySurah[a.Surah]++
	}

	var sec1 bytes.Buffer
	for _, sm := range canonicalSurahs {
		var rec [hqurSurahRecSize]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(sm.Number))
		ac := countBySurah[sm.Number]
		binary.LittleEndian.PutUint16(rec[2:4], ac)
		binary.LittleEndian.PutUint32(rec[4:8], firstIdxBySurah[sm.Number])
		if sm.RevelationPlace == "Madani" {
			rec[8] = 1
		}
		if sm.BismillahPre {
			rec[9] = 1
		}
		rec[10] = uint8(sm.RevelationOrder)
		rec[11] = 0
		binary.LittleEndian.PutUint16(rec[12:14], uint16(sm.StartPage))
		binary.LittleEndian.PutUint16(rec[14:16], uint16(sm.EndPage))
		copyFixedUTF8(rec[16:40], sm.NameTranslit)
		copyFixedUTF8(rec[40:64], sm.NameAR)
		sec1.Write(rec[:])
	}

	var sec2 bytes.Buffer
	for _, p := range canonicalMadaniPageStarts {
		var rec [hqurPageRecSize]byte
		binary.LittleEndian.PutUint16(rec[0:2], p.Surah)
		binary.LittleEndian.PutUint16(rec[2:4], p.Ayah)
		sec2.Write(rec[:])
	}

	var sec3 bytes.Buffer
	for _, sj := range canonicalSajdahs {
		var rec [hqurSajdahSize]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(sj.Surah))
		binary.LittleEndian.PutUint16(rec[2:4], uint16(sj.Ayah))
		if sj.Type == "obligatory" {
			rec[4] = 2
		} else {
			rec[4] = 1
		}
		rec[5] = 0
		sec3.Write(rec[:])
	}

	var sec4 bytes.Buffer
	for _, j := range canonicalJuzStarts {
		var rec [hqurJuzRecSize]byte
		binary.LittleEndian.PutUint16(rec[0:2], j.Surah)
		binary.LittleEndian.PutUint16(rec[2:4], j.Ayah)
		sec4.Write(rec[:])
	}

	var sec6 bytes.Buffer
	attrBytes := []byte(attribution)
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(attrBytes)))
	sec6.Write(lenBuf[:])
	sec6.Write(attrBytes)
	sec6.WriteByte(0)

	var sec5 bytes.Buffer
	for _, ay := range ayahs {
		tb := []byte(ay.Text)
		off := uint32(sec6.Len())
		sec6.Write(tb)
		sec6.WriteByte(0)

		pg := ay.Page
		if pg == 0 {
			pg = PageForAyah(ay.Surah, ay.Ayah)
		}
		jz := ay.Juz
		if jz == 0 {
			jz = JuzForAyah(ay.Surah, ay.Ayah)
		}
		var flags uint8
		if ay.HasSajdah {
			flags |= 0x01
		}
		var rec [hqurAyahRecSize]byte
		binary.LittleEndian.PutUint16(rec[0:2], uint16(ay.Surah))
		binary.LittleEndian.PutUint16(rec[2:4], uint16(ay.Ayah))
		binary.LittleEndian.PutUint16(rec[4:6], uint16(pg))
		rec[6] = uint8(jz)
		rec[7] = flags
		binary.LittleEndian.PutUint32(rec[8:12], off)
		binary.LittleEndian.PutUint32(rec[12:16], uint32(len(tb)))
		sec5.Write(rec[:])
	}

	var rawBuf bytes.Buffer
	rawBuf.Write(sec1.Bytes())
	rawBuf.Write(sec2.Bytes())
	rawBuf.Write(sec3.Bytes())
	rawBuf.Write(sec4.Bytes())
	rawBuf.Write(sec5.Bytes())
	rawBuf.Write(sec6.Bytes())
	rawPayload := rawBuf.Bytes()
	if len(rawPayload) > hqurMaxRawBytes {
		return nil, fmt.Errorf("HQUR raw payload exceeds %d bytes", hqurMaxRawBytes)
	}
	rawSHA := sha256.Sum256(rawPayload)

	var storedPayload []byte
	var hdrFlags uint16
	if compress {
		var zbuf bytes.Buffer
		zw, err := zlib.NewWriterLevel(&zbuf, zlib.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := zw.Write(rawPayload); err != nil {
			_ = zw.Close()
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		storedPayload = zbuf.Bytes()
		hdrFlags = hqurFlagZlib
	} else {
		storedPayload = rawPayload
	}

	var hdr [hqurHeaderSize]byte
	copy(hdr[0:4], hqurMagic)
	binary.LittleEndian.PutUint16(hdr[4:6], hqurVersion)
	binary.LittleEndian.PutUint16(hdr[6:8], hdrFlags)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(rawPayload)))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(len(storedPayload)))
	binary.LittleEndian.PutUint16(hdr[16:18], TotalSurahs)
	binary.LittleEndian.PutUint32(hdr[18:22], uint32(len(ayahs)))
	binary.LittleEndian.PutUint16(hdr[22:24], TotalMadaniPages)
	binary.LittleEndian.PutUint16(hdr[24:26], TotalSajdahs)
	binary.LittleEndian.PutUint16(hdr[26:28], TotalJuz)
	binary.LittleEndian.PutUint32(hdr[28:32], 0)
	copy(hdr[32:64], rawSHA[:])

	out := make([]byte, 0, hqurHeaderSize+len(storedPayload))
	out = append(out, hdr[:]...)
	out = append(out, storedPayload...)
	return out, nil
}

func copyFixedUTF8(dst []byte, s string) {
	if len(dst) == 0 {
		return
	}
	limit := len(dst) - 1
	raw := []byte(s)
	if len(raw) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(raw[cut]) {
			cut--
		}
		raw = raw[:cut]
	}
	copy(dst, raw)
	dst[len(raw)] = 0
}
