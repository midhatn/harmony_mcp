// SPDX-License-Identifier: MIT

// Package sanitize strips invisible Unicode format (Cf), control (Cc),
// bidirectional override, zero-width spoofing, and Unicode Tag characters
// from untrusted host desktop strings (window titles, UIA names, clipboard text)
// before returning them to mobile clients and language models.
package sanitize

import (
	"strings"
	"unicode"
)

func isJoiner(r rune) bool {
	return r == 0x200C || r == 0x200D
}

func isAllowedQuranFormat(r rune) bool {
	// Preserve U+06DD (۝ ARABIC END OF AYAH): Unicode General Category Cf,
	// but a visible Quranic verse-end marker that must never be stripped.
	return r == 0x06DD
}

func isBlockedInvisible(r rune) bool {
	// Preserve ZWNJ (U+200C) and ZWJ (U+200D) for legitimate Persian/Urdu/Indic
	// morphology and compound ZWJ emoji (consecutive joiner runs are collapsed separately).
	if isJoiner(r) || isAllowedQuranFormat(r) {
		return false
	}
	// Explicit Unicode Tag block (U+E0000..U+E007F) and Variation Selector Supplement
	// (U+E0100..U+E01EF) used for invisible prompt smuggling.
	if (r >= 0xE0000 && r <= 0xE007F) || (r >= 0xE0100 && r <= 0xE01EF) {
		return true
	}
	// Explicit Bidi overrides/isolates & zero-width spoofing formatters
	// (excluding U+200C ZWNJ and U+200D ZWJ).
	if (r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069) ||
		r == 0x200B || r == 0x200E || r == 0x200F ||
		(r >= 0x2060 && r <= 0x2064) ||
		r == 0x034F || r == 0x061C || r == 0x180E || r == 0xFEFF || r == 0x00AD {
		return true
	}
	// All remaining Unicode General Category Cf (Format) characters.
	if unicode.Is(unicode.Cf, r) {
		return true
	}
	return false
}

// Text strips invisible Unicode Cf/bidi/tag/smuggling characters and Cc control characters
// (except benign multiline whitespace \t, \n, \r) while preserving single legitimate ZWNJ
// (U+200C) and ZWJ (U+200D) joiners for Persian/Urdu/Indic scripts and ZWJ emoji, as well
// as U+06DD (۝ ARABIC END OF AYAH) so Quranic verse-end markers are never deleted.
func Text(s string) string {
	if s == "" {
		return s
	}
	dirty := false
	prevJoiner := false
	for _, r := range s {
		if isBlockedInvisible(r) {
			dirty = true
			break
		}
		if isJoiner(r) {
			if prevJoiner {
				dirty = true
				break
			}
			prevJoiner = true
			continue
		}
		prevJoiner = false
		if unicode.Is(unicode.Cc, r) && r != '\t' && r != '\n' && r != '\r' {
			dirty = true
			break
		}
	}
	if !dirty {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	prevJoiner = false
	for _, r := range s {
		if isBlockedInvisible(r) {
			continue
		}
		if isJoiner(r) {
			if prevJoiner {
				continue
			}
			prevJoiner = true
			b.WriteRune(r)
			continue
		}
		if unicode.Is(unicode.Cc, r) && r != '\t' && r != '\n' && r != '\r' {
			continue
		}
		prevJoiner = false
		b.WriteRune(r)
	}
	return b.String()
}

// Label strips invisible Unicode Cf/bidi/tag/smuggling characters and Cc control characters
// from single-line labels (window titles, UIA element names, automation IDs, process names),
// converting \r, \n, and \t into spaces while preserving single ZWNJ/ZWJ joiners and U+06DD
// (۝ ARABIC END OF AYAH).
func Label(s string) string {
	if s == "" {
		return s
	}
	dirty := false
	prevJoiner := false
	for _, r := range s {
		if isBlockedInvisible(r) || unicode.Is(unicode.Cc, r) {
			dirty = true
			break
		}
		if isJoiner(r) {
			if prevJoiner {
				dirty = true
				break
			}
			prevJoiner = true
		} else {
			prevJoiner = false
		}
	}
	if !dirty {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	prevJoiner = false
	for _, r := range s {
		if isBlockedInvisible(r) {
			continue
		}
		if isJoiner(r) {
			if prevJoiner {
				continue
			}
			prevJoiner = true
			b.WriteRune(r)
			continue
		}
		if unicode.Is(unicode.Cc, r) {
			if r == '\t' || r == '\n' || r == '\r' {
				prevJoiner = false
				b.WriteByte(' ')
			}
			continue
		}
		prevJoiner = false
		b.WriteRune(r)
	}
	return b.String()
}
