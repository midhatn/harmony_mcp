// SPDX-License-Identifier: MIT

// Package quran implements Harmony V8's 100%-offline zero-corruption Quran MCP tool suite
// (quran_grounding_rules, quran_lookup_ayah, quran_verify_quote, quran_search_offline,
// quran_metadata). All DB-backed tools fail closed when no verified local canonical Tanzil
// Uthmani (CC BY 3.0) or Harmony HQUR v1 (.q4qr) corpus is configured — never guessing
// or quoting Quranic Arabic from model memory.
package quran

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// Service encapsulates thread-safe offline corpus loading and grounding nonce attestation
// for a single Harmony MCP server instance.
type Service struct {
	configuredPath string
	loadOpts       LoadOptions
	nonces         *nonceTracker

	mu         sync.RWMutex
	cachedPath string
	cachedSize int64
	cachedMod  time.Time
	cached     *Corpus
}

// NewService constructs a Quran tool service configured with an optional offline DB path.
// When configuredPath is empty, HARMONY_QURAN_DB is checked at call time.
func NewService(configuredPath string) *Service {
	return &Service{
		configuredPath: strings.TrimSpace(configuredPath),
		nonces:         newNonceTracker(nonceMaxTracked),
	}
}

// NewServiceWithOptions constructs a Quran tool service with explicit loader options (e.g. tests).
func NewServiceWithOptions(configuredPath string, opts LoadOptions) *Service {
	return &Service{
		configuredPath: strings.TrimSpace(configuredPath),
		loadOpts:       opts,
		nonces:         newNonceTracker(nonceMaxTracked),
	}
}

// NewServiceWithCorpus constructs a Service backed directly by an in-memory Corpus (for unit tests).
func NewServiceWithCorpus(corpus *Corpus) *Service {
	return &Service{
		nonces: newNonceTracker(nonceMaxTracked),
		cached: corpus,
	}
}

func (s *Service) resolvePath() string {
	if s.configuredPath != "" {
		return s.configuredPath
	}
	if env := strings.TrimSpace(os.Getenv("HARMONY_QURAN_DB")); env != "" {
		return env
	}
	return strings.TrimSpace(os.Getenv("HARMONY_MCP_QURAN_DB"))
}

// getCorpus loads (or returns the cached) verified offline canonical Quran corpus.
// Fails closed with an explicit error whenever no database is configured or validation fails.
func (s *Service) getCorpus() (*Corpus, error) {
	path := s.resolvePath()

	// Support directly injected in-memory corpus (tests) when no file path overrides it.
	if path == "" {
		s.mu.RLock()
		c := s.cached
		cachedPath := s.cachedPath
		s.mu.RUnlock()
		if c != nil && cachedPath == "" {
			return c, nil
		}
		return nil, fmt.Errorf("offline Quran database is not configured (set HARMONY_QURAN_DB, --quran-db, or quran.db_path); failing closed — refusing to guess or quote Quran from memory")
	}

	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("offline Quran database unavailable at %q (%v); failing closed — refusing to quote Quran from memory", path, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("offline Quran database path %q is a directory, expected Tanzil Uthmani UTF-8 or HQUR v1 .q4qr file; failing closed", path)
	}

	s.mu.RLock()
	if s.cached != nil && s.cachedPath == path && s.cachedSize == fi.Size() && s.cachedMod.Equal(fi.ModTime()) {
		c := s.cached
		s.mu.RUnlock()
		return c, nil
	}
	s.mu.RUnlock()

	loaded, err := LoadCorpusWithOptions(path, s.loadOpts)
	if err != nil {
		return nil, fmt.Errorf("offline Quran database failed integrity check (%w); failing closed", err)
	}

	s.mu.Lock()
	s.cachedPath = path
	s.cachedSize = fi.Size()
	s.cachedMod = fi.ModTime()
	s.cached = loaded
	s.mu.Unlock()
	return loaded, nil
}

// Register adds all 5 clean-room offline Quran tools to the MCP server.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	svc := NewService(deps.QuranDBPath)
	RegisterWithService(srv, deps, svc)
}

// RegisterWithService registers all 5 offline Quran tools backed by an explicit Service.
func RegisterWithService(srv *mcp.Server, deps tools.Dependencies, svc *Service) {
	registerGroundingRules(srv, deps, svc)
	registerLookupAyah(srv, deps, svc)
	registerVerifyQuote(srv, deps, svc)
	registerSearchOffline(srv, deps, svc)
	registerMetadata(srv, deps)
}

func makeGroundedToolResult(payload any, assistantNudge string) (*mcp.CallToolResult, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal tool result: %w", err)
	}
	content := []mcp.Content{
		&mcp.TextContent{Text: string(b)},
	}
	if assistantNudge != "" {
		content = append(content, &mcp.TextContent{
			Text: assistantNudge,
			Annotations: &mcp.Annotations{
				Audience: []mcp.Role{"assistant"},
			},
		})
	}
	return &mcp.CallToolResult{
		Content:           content,
		StructuredContent: json.RawMessage(b),
	}, nil
}

// --- Tool 1: quran_grounding_rules ---

type groundingRulesInput struct{}

type groundingRulesOutput struct {
	Version         string `json:"version"`
	GroundingNonce  string `json:"grounding_nonce"`
	NonceTag        string `json:"nonce_tag"`
	DBConfigured    bool   `json:"db_configured"`
	DBLoaded        bool   `json:"db_loaded"`
	DBStatus        string `json:"db_status"`
	CorpusFormat    string `json:"corpus_format,omitempty"`
	CorpusAyahCount int    `json:"corpus_ayah_count,omitempty"`
	CorpusComplete  bool   `json:"corpus_complete,omitempty"`
	CorpusSHA256    string `json:"corpus_sha256,omitempty"`
	Attribution     string `json:"attribution,omitempty"`
	FailClosedRule  string `json:"fail_closed_rule"`
	GroundingRules  string `json:"grounding_rules"`
}

func registerGroundingRules(srv *mcp.Server, deps tools.Dependencies, svc *Service) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:  "quran_grounding_rules",
		Title: "Quran Anti-Hallucination Grounding Rules",
		Description: "Return Harmony V8's clean-room anti-hallucination grounding rules and mint a cryptographic " +
			"grounding_nonce (gnd-<16hex>) for offline Quran lookup, verification, and search. Call this before " +
			"quoting any Quranic verse; if the local offline Quran database is not configured, fail closed and " +
			"never quote Quranic Arabic from memory.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Quran Anti-Hallucination Grounding Rules",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, _ groundingRulesInput) (*mcp.CallToolResult, error) {
		nonce, err := svc.nonces.Mint()
		if err != nil {
			return nil, err
		}
		out := groundingRulesOutput{
			Version:        groundingVersion,
			GroundingNonce: nonce,
			NonceTag:       "<grounding_nonce>" + nonce + "</grounding_nonce>",
			DBConfigured:   svc.resolvePath() != "",
			FailClosedRule: "When db_loaded is false, REFUSE to quote Quranic Arabic from memory; ask the user to configure HARMONY_QURAN_DB or quran.db_path.",
			GroundingRules: harmonyQuranGroundingRules,
		}
		if corpus, cErr := svc.getCorpus(); cErr == nil && corpus != nil {
			out.DBConfigured = true
			out.DBLoaded = true
			out.DBStatus = "ready"
			out.CorpusFormat = corpus.Format
			out.CorpusAyahCount = len(corpus.Ayahs)
			out.CorpusComplete = corpus.Complete
			out.CorpusSHA256 = corpus.SHA256
			out.Attribution = corpus.Attribution
		} else {
			out.DBLoaded = false
			out.DBStatus = "unavailable_fail_closed: " + cErr.Error()
		}
		return makeGroundedToolResult(out,
			"Pass grounding_nonce="+nonce+" to quran_lookup_ayah, quran_verify_quote, and quran_search_offline. Never quote Quranic Arabic from memory.")
	})
}

// --- Tool 2: quran_lookup_ayah ---

type lookupAyahInput struct {
	Reference      string `json:"reference,omitempty" jsonschema:"Ayah reference or range, e.g. '2:255', '1:1-7', '112', or '2:255, 2:285-286'"`
	Surah          int    `json:"surah,omitempty" jsonschema:"Optional Surah number (1..114) when not using reference"`
	Ayah           int    `json:"ayah,omitempty" jsonschema:"Optional starting Ayah number within surah"`
	AyahEnd        int    `json:"ayah_end,omitempty" jsonschema:"Optional inclusive ending Ayah number within surah"`
	GroundingNonce string `json:"grounding_nonce,omitempty" jsonschema:"Nonce (gnd-<16hex>) minted by quran_grounding_rules"`
}

type lookedUpAyah struct {
	Surah        int    `json:"surah"`
	Ayah         int    `json:"ayah"`
	VerseKey     string `json:"verse_key"`
	SurahNameAR  string `json:"surah_name_ar"`
	SurahNameEN  string `json:"surah_name_en"`
	BismillahPre bool   `json:"bismillah_pre"`
	MadaniPage   int    `json:"madani_page"`
	Juz          int    `json:"juz"`
	IsSajdah     bool   `json:"is_sajdah"`
	SajdahType   string `json:"sajdah_type,omitempty"`
	WordCount    int    `json:"word_count"`
	TextUthmani  string `json:"text_uthmani"`
}

type lookupAyahOutput struct {
	Reference        string         `json:"reference"`
	Count            int            `json:"count"`
	Ayahs            []lookedUpAyah `json:"ayahs"`
	CorpusFormat     string         `json:"corpus_format"`
	CorpusSHA256     string         `json:"corpus_sha256"`
	Attribution      string         `json:"attribution"`
	Grounded         bool           `json:"grounded"`
	GroundingFooter  string         `json:"grounding_footer"`
	GroundingWarning string         `json:"grounding_warning,omitempty"`
	GroundingRules   string         `json:"grounding_rules,omitempty"`
}

func registerLookupAyah(srv *mcp.Server, deps tools.Dependencies, svc *Service) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:  "quran_lookup_ayah",
		Title: "Lookup Canonical Offline Quran Ayah",
		Description: "Retrieve exact 100%-verbatim canonical Hafs Uthmani text for a surah:ayah or range " +
			"(e.g. '2:255', '1:1-7', '112') from the local offline Tanzil Uthmani (CC BY 3.0) or HQUR v1 pack. " +
			"Fails closed if the local database is not configured — never guesses.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Lookup Canonical Offline Quran Ayah",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in lookupAyahInput) (*mcp.CallToolResult, error) {
		corpus, err := svc.getCorpus()
		if err != nil {
			return nil, err
		}

		spec := strings.TrimSpace(in.Reference)
		if spec == "" {
			if in.Surah <= 0 {
				return nil, fmt.Errorf("reference (e.g. '2:255') or surah (1..114) is required")
			}
			switch {
			case in.Ayah > 0 && in.AyahEnd > 0:
				spec = fmt.Sprintf("%d:%d-%d", in.Surah, in.Ayah, in.AyahEnd)
			case in.Ayah > 0:
				spec = fmt.Sprintf("%d:%d", in.Surah, in.Ayah)
			default:
				spec = fmt.Sprintf("%d", in.Surah)
			}
		}

		refs, err := ParseRefSpec(spec, 50)
		if err != nil {
			return nil, err
		}

		items := make([]lookedUpAyah, 0, len(refs))
		for _, r := range refs {
			entry, ok := corpus.Lookup(r.Surah, r.Ayah)
			if !ok {
				return nil, fmt.Errorf("ayah %s is missing from the loaded offline Quran corpus; failing closed", r.Key())
			}
			sm := canonicalSurahs[r.Surah-1]
			var sjType string
			if sj, ok := SajdahForAyah(r.Surah, r.Ayah); ok {
				sjType = sj.Type
			}
			items = append(items, lookedUpAyah{
				Surah:        entry.Surah,
				Ayah:         entry.Ayah,
				VerseKey:     entry.VerseKey,
				SurahNameAR:  sm.NameAR,
				SurahNameEN:  sm.NameTranslit,
				BismillahPre: sm.BismillahPre,
				MadaniPage:   entry.MadaniPage,
				Juz:          entry.Juz,
				IsSajdah:     entry.HasSajdah,
				SajdahType:   sjType,
				WordCount:    len(entry.Tokens),
				TextUthmani:  entry.Text,
			})
		}

		shortSHA := corpus.SHA256
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		out := lookupAyahOutput{
			Reference:       spec,
			Count:           len(items),
			Ayahs:           items,
			CorpusFormat:    corpus.Format,
			CorpusSHA256:    corpus.SHA256,
			Attribution:     corpus.Attribution,
			Grounded:        true,
			GroundingFooter: fmt.Sprintf("Grounded offline with Harmony Quran Corpus (%s, sha256:%s): quran_lookup_ayah(%s).", corpus.Format, shortSHA, spec),
		}

		nudge := "Quote text_uthmani verbatim letter-for-letter and harakah-for-harakah — never drop diacritics, Waqf signs, or U+06DD markers."
		if !svc.nonces.Validate(in.GroundingNonce) {
			out.GroundingWarning = "Missing or unrecognized grounding_nonce. Call quran_grounding_rules() first and pass its gnd-<16hex> nonce."
			out.GroundingRules = compactGroundingReminder
			nudge = compactGroundingReminder + " " + nudge
		}
		return makeGroundedToolResult(out, nudge)
	})
}

// --- Tool 3: quran_verify_quote ---

type verifyQuoteInput struct {
	Quote          string `json:"quote" jsonschema:"Arabic Quran quote (Uthmani, Imla'ei, OCR output, or model-drafted verse) to verify against the offline canonical corpus"`
	ExpectedRef    string `json:"expected_ref,omitempty" jsonschema:"Optional expected ayah or range (e.g. '2:255', '55:13') to disambiguate repeated verses"`
	GroundingNonce string `json:"grounding_nonce,omitempty" jsonschema:"Nonce (gnd-<16hex>) minted by quran_grounding_rules"`
}

func registerVerifyQuote(srv *mcp.Server, deps tools.Dependencies, svc *Service) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:  "quran_verify_quote",
		Title: "Verify Quran Quote Against Canonical Hafs Uthmani",
		Description: "Deterministically verify any Arabic quote or OCR snippet against the offline canonical Hafs " +
			"Uthmani corpus using dual-skeleton (Uthmani + Imla'ei) 3-gram alignment and exact word/harakah diff. " +
			"Returns EXACT_MATCH, MISMATCH_WITH_DIFF (listing every corrupted word verbatim alongside canonical " +
			"Uthmani text), NOT_QURAN, or AMBIGUOUS. Fails closed if the local database is not configured.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Verify Quran Quote Against Canonical Hafs Uthmani",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in verifyQuoteInput) (*mcp.CallToolResult, error) {
		corpus, err := svc.getCorpus()
		if err != nil {
			return nil, err
		}
		res, err := corpus.VerifyQuote(in.Quote, in.ExpectedRef)
		if err != nil {
			return nil, err
		}

		nudge := "When status is MISMATCH_WITH_DIFF, report every word diff transparently and present canonical_uthmani verbatim. When status is NOT_QURAN or AMBIGUOUS, do not force a verse attribution."
		if !svc.nonces.Validate(in.GroundingNonce) {
			res.GroundingWarning = "Missing or unrecognized grounding_nonce. Call quran_grounding_rules() first and pass its gnd-<16hex> nonce."
			res.GroundingRules = compactGroundingReminder
			nudge = compactGroundingReminder + " " + nudge
		}
		return makeGroundedToolResult(res, nudge)
	})
}

// --- Tool 4: quran_search_offline ---

type searchOfflineInput struct {
	Query          string `json:"query" jsonschema:"Arabic search query (Uthmani or Imla'ei, with or without diacritics)"`
	Surah          int    `json:"surah,omitempty" jsonschema:"Optional Surah filter (1..114)"`
	Limit          int    `json:"limit,omitempty" jsonschema:"Maximum results to return (default 10, max 50)"`
	ExactPhrase    bool   `json:"exact_phrase,omitempty" jsonschema:"Require contiguous dual-skeleton phrase match in exact word order"`
	GroundingNonce string `json:"grounding_nonce,omitempty" jsonschema:"Nonce (gnd-<16hex>) minted by quran_grounding_rules"`
}

func registerSearchOffline(srv *mcp.Server, deps tools.Dependencies, svc *Service) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:  "quran_search_offline",
		Title: "Search Canonical Offline Quran (BM25 b=0.24)",
		Description: "Search the local offline canonical Hafs Uthmani Quran corpus with Arabic/Uthmani/Imla'ei " +
			"normalization, BM25 length normalization b=0.24, and protected sacred words. Zero network calls; " +
			"fails closed if the local database is not configured.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Search Canonical Offline Quran (BM25 b=0.24)",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in searchOfflineInput) (*mcp.CallToolResult, error) {
		corpus, err := svc.getCorpus()
		if err != nil {
			return nil, err
		}
		res, err := corpus.SearchOffline(in.Query, in.Surah, in.Limit, in.ExactPhrase)
		if err != nil {
			return nil, err
		}

		nudge := "Quote returned text_uthmani verbatim letter-for-letter and harakah-for-harakah; use quran_lookup_ayah for surrounding context."
		if !svc.nonces.Validate(in.GroundingNonce) {
			res.GroundingWarning = "Missing or unrecognized grounding_nonce. Call quran_grounding_rules() first and pass its gnd-<16hex> nonce."
			res.GroundingRules = compactGroundingReminder
			nudge = compactGroundingReminder + " " + nudge
		}
		return makeGroundedToolResult(res, nudge)
	})
}

// --- Tool 5: quran_metadata ---

type metadataInput struct {
	Surah       int    `json:"surah,omitempty" jsonschema:"Optional Surah number (1..114)"`
	Ayah        int    `json:"ayah,omitempty" jsonschema:"Optional Ayah number within surah (returns full point metadata)"`
	Reference   string `json:"reference,omitempty" jsonschema:"Optional surah:ayah reference (e.g. '22:77', '2:255')"`
	SurahName   string `json:"surah_name,omitempty" jsonschema:"Optional Arabic, transliterated, or English Surah name lookup"`
	Juz         int    `json:"juz,omitempty" jsonschema:"Optional Juz number (1..30)"`
	Page        int    `json:"page,omitempty" jsonschema:"Optional Madani Mushaf page number (1..604)"`
	List        string `json:"list,omitempty" jsonschema:"Optional full table listing: 'surahs' (114), 'juz' (30), 'sajdahs' (all 15 incl. 22:77), or 'overview'"`
	SajdahsOnly bool   `json:"sajdahs_only,omitempty" jsonschema:"When true, return all 15 canonical Quranic Sajdahs (including 22:77)"`
}

type metadataOutput struct {
	QueryType        string         `json:"query_type"`
	TotalSurahs      int            `json:"total_surahs"`
	TotalAyahs       int            `json:"total_ayahs"`
	TotalJuz         int            `json:"total_juz"`
	TotalMadaniPages int            `json:"total_madani_pages"`
	TotalSajdahs     int            `json:"total_sajdahs"`
	Attribution      string         `json:"attribution"`
	AyahPoint        *AyahPointMeta `json:"ayah_point,omitempty"`
	Surah            *SurahMeta     `json:"surah,omitempty"`
	Surahs           []SurahMeta    `json:"surahs,omitempty"`
	Juz              *JuzMeta       `json:"juz,omitempty"`
	JuzList          []JuzMeta      `json:"juz_list,omitempty"`
	Page             *PageMeta      `json:"page,omitempty"`
	Sajdahs          []SajdahInfo   `json:"sajdahs,omitempty"`
}

func registerMetadata(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:  "quran_metadata",
		Title: "Offline Canonical Quran Structural Metadata",
		Description: "Query built-in 100%-offline structural metadata of the Holy Quran (works even without " +
			"HARMONY_QURAN_DB): all 114 Surahs (Arabic + English names, ayah counts totaling 6,236, Makki/Madani, " +
			"bismillah_pre=false for Surahs 1 & 9), 30 Juz, 604 Madani Mushaf pages, and all 15 Sajdahs (including 22:77).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Offline Canonical Quran Structural Metadata",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in metadataInput) (metadataOutput, error) {
		out := metadataOutput{
			TotalSurahs:      TotalSurahs,
			TotalAyahs:       TotalAyahs,
			TotalJuz:         TotalJuz,
			TotalMadaniPages: TotalMadaniPages,
			TotalSajdahs:     TotalSajdahs,
			Attribution:      "Structural metadata derived from Tanzil Project (https://tanzil.net, CC BY 3.0).",
		}

		if in.SajdahsOnly || strings.EqualFold(strings.TrimSpace(in.List), "sajdahs") {
			out.QueryType = "sajdahs"
			out.Sajdahs = AllSajdahs()
			return out, nil
		}

		if ref := strings.TrimSpace(in.Reference); ref != "" {
			parsed, err := ParseSingleRef(ref)
			if err != nil {
				return out, err
			}
			pt, err := AyahMeta(parsed.Surah, parsed.Ayah)
			if err != nil {
				return out, err
			}
			out.QueryType = "ayah_point"
			out.AyahPoint = &pt
			return out, nil
		}

		if in.Surah > 0 && in.Ayah > 0 {
			pt, err := AyahMeta(in.Surah, in.Ayah)
			if err != nil {
				return out, err
			}
			out.QueryType = "ayah_point"
			out.AyahPoint = &pt
			return out, nil
		}

		if in.Surah > 0 {
			sm, ok := SurahByNumber(in.Surah)
			if !ok {
				return out, fmt.Errorf("invalid surah %d: must be 1..%d", in.Surah, TotalSurahs)
			}
			out.QueryType = "surah"
			out.Surah = &sm
			var surahSajdahs []SajdahInfo
			for _, sj := range AllSajdahs() {
				if sj.Surah == in.Surah {
					surahSajdahs = append(surahSajdahs, sj)
				}
			}
			out.Sajdahs = surahSajdahs
			return out, nil
		}

		if name := strings.TrimSpace(in.SurahName); name != "" {
			matches := FindSurahsByName(name)
			if len(matches) == 0 {
				return out, fmt.Errorf("no surah matched name %q", name)
			}
			out.QueryType = "surah_search"
			out.Surahs = matches
			return out, nil
		}

		if in.Juz > 0 {
			jm, ok := JuzByNumber(in.Juz)
			if !ok {
				return out, fmt.Errorf("invalid juz %d: must be 1..%d", in.Juz, TotalJuz)
			}
			out.QueryType = "juz"
			out.Juz = &jm
			return out, nil
		}

		if in.Page > 0 {
			pm, ok := PageByNumber(in.Page)
			if !ok {
				return out, fmt.Errorf("invalid madani page %d: must be 1..%d", in.Page, TotalMadaniPages)
			}
			out.QueryType = "page"
			out.Page = &pm
			return out, nil
		}

		switch strings.ToLower(strings.TrimSpace(in.List)) {
		case "surahs":
			out.QueryType = "surahs"
			out.Surahs = AllSurahs()
		case "juz":
			out.QueryType = "juz_list"
			out.JuzList = AllJuz()
		case "", "overview":
			out.QueryType = "overview"
			out.Sajdahs = AllSajdahs()
		default:
			return out, fmt.Errorf("unsupported list %q: expected 'surahs', 'juz', 'sajdahs', or 'overview'", in.List)
		}
		return out, nil
	})
}
