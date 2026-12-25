// SPDX-License-Identifier: MIT

package quran

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
)

const (
	noncePrefix      = "gnd-"
	nonceMaxTracked  = 4096
	groundingVersion = "harmony-quran-grounding-v1"
)

// Clean-room Harmony V8 anti-hallucination grounding rules for the Holy Quran.
const harmonyQuranGroundingRules = `# Harmony V8 Offline Quran Grounding Protocol (100% Zero-Corruption Standard)

For the Holy Quran, **100.00% word-for-word, letter-for-letter, and harakah-for-harakah accuracy** takes priority above all else.

## Mandatory Rules
1. **NEVER Quote From Model Memory:** When the offline canonical Quran corpus is configured, you MUST retrieve Arabic verses via ` + "`quran_lookup_ayah`" + ` or verify any user/OCR/model quote via ` + "`quran_verify_quote`" + ` before presenting Quranic text.
2. **FAIL CLOSED When DB Is Missing:** If the offline Quran corpus (` + "`HARMONY_QURAN_DB`" + ` / ` + "`quran.db_path`" + `) is not configured or unavailable, you MUST refuse to quote Quranic Arabic from memory. Explain clearly that the offline canonical Quran database is missing and ask the user how they wish to proceed.
3. **Verbatim Reproduction (Citation Mode):** Copy the canonical Uthmani text returned by ` + "`quran_lookup_ayah`" + ` or ` + "`quran_verify_quote`" + ` character-for-character and harakah-for-harakah. Never drop diacritics, Dagger Alifs (U+0670), Hamzat Wasl (U+0671), Waqf pause signs (U+06D6..U+06DC), Sajdah marks (۩ U+06E9), or Ayah-end markers (۝ U+06DD).
4. **Transparent Verification & Repair:** Whenever ` + "`quran_verify_quote`" + ` returns ` + "`MISMATCH_WITH_DIFF`" + `, explicitly report every corrupted/mismatched word verbatim alongside the canonical Hafs Uthmani text. Whenever it returns ` + "`NOT_QURAN`" + ` or ` + "`AMBIGUOUS`" + `, do not force a verse attribution.
5. **Distinguish Verbatim Text From Commentary:** Clearly separate verbatim canonical Quran text from your own explanation or reflection, and never invent scholarly tafsir attributions or unverified grammatical statistics.
6. **Nonce Attestation:** Include the minted ` + "`grounding_nonce`" + ` (` + "`gnd-<16hex>`" + `) returned by ` + "`quran_grounding_rules`" + ` in subsequent ` + "`quran_lookup_ayah`" + `, ` + "`quran_verify_quote`" + `, and ` + "`quran_search_offline`" + ` calls.`

const compactGroundingReminder = "GROUNDING REMINDER: Call quran_grounding_rules() first and echo its grounding_nonce (gnd-<16hex>). Quote canonical_uthmani verbatim letter-for-letter and harakah-for-harakah — never paraphrase, truncate, or reconstruct Quranic Arabic from memory."

// nonceTracker maintains a thread-safe bounded FIFO/LRU set of minted gnd-<16hex> nonces.
type nonceTracker struct {
	mu    sync.Mutex
	order []string
	set   map[string]struct{}
	cap   int
}

func newNonceTracker(capacity int) *nonceTracker {
	if capacity <= 0 {
		capacity = nonceMaxTracked
	}
	return &nonceTracker{
		order: make([]string, 0, capacity),
		set:   make(map[string]struct{}, capacity),
		cap:   capacity,
	}
}

// Mint generates a fresh cryptographically random gnd-<16hex> nonce and records it.
func (nt *nonceTracker) Mint() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("mint grounding nonce: %w", err)
	}
	nonce := noncePrefix + hex.EncodeToString(buf[:])

	nt.mu.Lock()
	defer nt.mu.Unlock()
	if len(nt.order) >= nt.cap {
		oldest := nt.order[0]
		copy(nt.order, nt.order[1:])
		nt.order = nt.order[:len(nt.order)-1]
		delete(nt.set, oldest)
	}
	nt.order = append(nt.order, nonce)
	nt.set[nonce] = struct{}{}
	return nonce, nil
}

// SanitizeNonce strips accidental whitespace or <grounding_nonce>...</grounding_nonce> XML wrappers.
func SanitizeNonce(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "<grounding_nonce>") &&
		strings.HasSuffix(strings.ToLower(s), "</grounding_nonce>") {
		s = strings.TrimSpace(s[len("<grounding_nonce>") : len(s)-len("</grounding_nonce>")])
	}
	return strings.TrimSpace(s)
}

// Validate checks whether raw (after sanitizing optional XML wrapper) is a valid minted nonce.
func (nt *nonceTracker) Validate(raw string) bool {
	nonce := SanitizeNonce(raw)
	if len(nonce) != len(noncePrefix)+16 || !strings.HasPrefix(nonce, noncePrefix) {
		return false
	}
	nt.mu.Lock()
	_, ok := nt.set[nonce]
	nt.mu.Unlock()
	return ok
}
