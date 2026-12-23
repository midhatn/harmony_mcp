// SPDX-License-Identifier: MIT

package sanitize

import "testing"

func TestSanitizeTextStripsCfCcBidiZeroWidthAndTags(t *testing.T) {
	// Combine bidi override (U+202E RLO, U+202C PDF), zero-width space (U+200B),
	// BOM (U+FEFF), C0/C1 controls (\x00, \x07, \x1b, \x7f, U+0085),
	// Unicode Tag prompt smuggling (U+E0001..U+E007F), and Variation Selector Supplement (U+E0100..U+E01EF).
	smuggled := "Safe\u202Eevil\u202C\u200B\uFEFF\u2066iso\u2069" +
		"\x00\x07\x1b\x7f\u0085" +
		string([]rune{0xE0001, 0xE0069, 0xE0067, 0xE006E, 0xE006F, 0xE0072, 0xE0065, 0xE007F, 0xE0100, 0xE0101}) +
		"\nLine 2\tOK — مرحبا"

	got := Text(smuggled)
	want := "Safeeviliso\nLine 2\tOK — مرحبا"
	if got != want {
		t.Fatalf("Text() = %q, want %q", got, want)
	}

	// Preserve single ZWNJ (Persian/Urdu/Indic) and ZWJ (compound emoji), while collapsing
	// consecutive ZWNJ/ZWJ smuggling runs.
	persianAndEmoji := "می\u200Cخواهم 👨‍👩‍👧‍👦 👩‍💻 🏳️‍🌈 ❤️‍🔥"
	if got := Text(persianAndEmoji); got != persianAndEmoji {
		t.Fatalf("Text() corrupted Persian ZWNJ or ZWJ emoji:\n got  %q\n want %q", got, persianAndEmoji)
	}
	if got := Label(persianAndEmoji); got != persianAndEmoji {
		t.Fatalf("Label() corrupted Persian ZWNJ or ZWJ emoji:\n got  %q\n want %q", got, persianAndEmoji)
	}
	if got := Text("a\u200C\u200C\u200Db"); got != "a\u200Cb" {
		t.Fatalf("Text() should collapse consecutive joiner runs: got %q", got)
	}
}

func TestSanitizeLabelFlattensWhitespaceAndStripsControls(t *testing.T) {
	raw := "Invoice\u202Efdp.exe\u202C\r\nNext\tTab\x07\u200B\U000E0041"
	got := Label(raw)
	want := "Invoicefdp.exe  Next Tab"
	if got != want {
		t.Fatalf("Label() = %q, want %q", got, want)
	}

	// Clean strings return unchanged.
	clean := "Harmony IDE - main.go (مرحبا)"
	if Label(clean) != clean {
		t.Fatalf("Label modified clean string: got %q", Label(clean))
	}
	if Text(clean) != clean {
		t.Fatalf("Text modified clean string: got %q", Text(clean))
	}
}
