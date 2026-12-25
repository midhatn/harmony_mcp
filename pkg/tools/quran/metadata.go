// SPDX-License-Identifier: MIT

package quran

import (
	"fmt"
	"strconv"
	"strings"
)

// JuzMeta holds canonical structural boundaries for one of the 30 Juz.
type JuzMeta struct {
	Number     int    `json:"juz"`
	StartSurah int    `json:"start_surah"`
	StartAyah  int    `json:"start_ayah"`
	StartRef   string `json:"start_ref"`
	EndSurah   int    `json:"end_surah"`
	EndAyah    int    `json:"end_ayah"`
	EndRef     string `json:"end_ref"`
	AyahCount  int    `json:"ayah_count"`
	Surahs     []int  `json:"surahs"`
	StartPage  int    `json:"start_page"`
	EndPage    int    `json:"end_page"`
}

// PageMeta holds canonical structural boundaries for one of the 604 Madani Mushaf pages.
type PageMeta struct {
	Page               int    `json:"page"`
	StartSurah         int    `json:"start_surah"`
	StartAyah          int    `json:"start_ayah"`
	StartRef           string `json:"start_ref"`
	EndSurah           int    `json:"end_surah"`
	EndAyah            int    `json:"end_ayah"`
	EndRef             string `json:"end_ref"`
	AyahCount          int    `json:"ayah_count"`
	Surahs             []int  `json:"surahs"`
	Juz                int    `json:"juz"`
	CenterAlignedPage  bool   `json:"center_aligned_page,omitempty"`
	CenterAlignedLines []int  `json:"center_aligned_lines,omitempty"`
}

// SajdahInfo enriches SajdahMeta with verse key, Surah names, Juz, and Madani page.
type SajdahInfo struct {
	Number      int    `json:"sajdah_number"`
	Surah       int    `json:"surah"`
	Ayah        int    `json:"ayah"`
	VerseKey    string `json:"verse_key"`
	SurahNameAR string `json:"surah_name_ar"`
	SurahNameEN string `json:"surah_name_en"`
	Type        string `json:"type"`
	Juz         int    `json:"juz"`
	MadaniPage  int    `json:"madani_page"`
}

// AyahPointMeta holds complete built-in structural coordinates for a single Surah:Ayah.
type AyahPointMeta struct {
	Surah        int         `json:"surah"`
	Ayah         int         `json:"ayah"`
	VerseKey     string      `json:"verse_key"`
	GlobalAyahID int         `json:"global_ayah_id"`
	SurahMeta    SurahMeta   `json:"surah_meta"`
	Juz          int         `json:"juz"`
	MadaniPage   int         `json:"madani_page"`
	IsSajdah     bool        `json:"is_sajdah"`
	Sajdah       *SajdahInfo `json:"sajdah,omitempty"`
}

// AyahRef represents a single validated surah:ayah reference.
type AyahRef struct {
	Surah int
	Ayah  int
}

// Key returns canonical "S:V" notation.
func (r AyahRef) Key() string {
	return fmt.Sprintf("%d:%d", r.Surah, r.Ayah)
}

// Center-aligned Madani Mushaf lines (pages 1-2 are fully center-aligned).
var madaniCenterAlignedLines = map[int][]int{
	255: {2},
	528: {9}, // End of Surah 53 An-Najm
	534: {6},
	545: {6},
	586: {1},
	593: {2},
	594: {5},
	600: {10},
	602: {5, 15},
	603: {10, 15},
	604: {4, 9, 14, 15},
}

// AllSurahs returns a copy of all 114 canonical Surahs.
func AllSurahs() []SurahMeta {
	out := make([]SurahMeta, TotalSurahs)
	copy(out, canonicalSurahs[:])
	return out
}

// SurahByNumber returns canonical metadata for Surah 1..114.
func SurahByNumber(surah int) (SurahMeta, bool) {
	if surah < 1 || surah > TotalSurahs {
		return SurahMeta{}, false
	}
	return canonicalSurahs[surah-1], true
}

// ValidateAyah reports whether (surah, ayah) is a valid canonical Hafs Quran reference.
func ValidateAyah(surah, ayah int) error {
	sm, ok := SurahByNumber(surah)
	if !ok {
		return fmt.Errorf("invalid surah %d: must be 1..%d", surah, TotalSurahs)
	}
	if ayah < 1 || ayah > sm.AyahCount {
		return fmt.Errorf("invalid ayah %d:%d: surah %d (%s) has %d ayahs",
			surah, ayah, surah, sm.NameTranslit, sm.AyahCount)
	}
	return nil
}

// GlobalAyahIndex returns the 1-based global ayah number (1..6236) for (surah, ayah).
func GlobalAyahIndex(surah, ayah int) (int, error) {
	if err := ValidateAyah(surah, ayah); err != nil {
		return 0, err
	}
	return canonicalSurahs[surah-1].StartGlobalAyah + (ayah - 1), nil
}

// AyahFromGlobalIndex converts a 1-based global ayah index (1..6236) to (surah, ayah).
func AyahFromGlobalIndex(globalID int) (int, int, error) {
	if globalID < 1 || globalID > TotalAyahs {
		return 0, 0, fmt.Errorf("invalid global ayah index %d: must be 1..%d", globalID, TotalAyahs)
	}
	lo, hi := 0, TotalSurahs-1
	idx := 0
	for lo <= hi {
		mid := (lo + hi) / 2
		if canonicalSurahs[mid].StartGlobalAyah <= globalID {
			idx = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	sm := canonicalSurahs[idx]
	return sm.Number, globalID - sm.StartGlobalAyah + 1, nil
}

func coordLessOrEqual(a, b AyahCoord) bool {
	if a.Surah != b.Surah {
		return a.Surah < b.Surah
	}
	return a.Ayah <= b.Ayah
}

func prevAyahCoord(c AyahCoord) (int, int) {
	gid, err := GlobalAyahIndex(int(c.Surah), int(c.Ayah))
	if err != nil || gid <= 1 {
		return 1, 1
	}
	s, a, err := AyahFromGlobalIndex(gid - 1)
	if err != nil {
		return 1, 1
	}
	return s, a
}

func surahRangeSlice(startSurah, endSurah int) []int {
	if endSurah < startSurah {
		return nil
	}
	out := make([]int, 0, endSurah-startSurah+1)
	for s := startSurah; s <= endSurah; s++ {
		out = append(out, s)
	}
	return out
}

// PageForAyah returns the canonical Madani Mushaf page (1..604) for (surah, ayah).
func PageForAyah(surah, ayah int) int {
	if ValidateAyah(surah, ayah) != nil {
		return 0
	}
	target := AyahCoord{Surah: uint16(surah), Ayah: uint16(ayah)}
	lo, hi := 0, TotalMadaniPages-1
	ans := 1
	for lo <= hi {
		mid := (lo + hi) / 2
		if coordLessOrEqual(canonicalMadaniPageStarts[mid], target) {
			ans = mid + 1
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

// JuzForAyah returns the canonical Juz number (1..30) for (surah, ayah).
func JuzForAyah(surah, ayah int) int {
	if ValidateAyah(surah, ayah) != nil {
		return 0
	}
	target := AyahCoord{Surah: uint16(surah), Ayah: uint16(ayah)}
	lo, hi := 0, TotalJuz-1
	ans := 1
	for lo <= hi {
		mid := (lo + hi) / 2
		if coordLessOrEqual(canonicalJuzStarts[mid], target) {
			ans = mid + 1
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

// SajdahForAyah returns canonical SajdahInfo if (surah, ayah) is one of the 15 Sajdah verses (including 22:77).
func SajdahForAyah(surah, ayah int) (*SajdahInfo, bool) {
	for _, sj := range canonicalSajdahs {
		if sj.Surah == surah && sj.Ayah == ayah {
			sm := canonicalSurahs[surah-1]
			info := &SajdahInfo{
				Number:      sj.Number,
				Surah:       sj.Surah,
				Ayah:        sj.Ayah,
				VerseKey:    fmt.Sprintf("%d:%d", sj.Surah, sj.Ayah),
				SurahNameAR: sm.NameAR,
				SurahNameEN: sm.NameTranslit,
				Type:        sj.Type,
				Juz:         JuzForAyah(sj.Surah, sj.Ayah),
				MadaniPage:  PageForAyah(sj.Surah, sj.Ayah),
			}
			return info, true
		}
	}
	return nil, false
}

// AllSajdahs returns all 15 canonical Quranic Sajdahs (including 22:77).
func AllSajdahs() []SajdahInfo {
	out := make([]SajdahInfo, 0, TotalSajdahs)
	for _, sj := range canonicalSajdahs {
		if info, ok := SajdahForAyah(sj.Surah, sj.Ayah); ok {
			out = append(out, *info)
		}
	}
	return out
}

// JuzByNumber returns canonical Juz metadata for Juz 1..30.
func JuzByNumber(juz int) (JuzMeta, bool) {
	if juz < 1 || juz > TotalJuz {
		return JuzMeta{}, false
	}
	start := canonicalJuzStarts[juz-1]
	var endS, endA int
	if juz == TotalJuz {
		endS = TotalSurahs
		endA = canonicalSurahs[TotalSurahs-1].AyahCount
	} else {
		endS, endA = prevAyahCoord(canonicalJuzStarts[juz])
	}
	startGID, _ := GlobalAyahIndex(int(start.Surah), int(start.Ayah))
	endGID, _ := GlobalAyahIndex(endS, endA)
	return JuzMeta{
		Number:     juz,
		StartSurah: int(start.Surah),
		StartAyah:  int(start.Ayah),
		StartRef:   fmt.Sprintf("%d:%d", start.Surah, start.Ayah),
		EndSurah:   endS,
		EndAyah:    endA,
		EndRef:     fmt.Sprintf("%d:%d", endS, endA),
		AyahCount:  endGID - startGID + 1,
		Surahs:     surahRangeSlice(int(start.Surah), endS),
		StartPage:  PageForAyah(int(start.Surah), int(start.Ayah)),
		EndPage:    PageForAyah(endS, endA),
	}, true
}

// AllJuz returns metadata for all 30 Juz.
func AllJuz() []JuzMeta {
	out := make([]JuzMeta, 0, TotalJuz)
	for j := 1; j <= TotalJuz; j++ {
		if jm, ok := JuzByNumber(j); ok {
			out = append(out, jm)
		}
	}
	return out
}

// PageByNumber returns canonical Madani Mushaf page metadata for page 1..604.
func PageByNumber(page int) (PageMeta, bool) {
	if page < 1 || page > TotalMadaniPages {
		return PageMeta{}, false
	}
	start := canonicalMadaniPageStarts[page-1]
	var endS, endA int
	if page == TotalMadaniPages {
		endS = TotalSurahs
		endA = canonicalSurahs[TotalSurahs-1].AyahCount
	} else {
		endS, endA = prevAyahCoord(canonicalMadaniPageStarts[page])
	}
	startGID, _ := GlobalAyahIndex(int(start.Surah), int(start.Ayah))
	endGID, _ := GlobalAyahIndex(endS, endA)
	var centerLines []int
	if ls, ok := madaniCenterAlignedLines[page]; ok {
		centerLines = append([]int(nil), ls...)
	}
	return PageMeta{
		Page:               page,
		StartSurah:         int(start.Surah),
		StartAyah:          int(start.Ayah),
		StartRef:           fmt.Sprintf("%d:%d", start.Surah, start.Ayah),
		EndSurah:           endS,
		EndAyah:            endA,
		EndRef:             fmt.Sprintf("%d:%d", endS, endA),
		AyahCount:          endGID - startGID + 1,
		Surahs:             surahRangeSlice(int(start.Surah), endS),
		Juz:                JuzForAyah(int(start.Surah), int(start.Ayah)),
		CenterAlignedPage:  page == 1 || page == 2,
		CenterAlignedLines: centerLines,
	}, true
}

// AyahMeta returns complete built-in structural coordinates for (surah, ayah).
func AyahMeta(surah, ayah int) (AyahPointMeta, error) {
	gid, err := GlobalAyahIndex(surah, ayah)
	if err != nil {
		return AyahPointMeta{}, err
	}
	sm := canonicalSurahs[surah-1]
	sj, isSj := SajdahForAyah(surah, ayah)
	return AyahPointMeta{
		Surah:        surah,
		Ayah:         ayah,
		VerseKey:     fmt.Sprintf("%d:%d", surah, ayah),
		GlobalAyahID: gid,
		SurahMeta:    sm,
		Juz:          JuzForAyah(surah, ayah),
		MadaniPage:   PageForAyah(surah, ayah),
		IsSajdah:     isSj,
		Sajdah:       sj,
	}, nil
}

// FindSurahsByName searches canonical Surahs by Arabic name, transliteration, or English meaning.
func FindSurahsByName(query string) []SurahMeta {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	qLatin := foldLatinSurahName(q)
	qArabic := UthmaniSkeleton(q)
	qArabicNoAl := strings.TrimPrefix(qArabic, "ال")

	var exact, partial []SurahMeta
	for _, sm := range canonicalSurahs {
		arSkel := UthmaniSkeleton(sm.NameAR)
		arNoAl := strings.TrimPrefix(arSkel, "ال")
		trLatin := foldLatinSurahName(sm.NameTranslit)
		enLatin := foldLatinSurahName(sm.NameEN)

		if (qArabic != "" && (arSkel == qArabic || arNoAl == qArabicNoAl)) ||
			(qLatin != "" && (trLatin == qLatin || enLatin == qLatin || strings.TrimPrefix(trLatin, "al") == strings.TrimPrefix(qLatin, "al"))) {
			exact = append(exact, sm)
			continue
		}
		if (qArabic != "" && (strings.Contains(arSkel, qArabic) || (qArabicNoAl != "" && strings.Contains(arNoAl, qArabicNoAl)))) ||
			(qLatin != "" && (strings.Contains(trLatin, qLatin) || strings.Contains(enLatin, qLatin))) {
			partial = append(partial, sm)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func foldLatinSurahName(s string) string {
	var b strings.Builder
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "surah ")
	s = strings.TrimPrefix(s, "sura ")
	s = strings.TrimPrefix(s, "surat ")
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ParseSingleRef parses a single "S:V" reference strictly against canonical Quran bounds.
func ParseSingleRef(ref string) (AyahRef, error) {
	trimmed := strings.TrimSpace(ref)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 {
		return AyahRef{}, fmt.Errorf("invalid ayah reference %q: expected surah:ayah (e.g. 2:255)", ref)
	}
	s, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return AyahRef{}, fmt.Errorf("invalid surah number in %q", ref)
	}
	a, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return AyahRef{}, fmt.Errorf("invalid ayah number in %q", ref)
	}
	if err := ValidateAyah(s, a); err != nil {
		return AyahRef{}, err
	}
	return AyahRef{Surah: s, Ayah: a}, nil
}

// ParseRefSpec parses a reference specification supporting:
//   - Single ayah: "2:255"
//   - Same-surah range: "1:1-7", "2:285-286"
//   - Cross-surah range: "113:1-114:6"
//   - Whole surah: "112"
//   - Comma-separated list of the above: "1:1-7, 2:255"
//
// maxAyahs enforces a hard cap so calls never silently truncate mid-ayah.
func ParseRefSpec(spec string, maxAyahs int) ([]AyahRef, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, fmt.Errorf("reference must not be empty")
	}
	if maxAyahs <= 0 {
		maxAyahs = 50
	}

	var refs []AyahRef
	seen := make(map[AyahRef]struct{})
	add := func(s, a int) error {
		if err := ValidateAyah(s, a); err != nil {
			return err
		}
		r := AyahRef{Surah: s, Ayah: a}
		if _, dup := seen[r]; dup {
			return nil
		}
		if len(refs) >= maxAyahs {
			return fmt.Errorf("requested ayah count exceeds per-call limit of %d ayahs; split into smaller ranges to avoid truncation", maxAyahs)
		}
		seen[r] = struct{}{}
		refs = append(refs, r)
		return nil
	}

	for _, rawPart := range strings.Split(trimmed, ",") {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			bounds := strings.Split(part, "-")
			if len(bounds) != 2 {
				return nil, fmt.Errorf("invalid range %q: expected start-end", part)
			}
			left := strings.TrimSpace(bounds[0])
			right := strings.TrimSpace(bounds[1])
			startRef, err := ParseSingleRef(left)
			if err != nil {
				return nil, err
			}
			var endRef AyahRef
			if strings.Contains(right, ":") {
				endRef, err = ParseSingleRef(right)
				if err != nil {
					return nil, err
				}
			} else {
				endAyah, err := strconv.Atoi(right)
				if err != nil {
					return nil, fmt.Errorf("invalid range end %q in %q", right, part)
				}
				if err := ValidateAyah(startRef.Surah, endAyah); err != nil {
					return nil, err
				}
				endRef = AyahRef{Surah: startRef.Surah, Ayah: endAyah}
			}
			startGID, _ := GlobalAyahIndex(startRef.Surah, startRef.Ayah)
			endGID, _ := GlobalAyahIndex(endRef.Surah, endRef.Ayah)
			if endGID < startGID {
				return nil, fmt.Errorf("invalid range %q: end precedes start", part)
			}
			for gid := startGID; gid <= endGID; gid++ {
				s, a, err := AyahFromGlobalIndex(gid)
				if err != nil {
					return nil, err
				}
				if err := add(s, a); err != nil {
					return nil, err
				}
			}
			continue
		}

		if strings.Contains(part, ":") {
			r, err := ParseSingleRef(part)
			if err != nil {
				return nil, err
			}
			if err := add(r.Surah, r.Ayah); err != nil {
				return nil, err
			}
			continue
		}

		// Bare integer means whole Surah (within maxAyahs cap).
		surahNum, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("invalid reference %q: expected surah:ayah, range, or surah number", part)
		}
		sm, ok := SurahByNumber(surahNum)
		if !ok {
			return nil, fmt.Errorf("invalid surah %d: must be 1..%d", surahNum, TotalSurahs)
		}
		if sm.AyahCount > maxAyahs {
			return nil, fmt.Errorf("surah %d (%s) has %d ayahs which exceeds per-call limit of %d; request an explicit range (e.g. %d:1-%d)",
				surahNum, sm.NameTranslit, sm.AyahCount, maxAyahs, surahNum, maxAyahs)
		}
		for a := 1; a <= sm.AyahCount; a++ {
			if err := add(surahNum, a); err != nil {
				return nil, err
			}
		}
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("no valid ayah references found in %q", spec)
	}
	return refs, nil
}
