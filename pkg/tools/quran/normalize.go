// SPDX-License-Identifier: MIT

package quran

import (
	"sort"
	"strings"
	"unicode"
)

// Protected sacred names and proper Quranic nouns that must NEVER be stem-stripped
// during offline BM25 search (stored in canonical Uthmani skeleton form).
var protectedSacredSkeletons = map[string]struct{}{
	"الله":    {},
	"لله":     {},
	"بالله":   {},
	"تالله":   {},
	"والله":   {},
	"فالله":   {},
	"اللهم":   {},
	"الرحمن":  {},
	"الرحمان": {},
	"الرحيم":  {},
	"يس":      {},
	"ياسين":   {},
	"طه":      {},
	"موسي":    {},
	"عيسي":    {},
	"يوسف":    {},
	"ابرهيم":  {},
	"ابراهيم": {},
	"اسمعيل":  {},
	"اسماعيل": {},
	"اسحق":    {},
	"اسحاق":   {},
	"يعقوب":   {},
	"نوح":     {},
	"ادم":     {},
	"محمد":    {},
	"احمد":    {},
	"داود":    {},
	"داوود":   {},
	"سليمن":   {},
	"سليمان":  {},
	"هرون":    {},
	"هارون":   {},
	"يونس":    {},
	"زكريا":   {},
	"يحيي":    {},
	"مريم":    {},
	"جبريل":   {},
	"ميكال":   {},
	"ميكيل":   {},
	"قران":    {},
	"القران":  {},
	"اسلام":   {},
	"الاسلام": {},
	"ايمان":   {},
	"الايمان": {},
}

// IsProtectedSacredWord reports whether a normalized skeleton represents a sacred
// or proper Quranic name that must not be heuristically stemmed.
func IsProtectedSacredWord(skeleton string) bool {
	_, ok := protectedSacredSkeletons[skeleton]
	return ok
}

// isWaqfPauseSign reports whether r is a Quranic Waqf pause / Saktah sign (U+06D6..U+06DC,
// U+0615, U+0617) that must be faithfully preserved and audited during quote verification.
func isWaqfPauseSign(r rune) bool {
	return (r >= 0x06D6 && r <= 0x06DC) || r == 0x0615 || r == 0x0617
}

// isQuranicOrnamentOrWaqf reports whether r is a standalone Quranic pause sign,
// ayah-end marker, Rub el Hizb, or Sajdah sign.
func isQuranicOrnamentOrWaqf(r rune) bool {
	return isWaqfPauseSign(r) || r == 0x06DD || r == 0x06DE || r == 0x06E9
}

// isArabicDigitOrQuote reports decorative brackets, quotes, punctuation, and Arabic/ASCII digits
// commonly wrapped around Quran quotes (e.g. ﴿...﴾, «...», ۝٢٥٥).
func isArabicDigitOrQuote(r rune) bool {
	switch r {
	case '﴿', '﴾', '«', '»', '"', '\'', '“', '”', '‘', '’', '(', ')', '[', ']', '{', '}',
		'،', '؛', '؟', '.', ',', ':', ';', '!', '?', '-', '–', '—', '/':
		return true
	}
	if (r >= '0' && r <= '9') || (r >= 0x0660 && r <= 0x0669) || (r >= 0x06F0 && r <= 0x06F9) {
		return true
	}
	return false
}

// isArabicDiacriticOrMark reports whether r is a combining Quranic/Arabic harakah or annotation mark.
func isArabicDiacriticOrMark(r rune) bool {
	if (r >= 0x0610 && r <= 0x061A) ||
		(r >= 0x064B && r <= 0x065F) ||
		r == 0x0670 ||
		(r >= 0x06D6 && r <= 0x06ED) ||
		(r >= 0x08D3 && r <= 0x08FF) ||
		(r >= 0xFE70 && r <= 0xFE7F) {
		return true
	}
	return false
}

// isArabicBaseLetter reports whether r is an Arabic consonant/vowel base letter.
func isArabicBaseLetter(r rune) bool {
	if (r >= 0x0621 && r <= 0x063A) || (r >= 0x0641 && r <= 0x064A) {
		return true
	}
	switch r {
	case 0x0671, 0x0672, 0x0673, 0x0675, 0x06A9, 0x06CC, 0x06C1, 0x06BE:
		return true
	}
	return false
}

// LexicalToken holds one extracted Arabic lexical word alongside its verbatim original
// token form, dual normalized skeletons, and any immediately trailing Waqf pause signs
// (U+06D6..U+06DC) or Sajdah prostration mark (۩ U+06E9).
type LexicalToken struct {
	Raw               string // verbatim lexical word (outer citation wrappers & trailing standalone ornaments trimmed)
	CanonicalKey      string // mark-order-normalized exact letter+harakah key
	UthmaniSkeleton   string // consonant skeleton preserving Uthmani rasm
	ImlaeiSkeleton    string // modern Imla'ei orthographic skeleton (expanding dagger alif etc.)
	TrailingWaqf      []rune // ordered trailing Waqf/Saktah signs immediately following this word
	HasTrailingSajdah bool   // true if ۩ (U+06E9) immediately follows this word
}

// ExtractLexicalTokens splits an Arabic/Quranic string into lexical word tokens,
// attaching standalone or word-trailing Waqf pause signs (U+06D6..U+06DC) and Sajdah
// marks (۩ U+06E9) to their preceding lexical word for exact fidelity auditing while
// cleanly ignoring outer citation wrappers (﴿ ﴾ « »), End-of-Ayah (۝ U+06DD),
// Rub el Hizb (۞ U+06DE), and verse digits.
func ExtractLexicalTokens(text string) []LexicalToken {
	// Replace enclosing quotation brackets and citation ornament markers (۝, ۞) with spaces
	// so quotes like "﴿ٱللَّهُ ... ۝٢٥٥﴾" split cleanly without fusing words.
	// Keep Waqf signs (U+06D6..U+06DC) and Sajdah (۩ U+06E9) intact for auditing!
	var cleaned strings.Builder
	cleaned.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '﴿' || r == '﴾' || r == '«' || r == '»' || r == 0x06DD || r == 0x06DE:
			cleaned.WriteByte(' ')
		case unicode.IsSpace(r):
			cleaned.WriteByte(' ')
		default:
			cleaned.WriteRune(r)
		}
	}

	rawFields := strings.Fields(cleaned.String())
	tokens := make([]LexicalToken, 0, len(rawFields))
	for _, raw := range rawFields {
		if !containsArabicBaseLetter(raw) {
			// Standalone Waqf pause sign(s) or Sajdah (۩) token attaches to the preceding lexical word.
			if len(tokens) > 0 {
				for _, r := range raw {
					switch {
					case isWaqfPauseSign(r):
						tokens[len(tokens)-1].TrailingWaqf = append(tokens[len(tokens)-1].TrailingWaqf, r)
					case r == 0x06E9:
						tokens[len(tokens)-1].HasTrailingSajdah = true
					}
				}
			}
			continue
		}

		// Trim outer punctuation, digits, and trailing/leading pause ornaments, capturing
		// trailing Waqf/Sajdah marks (NEVER stripping mid-word marks like U+06DC in وَيَبْصُۜطُ).
		trimmed, trailingWaqf, hasSajdah := trimOuterNonLexicalAndCaptureMarks(raw)
		if trimmed == "" || !containsArabicBaseLetter(trimmed) {
			continue
		}
		tok := LexicalToken{
			Raw:               trimmed,
			CanonicalKey:      CanonicalHarakahKey(trimmed),
			UthmaniSkeleton:   UthmaniSkeleton(trimmed),
			ImlaeiSkeleton:    ImlaeiSkeleton(trimmed),
			TrailingWaqf:      trailingWaqf,
			HasTrailingSajdah: hasSajdah,
		}
		if tok.UthmaniSkeleton == "" {
			continue
		}
		tokens = append(tokens, tok)
	}
	return tokens
}

func trimOuterNonLexicalAndCaptureMarks(s string) (trimmed string, trailingWaqf []rune, hasSajdah bool) {
	runes := []rune(s)
	start := 0
	for start < len(runes) && (isArabicDigitOrQuote(runes[start]) || isQuranicOrnamentOrWaqf(runes[start])) {
		start++
	}
	end := len(runes)
	var revWaqf []rune
	for end > start && (isArabicDigitOrQuote(runes[end-1]) || isQuranicOrnamentOrWaqf(runes[end-1])) {
		r := runes[end-1]
		if isWaqfPauseSign(r) {
			revWaqf = append(revWaqf, r)
		} else if r == 0x06E9 {
			hasSajdah = true
		}
		end--
	}
	if len(revWaqf) > 1 {
		for l, r := 0, len(revWaqf)-1; l < r; l, r = l+1, r-1 {
			revWaqf[l], revWaqf[r] = revWaqf[r], revWaqf[l]
		}
	}
	if start >= end {
		return "", revWaqf, hasSajdah
	}
	return string(runes[start:end]), revWaqf, hasSajdah
}

func containsArabicBaseLetter(s string) bool {
	for _, r := range s {
		if isArabicBaseLetter(r) {
			return true
		}
	}
	return false
}

// CanonicalHarakahKey returns a canonical letter-for-letter, harakah-for-harakah comparison key.
// It NEVER drops vowels, shadda, sukun, tanween, dagger alif, hamzat wasl, maddah, or silent zeros,
// and NEVER folds non-Arabic Farsi Yeh (U+06CC) to Arabic Yeh (U+064A).
// It normalizes ONLY:
//  1. Combining mark order on the same base letter (so Unicode NFC Fatha+Shadda and Arabic
//     keyboard/Tanzil Shadda+Fatha match identically when the exact same marks are present).
//  2. Uthmani sukun (U+06E1) <-> standard Arabic sukun (U+0652).
//  3. Decorative Tatweel carrier U+0640 ONLY when immediately carrying U+0670 Dagger Alif
//     (preserving U+0640 when carrying Hamza U+0654/U+0655 as in يَـُٔودُهُۥ).
func CanonicalHarakahKey(word string) string {
	runes := []rune(word)
	var b strings.Builder
	b.Grow(len(word))

	var marks []rune
	flushMarks := func() {
		if len(marks) == 0 {
			return
		}
		if len(marks) > 1 {
			sort.Slice(marks, func(i, j int) bool { return marks[i] < marks[j] })
		}
		for _, m := range marks {
			b.WriteRune(m)
		}
		marks = marks[:0]
	}

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		// Strip zero-width joiners/spaces that shouldn't appear inside canonical tokens.
		if r == 0x200A || r == 0x200B || r == 0x2060 || r == 0xFEFF {
			continue
		}
		// Decorative Tatweel seat strictly before Dagger Alif (ـٰ -> ٰ).
		// Preserve Tatweel when carrying Hamza (ـٔ / ـٕ) or anything else.
		if r == 0x0640 && i+1 < len(runes) && runes[i+1] == 0x0670 {
			continue
		}
		if isArabicDiacriticOrMark(r) {
			if r == 0x06E1 {
				r = 0x0652
			}
			marks = append(marks, r)
			continue
		}
		flushMarks()
		b.WriteRune(r)
	}
	flushMarks()
	return b.String()
}

// UthmaniSkeleton strips all diacritics/harakat/tatweel/ornaments and folds orthographic
// Hamza/Alif/Yeh/Ta-Marbuta variants while preserving the Uthmani rasm consonant skeleton.
func UthmaniSkeleton(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isArabicDiacriticOrMark(r) || r == 0x0640 || isQuranicOrnamentOrWaqf(r) || isArabicDigitOrQuote(r) || unicode.IsSpace(r) {
			continue
		}
		switch r {
		case 0x0671, 0x0623, 0x0625, 0x0622, 0x0672, 0x0673, 0x0675:
			b.WriteRune('ا')
		case 0x0649, 0x06CC, 0x0626:
			b.WriteRune('ي')
		case 0x0629, 0x06C1:
			b.WriteRune('ه')
		case 0x0624:
			b.WriteRune('و')
		case 0x06A9:
			b.WriteRune('ك')
		default:
			if isArabicBaseLetter(r) {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// ImlaeiSkeleton computes the modern Imla'ei orthographic skeleton from either vocalized
// Uthmani or plain Imla'ei Arabic. In particular:
//   - Expands mid-word U+0670 Dagger Alif (e.g., ٱلسَّمَـٰوَٰتِ -> السماوات, صِرَٰطَ -> صراط,
//     ٱلْعَـٰلَمِينَ -> العالمين, مَـٰلِكِ -> مالك, هَـٰذَا -> هاذا/هذا handled cleanly)
//   - Maps Uthmani Waw+Dagger-Alif before Ta-Marbuta (ٱلصَّلَوٰةَ -> الصلاه, ٱلزَّكَوٰةَ -> الزكاه,
//     ٱلْحَيَوٰةَ -> الحياه)
//   - Drops standalone silent-zero Alif/Waw (U+06DF) except plural Waw-Alif (وا)
//   - Normalizes U+0640+U+0654 (Hamza on tatweel, e.g., يَـُٔودُهُۥ) cleanly.
func ImlaeiSkeleton(word string) string {
	runes := []rune(word)
	type cluster struct {
		base           rune
		hasDaggerAlif  bool
		hasRoundedZero bool
		hasHamzaAbove  bool
	}

	clusters := make([]cluster, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if unicode.IsSpace(r) || isArabicDigitOrQuote(r) || isQuranicOrnamentOrWaqf(r) {
			continue
		}
		if r == 0x0640 {
			// Tatweel carrying Dagger Alif attaches Dagger Alif to previous base consonant;
			// Tatweel carrying Hamza Above/Below (e.g. يَـُٔودُهُۥ) emits Hamza cluster.
			if i+1 < len(runes) && runes[i+1] == 0x0670 {
				if len(clusters) > 0 {
					clusters[len(clusters)-1].hasDaggerAlif = true
				}
				i++
				continue
			}
			if i+1 < len(runes) && (runes[i+1] == 0x0654 || runes[i+1] == 0x0655) {
				clusters = append(clusters, cluster{base: 'ء', hasHamzaAbove: true})
				i++
				continue
			}
			continue
		}
		if isArabicDiacriticOrMark(r) {
			if len(clusters) > 0 {
				switch r {
				case 0x0670:
					clusters[len(clusters)-1].hasDaggerAlif = true
				case 0x06DF:
					clusters[len(clusters)-1].hasRoundedZero = true
				case 0x0654, 0x0655:
					clusters[len(clusters)-1].hasHamzaAbove = true
				}
			}
			continue
		}
		if isArabicBaseLetter(r) {
			clusters = append(clusters, cluster{base: r})
		}
	}

	var b strings.Builder
	b.Grow(len(word))
	for i, c := range clusters {
		// Uthmani Waw + Dagger Alif before Ta-Marbuta / final Alif:
		// ٱلصَّلَوٰةَ -> الصلاه, ٱلزَّكَوٰةَ -> الزكاه, ٱلْحَيَوٰةَ -> الحياه, ٱلرِّبَوٰا۟ -> الربا
		if c.base == 'و' && c.hasDaggerAlif {
			if i+1 < len(clusters) && (clusters[i+1].base == 'ة' || clusters[i+1].base == 'ا') {
				b.WriteRune('ا')
				continue
			}
		}
		// Skip silent rounded-zero letters (e.g., أُو۟لَـٰٓئِكَ -> اولائك, ٱلرِّبَوٰا۟ -> الربا)
		// except Arabic plural trailing وا (قَالُوا۟ -> قالوا).
		if c.hasRoundedZero {
			if c.base == 'و' && i+1 < len(clusters) && clusters[i+1].base == 'ل' {
				// أُو۟لَـٰٓئِكَ keeps و in Imla'ei أولئك -> اوليك
			} else if c.base == 'ا' && i > 0 && clusters[i-1].base == 'و' && !clusters[i-1].hasDaggerAlif {
				// Plural وا keeps Alif in Imla'ei (قالوا)
			} else {
				continue
			}
		}

		// Fold base letter.
		var folded rune
		switch c.base {
		case 0x0671, 0x0623, 0x0625, 0x0622, 0x0672, 0x0673, 0x0675:
			folded = 'ا'
		case 0x0649, 0x06CC, 0x0626:
			folded = 'ي'
		case 0x0629, 0x06C1:
			folded = 'ه'
		case 0x0624:
			folded = 'و'
		case 0x06A9:
			folded = 'ك'
		default:
			folded = c.base
		}
		b.WriteRune(folded)

		// Expand mid-word Dagger Alif into explicit Alif (except word-final Alif Maksura ىٰ
		// like مُوسَىٰ / عَلَىٰ / إِلَىٰ which stays ي in Imla'ei, and except after ا itself).
		if c.hasDaggerAlif {
			isWordFinalMaksura := (c.base == 0x0649 || c.base == 'ي') && i == len(clusters)-1
			if !isWordFinalMaksura && folded != 'ا' {
				b.WriteRune('ا')
			}
		}
	}
	res := b.String()
	if res == "" {
		return UthmaniSkeleton(word)
	}
	return res
}

// isBasmalahPrefixTokens checks whether the first 4 lexical tokens are Bismillah
// (بسم الله الرحمن الرحيم), catching ALL 112 Surahs including 95:1 and 97:1
// where Tanzil places Shadda on بِّسْمِ.
func isBasmalahPrefixTokens(tokens []LexicalToken) bool {
	if len(tokens) < 4 {
		return false
	}
	return tokens[0].UthmaniSkeleton == "بسم" &&
		tokens[1].UthmaniSkeleton == "الله" &&
		(tokens[2].UthmaniSkeleton == "الرحمن" || tokens[2].ImlaeiSkeleton == "الرحمان") &&
		tokens[3].UthmaniSkeleton == "الرحيم"
}

// stripLeadingBasmalahFromAyah1 removes the prepended Basmalah prefix present in raw
// Tanzil txt-2 exports on Ayah 1 of Surahs 2..8 and 10..114, while leaving 1:1 and
// 27:30 completely untouched.
func stripLeadingBasmalahFromAyah1(surah, ayah int, text string) string {
	if surah == 1 || surah == 9 || ayah != 1 {
		return text
	}
	tokens := ExtractLexicalTokens(text)
	if !isBasmalahPrefixTokens(tokens) || len(tokens) <= 4 {
		return text
	}
	// Strip the exact first 4 whitespace-separated tokens (Basmalah has 0 Waqf tokens).
	fields := strings.Fields(text)
	if len(fields) <= 4 {
		return text
	}
	if UthmaniSkeleton(fields[0]) == "بسم" &&
		UthmaniSkeleton(fields[1]) == "الله" &&
		UthmaniSkeleton(fields[2]) == "الرحمن" &&
		UthmaniSkeleton(fields[3]) == "الرحيم" {
		return strings.Join(fields[4:], " ")
	}
	return text
}

// runeEditDistance computes exact Levenshtein edit distance over Unicode runes.
func runeEditDistance(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	na, nb := len(ra), len(rb)
	if na == 0 {
		return nb
	}
	if nb == 0 {
		return na
	}
	prev := make([]int, nb+1)
	curr := make([]int, nb+1)
	for j := 0; j <= nb; j++ {
		prev[j] = j
	}
	for i := 1; i <= na; i++ {
		curr[0] = i
		for j := 1; j <= nb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[nb]
}

// dualSkeletonSimilarity returns the best normalized similarity in [0.0, 1.0] between
// two lexical tokens across both Uthmani and Imla'ei skeletons.
func dualSkeletonSimilarity(q, c LexicalToken) float64 {
	if q.UthmaniSkeleton == c.UthmaniSkeleton ||
		q.UthmaniSkeleton == c.ImlaeiSkeleton ||
		q.ImlaeiSkeleton == c.UthmaniSkeleton ||
		q.ImlaeiSkeleton == c.ImlaeiSkeleton {
		return 1.0
	}
	pairs := [4][2]string{
		{q.UthmaniSkeleton, c.UthmaniSkeleton},
		{q.UthmaniSkeleton, c.ImlaeiSkeleton},
		{q.ImlaeiSkeleton, c.UthmaniSkeleton},
		{q.ImlaeiSkeleton, c.ImlaeiSkeleton},
	}
	best := 0.0
	for _, p := range pairs {
		a, b := p[0], p[1]
		la, lb := len([]rune(a)), len([]rune(b))
		maxLen := la
		if lb > maxLen {
			maxLen = lb
		}
		if maxLen == 0 {
			continue
		}
		dist := runeEditDistance(a, b)
		sim := 1.0 - float64(dist)/float64(maxLen)
		if sim > best {
			best = sim
		}
	}
	if best < 0 {
		return 0
	}
	return best
}

// bestSkeletonEditDistance returns the minimum rune edit distance and denominator length
// between two tokens across their Uthmani and Imla'ei skeletons.
func bestSkeletonEditDistance(q, c LexicalToken) (int, int) {
	pairs := [4][2]string{
		{q.UthmaniSkeleton, c.UthmaniSkeleton},
		{q.UthmaniSkeleton, c.ImlaeiSkeleton},
		{q.ImlaeiSkeleton, c.UthmaniSkeleton},
		{q.ImlaeiSkeleton, c.ImlaeiSkeleton},
	}
	bestDist := 1 << 30
	bestMax := 1
	for _, p := range pairs {
		a, b := p[0], p[1]
		la, lb := len([]rune(a)), len([]rune(b))
		maxLen := la
		if lb > maxLen {
			maxLen = lb
		}
		if maxLen == 0 {
			continue
		}
		d := runeEditDistance(a, b)
		if d < bestDist || (d == bestDist && maxLen < bestMax) {
			bestDist = d
			bestMax = maxLen
		}
	}
	if bestDist == 1<<30 {
		return 0, 1
	}
	return bestDist, bestMax
}

// baseConsonantsOnly strips all combining diacritics and Tatweel while keeping exact
// Arabic base letters (including distinguishing ٱ vs ا, أ vs ا, ى vs ي, ة vs ه, and
// non-Arabic Farsi Yeh U+06CC vs Arabic Yeh U+064A) so letter-level vs harakah-level
// mismatches are classified accurately.
func baseConsonantsOnly(word string) string {
	var b strings.Builder
	b.Grow(len(word))
	for _, r := range word {
		if isArabicDiacriticOrMark(r) || r == 0x0640 || isQuranicOrnamentOrWaqf(r) || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// classifyWordDiff determines whether observed matches canonical 100% letter-for-letter
// and harakah-for-harakah, or classifies the exact mismatch type.
func classifyWordDiff(observed, canonical LexicalToken) (exact bool, kind string, detail string) {
	if observed.CanonicalKey == canonical.CanonicalKey {
		return true, "", ""
	}
	if baseConsonantsOnly(observed.Raw) == baseConsonantsOnly(canonical.Raw) {
		return false, "HARAKAH_MISMATCH", "base letters match but diacritics/harakat differ from canonical Hafs Uthmani"
	}
	if observed.UthmaniSkeleton == canonical.UthmaniSkeleton || observed.UthmaniSkeleton == canonical.ImlaeiSkeleton || observed.ImlaeiSkeleton == canonical.ImlaeiSkeleton {
		return false, "HARAKAH_MISMATCH", "orthographic variant (e.g. Imla'ei vs Uthmani rasm, Hamzat Wasl, or missing diacritics) compared to canonical Hafs Uthmani"
	}
	return false, "LETTER_MISMATCH", "corrupted or missing Arabic letters compared to canonical Hafs Uthmani"
}
