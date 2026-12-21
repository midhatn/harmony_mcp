// SPDX-License-Identifier: Apache-2.0

// Package sanitize strips invisible Unicode format (Cf), control (Cc),
// bidirectional override, zero-width spoofing, and Unicode Tag characters
// from untrusted host desktop strings (window titles, UIA names, clipboard text)
// before returning them to mobile clients and language models.
package sanitize

import (
	"strings"
	"unicode"
)

func isBlockedInvisible(r rune) bool {
	// Explicit Unicode Tag block (U+E0000..U+E007F) used for invisible prompt smuggling.
	if r >= 0xE0000 && r <= 0xE007F {
		return true
	}
	// Explicit Bidi overrides/isolates & zero-width spoofing formatters.
	if (r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069) ||
		(r >= 0x200B && r <= 0x200F) ||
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

// Text strips all Unicode Cf invisible/bidi/tag characters and Cc control characters
// (except benign multiline whitespace \t, \n, \r) from untrusted text such as clipboard content.
func Text(s string) string {
	if s == "" {
		return s
	}
	dirty := false
	for _, r := range s {
		if isBlockedInvisible(r) {
			dirty = true
			break
		}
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
	for _, r := range s {
		if isBlockedInvisible(r) {
			continue
		}
		if unicode.Is(unicode.Cc, r) && r != '\t' && r != '\n' && r != '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Label strips all Unicode Cf invisible/bidi/tag characters and Cc control characters
// from single-line labels (window titles, UIA element names, automation IDs, process names),
// converting \r, \n, and \t into spaces.
func Label(s string) string {
	if s == "" {
		return s
	}
	dirty := false
	for _, r := range s {
		if isBlockedInvisible(r) || unicode.Is(unicode.Cc, r) {
			dirty = true
			break
		}
	}
	if !dirty {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isBlockedInvisible(r) {
			continue
		}
		if unicode.Is(unicode.Cc, r) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
