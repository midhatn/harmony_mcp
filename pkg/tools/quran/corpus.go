// SPDX-License-Identifier: MIT

package quran

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxCorpusFileBytes = 32 * 1024 * 1024 // 32 MiB cap for offline corpus files
	bm25K1             = 1.2
	bm25B              = 0.24 // Low length normalization tuned for 1-word to 128-word Quranic ayahs
)

// LoadOptions controls corpus validation strictness.
type LoadOptions struct {
	// AllowPartial permits loading a subset of ayahs (used strictly in unit tests;
	// production HARMONY_QURAN_DB loading always keeps AllowPartial=false to fail closed).
	AllowPartial bool
}

// AyahEntry holds one canonical verbatim ayah and its pre-tokenized lexical words.
type AyahEntry struct {
	Index      int // 0-based index in Corpus.Ayahs
	Surah      int
	Ayah       int
	VerseKey   string
	MadaniPage int
	Juz        int
	HasSajdah  bool
	Text       string         // 100% verbatim canonical Uthmani UTF-8 text (never mutated!)
	Tokens     []LexicalToken // lexical words (excluding standalone Waqf/Sajdah/End-of-Ayah ornaments)
	FirstWord  int            // starting index in Corpus.Words flattened stream
}

// WordRef points from a flattened canonical word index back to its ayah and 1-based word position.
type WordRef struct {
	AyahIdx  int
	WordInAy int // 1-based lexical word index within the ayah (e.g. 1..50 for Ayat al-Kursi)
	Token    LexicalToken
}

type bm25Posting struct {
	AyahIdx int
	TF      int
}

// Corpus holds a verified, immutable in-memory canonical Hafs Uthmani Quran database
// along with dual-skeleton 3-gram/2-gram alignment indexes and a BM25 (b=0.24) search index.
type Corpus struct {
	Format      string // "HQUR_V1", "TANZIL_XML", or "TANZIL_TXT"
	SourcePath  string
	Attribution string
	SHA256      string // SHA-256 hex of canonical content
	Complete    bool   // true iff all 114 Surahs / 6,236 Ayahs verified

	Ayahs      []AyahEntry
	ByRef      map[AyahRef]int
	Words      []WordRef
	Trigrams   map[string][]int // "s0\x1fs1\x1fs2" -> flattened word start indices
	Bigrams    map[string][]int // "s0\x1fs1" -> flattened word start indices
	WordIndex  map[string][]int // single skeleton -> flattened word indices (for 1-word ayahs)
	Postings   map[string][]bm25Posting
	AvgDocLen  float64
	TotalWords int
}

// LoadCorpus loads, validates, and indexes a local offline Quran corpus from path.
// Supports Harmony HQUR v1 (.q4qr), Tanzil Uthmani XML (.xml / .xml.gz), and
// Tanzil Uthmani UTF-8 pipe-delimited text (.txt / .txt.gz).
// Production default enforces full 114-Surah / 6,236-Ayah fail-closed integrity.
func LoadCorpus(path string) (*Corpus, error) {
	return LoadCorpusWithOptions(path, LoadOptions{})
}

// LoadCorpusWithOptions loads and validates a corpus file with explicit options.
func LoadCorpusWithOptions(path string, opts LoadOptions) (*Corpus, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return nil, fmt.Errorf("offline Quran database path is empty")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("open offline Quran database %q: %w", p, err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxCorpusFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read offline Quran database %q: %w", p, err)
	}
	if len(data) > maxCorpusFileBytes {
		return nil, fmt.Errorf("offline Quran database %q exceeds %d-byte limit", p, maxCorpusFileBytes)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("offline Quran database %q is empty", p)
	}

	c, err := ParseCorpusBytes(data, opts)
	if err != nil {
		return nil, fmt.Errorf("load %q: %w", p, err)
	}
	c.SourcePath = p
	return c, nil
}

// ParseCorpusBytes auto-detects and parses HQUR v1, Tanzil XML, or Tanzil UTF-8 text (or gzip thereof).
func ParseCorpusBytes(data []byte, opts LoadOptions) (*Corpus, error) {
	// Transparent gzip decompression with hard zip-bomb cap.
	if len(data) >= 2 && data[0] == 0x1F && data[1] == 0x8B {
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("gzip open: %w", err)
		}
		defer gr.Close()
		unpacked, err := io.ReadAll(io.LimitReader(gr, maxCorpusFileBytes+1))
		if err != nil {
			return nil, fmt.Errorf("gzip decompress: %w", err)
		}
		if len(unpacked) > maxCorpusFileBytes {
			return nil, fmt.Errorf("decompressed Quran corpus exceeds %d-byte limit", maxCorpusFileBytes)
		}
		data = unpacked
	}

	if len(data) >= 4 && string(data[0:4]) == hqurMagic {
		parsed, err := parseHQURv1(data)
		if err != nil {
			return nil, err
		}
		return buildCorpus("HQUR_V1", parsed.Attribution, parsed.PayloadSHA, parsed.Ayahs, opts)
	}

	// Strip optional UTF-8 BOM for text/XML formats.
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(trimmed) {
		return nil, fmt.Errorf("Quran corpus is not valid UTF-8")
	}
	sum := sha256.Sum256(trimmed)
	shaHex := hex.EncodeToString(sum[:])

	firstNonSpace := bytes.TrimLeft(trimmed, " \t\r\n")
	if len(firstNonSpace) > 0 && firstNonSpace[0] == '<' {
		recs, attr, err := parseTanzilXML(trimmed)
		if err != nil {
			return nil, err
		}
		return buildCorpus("TANZIL_XML", attr, shaHex, recs, opts)
	}

	recs, attr, err := parseTanzilText(trimmed)
	if err != nil {
		return nil, err
	}
	return buildCorpus("TANZIL_TXT", attr, shaHex, recs, opts)
}

type tanzilXMLQuran struct {
	Suras []tanzilXMLSura `xml:"sura"`
}

type tanzilXMLSura struct {
	Index int            `xml:"index,attr"`
	Ayas  []tanzilXMLAya `xml:"aya"`
}

type tanzilXMLAya struct {
	Index int    `xml:"index,attr"`
	Text  string `xml:"text,attr"`
}

func parseTanzilXML(data []byte) ([]rawAyahRecord, string, error) {
	var doc tanzilXMLQuran
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, "", fmt.Errorf("parse Tanzil XML: %w", err)
	}
	if len(doc.Suras) == 0 {
		return nil, "", fmt.Errorf("Tanzil XML contains no <sura> elements")
	}
	recs := make([]rawAyahRecord, 0, TotalAyahs)
	for _, s := range doc.Suras {
		for _, a := range s.Ayas {
			txt := strings.TrimSpace(a.Text)
			txt = stripLeadingBasmalahFromAyah1(s.Index, a.Index, txt)
			recs = append(recs, rawAyahRecord{
				Surah:     s.Index,
				Ayah:      a.Index,
				Page:      PageForAyah(s.Index, a.Index),
				Juz:       JuzForAyah(s.Index, a.Index),
				HasSajdah: strings.ContainsRune(txt, 0x06E9),
				Text:      txt,
			})
		}
	}
	return recs, "Tanzil Quran Text (Uthmani, CC BY 3.0, verbatim) - https://tanzil.net", nil
}

func parseTanzilText(data []byte) ([]rawAyahRecord, string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	recs := make([]rawAyahRecord, 0, TotalAyahs)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			return nil, "", fmt.Errorf("Tanzil text line %d: expected surah|ayah|text", lineNo)
		}
		s, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			return nil, "", fmt.Errorf("Tanzil text line %d: invalid surah %q", lineNo, parts[0])
		}
		a, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			return nil, "", fmt.Errorf("Tanzil text line %d: invalid ayah %q", lineNo, parts[1])
		}
		txt := strings.TrimSpace(parts[2])
		txt = stripLeadingBasmalahFromAyah1(s, a, txt)
		recs = append(recs, rawAyahRecord{
			Surah:     s,
			Ayah:      a,
			Page:      PageForAyah(s, a),
			Juz:       JuzForAyah(s, a),
			HasSajdah: strings.ContainsRune(txt, 0x06E9),
			Text:      txt,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, "", fmt.Errorf("scan Tanzil text: %w", err)
	}
	if len(recs) == 0 {
		return nil, "", fmt.Errorf("Tanzil text contains no ayah lines")
	}
	return recs, "Tanzil Quran Text (Uthmani, CC BY 3.0, verbatim) - https://tanzil.net", nil
}

// buildCorpus validates corpus integrity (fail-closed) and builds dual-skeleton + BM25 indexes.
func buildCorpus(format, attribution, shaHex string, recs []rawAyahRecord, opts LoadOptions) (*Corpus, error) {
	if len(recs) == 0 {
		return nil, fmt.Errorf("corpus contains zero ayahs")
	}

	// Sort deterministically by (surah, ayah).
	sorted := make([]rawAyahRecord, len(recs))
	copy(sorted, recs)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Surah != sorted[j].Surah {
			return sorted[i].Surah < sorted[j].Surah
		}
		return sorted[i].Ayah < sorted[j].Ayah
	})

	seen := make(map[AyahRef]struct{}, len(sorted))
	surahCounts := make([]int, TotalSurahs+1)
	var (
		waqfLaCount         int
		sajdahGlyphCoords   []AyahRef
		legacyDammatanCount int
		legacyKasratanCount int
		legacyFathatanCount int
		roundedZeroCount    int
		sukun0652Count      int
		uthmaniSukun06E1    int
		bismillahAyah1Count int
	)

	for _, r := range sorted {
		if err := ValidateAyah(r.Surah, r.Ayah); err != nil {
			return nil, fmt.Errorf("corpus integrity failure: %w", err)
		}
		ref := AyahRef{Surah: r.Surah, Ayah: r.Ayah}
		if _, dup := seen[ref]; dup {
			return nil, fmt.Errorf("corpus integrity failure: duplicate ayah %s", ref.Key())
		}
		seen[ref] = struct{}{}
		surahCounts[r.Surah]++

		if strings.TrimSpace(r.Text) == "" || !utf8.ValidString(r.Text) {
			return nil, fmt.Errorf("corpus integrity failure: empty or invalid UTF-8 at %s", ref.Key())
		}
		for _, ch := range r.Text {
			switch ch {
			case 0x06D9:
				waqfLaCount++
			case 0x065E:
				legacyDammatanCount++
			case 0x0656:
				legacyKasratanCount++
			case 0x0657:
				legacyFathatanCount++
			case 0x06DF:
				roundedZeroCount++
			case 0x0652:
				sukun0652Count++
			case 0x06E1:
				uthmaniSukun06E1++
			}
		}
		if strings.ContainsRune(r.Text, 0x06E9) {
			sajdahGlyphCoords = append(sajdahGlyphCoords, ref)
		}
		if r.Surah != 1 && r.Surah != 9 && r.Ayah == 1 {
			toks := ExtractLexicalTokens(r.Text)
			if isBasmalahPrefixTokens(toks) {
				bismillahAyah1Count++
			}
		}
	}

	// Always reject legacy KFGQPC font encoding hacks (10,631-mark corruption trap!).
	if legacyDammatanCount > 0 || legacyKasratanCount > 0 || legacyFathatanCount > 0 {
		return nil, fmt.Errorf("corpus integrity failure: legacy KFGQPC font-hack codepoints detected (U+065E=%d U+0656=%d U+0657=%d)",
			legacyDammatanCount, legacyKasratanCount, legacyFathatanCount)
	}
	if uthmaniSukun06E1 > 0 && sukun0652Count > 0 {
		return nil, fmt.Errorf("corpus integrity failure: mixed U+06E1 and U+0652 legacy KFGQPC encoding detected")
	}
	if bismillahAyah1Count > 0 {
		return nil, fmt.Errorf("corpus integrity failure: %d Ayah-1 rows on Surahs 2..114 have Basmalah prepended", bismillahAyah1Count)
	}

	isComplete := len(sorted) == TotalAyahs
	if isComplete {
		for s := 1; s <= TotalSurahs; s++ {
			if surahCounts[s] != canonicalSurahs[s-1].AyahCount {
				isComplete = false
				break
			}
		}
	}

	if !opts.AllowPartial {
		if !isComplete {
			return nil, fmt.Errorf("corpus integrity failure: expected all %d canonical ayahs across %d surahs, got %d ayahs",
				TotalAyahs, TotalSurahs, len(sorted))
		}
		if waqfLaCount <= 0 {
			return nil, fmt.Errorf("corpus integrity failure: U+06D9 (Waqf La) count is 0; corpus is incomplete")
		}
		if len(sajdahGlyphCoords) != TotalSajdahs {
			return nil, fmt.Errorf("corpus integrity failure: expected %d U+06E9 Sajdah marks (including 22:77), got %d",
				TotalSajdahs, len(sajdahGlyphCoords))
		}
		has2277 := false
		for _, sc := range sajdahGlyphCoords {
			if sc.Surah == 22 && sc.Ayah == 77 {
				has2277 = true
				break
			}
		}
		if !has2277 {
			return nil, fmt.Errorf("corpus integrity failure: 15th Sajdah mark (U+06E9) at 22:77 missing")
		}
		if roundedZeroCount < 3900 {
			return nil, fmt.Errorf("corpus integrity failure: U+06DF rounded zero count %d below canonical minimum", roundedZeroCount)
		}
	}

	c := &Corpus{
		Format:      format,
		Attribution: attribution,
		SHA256:      shaHex,
		Complete:    isComplete,
		Ayahs:       make([]AyahEntry, len(sorted)),
		ByRef:       make(map[AyahRef]int, len(sorted)),
		Words:       make([]WordRef, 0, len(sorted)*12),
		Trigrams:    make(map[string][]int, len(sorted)*8),
		Bigrams:     make(map[string][]int, len(sorted)*10),
		WordIndex:   make(map[string][]int, len(sorted)*2),
		Postings:    make(map[string][]bm25Posting, len(sorted)*3),
	}

	totalDocLen := 0
	for i, r := range sorted {
		toks := ExtractLexicalTokens(r.Text)
		pg := r.Page
		if pg == 0 {
			pg = PageForAyah(r.Surah, r.Ayah)
		}
		jz := r.Juz
		if jz == 0 {
			jz = JuzForAyah(r.Surah, r.Ayah)
		}
		_, isSajdahMeta := SajdahForAyah(r.Surah, r.Ayah)
		hasSajdah := r.HasSajdah || isSajdahMeta || strings.ContainsRune(r.Text, 0x06E9)

		firstWord := len(c.Words)
		entry := AyahEntry{
			Index:      i,
			Surah:      r.Surah,
			Ayah:       r.Ayah,
			VerseKey:   fmt.Sprintf("%d:%d", r.Surah, r.Ayah),
			MadaniPage: pg,
			Juz:        jz,
			HasSajdah:  hasSajdah,
			Text:       r.Text,
			Tokens:     toks,
			FirstWord:  firstWord,
		}
		c.Ayahs[i] = entry
		c.ByRef[AyahRef{Surah: r.Surah, Ayah: r.Ayah}] = i

		// Build per-ayah BM25 term frequencies (dual-skeleton + light non-sacred stems).
		docTF := make(map[string]int, len(toks)*2)
		for wi, tok := range toks {
			wIdx := len(c.Words)
			c.Words = append(c.Words, WordRef{
				AyahIdx:  i,
				WordInAy: wi + 1,
				Token:    tok,
			})
			addUniqueWordPos(c.WordIndex, tok.UthmaniSkeleton, wIdx)
			if tok.ImlaeiSkeleton != tok.UthmaniSkeleton {
				addUniqueWordPos(c.WordIndex, tok.ImlaeiSkeleton, wIdx)
			}
			for _, term := range searchIndexTerms(tok) {
				docTF[term]++
			}
		}
		totalDocLen += len(toks)
		for term, tf := range docTF {
			c.Postings[term] = append(c.Postings[term], bm25Posting{AyahIdx: i, TF: tf})
		}
	}

	c.TotalWords = len(c.Words)
	if len(c.Ayahs) > 0 {
		c.AvgDocLen = math.Max(1.0, float64(totalDocLen)/float64(len(c.Ayahs)))
	}

	// Build dual-skeleton 3-gram and 2-gram inverted indexes across the flattened word stream.
	// Indexing distinct Uthmani/Imla'ei skeleton combinations per n-gram guarantees fast anchoring
	// even when input mixes modern Imla'ei spelling with Uthmani rasm.
	for i := 0; i < len(c.Words); i++ {
		if i+1 < len(c.Words) {
			s0 := tokenVariants(c.Words[i].Token)
			s1 := tokenVariants(c.Words[i+1].Token)
			for _, a := range s0 {
				for _, b := range s1 {
					key := a + "\x1f" + b
					c.Bigrams[key] = append(c.Bigrams[key], i)
				}
			}
		}
		if i+2 < len(c.Words) {
			s0 := tokenVariants(c.Words[i].Token)
			s1 := tokenVariants(c.Words[i+1].Token)
			s2 := tokenVariants(c.Words[i+2].Token)
			for _, a := range s0 {
				for _, b := range s1 {
					for _, d := range s2 {
						key := a + "\x1f" + b + "\x1f" + d
						c.Trigrams[key] = append(c.Trigrams[key], i)
					}
				}
			}
		}
	}

	return c, nil
}

func addUniqueWordPos(m map[string][]int, key string, pos int) {
	if key == "" {
		return
	}
	list := m[key]
	if len(list) > 0 && list[len(list)-1] == pos {
		return
	}
	m[key] = append(list, pos)
}

func tokenVariants(tok LexicalToken) []string {
	if tok.ImlaeiSkeleton == "" || tok.ImlaeiSkeleton == tok.UthmaniSkeleton {
		return []string{tok.UthmaniSkeleton}
	}
	return []string{tok.UthmaniSkeleton, tok.ImlaeiSkeleton}
}

// searchIndexTerms returns the normalized terms to index for a canonical word under BM25.
// Sacred/proper Quranic names are NEVER heuristically stemmed; explicit grammatical forms
// of Allah (لله/بالله/والله/فالله/تالله) also map to canonical "الله".
func searchIndexTerms(tok LexicalToken) []string {
	seen := make(map[string]struct{}, 4)
	add := func(s string) {
		if s != "" {
			seen[s] = struct{}{}
		}
	}

	u := tok.UthmaniSkeleton
	im := tok.ImlaeiSkeleton
	add(u)
	add(im)

	// Map explicit inflected forms of the sacred name Allah -> "الله" without stripping.
	switch u {
	case "لله", "بالله", "تالله", "والله", "فالله":
		add("الله")
	}

	// Only apply light proclitic/definite-article expansion to non-protected words.
	if !IsProtectedSacredWord(u) && !IsProtectedSacredWord(im) {
		if stem := lightArabicStem(u); stem != "" && stem != u {
			add(stem)
		}
		if im != u {
			if stem := lightArabicStem(im); stem != "" && stem != im {
				add(stem)
			}
		}
	}

	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	return out
}

// lightArabicStem removes leading single-letter Arabic conjunctions/prepositions (و/ف/ب/ك/ل)
// and/or definite article (ال) ONLY when the remaining core has >= 3 Arabic letters and is
// not a protected sacred word.
func lightArabicStem(sk string) string {
	if IsProtectedSacredWord(sk) {
		return sk
	}
	runes := []rune(sk)
	if len(runes) <= 3 {
		return sk
	}
	cur := runes
	// Strip single proclitic و/ف/ب/ك/ل if followed by ال or >= 3 remaining letters.
	switch cur[0] {
	case 'و', 'ف', 'ب', 'ك', 'ل':
		if len(cur)-1 >= 3 {
			cand := string(cur[1:])
			if !IsProtectedSacredWord(cand) {
				cur = cur[1:]
			} else {
				return cand
			}
		}
	}
	// Strip definite article ال if >= 3 letters remain.
	if len(cur) >= 5 && cur[0] == 'ا' && cur[1] == 'ل' {
		cand := string(cur[2:])
		if !IsProtectedSacredWord(cand) {
			cur = cur[2:]
		}
	}
	return string(cur)
}

// Lookup returns a single AyahEntry by (surah, ayah).
func (c *Corpus) Lookup(surah, ayah int) (AyahEntry, bool) {
	if c == nil {
		return AyahEntry{}, false
	}
	idx, ok := c.ByRef[AyahRef{Surah: surah, Ayah: ayah}]
	if !ok {
		return AyahEntry{}, false
	}
	return c.Ayahs[idx], true
}
