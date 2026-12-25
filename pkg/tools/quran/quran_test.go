// SPDX-License-Identifier: MIT

package quran

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// Verbatim canonical Tanzil Uthmani (CC BY 3.0, https://tanzil.net) test excerpts.
const (
	uthmani1_1   = "بِسْمِ ٱللَّهِ ٱلرَّحْمَـٰنِ ٱلرَّحِيمِ"
	uthmani1_2   = "ٱلْحَمْدُ لِلَّهِ رَبِّ ٱلْعَـٰلَمِينَ"
	uthmani1_3   = "ٱلرَّحْمَـٰنِ ٱلرَّحِيمِ"
	uthmani1_4   = "مَـٰلِكِ يَوْمِ ٱلدِّينِ"
	uthmani1_5   = "إِيَّاكَ نَعْبُدُ وَإِيَّاكَ نَسْتَعِينُ"
	uthmani1_6   = "ٱهْدِنَا ٱلصِّرَٰطَ ٱلْمُسْتَقِيمَ"
	uthmani1_7   = "صِرَٰطَ ٱلَّذِينَ أَنْعَمْتَ عَلَيْهِمْ غَيْرِ ٱلْمَغْضُوبِ عَلَيْهِمْ وَلَا ٱلضَّآلِّينَ"
	uthmani2_1   = "الٓمٓ"
	uthmani2_5   = "أُو۟لَـٰٓئِكَ عَلَىٰ هُدًى مِّن رَّبِّهِمْ ۖ وَأُو۟لَـٰٓئِكَ هُمُ ٱلْمُفْلِحُونَ"
	uthmani2_25  = "وَبَشِّرِ ٱلَّذِينَ ءَامَنُوا۟ وَعَمِلُوا۟ ٱلصَّـٰلِحَـٰتِ أَنَّ لَهُمْ جَنَّـٰتٍ تَجْرِى مِن تَحْتِهَا ٱلْأَنْهَـٰرُ ۖ كُلَّمَا رُزِقُوا۟ مِنْهَا مِن ثَمَرَةٍ رِّزْقًا ۙ قَالُوا۟ هَـٰذَا ٱلَّذِى رُزِقْنَا مِن قَبْلُ ۖ وَأُتُوا۟ بِهِۦ مُتَشَـٰبِهًا ۖ وَلَهُمْ فِيهَآ أَزْوَٰجٌ مُّطَهَّرَةٌ ۖ وَهُمْ فِيهَا خَـٰلِدُونَ"
	uthmani2_255 = "ٱللَّهُ لَآ إِلَـٰهَ إِلَّا هُوَ ٱلْحَىُّ ٱلْقَيُّومُ ۚ لَا تَأْخُذُهُۥ سِنَةٌ وَلَا نَوْمٌ ۚ لَّهُۥ مَا فِى ٱلسَّمَـٰوَٰتِ وَمَا فِى ٱلْأَرْضِ ۗ مَن ذَا ٱلَّذِى يَشْفَعُ عِندَهُۥٓ إِلَّا بِإِذْنِهِۦ ۚ يَعْلَمُ مَا بَيْنَ أَيْدِيهِمْ وَمَا خَلْفَهُمْ ۖ وَلَا يُحِيطُونَ بِشَىْءٍ مِّنْ عِلْمِهِۦٓ إِلَّا بِمَا شَآءَ ۚ وَسِعَ كُرْسِيُّهُ ٱلسَّمَـٰوَٰتِ وَٱلْأَرْضَ ۖ وَلَا يَـُٔودُهُۥ حِفْظُهُمَا ۚ وَهُوَ ٱلْعَلِىُّ ٱلْعَظِيمُ"
	uthmani22_77 = "يَـٰٓأَيُّهَا ٱلَّذِينَ ءَامَنُوا۟ ٱرْكَعُوا۟ وَٱسْجُدُوا۟ وَٱعْبُدُوا۟ رَبَّكُمْ وَٱفْعَلُوا۟ ٱلْخَيْرَ لَعَلَّكُمْ تُفْلِحُونَ ۩"
	uthmani55_13 = "فَبِأَىِّ ءَالَآءِ رَبِّكُمَا تُكَذِّبَانِ"
	uthmani95_1  = "وَٱلتِّينِ وَٱلزَّيْتُونِ"
	uthmani97_1  = "إِنَّآ أَنزَلْنَـٰهُ فِى لَيْلَةِ ٱلْقَدْرِ"
	uthmani112_1 = "قُلْ هُوَ ٱللَّهُ أَحَدٌ"
	uthmani112_2 = "ٱللَّهُ ٱلصَّمَدُ"
	uthmani112_3 = "لَمْ يَلِدْ وَلَمْ يُولَدْ"
	uthmani112_4 = "وَلَمْ يَكُن لَّهُۥ كُفُوًا أَحَدٌۢ"
	uthmani113_5 = "وَمِن شَرِّ حَاسِدٍ إِذَا حَسَدَ"
	uthmani114_1 = "قُلْ أَعُوذُ بِرَبِّ ٱلنَّاسِ"
	uthmani114_6 = "مِنَ ٱلْجِنَّةِ وَٱلنَّاسِ"
)

func buildFixtureCorpus(t *testing.T) *Corpus {
	t.Helper()
	recs := []rawAyahRecord{
		{Surah: 1, Ayah: 1, Text: uthmani1_1},
		{Surah: 1, Ayah: 2, Text: uthmani1_2},
		{Surah: 1, Ayah: 3, Text: uthmani1_3},
		{Surah: 1, Ayah: 4, Text: uthmani1_4},
		{Surah: 1, Ayah: 5, Text: uthmani1_5},
		{Surah: 1, Ayah: 6, Text: uthmani1_6},
		{Surah: 1, Ayah: 7, Text: uthmani1_7},
		{Surah: 2, Ayah: 1, Text: uthmani2_1},
		{Surah: 2, Ayah: 5, Text: uthmani2_5},
		{Surah: 2, Ayah: 25, Text: uthmani2_25},
		{Surah: 2, Ayah: 255, Text: uthmani2_255},
		{Surah: 22, Ayah: 77, Text: uthmani22_77, HasSajdah: true},
		{Surah: 55, Ayah: 13, Text: uthmani55_13},
		{Surah: 55, Ayah: 16, Text: uthmani55_13},
		{Surah: 55, Ayah: 18, Text: uthmani55_13},
		{Surah: 95, Ayah: 1, Text: uthmani95_1},
		{Surah: 97, Ayah: 1, Text: uthmani97_1},
		{Surah: 112, Ayah: 1, Text: uthmani112_1},
		{Surah: 112, Ayah: 2, Text: uthmani112_2},
		{Surah: 112, Ayah: 3, Text: uthmani112_3},
		{Surah: 112, Ayah: 4, Text: uthmani112_4},
		{Surah: 113, Ayah: 5, Text: uthmani113_5},
		{Surah: 114, Ayah: 1, Text: uthmani114_1},
		{Surah: 114, Ayah: 6, Text: uthmani114_6},
	}
	c, err := buildCorpus("TEST_FIXTURE", "Tanzil Uthmani CC BY 3.0", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", recs, LoadOptions{AllowPartial: true})
	if err != nil {
		t.Fatalf("buildFixtureCorpus: %v", err)
	}
	return c
}

func TestMetadataCompletenessAndSajdah2277(t *testing.T) {
	surahs := AllSurahs()
	if len(surahs) != 114 {
		t.Fatalf("expected 114 surahs, got %d", len(surahs))
	}

	totalAyahs := 0
	totalRukus := 0
	for i, sm := range surahs {
		if sm.Number != i+1 {
			t.Fatalf("surah index mismatch at %d: got %d", i, sm.Number)
		}
		if sm.NameAR == "" || sm.NameEN == "" || sm.NameTranslit == "" {
			t.Fatalf("surah %d missing names: %+v", sm.Number, sm)
		}
		if sm.RevelationPlace != "Makki" && sm.RevelationPlace != "Madani" {
			t.Fatalf("surah %d invalid revelation_place %q", sm.Number, sm.RevelationPlace)
		}
		wantBism := sm.Number != 1 && sm.Number != 9
		if sm.BismillahPre != wantBism {
			t.Fatalf("surah %d bismillah_pre=%v, want %v", sm.Number, sm.BismillahPre, wantBism)
		}
		if sm.StartGlobalAyah != totalAyahs+1 {
			t.Fatalf("surah %d StartGlobalAyah=%d, want %d", sm.Number, sm.StartGlobalAyah, totalAyahs+1)
		}
		totalAyahs += sm.AyahCount
		totalRukus += sm.RukuCount
	}
	if totalAyahs != 6236 {
		t.Fatalf("sum of ayah counts = %d, want 6236", totalAyahs)
	}
	if totalRukus != 556 {
		t.Fatalf("sum of ruku counts = %d, want 556", totalRukus)
	}

	// Verify all 30 Juz partition 6,236 ayahs cleanly.
	juzList := AllJuz()
	if len(juzList) != 30 {
		t.Fatalf("expected 30 juz, got %d", len(juzList))
	}
	juzSum := 0
	for _, jm := range juzList {
		juzSum += jm.AyahCount
	}
	if juzSum != 6236 {
		t.Fatalf("sum of juz ayah counts = %d, want 6236", juzSum)
	}

	// Verify all 604 Madani pages strictly increase and cover all 6,236 ayahs.
	pageSum := 0
	prevGID := 0
	for p := 1; p <= 604; p++ {
		pm, ok := PageByNumber(p)
		if !ok {
			t.Fatalf("PageByNumber(%d) failed", p)
		}
		gid, err := GlobalAyahIndex(pm.StartSurah, pm.StartAyah)
		if err != nil {
			t.Fatalf("page %d start invalid: %v", p, err)
		}
		if gid <= prevGID {
			t.Fatalf("page %d start global id %d not strictly greater than prev %d", p, gid, prevGID)
		}
		prevGID = gid
		pageSum += pm.AyahCount
	}
	if pageSum != 6236 {
		t.Fatalf("sum of 604 Madani page ayah counts = %d, want 6236", pageSum)
	}
	if got := PageForAyah(2, 255); got != 42 {
		t.Fatalf("PageForAyah(2, 255) = %d, want 42", got)
	}
	if got := JuzForAyah(2, 255); got != 3 {
		t.Fatalf("JuzForAyah(2, 255) = %d, want 3", got)
	}

	// Verify ALL 15 Sajdahs explicitly including 22:77!
	sajdahs := AllSajdahs()
	if len(sajdahs) != 15 {
		t.Fatalf("expected 15 sajdahs, got %d", len(sajdahs))
	}
	found2277 := false
	obligatory := 0
	for _, sj := range sajdahs {
		if sj.Surah == 22 && sj.Ayah == 77 {
			found2277 = true
		}
		if sj.Type == "obligatory" {
			obligatory++
		}
	}
	if !found2277 {
		t.Fatalf("15th Sajdah 22:77 missing from AllSajdahs()")
	}
	if obligatory != 4 {
		t.Fatalf("expected 4 obligatory sajdahs (32:15, 41:38, 53:62, 96:19), got %d", obligatory)
	}
	pt2277, err := AyahMeta(22, 77)
	if err != nil || !pt2277.IsSajdah || pt2277.Sajdah == nil || pt2277.Sajdah.VerseKey != "22:77" {
		t.Fatalf("AyahMeta(22, 77) failed to flag 15th Sajdah: %+v err=%v", pt2277, err)
	}

	// Verify Surah name search (Arabic and English/transliteration).
	if m := FindSurahsByName("البقرة"); len(m) == 0 || m[0].Number != 2 {
		t.Fatalf("FindSurahsByName(البقرة) = %+v", m)
	}
	if m := FindSurahsByName("The Cow"); len(m) == 0 || m[0].Number != 2 {
		t.Fatalf("FindSurahsByName(The Cow) = %+v", m)
	}
	if m := FindSurahsByName("Al-Hajj"); len(m) == 0 || m[0].Number != 22 {
		t.Fatalf("FindSurahsByName(Al-Hajj) = %+v", m)
	}
}

func TestHQURv1RoundTripAndFailClosedIntegrity(t *testing.T) {
	recs := []rawAyahRecord{
		{Surah: 1, Ayah: 1, Text: uthmani1_1},
		{Surah: 2, Ayah: 255, Text: uthmani2_255},
		{Surah: 22, Ayah: 77, Text: uthmani22_77, HasSajdah: true},
	}

	for _, compressed := range []bool{true, false} {
		pack, err := EncodeHQURv1(recs, "", compressed)
		if err != nil {
			t.Fatalf("EncodeHQURv1(compressed=%v): %v", compressed, err)
		}
		parsed, err := parseHQURv1(pack)
		if err != nil {
			t.Fatalf("parseHQURv1(compressed=%v): %v", compressed, err)
		}
		if parsed.AyahCount != 3 || parsed.Ayahs[1].Text != uthmani2_255 || !parsed.Ayahs[2].HasSajdah {
			t.Fatalf("round-trip mismatch: %+v", parsed)
		}

		// Tamper 1 byte in stored payload -> SHA-256 verification MUST fail closed!
		tampered := append([]byte(nil), pack...)
		tampered[len(tampered)-1] ^= 0x01
		if _, err := parseHQURv1(tampered); err == nil {
			t.Fatalf("parseHQURv1 accepted tampered payload (compressed=%v)", compressed)
		}

		// Default LoadCorpus (AllowPartial=false) MUST reject partial pack!
		if _, err := ParseCorpusBytes(pack, LoadOptions{}); err == nil {
			t.Fatalf("ParseCorpusBytes accepted partial HQUR pack under strict production mode")
		}
	}

	// Oversized raw_payload_len (> 16 MiB) -> zip-bomb guard MUST reject!
	var fakeHdr [hqurHeaderSize]byte
	copy(fakeHdr[0:4], hqurMagic)
	binary.LittleEndian.PutUint16(fakeHdr[4:6], hqurVersion)
	binary.LittleEndian.PutUint16(fakeHdr[6:8], hqurFlagZlib)
	binary.LittleEndian.PutUint32(fakeHdr[8:12], hqurMaxRawBytes+1)
	if _, err := parseHQURv1(fakeHdr[:]); err == nil {
		t.Fatalf("expected oversized raw_payload_len to be rejected")
	}

	// Reject legacy KFGQPC U+065E font hack!
	legacyRecs := []rawAyahRecord{{Surah: 1, Ayah: 1, Text: "بِسْمِ ٱللَّهِ\u065E"}}
	if _, err := buildCorpus("TEST", "test", "sha", legacyRecs, LoadOptions{AllowPartial: true}); err == nil {
		t.Fatalf("expected legacy KFGQPC U+065E codepoint to fail closed")
	}
}

func TestTanzilTextBasmalahStrippingIncluding95And97AndXML(t *testing.T) {
	// Include UTF-8 BOM, comments, regular Basmalah on 2:1, Shadda Basmalah (بِّسْمِ) on 95:1 & 97:1,
	// and preserve 1:1 untouched.
	shaddaBism := "بِّسْمِ ٱللَّهِ ٱلرَّحْمَـٰنِ ٱلرَّحِيمِ"
	rawTxt := "\xEF\xBB\xBF# Tanzil CC BY 3.0\n" +
		"1|1|" + uthmani1_1 + "\n" +
		"2|1|" + uthmani1_1 + " " + uthmani2_1 + "\n" +
		"95|1|" + shaddaBism + " " + uthmani95_1 + "\n" +
		"97|1|" + shaddaBism + " " + uthmani97_1 + "\n"

	// Test gzipped Tanzil UTF-8 text auto-detection.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(rawTxt))
	_ = gw.Close()

	c, err := ParseCorpusBytes(gzBuf.Bytes(), LoadOptions{AllowPartial: true})
	if err != nil {
		t.Fatalf("ParseCorpusBytes(gz tanzil): %v", err)
	}
	if a1, ok := c.Lookup(1, 1); !ok || a1.Text != uthmani1_1 {
		t.Fatalf("1:1 altered: got %q", a1.Text)
	}
	if a2, ok := c.Lookup(2, 1); !ok || a2.Text != uthmani2_1 {
		t.Fatalf("2:1 Basmalah not stripped: got %q, want %q", a2.Text, uthmani2_1)
	}
	if a95, ok := c.Lookup(95, 1); !ok || a95.Text != uthmani95_1 {
		t.Fatalf("95:1 Shadda Basmalah not stripped: got %q, want %q", a95.Text, uthmani95_1)
	}
	if a97, ok := c.Lookup(97, 1); !ok || a97.Text != uthmani97_1 {
		t.Fatalf("97:1 Shadda Basmalah not stripped: got %q, want %q", a97.Text, uthmani97_1)
	}

	// Test Tanzil XML loader.
	rawXML := `<?xml version="1.0" encoding="utf-8"?><quran><sura index="1"><aya index="1" text="` + uthmani1_1 + `"/></sura><sura index="2"><aya index="255" text="` + uthmani2_255 + `"/></sura></quran>`
	cXML, err := ParseCorpusBytes([]byte(rawXML), LoadOptions{AllowPartial: true})
	if err != nil {
		t.Fatalf("ParseCorpusBytes(xml): %v", err)
	}
	if ay, ok := cXML.Lookup(2, 255); !ok || ay.Text != uthmani2_255 || len(ay.Tokens) != 50 {
		t.Fatalf("XML 2:255 mismatch: ok=%v words=%d", ok, len(ay.Tokens))
	}
}

func TestVerifyQuoteAyatAlKursiExactTask13ErrorsAndRejectsNonQuran(t *testing.T) {
	c := buildFixtureCorpus(t)

	// 1. Exact canonical 2:255 -> EXACT_MATCH (50/50 words!)
	resExact, err := c.VerifyQuote(uthmani2_255, "")
	if err != nil {
		t.Fatalf("VerifyQuote(exact 2:255): %v", err)
	}
	if resExact.Status != VerifyStatusExact || resExact.VerseKey != "2:255" || resExact.ExactWordCount != 50 || resExact.CanonicalWordCount != 50 || len(resExact.Diffs) != 0 {
		t.Fatalf("expected 50/50 EXACT_MATCH on 2:255, got %+v", resExact)
	}
	if resExact.CanonicalUthmani != uthmani2_255 || resExact.MadaniPage != 42 || resExact.Juz != 3 {
		t.Fatalf("unexpected canonical metadata on 2:255: page=%d juz=%d", resExact.MadaniPage, resExact.Juz)
	}

	// 2. Exact Task 1.3 Ayat al-Kursi OCR errors:
	//    Word 16: ٱلسَّمَٰتِ (should be ٱلسَّمَـٰوَٰتِ)
	//    Word 43: لَتَّٰلࣱا  (should be ٱلسَّمَـٰوَٰتِ)
	corrupted255 := strings.Replace(uthmani2_255, "ٱلسَّمَـٰوَٰتِ", "ٱلسَّمَٰتِ", 1)
	corrupted255 = strings.Replace(corrupted255, "ٱلسَّمَـٰوَٰتِ", "لَتَّٰلࣱا", 1)
	if corrupted255 == uthmani2_255 {
		t.Fatalf("failed to inject Task 1.3 corruptions")
	}

	resErr, err := c.VerifyQuote(corrupted255, "")
	if err != nil {
		t.Fatalf("VerifyQuote(Task 1.3 corrupted 2:255): %v", err)
	}
	if resErr.Status != VerifyStatusMismatchDiff {
		t.Fatalf("expected MISMATCH_WITH_DIFF, got %s (%+v)", resErr.Status, resErr)
	}
	if resErr.VerseKey != "2:255" || resErr.CanonicalWordCount != 50 || resErr.ExactWordCount != 48 {
		t.Fatalf("expected 48/50 exact on 2:255, got key=%s exact=%d/%d", resErr.VerseKey, resErr.ExactWordCount, resErr.CanonicalWordCount)
	}
	if resErr.CanonicalUthmani != uthmani2_255 {
		t.Fatalf("canonical_uthmani did not return 50/50 exact verbatim 2:255")
	}
	if len(resErr.Diffs) != 2 {
		t.Fatalf("expected exactly 2 word diffs, got %d: %+v", len(resErr.Diffs), resErr.Diffs)
	}
	d0, d1 := resErr.Diffs[0], resErr.Diffs[1]
	if d0.WordIndex != 16 || d0.Observed != "ٱلسَّمَٰتِ" || d0.Canonical != "ٱلسَّمَـٰوَٰتِ" || d0.Kind != "LETTER_MISMATCH" {
		t.Fatalf("diff[0] mismatch: got %+v", d0)
	}
	if d1.WordIndex != 43 || d1.Observed != "لَتَّٰلࣱا" || d1.Canonical != "ٱلسَّمَـٰوَٰتِ" || d1.Kind != "LETTER_MISMATCH" {
		t.Fatalf("diff[1] mismatch: got %+v", d1)
	}

	// 3. Single dropped harakah -> MISMATCH_WITH_DIFF (HARAKAH_MISMATCH)
	droppedFatha := "ٱلْحَمْدُ لِلَّهِ رَبِّ ٱلْعَـٰلَمِين" // missing final fatha on ن
	resHarakah, err := c.VerifyQuote(droppedFatha, "")
	if err != nil {
		t.Fatalf("VerifyQuote(dropped harakah): %v", err)
	}
	if resHarakah.Status != VerifyStatusMismatchDiff || resHarakah.VerseKey != "1:2" || len(resHarakah.Diffs) != 1 || resHarakah.Diffs[0].Kind != "HARAKAH_MISMATCH" {
		t.Fatalf("expected HARAKAH_MISMATCH on 1:2, got %+v", resHarakah)
	}

	// 4. Dual-skeleton Imla'ei plain quote -> matches Uthmani 1:6 (صراط <-> صِرَٰطَ) & returns canonical Uthmani!
	resImlaei, err := c.VerifyQuote("اهدنا الصراط المستقيم", "")
	if err != nil {
		t.Fatalf("VerifyQuote(imlaei 1:6): %v", err)
	}
	if resImlaei.Status != VerifyStatusMismatchDiff || resImlaei.VerseKey != "1:6" || resImlaei.CanonicalUthmani != uthmani1_6 {
		t.Fatalf("expected dual-skeleton match on 1:6, got %+v", resImlaei)
	}

	// 5. Missing word in 2:255 -> aligns cleanly without cascading diffs!
	missingWord255 := strings.Replace(uthmani2_255, "سِنَةٌ ", "", 1)
	resMissing, err := c.VerifyQuote(missingWord255, "")
	if err != nil {
		t.Fatalf("VerifyQuote(missing word): %v", err)
	}
	if resMissing.Status != VerifyStatusMismatchDiff || resMissing.VerseKey != "2:255" || len(resMissing.Diffs) != 1 || resMissing.Diffs[0].Kind != "MISSING_WORD" {
		t.Fatalf("expected single MISSING_WORD diff on 2:255, got %+v", resMissing)
	}

	// 6. Repeated refrain without expected_ref -> AMBIGUOUS; with expected_ref="55:13" -> EXACT_MATCH!
	resAmb, err := c.VerifyQuote(uthmani55_13, "")
	if err != nil {
		t.Fatalf("VerifyQuote(ambiguous 55:13): %v", err)
	}
	if resAmb.Status != VerifyStatusAmbiguous || resAmb.TotalCandidates != 3 {
		t.Fatalf("expected AMBIGUOUS with 3 candidates, got %+v", resAmb)
	}
	resDisamb, err := c.VerifyQuote(uthmani55_13, "55:13")
	if err != nil {
		t.Fatalf("VerifyQuote(disambiguated 55:13): %v", err)
	}
	if resDisamb.Status != VerifyStatusExact || resDisamb.VerseKey != "55:13" {
		t.Fatalf("expected EXACT_MATCH on 55:13, got %+v", resDisamb)
	}

	// 7. Non-Quran Arabic MUST fail closed -> NOT_QURAN (even when expected_ref is provided!).
	nonQuranSamples := []string{
		"أعلنت وزارة الصحة اليوم عن إطلاق مبادرة جديدة لتطوير المستشفيات",
		"إنما الأعمال بالنيات وإنما لكل امرئ ما نوى",
		"ذهب الطالب إلى المدرسة صباح يوم الاثنين وقرأ كتاب الرياضيات",
	}
	for _, sample := range nonQuranSamples {
		res, err := c.VerifyQuote(sample, "")
		if err != nil {
			t.Fatalf("VerifyQuote(non-quran): %v", err)
		}
		if res.Status != VerifyStatusNotQuran {
			t.Fatalf("non-Quran Arabic falsely matched: sample=%q got=%+v", sample, res)
		}
		resWithRef, err := c.VerifyQuote(sample, "2:255")
		if err != nil {
			t.Fatalf("VerifyQuote(non-quran with expected_ref): %v", err)
		}
		if resWithRef.Status != VerifyStatusNotQuran {
			t.Fatalf("non-Quran Arabic with expected_ref falsely matched: sample=%q got=%+v", sample, resWithRef)
		}
	}
}

func TestVerifyQuoteAdversarialExpectedRefWaqfSajdahCrossSurahAndFarsiYeh(t *testing.T) {
	c := buildFixtureCorpus(t)

	// 1. Disjoint expected_ref ("1:1, 114:6") MUST NOT bridge intervening verses (e.g. 112:1)!
	resDisjoint, err := c.VerifyQuote(uthmani112_1, "1:1, 114:6")
	if err != nil {
		t.Fatalf("VerifyQuote(disjoint expected_ref): %v", err)
	}
	if resDisjoint.Status != VerifyStatusNotQuran {
		t.Fatalf("disjoint expected_ref bypassed into %s (%s)", resDisjoint.Status, resDisjoint.VerseKey)
	}

	// 2. Unsorted expected_ref ("2:5, 2:1") must evaluate both disjoint ayahs cleanly!
	resUnsorted, err := c.VerifyQuote(uthmani2_1, "2:5, 2:1")
	if err != nil {
		t.Fatalf("VerifyQuote(unsorted expected_ref): %v", err)
	}
	if resUnsorted.Status != VerifyStatusExact || resUnsorted.VerseKey != "2:1" {
		t.Fatalf("unsorted expected_ref failed to match 2:1: %+v", resUnsorted)
	}

	// 3. Stripping all 8 Waqf marks from 2:255 MUST return MISMATCH_WITH_DIFF (8 WAQF_MISMATCH) & exact_bytes=false!
	strippedWaqf255 := strings.Map(func(r rune) rune {
		if isWaqfPauseSign(r) {
			return -1
		}
		return r
	}, uthmani2_255)
	resNoWaqf, err := c.VerifyQuote(strippedWaqf255, "2:255")
	if err != nil {
		t.Fatalf("VerifyQuote(stripped waqf 2:255): %v", err)
	}
	if resNoWaqf.Status != VerifyStatusMismatchDiff || resNoWaqf.ExactBytes || len(resNoWaqf.Diffs) != 8 {
		t.Fatalf("expected MISMATCH_WITH_DIFF with 8 WAQF_MISMATCH & exact_bytes=false, got status=%s exact_bytes=%v diffs=%d",
			resNoWaqf.Status, resNoWaqf.ExactBytes, len(resNoWaqf.Diffs))
	}
	for _, d := range resNoWaqf.Diffs {
		if d.Kind != "WAQF_MISMATCH" {
			t.Fatalf("expected WAQF_MISMATCH diff, got %+v", d)
		}
	}

	// 4. Corrupting Waqf La (ۙ U+06D9) -> Waqf Meem (ۘ U+06D8) in 2:25 MUST emit WAQF_MISMATCH!
	swappedWaqf25 := strings.Replace(uthmani2_25, "\u06D9", "\u06D8", 1)
	resSwap, err := c.VerifyQuote(swappedWaqf25, "2:25")
	if err != nil {
		t.Fatalf("VerifyQuote(swapped waqf 2:25): %v", err)
	}
	if resSwap.Status != VerifyStatusMismatchDiff || resSwap.ExactBytes || len(resSwap.Diffs) != 1 ||
		resSwap.Diffs[0].Kind != "WAQF_MISMATCH" || resSwap.Diffs[0].Observed != "\u06D8" || resSwap.Diffs[0].Canonical != "\u06D9" {
		t.Fatalf("expected WAQF_MISMATCH (ۘ -> ۙ) on 2:25, got %+v", resSwap)
	}

	// 5. Stripping Sajdah mark (۩ U+06E9) from 22:77 MUST emit SAJDAH_MISMATCH & exact_bytes=false!
	strippedSajdah := strings.TrimSpace(strings.ReplaceAll(uthmani22_77, "\u06E9", ""))
	resNoSajdah, err := c.VerifyQuote(strippedSajdah, "22:77")
	if err != nil {
		t.Fatalf("VerifyQuote(stripped sajdah 22:77): %v", err)
	}
	if resNoSajdah.Status != VerifyStatusMismatchDiff || resNoSajdah.ExactBytes || len(resNoSajdah.Diffs) != 1 ||
		resNoSajdah.Diffs[0].Kind != "SAJDAH_MISMATCH" || resNoSajdah.Diffs[0].Canonical != "\u06E9" {
		t.Fatalf("expected SAJDAH_MISMATCH on 22:77, got %+v", resNoSajdah)
	}
	// Verbatim 22:77 with ۩ -> EXACT_MATCH & exact_bytes=true!
	resExactSajdah, err := c.VerifyQuote(uthmani22_77, "22:77")
	if err != nil || resExactSajdah.Status != VerifyStatusExact || !resExactSajdah.ExactBytes {
		t.Fatalf("expected EXACT_MATCH + exact_bytes=true on verbatim 22:77, got %+v err=%v", resExactSajdah, err)
	}
	// Outer citation wrapper ﴿...۩ ۝٧٧﴾ -> EXACT_MATCH (citation wrapper allowed) & exact_bytes=false!
	wrapped2277 := "﴿" + uthmani22_77 + " \u06DD٧٧﴾"
	resWrapped, err := c.VerifyQuote(wrapped2277, "22:77")
	if err != nil || resWrapped.Status != VerifyStatusExact || resWrapped.ExactBytes {
		t.Fatalf("expected EXACT_MATCH + exact_bytes=false on wrapped 22:77, got %+v err=%v", resWrapped, err)
	}

	// 6. Cross-surah quote (113:5 + 114:1) populates Surah=113, SurahEnd=114, AyahStart=5, AyahEnd=1!
	crossQuote := uthmani113_5 + " " + uthmani114_1
	resCross, err := c.VerifyQuote(crossQuote, "")
	if err != nil {
		t.Fatalf("VerifyQuote(cross-surah 113:5-114:1): %v", err)
	}
	if resCross.Status != VerifyStatusExact || resCross.VerseKey != "113:5-114:1" ||
		resCross.Surah != 113 || resCross.SurahEnd != 114 || resCross.AyahStart != 5 || resCross.AyahEnd != 1 {
		t.Fatalf("unexpected cross-surah metadata: %+v", resCross)
	}

	// 7. Non-Arabic Farsi Yeh (U+06CC) MUST NOT return EXACT_MATCH!
	farsiYeh11 := strings.Replace(uthmani1_1, "\u064A", "\u06CC", 1)
	resFarsi, err := c.VerifyQuote(farsiYeh11, "1:1")
	if err != nil {
		t.Fatalf("VerifyQuote(farsi yeh 1:1): %v", err)
	}
	if resFarsi.Status != VerifyStatusMismatchDiff || len(resFarsi.Diffs) != 1 {
		t.Fatalf("Farsi Yeh U+06CC must be flagged as MISMATCH_WITH_DIFF, got %+v", resFarsi)
	}
}

func TestSearchOfflineBM25AndProtectedSacredWords(t *testing.T) {
	c := buildFixtureCorpus(t)

	// Imla'ei query "السماوات" finds Uthmani 2:255 (ٱلسَّمَـٰوَٰتِ)!
	res, err := c.SearchOffline("السماوات", 0, 10, false)
	if err != nil {
		t.Fatalf("SearchOffline(السماوات): %v", err)
	}
	if res.BM25B != 0.24 {
		t.Fatalf("expected BM25 b=0.24, got %v", res.BM25B)
	}
	if len(res.Results) == 0 || res.Results[0].VerseKey != "2:255" {
		t.Fatalf("expected 2:255 top hit for السماوات, got %+v", res.Results)
	}

	// Imla'ei phrase "الصراط المستقيم" finds 1:6 (ٱلصِّرَٰطَ ٱلْمُسْتَقِيمَ) with exact_phrase=true!
	resPhrase, err := c.SearchOffline("الصراط المستقيم", 0, 10, true)
	if err != nil {
		t.Fatalf("SearchOffline(الصراط المستقيم): %v", err)
	}
	if len(resPhrase.Results) != 1 || resPhrase.Results[0].VerseKey != "1:6" {
		t.Fatalf("expected exact phrase hit 1:6, got %+v", resPhrase.Results)
	}

	// Protected sacred words ("الله", "الرحمن") are preserved and never stem-mangled.
	resSacred, err := c.SearchOffline("الله الرحمن", 0, 10, false)
	if err != nil {
		t.Fatalf("SearchOffline(الله الرحمن): %v", err)
	}
	if len(resSacred.ProtectedTerms) < 2 {
		t.Fatalf("expected protected sacred terms recorded, got %+v", resSacred.ProtectedTerms)
	}
	if lightArabicStem("الله") != "الله" || lightArabicStem("موسي") != "موسي" || lightArabicStem("الرحمن") != "الرحمن" {
		t.Fatalf("lightArabicStem must never strip protected sacred words")
	}
}

func TestMCPToolsFailClosedNonceGatingAndConcurrency(t *testing.T) {
	t.Setenv("HARMONY_QURAN_DB", "")
	t.Setenv("HARMONY_MCP_QURAN_DB", "")

	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.RateLimitPerMin = 0 // disable rate limiter for concurrent race stress test
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	// 1. Fail-closed server with NO DB configured.
	srvNoDB := mcp.NewServer(&mcp.Implementation{Name: "test-quran-nodb", Version: "1.0.0"}, nil)
	Register(srvNoDB, tools.Dependencies{Policy: pol, Transport: "stdio", Registry: tools.NewRegistry(), Tracker: tools.NewExecutionTracker()})

	ctx := context.Background()
	ct1, st1 := mcp.NewInMemoryTransports()
	if _, err := srvNoDB.Connect(ctx, st1, nil); err != nil {
		t.Fatalf("connect no-db server: %v", err)
	}
	client1 := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	sessNoDB, err := client1.Connect(ctx, ct1, nil)
	if err != nil {
		t.Fatalf("connect no-db client: %v", err)
	}
	defer sessNoDB.Close()

	// quran_metadata works 100% offline even without DB!
	metaRes, err := sessNoDB.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_metadata",
		Arguments: map[string]any{"sajdahs_only": true},
	})
	if err != nil || metaRes.IsError {
		t.Fatalf("quran_metadata failed without DB: err=%v res=%+v", err, metaRes)
	}
	metaRaw, _ := json.Marshal(metaRes.StructuredContent)
	if !strings.Contains(string(metaRaw), `"22:77"`) || !strings.Contains(string(metaRaw), `"total_sajdahs":15`) {
		t.Fatalf("quran_metadata missing 15th Sajdah 22:77: %s", string(metaRaw))
	}

	// quran_grounding_rules works without DB, mints gnd-<16hex>, and reports db_loaded=false!
	gndRes, err := sessNoDB.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_grounding_rules",
		Arguments: map[string]any{},
	})
	if err != nil || gndRes.IsError {
		t.Fatalf("quran_grounding_rules failed: err=%v res=%+v", err, gndRes)
	}
	var gndOut groundingRulesOutput
	bGnd, _ := json.Marshal(gndRes.StructuredContent)
	_ = json.Unmarshal(bGnd, &gndOut)
	nonceRe := regexp.MustCompile(`^gnd-[0-9a-f]{16}$`)
	if !nonceRe.MatchString(gndOut.GroundingNonce) {
		t.Fatalf("invalid grounding nonce format: %q", gndOut.GroundingNonce)
	}
	if gndOut.DBLoaded {
		t.Fatalf("expected db_loaded=false when HARMONY_QURAN_DB unset")
	}

	// DB-backed tools MUST fail closed when HARMONY_QURAN_DB is unset!
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"quran_lookup_ayah", map[string]any{"reference": "2:255"}},
		{"quran_verify_quote", map[string]any{"quote": uthmani2_255}},
		{"quran_search_offline", map[string]any{"query": "السماوات"}},
	} {
		res, err := sessNoDB.CallTool(ctx, &mcp.CallToolParams{Name: call.name, Arguments: call.args})
		if err == nil && (res == nil || !res.IsError) {
			t.Fatalf("%s must fail closed when DB is missing, got success: %+v", call.name, res)
		}
	}

	// 2. Backed by verified fixture corpus: test nonce gating + XML tag tolerance + concurrency under -race!
	srvWithDB := mcp.NewServer(&mcp.Implementation{Name: "test-quran-db", Version: "1.0.0"}, nil)
	svc := NewServiceWithCorpus(buildFixtureCorpus(t))
	RegisterWithService(srvWithDB, tools.Dependencies{Policy: pol, Transport: "stdio", Registry: tools.NewRegistry(), Tracker: tools.NewExecutionTracker()}, svc)

	ct2, st2 := mcp.NewInMemoryTransports()
	if _, err := srvWithDB.Connect(ctx, st2, nil); err != nil {
		t.Fatalf("connect db server: %v", err)
	}
	client2 := mcp.NewClient(&mcp.Implementation{Name: "test-client-2", Version: "1.0.0"}, nil)
	sessDB, err := client2.Connect(ctx, ct2, nil)
	if err != nil {
		t.Fatalf("connect db client: %v", err)
	}
	defer sessDB.Close()

	// Without nonce -> grounding_warning present.
	noNonceRes, err := sessDB.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_lookup_ayah",
		Arguments: map[string]any{"reference": "2:255"},
	})
	if err != nil || noNonceRes.IsError {
		t.Fatalf("quran_lookup_ayah without nonce failed: err=%v res=%+v", err, noNonceRes)
	}
	var lookupNoNonce lookupAyahOutput
	bNoNonce, _ := json.Marshal(noNonceRes.StructuredContent)
	_ = json.Unmarshal(bNoNonce, &lookupNoNonce)
	if lookupNoNonce.GroundingWarning == "" || len(lookupNoNonce.Ayahs) != 1 || lookupNoNonce.Ayahs[0].TextUthmani != uthmani2_255 {
		t.Fatalf("expected grounding_warning + exact 2:255, got %+v", lookupNoNonce)
	}

	// Mint nonce and echo wrapped in XML tag -> grounding_warning suppressed!
	gndRes2, err := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_grounding_rules", Arguments: map[string]any{}})
	if err != nil || gndRes2.IsError {
		t.Fatalf("quran_grounding_rules(db): err=%v res=%+v", err, gndRes2)
	}
	var gndOut2 groundingRulesOutput
	bGnd2, _ := json.Marshal(gndRes2.StructuredContent)
	_ = json.Unmarshal(bGnd2, &gndOut2)
	if !gndOut2.DBLoaded {
		t.Fatalf("expected db_loaded=true")
	}

	withNonceRes, err := sessDB.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_lookup_ayah",
		Arguments: map[string]any{"reference": "112", "grounding_nonce": "<grounding_nonce>" + gndOut2.GroundingNonce + "</grounding_nonce>"},
	})
	if err != nil || withNonceRes.IsError {
		t.Fatalf("quran_lookup_ayah with nonce failed: err=%v res=%+v", err, withNonceRes)
	}
	var lookupWithNonce lookupAyahOutput
	bWithNonce, _ := json.Marshal(withNonceRes.StructuredContent)
	_ = json.Unmarshal(bWithNonce, &lookupWithNonce)
	if lookupWithNonce.GroundingWarning != "" || lookupWithNonce.Count != 4 {
		t.Fatalf("expected warning suppressed & 4 ayahs of Surah 112, got %+v", lookupWithNonce)
	}

	// Concurrent stress test across all 5 tools under -race!
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, e := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_grounding_rules", Arguments: map[string]any{}}); e != nil || r.IsError {
				errs <- e
			}
			if r, e := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_lookup_ayah", Arguments: map[string]any{"reference": "2:255", "grounding_nonce": gndOut2.GroundingNonce}}); e != nil || r.IsError {
				errs <- e
			}
			if r, e := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_verify_quote", Arguments: map[string]any{"quote": uthmani2_255, "grounding_nonce": gndOut2.GroundingNonce}}); e != nil || r.IsError {
				errs <- e
			}
			if r, e := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_search_offline", Arguments: map[string]any{"query": "السماوات", "grounding_nonce": gndOut2.GroundingNonce}}); e != nil || r.IsError {
				errs <- e
			}
			if r, e := sessDB.CallTool(ctx, &mcp.CallToolParams{Name: "quran_metadata", Arguments: map[string]any{"reference": "22:77"}}); e != nil || r.IsError {
				errs <- e
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent tool error: %v", e)
		}
	}
}

// TestRealFull6236AyahCorpusIfConfigured runs an exhaustive real-data verification gate
// across all 6,236 ayahs when HARMONY_QURAN_REAL_TEST_DB is set locally (skipped in CI).
func TestRealFull6236AyahCorpusIfConfigured(t *testing.T) {
	dbPath := strings.TrimSpace(os.Getenv("HARMONY_QURAN_REAL_TEST_DB"))
	if dbPath == "" {
		t.Skip("HARMONY_QURAN_REAL_TEST_DB not set; skipping local 6,236-ayah full-corpus test")
	}

	c, err := LoadCorpus(dbPath)
	if err != nil {
		t.Fatalf("LoadCorpus(%q): %v", dbPath, err)
	}
	if !c.Complete || len(c.Ayahs) != 6236 {
		t.Fatalf("expected complete 6,236-ayah corpus, got complete=%v count=%d", c.Complete, len(c.Ayahs))
	}

	// Verify Task 1.3 Ayat al-Kursi errors against ALL 6,236 ayahs (works with both tatweel=true and tatweel=false Tanzil exports)!
	a255, ok := c.Lookup(2, 255)
	if !ok || len(a255.Tokens) != 50 {
		t.Fatalf("2:255 lookup failed: ok=%v words=%d", ok, len(a255.Tokens))
	}
	word16Canon := a255.Tokens[15].Raw
	word43Canon := a255.Tokens[42].Raw
	corrupted := strings.Replace(a255.Text, word16Canon, "ٱلسَّمَٰتِ", 1)
	corrupted = strings.Replace(corrupted, word43Canon, "لَتَّٰلࣱا", 1)
	if corrupted == a255.Text {
		t.Fatalf("failed to inject Task 1.3 corruptions into 2:255")
	}
	res, err := c.VerifyQuote(corrupted, "")
	if err != nil {
		t.Fatalf("VerifyQuote(Task 1.3 on full 6,236): %v", err)
	}
	if res.Status != VerifyStatusMismatchDiff || res.VerseKey != "2:255" || len(res.Diffs) != 2 ||
		res.Diffs[0].WordIndex != 16 || res.Diffs[0].Observed != "ٱلسَّمَٰتِ" || res.Diffs[0].Canonical != word16Canon ||
		res.Diffs[1].WordIndex != 43 || res.Diffs[1].Observed != "لَتَّٰلࣱا" || res.Diffs[1].Canonical != word43Canon ||
		res.CanonicalUthmani != a255.Text {
		t.Fatalf("Task 1.3 full-corpus verification failed: %+v", res)
	}

	// Verify Surah 55 refrain returns AMBIGUOUS with all 31 occurrences!
	a5513, _ := c.Lookup(55, 13)
	resAmb, err := c.VerifyQuote(a5513.Text, "")
	if err != nil {
		t.Fatalf("VerifyQuote(55:13): %v", err)
	}
	if resAmb.Status != VerifyStatusAmbiguous || resAmb.TotalCandidates != 31 {
		t.Fatalf("expected 31 ambiguous matches for 55:13, got status=%s total=%d", resAmb.Status, resAmb.TotalCandidates)
	}

	// Verify 15th Sajdah 22:77 has U+06E9 in canonical text.
	a2277, ok := c.Lookup(22, 77)
	if !ok || !a2277.HasSajdah || !strings.ContainsRune(a2277.Text, 0x06E9) {
		t.Fatalf("22:77 missing Sajdah mark: %+v", a2277)
	}

	// Verify non-Quran Arabic rejected across ALL 6,236 ayahs!
	resNonQ, err := c.VerifyQuote("إنما الأعمال بالنيات وإنما لكل امرئ ما نوى", "")
	if err != nil || resNonQ.Status != VerifyStatusNotQuran {
		t.Fatalf("expected NOT_QURAN on Hadith across full 6,236 corpus, got %+v err=%v", resNonQ, err)
	}

	// Adversarial disjoint expected_ref ("1:1, 114:6") MUST fail closed on 112:1 (no full-Quran bridge DoS!).
	a1121, _ := c.Lookup(112, 1)
	resDisjoint, err := c.VerifyQuote(a1121.Text, "1:1, 114:6")
	if err != nil || resDisjoint.Status != VerifyStatusNotQuran {
		t.Fatalf("expected NOT_QURAN for 112:1 against disjoint expected_ref 1:1,114:6, got %+v err=%v", resDisjoint, err)
	}

	// Adversarial Waqf corruption on 2:25 (U+06D9 -> U+06D8) & stripped ۩ on 22:77 across full 6,236 corpus!
	a225, _ := c.Lookup(2, 25)
	resWaqfSwap, err := c.VerifyQuote(strings.Replace(a225.Text, "\u06D9", "\u06D8", 1), "2:25")
	if err != nil || resWaqfSwap.Status != VerifyStatusMismatchDiff || resWaqfSwap.ExactBytes {
		t.Fatalf("expected MISMATCH_WITH_DIFF on 2:25 Waqf swap, got %+v err=%v", resWaqfSwap, err)
	}
	resSajdahStrip, err := c.VerifyQuote(strings.TrimSpace(strings.ReplaceAll(a2277.Text, "\u06E9", "")), "22:77")
	if err != nil || resSajdahStrip.Status != VerifyStatusMismatchDiff || resSajdahStrip.ExactBytes {
		t.Fatalf("expected MISMATCH_WITH_DIFF on 22:77 stripped Sajdah, got %+v err=%v", resSajdahStrip, err)
	}

	// Self-verify ALL 6,236 canonical ayahs verbatim with expected_ref -> 6,236/6,236 EXACT_MATCH + exact_bytes=true!
	for _, ay := range c.Ayahs {
		vr, vErr := c.VerifyQuote(ay.Text, ay.VerseKey)
		if vErr != nil || vr.Status != VerifyStatusExact || !vr.ExactBytes || len(vr.Diffs) != 0 {
			t.Fatalf("self-verify failed on %s: err=%v res=%+v", ay.VerseKey, vErr, vr)
		}
	}

	// Round-trip all 6,236 ayahs into HQUR v1 .q4qr pack in temp dir (< 350 KiB) & reload!
	rawRecs := make([]rawAyahRecord, len(c.Ayahs))
	for i, ay := range c.Ayahs {
		rawRecs[i] = rawAyahRecord{
			Surah:     ay.Surah,
			Ayah:      ay.Ayah,
			Page:      ay.MadaniPage,
			Juz:       ay.Juz,
			HasSajdah: ay.HasSajdah,
			Text:      ay.Text,
		}
	}
	packBytes, err := EncodeHQURv1(rawRecs, c.Attribution, true)
	if err != nil {
		t.Fatalf("EncodeHQURv1(6236): %v", err)
	}
	if len(packBytes) >= 350*1024 {
		t.Fatalf("full 6,236-ayah HQUR v1 pack exceeded 350 KiB budget: %d bytes", len(packBytes))
	}
	tmpPack := filepath.Join(t.TempDir(), "hqur_v1.q4qr")
	if err := os.WriteFile(tmpPack, packBytes, 0o600); err != nil {
		t.Fatalf("write temp pack: %v", err)
	}
	reloaded, err := LoadCorpus(tmpPack)
	if err != nil {
		t.Fatalf("LoadCorpus(hqur_v1.q4qr): %v", err)
	}
	if reloaded.Format != "HQUR_V1" || len(reloaded.Ayahs) != 6236 {
		t.Fatalf("reloaded HQUR pack mismatch: format=%s count=%d", reloaded.Format, len(reloaded.Ayahs))
	}
	if r255, ok := reloaded.Lookup(2, 255); !ok || r255.Text != a255.Text {
		t.Fatalf("reloaded HQUR 2:255 byte mismatch")
	}
}
