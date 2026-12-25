// SPDX-License-Identifier: MIT

package quran

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const (
	VerifyStatusExact        = "EXACT_MATCH"
	VerifyStatusMismatchDiff = "MISMATCH_WITH_DIFF"
	VerifyStatusNotQuran     = "NOT_QURAN"
	VerifyStatusAmbiguous    = "AMBIGUOUS"

	maxVerifyQueryWords = 500
	maxVerifySpanWords  = 1500
	maxSearchQueryWords = 64
)

// WordDiff describes a single verbatim discrepancy between a quoted word and the
// canonical Hafs Uthmani text.
type WordDiff struct {
	WordIndex int    `json:"word_index"` // 1-based word index within the matched canonical span (matches 1..50 for Ayat al-Kursi)
	AyahKey   string `json:"ayah_key,omitempty"`
	AyahWord  int    `json:"ayah_word_index,omitempty"` // 1-based word index inside that specific ayah
	Kind      string `json:"kind"`                      // LETTER_MISMATCH, HARAKAH_MISMATCH, MISSING_WORD, EXTRA_WORD, WAQF_MISMATCH, SAJDAH_MISMATCH
	Observed  string `json:"observed,omitempty"`
	Canonical string `json:"canonical,omitempty"`
	Detail    string `json:"detail"`
}

// AmbiguousCandidate summarizes one equally ranked canonical match when a quote is ambiguous.
type AmbiguousCandidate struct {
	VerseKey   string `json:"verse_key"`
	Surah      int    `json:"surah"`
	Ayah       int    `json:"ayah"`
	MadaniPage int    `json:"madani_page"`
	Juz        int    `json:"juz"`
	WordStart  int    `json:"word_start"`
	WordEnd    int    `json:"word_end"`
}

// VerifyResult is the structured output of offline canonical Quran quote verification.
type VerifyResult struct {
	Status             string               `json:"status"` // EXACT_MATCH, MISMATCH_WITH_DIFF, NOT_QURAN, AMBIGUOUS
	Grounded           bool                 `json:"grounded"`
	Surah              int                  `json:"surah,omitempty"`
	SurahEnd           int                  `json:"surah_end,omitempty"`
	AyahStart          int                  `json:"ayah_start,omitempty"`
	AyahEnd            int                  `json:"ayah_end,omitempty"`
	VerseKey           string               `json:"verse_key,omitempty"`
	SurahNameAR        string               `json:"surah_name_ar,omitempty"`
	SurahNameEN        string               `json:"surah_name_en,omitempty"`
	MadaniPage         int                  `json:"madani_page,omitempty"`
	Juz                int                  `json:"juz,omitempty"`
	IsSajdah           bool                 `json:"is_sajdah,omitempty"`
	IsPartialAyah      bool                 `json:"is_partial_ayah,omitempty"`
	WordStart          int                  `json:"word_start,omitempty"`
	WordEnd            int                  `json:"word_end,omitempty"`
	QueryWordCount     int                  `json:"query_word_count"`
	CanonicalWordCount int                  `json:"canonical_word_count,omitempty"`
	ExactWordCount     int                  `json:"exact_word_count,omitempty"`
	ExactBytes         bool                 `json:"exact_bytes,omitempty"`
	SkeletonCER        float64              `json:"skeleton_cer"`
	CanonicalUthmani   string               `json:"canonical_uthmani,omitempty"`
	MatchedSpanUthmani string               `json:"matched_span_uthmani,omitempty"`
	Diffs              []WordDiff           `json:"diffs,omitempty"`
	Candidates         []AmbiguousCandidate `json:"candidates,omitempty"`
	TotalCandidates    int                  `json:"total_candidates,omitempty"`
	Reason             string               `json:"reason,omitempty"`
	CorpusSHA256       string               `json:"corpus_sha256"`
	GroundingWarning   string               `json:"grounding_warning,omitempty"`
	GroundingRules     string               `json:"grounding_rules,omitempty"`
}

type wordSpan struct {
	start int // inclusive index into Corpus.Words
	end   int // exclusive index into Corpus.Words
}

type alignedEvaluation struct {
	span               wordSpan
	ayahStartIdx       int
	ayahEndIdx         int
	score              float64 // higher is better (1.0 = perfect skeleton alignment)
	skeletonCER        float64
	matchedRatio       float64
	exactSkeletonCount int
	exactWordCount     int
	diffs              []WordDiff
}

// VerifyQuote deterministically aligns quote against the canonical offline Hafs Uthmani
// corpus using dual-skeleton (Uthmani + Imla'ei) 3-gram/2-gram indexing and optimal
// word-level alignment, then performs a 100% letter-for-letter & harakah-for-harakah audit.
func (c *Corpus) VerifyQuote(quote string, expectedRef string) (*VerifyResult, error) {
	if c == nil || len(c.Ayahs) == 0 {
		return nil, fmt.Errorf("offline Quran corpus is not loaded")
	}

	qTokens := ExtractLexicalTokens(quote)
	if len(qTokens) > maxVerifyQueryWords {
		return nil, fmt.Errorf("quote contains %d lexical words, exceeding per-call verification limit of %d words; split into smaller passages", len(qTokens), maxVerifyQueryWords)
	}
	if len(qTokens) == 0 {
		return &VerifyResult{
			Status:       VerifyStatusNotQuran,
			Grounded:     true,
			SkeletonCER:  1.0,
			Reason:       "input contains no Arabic lexical words",
			CorpusSHA256: c.SHA256,
		}, nil
	}

	// Optional explicit expected_ref disambiguates repeated verses (e.g. 55:13) while still
	// strictly enforcing NOT_QURAN similarity gates so non-Quran Arabic is NEVER force-matched.
	// Disjoint or unsorted comma-separated refs are grouped into bounded contiguous runs
	// (never bridged across intervening verses).
	var spans []wordSpan
	if strings.TrimSpace(expectedRef) != "" {
		refs, err := ParseRefSpec(expectedRef, 50)
		if err != nil {
			return nil, fmt.Errorf("invalid expected_ref %q: %w", expectedRef, err)
		}
		runSpans, err := c.wordSpansForRefs(refs)
		if err != nil {
			return nil, err
		}
		for _, span := range runSpans {
			spans = append(spans, span)
			// Also consider the best sub-span inside this contiguous run if quote is shorter.
			if len(qTokens) < span.end-span.start {
				spans = append(spans, c.bestSubSpansInRange(qTokens, span)...)
			}
		}
	} else {
		spans = c.proposeCandidateSpans(qTokens)
	}

	if len(spans) == 0 {
		return &VerifyResult{
			Status:         VerifyStatusNotQuran,
			Grounded:       true,
			QueryWordCount: len(qTokens),
			SkeletonCER:    1.0,
			Reason:         "no matching Quranic dual-skeleton n-grams found in offline canonical corpus",
			CorpusSHA256:   c.SHA256,
		}, nil
	}

	// Deduplicate candidate spans and score each with optimal word-level alignment.
	seenSpan := make(map[wordSpan]struct{}, len(spans))
	evals := make([]alignedEvaluation, 0, len(spans))
	for _, sp := range spans {
		if sp.start < 0 || sp.end > len(c.Words) || sp.start >= sp.end || sp.end-sp.start > maxVerifySpanWords {
			continue
		}
		if _, dup := seenSpan[sp]; dup {
			continue
		}
		seenSpan[sp] = struct{}{}
		ev := c.evaluateSpan(qTokens, sp)
		evals = append(evals, ev)
	}
	if len(evals) == 0 {
		return &VerifyResult{
			Status:         VerifyStatusNotQuran,
			Grounded:       true,
			QueryWordCount: len(qTokens),
			SkeletonCER:    1.0,
			Reason:         "no valid canonical candidate spans available",
			CorpusSHA256:   c.SHA256,
		}, nil
	}

	sort.Slice(evals, func(i, j int) bool {
		a, b := evals[i], evals[j]
		// Prefer passing Quran gate first.
		aPass := passesQuranGate(len(qTokens), a)
		bPass := passesQuranGate(len(qTokens), b)
		if aPass != bPass {
			return aPass
		}
		// Primary: lowest skeleton CER, then highest score, then fewest diffs, then canonical order.
		if math.Abs(a.skeletonCER-b.skeletonCER) > 1e-6 {
			return a.skeletonCER < b.skeletonCER
		}
		if math.Abs(a.score-b.score) > 1e-6 {
			return a.score > b.score
		}
		if len(a.diffs) != len(b.diffs) {
			return len(a.diffs) < len(b.diffs)
		}
		if a.span.start != b.span.start {
			return a.span.start < b.span.start
		}
		return a.span.end < b.span.end
	})

	best := evals[0]
	if !passesQuranGate(len(qTokens), best) {
		return &VerifyResult{
			Status:         VerifyStatusNotQuran,
			Grounded:       true,
			QueryWordCount: len(qTokens),
			SkeletonCER:    round4(best.skeletonCER),
			Reason:         fmt.Sprintf("input failed strict Quran verification gate (skeleton_cer=%.3f, matched_ratio=%.2f, exact_skeleton_words=%d/%d)", best.skeletonCER, best.matchedRatio, best.exactSkeletonCount, len(qTokens)),
			CorpusSHA256:   c.SHA256,
		}, nil
	}

	// Check for AMBIGUOUS: multiple distinct non-overlapping canonical verses/spans tying at best quality.
	if strings.TrimSpace(expectedRef) == "" {
		tied := collectAmbiguousTies(evals, best)
		if len(tied) > 1 {
			limit := min(len(tied), 15)
			cands := make([]AmbiguousCandidate, 0, limit)
			for _, ev := range tied[:limit] {
				startAy := c.Ayahs[ev.ayahStartIdx]
				cands = append(cands, AmbiguousCandidate{
					VerseKey:   formatSpanVerseKey(c.Ayahs[ev.ayahStartIdx], c.Ayahs[ev.ayahEndIdx]),
					Surah:      startAy.Surah,
					Ayah:       startAy.Ayah,
					MadaniPage: startAy.MadaniPage,
					Juz:        startAy.Juz,
					WordStart:  c.Words[ev.span.start].WordInAy,
					WordEnd:    c.Words[ev.span.end-1].WordInAy,
				})
			}
			return &VerifyResult{
				Status:             VerifyStatusAmbiguous,
				Grounded:           true,
				QueryWordCount:     len(qTokens),
				CanonicalWordCount: best.span.end - best.span.start,
				ExactWordCount:     best.exactWordCount,
				SkeletonCER:        round4(best.skeletonCER),
				CanonicalUthmani:   c.joinCanonicalAyahs(best.ayahStartIdx, best.ayahEndIdx),
				MatchedSpanUthmani: c.joinWordSpan(best.span),
				Diffs:              best.diffs,
				Candidates:         cands,
				TotalCandidates:    len(tied),
				Reason:             fmt.Sprintf("quote matches %d identical canonical locations in the Quran; pass expected_ref to disambiguate", len(tied)),
				CorpusSHA256:       c.SHA256,
			}, nil
		}
	}

	startAy := c.Ayahs[best.ayahStartIdx]
	endAy := c.Ayahs[best.ayahEndIdx]
	sm := canonicalSurahs[startAy.Surah-1]
	canonicalFull := c.joinCanonicalAyahs(best.ayahStartIdx, best.ayahEndIdx)

	wordStart := c.Words[best.span.start].WordInAy
	wordEnd := c.Words[best.span.end-1].WordInAy
	isPartial := best.span.start != startAy.FirstWord || best.span.end != (endAy.FirstWord+len(endAy.Tokens))
	matchedSpanText := canonicalFull
	if isPartial {
		matchedSpanText = c.joinWordSpanWithMarks(best.span)
	}

	hasSajdah := false
	for idx := best.ayahStartIdx; idx <= best.ayahEndIdx; idx++ {
		if c.Ayahs[idx].HasSajdah {
			hasSajdah = true
			break
		}
	}

	status := VerifyStatusExact
	if len(best.diffs) > 0 {
		status = VerifyStatusMismatchDiff
	}

	trimmedQuote := strings.TrimSpace(quote)
	exactBytes := false
	if status == VerifyStatusExact {
		if !isPartial {
			exactBytes = trimmedQuote == canonicalFull
		} else {
			exactBytes = trimmedQuote != "" && strings.Contains(canonicalFull, trimmedQuote)
		}
	}

	return &VerifyResult{
		Status:             status,
		Grounded:           true,
		Surah:              startAy.Surah,
		SurahEnd:           endAy.Surah,
		AyahStart:          startAy.Ayah,
		AyahEnd:            endAy.Ayah,
		VerseKey:           formatSpanVerseKey(startAy, endAy),
		SurahNameAR:        sm.NameAR,
		SurahNameEN:        sm.NameTranslit,
		MadaniPage:         startAy.MadaniPage,
		Juz:                startAy.Juz,
		IsSajdah:           hasSajdah,
		IsPartialAyah:      isPartial,
		WordStart:          wordStart,
		WordEnd:            wordEnd,
		QueryWordCount:     len(qTokens),
		CanonicalWordCount: best.span.end - best.span.start,
		ExactWordCount:     best.exactWordCount,
		ExactBytes:         exactBytes,
		SkeletonCER:        round4(best.skeletonCER),
		CanonicalUthmani:   canonicalFull,
		MatchedSpanUthmani: matchedSpanText,
		Diffs:              best.diffs,
		CorpusSHA256:       c.SHA256,
	}, nil
}

func formatSpanVerseKey(startAy, endAy AyahEntry) string {
	if startAy.Index == endAy.Index {
		return startAy.VerseKey
	}
	if startAy.Surah == endAy.Surah {
		return fmt.Sprintf("%d:%d-%d", startAy.Surah, startAy.Ayah, endAy.Ayah)
	}
	return fmt.Sprintf("%d:%d-%d:%d", startAy.Surah, startAy.Ayah, endAy.Surah, endAy.Ayah)
}

func (c *Corpus) joinCanonicalAyahs(startIdx, endIdx int) string {
	if startIdx == endIdx {
		return c.Ayahs[startIdx].Text
	}
	var parts []string
	for i := startIdx; i <= endIdx; i++ {
		parts = append(parts, c.Ayahs[i].Text)
	}
	return strings.Join(parts, " ")
}

func (c *Corpus) joinWordSpan(sp wordSpan) string {
	return c.joinWordSpanWithMarks(sp)
}

func (c *Corpus) joinWordSpanWithMarks(sp wordSpan) string {
	parts := make([]string, 0, (sp.end-sp.start)*2)
	for i := sp.start; i < sp.end; i++ {
		tok := c.Words[i].Token
		parts = append(parts, tok.Raw)
		if len(tok.TrailingWaqf) > 0 {
			for _, w := range tok.TrailingWaqf {
				parts = append(parts, string(w))
			}
		}
		if tok.HasTrailingSajdah {
			parts = append(parts, "\u06E9")
		}
	}
	return strings.Join(parts, " ")
}

// wordSpansForRefs sorts refs into canonical order and groups them into contiguous runs
// so disjoint refs (e.g. "1:1, 114:6") NEVER bridge intervening verses or blow up DP memory,
// and unsorted refs (e.g. "2:5, 2:1") are evaluated cleanly.
func (c *Corpus) wordSpansForRefs(refs []AyahRef) ([]wordSpan, error) {
	type indexedRef struct {
		ref   AyahRef
		gid   int
		entry AyahEntry
	}
	items := make([]indexedRef, 0, len(refs))
	for _, r := range refs {
		entry, ok := c.Lookup(r.Surah, r.Ayah)
		if !ok {
			return nil, fmt.Errorf("ayah %s not present in loaded corpus", r.Key())
		}
		gid, err := GlobalAyahIndex(r.Surah, r.Ayah)
		if err != nil {
			return nil, err
		}
		items = append(items, indexedRef{ref: r, gid: gid, entry: entry})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].gid < items[j].gid })

	var spans []wordSpan
	runStart := 0
	for i := 1; i <= len(items); i++ {
		if i < len(items) && items[i].gid == items[i-1].gid+1 {
			continue
		}
		first := items[runStart].entry
		last := items[i-1].entry
		sp := wordSpan{
			start: first.FirstWord,
			end:   last.FirstWord + len(last.Tokens),
		}
		if sp.end-sp.start > maxVerifySpanWords {
			return nil, fmt.Errorf("expected_ref contiguous span %s-%s has %d words, exceeding verification limit of %d words",
				first.VerseKey, last.VerseKey, sp.end-sp.start, maxVerifySpanWords)
		}
		spans = append(spans, sp)
		runStart = i
	}
	return spans, nil
}

func (c *Corpus) bestSubSpansInRange(qTokens []LexicalToken, outer wordSpan) []wordSpan {
	m := len(qTokens)
	outerLen := outer.end - outer.start
	if m == 0 || m >= outerLen {
		return nil
	}
	type scoredStart struct {
		start int
		sim   float64
	}
	var cands []scoredStart
	for s := outer.start; s+m <= outer.end; s++ {
		sim := 0.0
		for i := 0; i < m; i++ {
			sim += dualSkeletonSimilarity(qTokens[i], c.Words[s+i].Token)
		}
		cands = append(cands, scoredStart{start: s, sim: sim})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].sim > cands[j].sim })
	limit := min(len(cands), 4)
	out := make([]wordSpan, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, wordSpan{start: cands[i].start, end: cands[i].start + m})
	}
	return out
}

// proposeCandidateSpans uses dual-skeleton 3-gram (falling back to 2-gram / 1-word ayah)
// anchor voting to propose high-recall canonical word spans.
func (c *Corpus) proposeCandidateSpans(qTokens []LexicalToken) []wordSpan {
	m := len(qTokens)
	votes := make(map[int]int)

	// 1. Dual-skeleton 3-gram voting (88.7% globally unique across all 6,236 ayahs!).
	if m >= 3 {
		for qi := 0; qi+2 < m; qi++ {
			v0 := tokenVariants(qTokens[qi])
			v1 := tokenVariants(qTokens[qi+1])
			v2 := tokenVariants(qTokens[qi+2])
			hitAnchors := make(map[int]struct{})
			for _, a := range v0 {
				for _, b := range v1 {
					for _, d := range v2 {
						key := a + "\x1f" + b + "\x1f" + d
						for _, pos := range c.Trigrams[key] {
							anchor := pos - qi
							if anchor >= 0 && anchor < len(c.Words) {
								hitAnchors[anchor] = struct{}{}
							}
						}
					}
				}
			}
			for anchor := range hitAnchors {
				votes[anchor] += 3
			}
		}
	}

	// 2. Dual-skeleton 2-gram voting when m == 2 or 3-gram votes are sparse (e.g. heavy corruption).
	if m == 2 || len(votes) == 0 {
		for qi := 0; qi+1 < m; qi++ {
			v0 := tokenVariants(qTokens[qi])
			v1 := tokenVariants(qTokens[qi+1])
			hitAnchors := make(map[int]struct{})
			for _, a := range v0 {
				for _, b := range v1 {
					key := a + "\x1f" + b
					for _, pos := range c.Bigrams[key] {
						anchor := pos - qi
						if anchor >= 0 && anchor < len(c.Words) {
							hitAnchors[anchor] = struct{}{}
						}
					}
				}
			}
			for anchor := range hitAnchors {
				votes[anchor]++
			}
		}
	}

	// 3. Single-word quote: only propose exact 1-word ayahs (e.g. الٓمٓ, مُدْهَآمَّتَانِ, طه)
	// so common single words like "في" never falsely match random long verses.
	if m == 1 {
		var spans []wordSpan
		for _, v := range tokenVariants(qTokens[0]) {
			for _, pos := range c.WordIndex[v] {
				ay := c.Ayahs[c.Words[pos].AyahIdx]
				if len(ay.Tokens) == 1 {
					spans = append(spans, wordSpan{start: ay.FirstWord, end: ay.FirstWord + 1})
				}
			}
		}
		return spans
	}

	if len(votes) == 0 {
		return nil
	}

	// Merge votes within +-2 words to handle dropped/inserted words cleanly.
	type anchorVote struct {
		anchor int
		score  int
	}
	ranked := make([]anchorVote, 0, len(votes))
	for a, v := range votes {
		clusterScore := v
		for delta := -2; delta <= 2; delta++ {
			if delta == 0 {
				continue
			}
			if nb, ok := votes[a+delta]; ok {
				clusterScore += nb
			}
		}
		ranked = append(ranked, anchorVote{anchor: a, score: clusterScore})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].anchor < ranked[j].anchor
	})

	// Retain top anchors (keeping all ties at max score so AMBIGUOUS detection sees every repeated verse!).
	topScore := ranked[0].score
	maxAnchors := 40
	var spans []wordSpan
	for idx, av := range ranked {
		if idx >= maxAnchors && av.score < topScore {
			break
		}
		if idx >= 64 {
			break
		}
		a := av.anchor
		end := a + m
		if end > len(c.Words) {
			end = len(c.Words)
		}
		spans = append(spans, wordSpan{start: a, end: end})

		// Snap to exact full-ayah boundaries when anchor starts near an ayah start and
		// length is close to the full ayah (or multi-ayah) length — handles 1-2 dropped/inserted words!
		startAy := c.Ayahs[c.Words[a].AyahIdx]
		if absInt(a-startAy.FirstWord) <= 2 {
			ayEnd := startAy.FirstWord + len(startAy.Tokens)
			margin := max(2, m/6)
			if absInt(len(startAy.Tokens)-m) <= margin {
				spans = append(spans, wordSpan{start: startAy.FirstWord, end: ayEnd})
			}
			// Multi-ayah snap: if end lands within +-2 words of some later ayah's end.
			if end-1 >= 0 && end-1 < len(c.Words) {
				endAy := c.Ayahs[c.Words[end-1].AyahIdx]
				endAyEnd := endAy.FirstWord + len(endAy.Tokens)
				if absInt(endAyEnd-end) <= 2 && endAyEnd > startAy.FirstWord {
					spans = append(spans, wordSpan{start: startAy.FirstWord, end: endAyEnd})
				}
			}
		}
	}
	return spans
}

// evaluateSpan performs optimal word-level Needleman-Wunsch alignment between qTokens and
// the canonical slice C[span.start:span.end], then runs a 100% exact letter+harakah diff audit.
func (c *Corpus) evaluateSpan(qTokens []LexicalToken, sp wordSpan) alignedEvaluation {
	m := len(qTokens)
	n := sp.end - sp.start
	cWords := c.Words[sp.start:sp.end]

	// DP table minimizing alignment cost (0 = exact skeleton match, <=1 = substitution, 1.05 = gap).
	const gapCost = 1.05
	dp := make([][]float64, m+1)
	bt := make([][]uint8, m+1) // 1=diag, 2=up(extra query word), 3=left(missing canonical word)
	for i := 0; i <= m; i++ {
		dp[i] = make([]float64, n+1)
		bt[i] = make([]uint8, n+1)
	}
	for i := 1; i <= m; i++ {
		dp[i][0] = float64(i) * gapCost
		bt[i][0] = 2
	}
	for j := 1; j <= n; j++ {
		dp[0][j] = float64(j) * gapCost
		bt[0][j] = 3
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			sim := dualSkeletonSimilarity(qTokens[i-1], cWords[j-1].Token)
			subCost := dp[i-1][j-1] + (1.0 - sim)
			delCost := dp[i-1][j] + gapCost
			insCost := dp[i][j-1] + gapCost

			bestCost := subCost
			dir := uint8(1)
			if delCost < bestCost {
				bestCost = delCost
				dir = 2
			}
			if insCost < bestCost {
				bestCost = insCost
				dir = 3
			}
			dp[i][j] = bestCost
			bt[i][j] = dir
		}
	}

	type alignOp struct {
		op uint8 // 1=pair, 2=extra query word, 3=missing canonical word
		qi int
		ci int
	}
	ops := make([]alignOp, 0, max(m, n))
	i, j := m, n
	for i > 0 || j > 0 {
		dir := bt[i][j]
		switch dir {
		case 1:
			ops = append(ops, alignOp{op: 1, qi: i - 1, ci: j - 1})
			i--
			j--
		case 2:
			ops = append(ops, alignOp{op: 2, qi: i - 1, ci: -1})
			i--
		default:
			ops = append(ops, alignOp{op: 3, qi: -1, ci: j - 1})
			j--
		}
	}
	// Reverse to forward order.
	for l, r := 0, len(ops)-1; l < r; l, r = l+1, r-1 {
		ops[l], ops[r] = ops[r], ops[l]
	}

	var (
		totalEdits   int
		totalChars   int
		strongCount  int
		exactSkelCnt int
		exactWordCnt int
		diffs        []WordDiff
	)

	startAy := c.Ayahs[cWords[0].AyahIdx]
	endAy := c.Ayahs[cWords[n-1].AyahIdx]
	isPartial := sp.start != startAy.FirstWord || sp.end != (endAy.FirstWord+len(endAy.Tokens))

	for _, op := range ops {
		switch op.op {
		case 1:
			qt := qTokens[op.qi]
			cw := cWords[op.ci]
			sim := dualSkeletonSimilarity(qt, cw.Token)
			d, mx := bestSkeletonEditDistance(qt, cw.Token)
			totalEdits += d
			totalChars += mx
			if sim >= 0.70 {
				strongCount++
			}
			if sim == 1.0 {
				exactSkelCnt++
			}
			exact, kind, detail := classifyWordDiff(qt, cw.Token)
			if exact {
				exactWordCnt++
			} else {
				diffs = append(diffs, WordDiff{
					WordIndex: op.ci + 1,
					AyahKey:   c.Ayahs[cw.AyahIdx].VerseKey,
					AyahWord:  cw.WordInAy,
					Kind:      kind,
					Observed:  qt.Raw,
					Canonical: cw.Token.Raw,
					Detail:    detail,
				})
			}

			// Audit Waqf pause signs (U+06D6..U+06DC) and Sajdah prostration mark (۩ U+06E9)
			// on every word inside the span (and on the final word whenever the match covers
			// the full ayah boundary, or whenever a mark was explicitly supplied in a partial quote).
			isSliceEndCut := isPartial && op.ci == n-1
			if !equalRuneSlices(qt.TrailingWaqf, cw.Token.TrailingWaqf) {
				if !isSliceEndCut || len(qt.TrailingWaqf) > 0 {
					detail := "Waqf pause sign differs from canonical Hafs Uthmani"
					if len(qt.TrailingWaqf) == 0 {
						detail = "canonical Hafs Uthmani Waqf pause sign omitted from quote"
					} else if len(cw.Token.TrailingWaqf) == 0 {
						detail = "unexpected Waqf pause sign not present in canonical Hafs Uthmani"
					}
					diffs = append(diffs, WordDiff{
						WordIndex: op.ci + 1,
						AyahKey:   c.Ayahs[cw.AyahIdx].VerseKey,
						AyahWord:  cw.WordInAy,
						Kind:      "WAQF_MISMATCH",
						Observed:  string(qt.TrailingWaqf),
						Canonical: string(cw.Token.TrailingWaqf),
						Detail:    detail,
					})
				}
			}
			if qt.HasTrailingSajdah != cw.Token.HasTrailingSajdah {
				if !isSliceEndCut || qt.HasTrailingSajdah {
					obsSaj := ""
					canSaj := ""
					detail := "Sajdah prostration mark (۩ U+06E9) omitted from canonical verse"
					if qt.HasTrailingSajdah {
						obsSaj = "\u06E9"
						detail = "unexpected Sajdah prostration mark (۩ U+06E9) not present in canonical verse"
					}
					if cw.Token.HasTrailingSajdah {
						canSaj = "\u06E9"
					}
					diffs = append(diffs, WordDiff{
						WordIndex: op.ci + 1,
						AyahKey:   c.Ayahs[cw.AyahIdx].VerseKey,
						AyahWord:  cw.WordInAy,
						Kind:      "SAJDAH_MISMATCH",
						Observed:  obsSaj,
						Canonical: canSaj,
						Detail:    detail,
					})
				}
			}
		case 2:
			qt := qTokens[op.qi]
			qLen := len([]rune(qt.UthmaniSkeleton))
			if qLen == 0 {
				qLen = 1
			}
			totalEdits += qLen
			totalChars += qLen
			diffs = append(diffs, WordDiff{
				WordIndex: op.qi + 1,
				Kind:      "EXTRA_WORD",
				Observed:  qt.Raw,
				Detail:    "unexpected extra word not present in canonical Hafs Uthmani text",
			})
		case 3:
			cw := cWords[op.ci]
			cLen := len([]rune(cw.Token.UthmaniSkeleton))
			if cLen == 0 {
				cLen = 1
			}
			totalEdits += cLen
			totalChars += cLen
			diffs = append(diffs, WordDiff{
				WordIndex: op.ci + 1,
				AyahKey:   c.Ayahs[cw.AyahIdx].VerseKey,
				AyahWord:  cw.WordInAy,
				Kind:      "MISSING_WORD",
				Canonical: cw.Token.Raw,
				Detail:    "canonical Hafs Uthmani word omitted from quote",
			})
		}
	}

	if totalChars == 0 {
		totalChars = 1
	}
	cer := float64(totalEdits) / float64(totalChars)
	denom := float64(max(m, n))
	matchedRatio := float64(strongCount) / denom
	score := math.Max(0.0, 1.0-dp[m][n]/denom)

	return alignedEvaluation{
		span:               sp,
		ayahStartIdx:       cWords[0].AyahIdx,
		ayahEndIdx:         cWords[n-1].AyahIdx,
		score:              score,
		skeletonCER:        cer,
		matchedRatio:       matchedRatio,
		exactSkeletonCount: exactSkelCnt,
		exactWordCount:     exactWordCnt,
		diffs:              diffs,
	}
}

func passesQuranGate(queryWords int, ev alignedEvaluation) bool {
	if queryWords <= 0 {
		return false
	}
	switch {
	case queryWords == 1:
		return ev.skeletonCER <= 0.15 && ev.exactSkeletonCount == 1
	case queryWords == 2:
		return ev.skeletonCER <= 0.15 && ev.exactSkeletonCount >= 1 && ev.matchedRatio >= 0.70
	case queryWords <= 5:
		return ev.skeletonCER <= 0.18 && ev.exactSkeletonCount >= 2 && ev.matchedRatio >= 0.65
	default:
		return ev.skeletonCER <= 0.25 && ev.exactSkeletonCount >= 2 && ev.matchedRatio >= 0.65
	}
}

func collectAmbiguousTies(evals []alignedEvaluation, best alignedEvaluation) []alignedEvaluation {
	tied := []alignedEvaluation{best}
	for _, ev := range evals[1:] {
		if math.Abs(ev.skeletonCER-best.skeletonCER) > 1e-4 ||
			math.Abs(ev.score-best.score) > 1e-4 ||
			len(ev.diffs) != len(best.diffs) {
			break
		}
		// Skip overlapping windows of the exact same occurrence (e.g. snapped vs unsnapped).
		overlaps := false
		for _, prev := range tied {
			if ev.span.start < prev.span.end && prev.span.start < ev.span.end {
				overlaps = true
				break
			}
		}
		if !overlaps {
			tied = append(tied, ev)
		}
	}
	return tied
}

// SearchHit holds one ranked offline Quran search hit with canonical verbatim Uthmani text.
type SearchHit struct {
	Surah        int      `json:"surah"`
	Ayah         int      `json:"ayah"`
	VerseKey     string   `json:"verse_key"`
	SurahNameAR  string   `json:"surah_name_ar"`
	SurahNameEN  string   `json:"surah_name_en"`
	MadaniPage   int      `json:"madani_page"`
	Juz          int      `json:"juz"`
	IsSajdah     bool     `json:"is_sajdah"`
	TextUthmani  string   `json:"text_uthmani"`
	Score        float64  `json:"score"`
	MatchedTerms []string `json:"matched_terms"`
}

// SearchResult is the structured output of quran_search_offline.
type SearchResult struct {
	Query            string      `json:"query"`
	SurahFilter      int         `json:"surah_filter,omitempty"`
	ExactPhrase      bool        `json:"exact_phrase,omitempty"`
	BM25B            float64     `json:"bm25_b"`
	BM25K1           float64     `json:"bm25_k1"`
	ProtectedTerms   []string    `json:"protected_terms,omitempty"`
	TotalFound       int         `json:"total_found"`
	Results          []SearchHit `json:"results"`
	CorpusSHA256     string      `json:"corpus_sha256"`
	Grounded         bool        `json:"grounded"`
	GroundingWarning string      `json:"grounding_warning,omitempty"`
	GroundingRules   string      `json:"grounding_rules,omitempty"`
}

// SearchOffline runs Arabic/Uthmani-normalized offline search using Okapi BM25 with
// length normalization b=0.24 (k1=1.2) and protected sacred Quranic words.
func (c *Corpus) SearchOffline(query string, surahFilter int, limit int, exactPhrase bool) (*SearchResult, error) {
	if c == nil || len(c.Ayahs) == 0 {
		return nil, fmt.Errorf("offline Quran corpus is not loaded")
	}
	if surahFilter != 0 {
		if _, ok := SurahByNumber(surahFilter); !ok {
			return nil, fmt.Errorf("invalid surah filter %d: must be 1..%d", surahFilter, TotalSurahs)
		}
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}

	qTokens := ExtractLexicalTokens(query)
	if len(qTokens) == 0 {
		return nil, fmt.Errorf("search query %q contains no searchable Arabic terms", query)
	}
	if len(qTokens) > maxSearchQueryWords {
		return nil, fmt.Errorf("search query contains %d terms, exceeding maximum of %d terms", len(qTokens), maxSearchQueryWords)
	}

	var protectedHit []string
	protectedSeen := map[string]struct{}{}
	docScores := make(map[int]float64)
	docTerms := make(map[int]map[string]struct{})
	nDocs := float64(len(c.Ayahs))

	for _, qt := range qTokens {
		if IsProtectedSacredWord(qt.UthmaniSkeleton) || IsProtectedSacredWord(qt.ImlaeiSkeleton) {
			if _, ok := protectedSeen[qt.UthmaniSkeleton]; !ok {
				protectedSeen[qt.UthmaniSkeleton] = struct{}{}
				protectedHit = append(protectedHit, qt.UthmaniSkeleton)
			}
		}
		terms := searchIndexTerms(qt)
		// Take the highest-scoring posting match per query token for each document to avoid
		// double-counting dual-skeleton variants of the same query token.
		bestPerDoc := make(map[int]float64)
		bestTermPerDoc := make(map[int]string)

		for _, term := range terms {
			posts := c.Postings[term]
			if len(posts) == 0 {
				continue
			}
			df := float64(len(posts))
			idf := math.Log(1.0 + (nDocs-df+0.5)/(df+0.5))
			for _, p := range posts {
				ay := c.Ayahs[p.AyahIdx]
				if surahFilter != 0 && ay.Surah != surahFilter {
					continue
				}
				dl := float64(len(ay.Tokens))
				if dl < 1 {
					dl = 1
				}
				tf := float64(p.TF)
				s := idf * (tf * (bm25K1 + 1.0)) / (tf + bm25K1*(1.0-bm25B+bm25B*(dl/c.AvgDocLen)))
				if s > bestPerDoc[p.AyahIdx] {
					bestPerDoc[p.AyahIdx] = s
					bestTermPerDoc[p.AyahIdx] = term
				}
			}
		}
		for docIdx, s := range bestPerDoc {
			docScores[docIdx] += s
			if docTerms[docIdx] == nil {
				docTerms[docIdx] = make(map[string]struct{})
			}
			docTerms[docIdx][bestTermPerDoc[docIdx]] = struct{}{}
		}
	}

	type scoredDoc struct {
		idx   int
		score float64
	}
	ranked := make([]scoredDoc, 0, len(docScores))
	for docIdx, sc := range docScores {
		ay := c.Ayahs[docIdx]
		hasPhrase := len(qTokens) >= 2 && containsContiguousPhrase(ay.Tokens, qTokens)
		if exactPhrase && len(qTokens) >= 2 && !hasPhrase {
			continue
		}
		if hasPhrase {
			sc += 2.0 // deterministic boost for contiguous phrase matches
		}
		ranked = append(ranked, scoredDoc{idx: docIdx, score: sc})
	}

	sort.Slice(ranked, func(i, j int) bool {
		if math.Abs(ranked[i].score-ranked[j].score) > 1e-9 {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].idx < ranked[j].idx
	})

	totalFound := len(ranked)
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}

	hits := make([]SearchHit, 0, len(ranked))
	for _, r := range ranked {
		ay := c.Ayahs[r.idx]
		sm := canonicalSurahs[ay.Surah-1]
		terms := make([]string, 0, len(docTerms[r.idx]))
		for t := range docTerms[r.idx] {
			terms = append(terms, t)
		}
		sort.Strings(terms)
		hits = append(hits, SearchHit{
			Surah:        ay.Surah,
			Ayah:         ay.Ayah,
			VerseKey:     ay.VerseKey,
			SurahNameAR:  sm.NameAR,
			SurahNameEN:  sm.NameTranslit,
			MadaniPage:   ay.MadaniPage,
			Juz:          ay.Juz,
			IsSajdah:     ay.HasSajdah,
			TextUthmani:  ay.Text,
			Score:        round4(r.score),
			MatchedTerms: terms,
		})
	}

	return &SearchResult{
		Query:          query,
		SurahFilter:    surahFilter,
		ExactPhrase:    exactPhrase,
		BM25B:          bm25B,
		BM25K1:         bm25K1,
		ProtectedTerms: protectedHit,
		TotalFound:     totalFound,
		Results:        hits,
		CorpusSHA256:   c.SHA256,
		Grounded:       true,
	}, nil
}

func containsContiguousPhrase(docTokens, queryTokens []LexicalToken) bool {
	if len(queryTokens) == 0 || len(queryTokens) > len(docTokens) {
		return false
	}
	for i := 0; i <= len(docTokens)-len(queryTokens); i++ {
		ok := true
		for j := 0; j < len(queryTokens); j++ {
			if dualSkeletonSimilarity(queryTokens[j], docTokens[i+j]) < 1.0 {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func equalRuneSlices(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
