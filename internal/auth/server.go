package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/midhatn/harmony_mcp/internal/config"
)

const (
	DefaultScope       = "pc:control"
	maxPendingAuths    = 64
	maxDCRClients      = 128
	maxPairedClients   = 128
	dcrRatePerMin      = 20
	pairRatePerMin     = 20
	tokenOpsRatePerMin = 120
	maxOAuthFormBytes  = 64 * 1024
)

type pendingAuth struct {
	Nonce         string
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	Scope         string
	CodeChallenge string
	Resource      string
	ExpiresAt     time.Time
	FailedTries   int
}

type authCode struct {
	Code          string
	ClientID      string
	ClientName    string
	RedirectURI   string
	Scope         string
	CodeChallenge string
	Resource      string
	ExpiresAt     time.Time
}

// Options configures the embedded OAuth 2.1 server.
type Options struct {
	Config        config.AuthConfig
	PolicyProfile string
	PublicURL     string
	Store         *Store
	HTTPClient    *http.Client // optional, used for CIMD metadata fetch
}

// Server implements an embedded OAuth 2.1 Authorization Server + MCP Resource Server verifier.
type Server struct {
	cfg           config.AuthConfig
	policyProfile string
	accessTTL     time.Duration
	refreshTTL    time.Duration
	store         *Store
	httpClient    *http.Client

	mu              sync.RWMutex
	publicURL       string
	pairingSecret   string
	isPassphrase    bool
	pending         map[string]*pendingAuth
	codes           map[string]*authCode
	pairFailedTries int
	pairLockedUntil time.Time
	dcrTokens       float64
	dcrLastRef      time.Time
	pairTokens      float64
	pairLastRef     time.Time
	tokenTokens     float64
	tokenLastRef    time.Time
	customCIMDHTTP  bool
}

// NewServer creates an embedded OAuth 2.1 server ready to serve MCP clients.
func NewServer(opts Options) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("auth store is required")
	}
	accessTTL, err := time.ParseDuration(opts.Config.AccessTokenTTL)
	if err != nil || accessTTL <= 0 {
		accessTTL = 15 * time.Minute
	}
	refreshTTL, err := time.ParseDuration(opts.Config.RefreshTokenTTL)
	if err != nil || refreshTTL <= 0 {
		refreshTTL = 30 * 24 * time.Hour
	}

	secret := strings.TrimSpace(opts.Config.Passphrase)
	isPass := true
	if secret == "" {
		pin, err := generatePairingPIN()
		if err != nil {
			return nil, fmt.Errorf("generate pairing PIN: %w", err)
		}
		secret = pin
		isPass = false
	}

	httpClient := opts.HTTPClient
	customHTTP := httpClient != nil
	if httpClient == nil {
		httpClient = newSafeCIMDHTTPClient()
	}

	now := time.Now()
	s := &Server{
		cfg:            opts.Config,
		policyProfile:  opts.PolicyProfile,
		accessTTL:      accessTTL,
		refreshTTL:     refreshTTL,
		store:          opts.Store,
		httpClient:     httpClient,
		publicURL:      strings.TrimRight(strings.TrimSpace(opts.PublicURL), "/"),
		pairingSecret:  secret,
		isPassphrase:   isPass,
		pending:        make(map[string]*pendingAuth),
		codes:          make(map[string]*authCode),
		dcrTokens:      dcrRatePerMin,
		dcrLastRef:     now,
		pairTokens:     pairRatePerMin,
		pairLastRef:    now,
		tokenTokens:    tokenOpsRatePerMin,
		tokenLastRef:   now,
		customCIMDHTTP: customHTTP,
	}

	// Register static client if configured (for clients using manual OAuth fields).
	if cid := strings.TrimSpace(opts.Config.StaticClientID); cid != "" {
		method := "none"
		var secretHash string
		if csec := strings.TrimSpace(opts.Config.StaticClientSecret); csec != "" {
			method = "client_secret_post"
			secretHash = hashSecret(csec)
		}
		_ = opts.Store.PutClient(&Client{
			ClientID:                cid,
			ClientSecretHash:        secretHash,
			ClientName:              "Static OAuth Client",
			TokenEndpointAuthMethod: method,
			CreatedAt:               time.Now().UTC(),
			Source:                  "static",
		})
	}

	return s, nil
}

// SetPublicURL updates the canonical external HTTPS base URL (e.g., after a tunnel opens).
func (s *Server) SetPublicURL(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

// PublicURL returns the currently configured external base URL.
func (s *Server) PublicURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.publicURL
}

// PairingSecret returns the active Pairing PIN or indicates if a custom passphrase is used.
func (s *Server) PairingSecret() (secret string, isPassphrase bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pairingSecret, s.isPassphrase
}

// RotatePairingPIN generates a fresh 6-digit pairing PIN (only if not using a fixed passphrase).
func (s *Server) RotatePairingPIN() (string, error) {
	pin, err := generatePairingPIN()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairingSecret = pin
	s.isPassphrase = false
	return pin, nil
}

// Store returns the underlying persistent store.
func (s *Server) Store() *Store {
	return s.store
}

// isSafeHostHeader validates that a Host header value is a clean host[:port]
// without path, query, fragment, userinfo, or control characters.
func isSafeHostHeader(host string) bool {
	if host == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c == 0x7f {
			return false
		}
	}
	u, err := url.Parse("https://" + host)
	return err == nil &&
		u.Host == host &&
		u.User == nil &&
		u.Path == "" &&
		u.RawQuery == "" &&
		u.Fragment == "" &&
		u.Hostname() != ""
}

// BaseURL resolves the canonical external URL for the current request.
// Direct TLS connections (e.g., LAN HTTPS when running --lan alongside --tunnel)
// derive https://<r.Host> from the validated Host header so LAN clients discover
// direct LAN OAuth endpoints instead of being redirected to a tunnel PublicURL.
// Plain-HTTP tunnel/loopback connections use configured PublicURL when set, and
// otherwise derive scheme/host strictly from r.TLS and r.Host — never trusting
// spoofable X-Forwarded-Proto or X-Forwarded-Host headers.
func (s *Server) BaseURL(r *http.Request) string {
	if r != nil && r.TLS != nil {
		if host := strings.TrimSpace(r.Host); isSafeHostHeader(host) {
			return "https://" + host
		}
	}
	if u := s.PublicURL(); u != "" {
		return u
	}
	scheme := "http"
	if r != nil && r.TLS != nil {
		scheme = "https"
	}
	host := ""
	if r != nil {
		if h := strings.TrimSpace(r.Host); isSafeHostHeader(h) {
			host = h
		}
	}
	return fmt.Sprintf("%s://%s", scheme, host)
}

// RegisterRoutes mounts all OAuth 2.1 and well-known discovery endpoints on mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	s.RegisterRoutesWithMiddleware(mux, nil)
}

// RegisterRoutesWithMiddleware mounts all OAuth 2.1 and well-known discovery endpoints on mux,
// wrapping each route with wrap (e.g. Host allowlist middleware) when non-nil.
func (s *Server) RegisterRoutesWithMiddleware(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	apply := func(h http.Handler) http.Handler {
		if wrap != nil {
			return wrap(h)
		}
		return h
	}

	// RFC 9728 Protected Resource Metadata (both root and resource-path suffixed variants).
	mux.Handle("/.well-known/oauth-protected-resource", apply(s.withCORS(http.HandlerFunc(s.handleProtectedResourceMetadata))))
	mux.Handle("/.well-known/oauth-protected-resource/mcp", apply(s.withCORS(http.HandlerFunc(s.handleProtectedResourceMetadata))))

	// RFC 8414 Authorization Server Metadata (plus OpenID discovery alias).
	mux.Handle("/.well-known/oauth-authorization-server", apply(s.withCORS(http.HandlerFunc(s.handleAuthServerMetadata))))
	mux.Handle("/.well-known/openid-configuration", apply(s.withCORS(http.HandlerFunc(s.handleAuthServerMetadata))))

	// OAuth 2.1 endpoints.
	mux.Handle("/oauth/register", apply(s.withCORS(http.HandlerFunc(s.handleRegister))))
	mux.Handle("/oauth/authorize", apply(http.HandlerFunc(s.handleAuthorize)))
	mux.Handle("/oauth/token", apply(s.withCORS(http.HandlerFunc(s.handleToken))))
	mux.Handle("/oauth/revoke", apply(s.withCORS(http.HandlerFunc(s.handleRevoke))))
	// Direct single-use Pairing PIN -> OAuth 2.1 token exchange (for QR pairing / native Harmony Android).
	mux.Handle("/oauth/pair", apply(s.withCORS(http.HandlerFunc(s.handlePair))))
}

// RequireBearerMiddleware wraps an MCP HTTP handler with RFC 9728 + OAuth 2.1 bearer verification.
func (s *Server) RequireBearerMiddleware(next http.Handler) http.Handler {
	return s.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := s.BaseURL(r)
		mw := mcpauth.RequireBearerToken(s.VerifyToken, &mcpauth.RequireBearerTokenOptions{
			ResourceMetadataURL: base + "/.well-known/oauth-protected-resource",
			ClockSkew:           30 * time.Second,
		})
		mw(next).ServeHTTP(w, r)
	}))
}

// VerifyToken implements github.com/modelcontextprotocol/go-sdk/auth.TokenVerifier.
func (s *Server) VerifyToken(ctx context.Context, token string, req *http.Request) (*mcpauth.TokenInfo, error) {
	rec, ok := s.store.GetAccessToken(token)
	if !ok {
		return nil, mcpauth.ErrInvalidToken
	}
	if time.Now().After(rec.ExpiresAt) {
		return nil, mcpauth.ErrInvalidToken
	}
	// RFC 8707 resource audience check (if the token was bound to a resource).
	if rec.Resource != "" && req != nil {
		base := s.BaseURL(req)
		if !resourceMatches(rec.Resource, base) {
			return nil, mcpauth.ErrInvalidToken
		}
	}
	return &mcpauth.TokenInfo{
		Scopes:     rec.Scopes,
		Expiration: rec.ExpiresAt,
		UserID:     rec.ClientID,
		Extra: map[string]any{
			"client_name": rec.ClientName,
			"resource":    rec.Resource,
		},
	}, nil
}

func (s *Server) handleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := s.BaseURL(r)
	meta := &oauthex.ProtectedResourceMetadata{
		Resource:               base + "/mcp",
		AuthorizationServers:   []string{base},
		ScopesSupported:        []string{DefaultScope, "mcp:tools"},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Harmony MCP (" + hostnameOrDefault() + ")",
	}
	mcpauth.ProtectedResourceMetadataHandler(meta).ServeHTTP(w, r)
}

func (s *Server) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := s.BaseURL(r)
	meta := &oauthex.AuthServerMeta{
		Issuer:                                     base,
		AuthorizationEndpoint:                      base + "/oauth/authorize",
		TokenEndpoint:                              base + "/oauth/token",
		RevocationEndpoint:                         base + "/oauth/revoke",
		ScopesSupported:                            []string{DefaultScope, "mcp:tools"},
		ResponseTypesSupported:                     []string{"code"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported:          []string{"none", "client_secret_post", "client_secret_basic"},
		CodeChallengeMethodsSupported:              []string{"S256"},
		ClientIDMetadataDocumentSupported:          true,
		AuthorizationResponseIssParameterSupported: true,
	}
	if s.cfg.AllowDCR {
		meta.RegistrationEndpoint = base + "/oauth/register"
	}
	writeJSON(w, http.StatusOK, meta)
}

type dcrRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

type dcrResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   int64    `json:"client_secret_expires_at,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AllowDCR {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "dynamic client registration is disabled")
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.allowDCRRate() {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many client registrations; retry shortly")
		return
	}
	if s.store.CountClientsBySource("dcr") >= maxDCRClients {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "maximum dynamic client registrations reached")
		return
	}

	var req dcrRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON body")
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uris must contain at least one URI")
		return
	}
	for _, ru := range req.RedirectURIs {
		if !isValidRedirectURI(ru) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect URI must be https, loopback http, or a custom app scheme")
			return
		}
	}

	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	switch authMethod {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported token_endpoint_auth_method")
		return
	}

	clientID, err := randomToken(18)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate client_id")
		return
	}
	clientID = "hmcp_" + clientID

	var rawSecret, secretHash string
	if authMethod != "none" {
		rawSecret, err = randomToken(32)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate client_secret")
			return
		}
		secretHash = hashSecret(rawSecret)
	}

	name := truncateUTF8(strings.TrimSpace(req.ClientName), 64)
	if name == "" {
		name = "MCP Client"
	}

	now := time.Now().UTC()
	client := &Client{
		ClientID:                clientID,
		ClientSecretHash:        secretHash,
		ClientName:              name,
		RedirectURIs:            req.RedirectURIs,
		TokenEndpointAuthMethod: authMethod,
		CreatedAt:               now,
		Source:                  "dcr",
	}
	if err := s.store.PutClient(client); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to persist client")
		return
	}

	resp := dcrResponse{
		ClientID:                clientID,
		ClientSecret:            rawSecret,
		ClientIDIssuedAt:        now.Unix(),
		ClientName:              name,
		RedirectURIs:            req.RedirectURIs,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: authMethod,
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleAuthorizeGET(w, r)
	case http.MethodPost:
		s.handleAuthorizePOST(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAuthorizeGET(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	responseType := q.Get("response_type")
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	state := q.Get("state")
	scope := strings.TrimSpace(q.Get("scope"))
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	resource := strings.TrimSpace(q.Get("resource"))

	if clientID == "" {
		http.Error(w, "missing client_id", http.StatusBadRequest)
		return
	}
	client, err := s.resolveClient(r.Context(), clientID)
	if err != nil {
		http.Error(w, fmt.Sprintf("unknown or invalid client_id: %v", err), http.StatusBadRequest)
		return
	}

	if redirectURI == "" {
		if len(client.RedirectURIs) == 1 {
			redirectURI = client.RedirectURIs[0]
		} else {
			http.Error(w, "missing redirect_uri", http.StatusBadRequest)
			return
		}
	}
	if !s.isRedirectAllowed(client, redirectURI) {
		http.Error(w, "redirect_uri is not registered for this client", http.StatusBadRequest)
		return
	}

	if responseType != "code" {
		redirectWithError(w, r, redirectURI, state, s.BaseURL(r), "unsupported_response_type", "only response_type=code is supported")
		return
	}
	if codeChallenge == "" || codeChallengeMethod != "S256" {
		redirectWithError(w, r, redirectURI, state, s.BaseURL(r), "invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	if resource != "" && !resourceMatches(resource, s.BaseURL(r)) {
		redirectWithError(w, r, redirectURI, state, s.BaseURL(r), "invalid_target", "resource parameter does not match this MCP server")
		return
	}
	if scope == "" {
		scope = DefaultScope
	}

	nonce, err := randomToken(24)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	pa := &pendingAuth{
		Nonce:         nonce,
		ClientID:      client.ClientID,
		ClientName:    client.ClientName,
		RedirectURI:   redirectURI,
		State:         state,
		Scope:         scope,
		CodeChallenge: codeChallenge,
		Resource:      resource,
		ExpiresAt:     time.Now().Add(5 * time.Minute),
	}

	s.mu.Lock()
	s.prunePendingLocked()
	if len(s.pending) >= maxPendingAuths {
		s.mu.Unlock()
		http.Error(w, "too many pending authorization requests; retry shortly", http.StatusTooManyRequests)
		return
	}
	s.pending[nonce] = pa
	s.mu.Unlock()

	s.renderConsentPage(w, pa, "")
}

func (s *Server) handleAuthorizePOST(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxOAuthFormBytes)
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form submission", http.StatusBadRequest)
		return
	}
	nonce := strings.TrimSpace(r.FormValue("nonce"))
	decision := strings.TrimSpace(r.FormValue("decision"))
	pinInput := strings.TrimSpace(r.FormValue("pin"))

	s.mu.Lock()
	s.prunePendingLocked()
	pa, ok := s.pending[nonce]
	if !ok {
		s.mu.Unlock()
		http.Error(w, "authorization request expired or invalid — please restart pairing", http.StatusBadRequest)
		return
	}
	if decision != "approve" {
		delete(s.pending, nonce)
		s.mu.Unlock()
		redirectWithError(w, r, pa.RedirectURI, pa.State, s.BaseURL(r), "access_denied", "user denied authorization")
		return
	}

	// Enforce shared global pairing lockout across BOTH /oauth/authorize and /oauth/pair.
	if time.Now().Before(s.pairLockedUntil) {
		s.mu.Unlock()
		http.Error(w, "too many invalid pairing PIN attempts; temporarily locked", http.StatusTooManyRequests)
		return
	}

	expected := normalizePIN(s.pairingSecret, s.isPassphrase)
	provided := normalizePIN(pinInput, s.isPassphrase)
	match := len(expected) > 0 && subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
	if !match {
		pa.FailedTries++
		s.pairFailedTries++
		globalLocked := false
		if s.pairFailedTries >= 5 {
			s.pairLockedUntil = time.Now().Add(30 * time.Second)
			s.pairFailedTries = 0
			globalLocked = true
			if !s.isPassphrase {
				if nextPIN, err := generatePairingPIN(); err == nil {
					s.pairingSecret = nextPIN
				}
			}
		}
		if globalLocked || pa.FailedTries >= 5 {
			delete(s.pending, nonce)
			s.mu.Unlock()
			time.Sleep(250 * time.Millisecond)
			redirectWithError(w, r, pa.RedirectURI, pa.State, s.BaseURL(r), "access_denied", "too many invalid pairing PIN attempts")
			return
		}
		remaining := 5 - s.pairFailedTries
		if nonceRem := 5 - pa.FailedTries; nonceRem < remaining {
			remaining = nonceRem
		}
		s.mu.Unlock()
		time.Sleep(250 * time.Millisecond)
		s.renderConsentPage(w, pa, fmt.Sprintf("Invalid Pairing PIN / Passphrase (%d attempts left).", remaining))
		return
	}

	// Single-use guarantee: reset lockout counters and immediately rotate random Pairing PIN.
	s.pairFailedTries = 0
	s.pairLockedUntil = time.Time{}
	if !s.isPassphrase {
		if nextPIN, err := generatePairingPIN(); err == nil {
			s.pairingSecret = nextPIN
		}
	}

	delete(s.pending, nonce)
	codeStr, err := randomToken(32)
	if err != nil {
		s.mu.Unlock()
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.codes[codeStr] = &authCode{
		Code:          codeStr,
		ClientID:      pa.ClientID,
		ClientName:    pa.ClientName,
		RedirectURI:   pa.RedirectURI,
		Scope:         pa.Scope,
		CodeChallenge: pa.CodeChallenge,
		Resource:      pa.Resource,
		ExpiresAt:     time.Now().Add(2 * time.Minute),
	}
	s.mu.Unlock()

	u, err := url.Parse(pa.RedirectURI)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set("code", codeStr)
	if pa.State != "" {
		q.Set("state", pa.State)
	}
	// RFC 9207 issuer identification parameter
	q.Set("iss", s.BaseURL(r))
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientName   string `json:"client_name,omitempty"`
}

type pairRequest struct {
	PIN        string `json:"pin"`
	Code       string `json:"code"` // optional alias for pin
	ClientName string `json:"client_name"`
	DeviceID   string `json:"device_id"`
	Resource   string `json:"resource"`
}

// handlePair exchanges the single-use 6-digit Pairing PIN (or passphrase) directly for an OAuth 2.1
// access/refresh token pair with no browser redirect required (used by Harmony Android QR pairing).
func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.allowPairRate() {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many pairing attempts; retry shortly")
		return
	}
	if s.store.CountClientsBySource("pair") >= maxPairedClients {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "maximum paired clients reached")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	var req pairRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	providedRaw := strings.TrimSpace(req.PIN)
	if providedRaw == "" {
		providedRaw = strings.TrimSpace(req.Code)
	}
	if providedRaw == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "pin is required")
		return
	}

	s.mu.Lock()
	if time.Now().Before(s.pairLockedUntil) {
		s.mu.Unlock()
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many invalid pairing attempts; retry shortly")
		return
	}
	expected := normalizePIN(s.pairingSecret, s.isPassphrase)
	provided := normalizePIN(providedRaw, s.isPassphrase)
	match := len(expected) > 0 && subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
	if !match {
		s.pairFailedTries++
		if s.pairFailedTries >= 5 {
			s.pairLockedUntil = time.Now().Add(30 * time.Second)
			s.pairFailedTries = 0
			// Also rotate random PIN after 5 wrong guesses to defeat brute force.
			if !s.isPassphrase {
				if nextPIN, err := generatePairingPIN(); err == nil {
					s.pairingSecret = nextPIN
				}
			}
		}
		s.mu.Unlock()
		time.Sleep(250 * time.Millisecond)
		writeOAuthError(w, http.StatusUnauthorized, "invalid_grant", "invalid pairing PIN")
		return
	}

	// Single-use guarantee: immediately rotate random Pairing PIN on successful exchange.
	s.pairFailedTries = 0
	s.pairLockedUntil = time.Time{}
	if !s.isPassphrase {
		if nextPIN, err := generatePairingPIN(); err == nil {
			s.pairingSecret = nextPIN
		}
	}
	s.mu.Unlock()

	clientName := truncateUTF8(strings.TrimSpace(req.ClientName), 64)
	if clientName == "" {
		clientName = "Harmony Android"
	}

	cidRand, err := randomToken(16)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate client_id")
		return
	}
	clientID := "hmcp_" + cidRand

	client := &Client{
		ClientID:                clientID,
		ClientName:              clientName,
		TokenEndpointAuthMethod: "none",
		CreatedAt:               time.Now().UTC(),
		Source:                  "pair",
	}
	if err := s.store.PutClient(client); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to persist paired client")
		return
	}

	// Leave resource empty when omitted so Harmony Android can seamlessly roam between LAN HTTPS and Tailscale Serve.
	boundResource := strings.TrimSpace(req.Resource)
	s.issueAndRespondTokens(w, client.ClientID, client.ClientName, []string{DefaultScope, "mcp:tools"}, boundResource)
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.allowTokenOpsRate() {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many token requests; retry shortly")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxOAuthFormBytes)
	}
	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	clientID, clientSecret := extractClientAuth(r, params)
	grantType := params.Get("grant_type")

	switch grantType {
	case "authorization_code":
		s.handleAuthCodeGrant(w, r, clientID, clientSecret, params)
	case "refresh_token":
		s.handleRefreshGrant(w, r, clientID, clientSecret, params)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code and refresh_token are supported")
	}
}

func (s *Server) handleAuthCodeGrant(w http.ResponseWriter, r *http.Request, clientID, clientSecret string, params url.Values) {
	codeStr := strings.TrimSpace(params.Get("code"))
	redirectURI := strings.TrimSpace(params.Get("redirect_uri"))
	codeVerifier := strings.TrimSpace(params.Get("code_verifier"))
	resource := strings.TrimSpace(params.Get("resource"))

	if codeStr == "" || codeVerifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code and code_verifier are required")
		return
	}

	s.mu.Lock()
	s.pruneCodesLocked()
	ac, ok := s.codes[codeStr]
	if ok {
		delete(s.codes, codeStr) // strictly single-use
	}
	s.mu.Unlock()

	if !ok || time.Now().After(ac.ExpiresAt) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "authorization code is invalid or expired")
		return
	}

	if clientID == "" {
		clientID = ac.ClientID
	}
	if clientID != ac.ClientID {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client_id mismatch")
		return
	}
	client, ok := s.store.GetClient(clientID)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "unknown client")
		return
	}
	if err := verifyClientSecret(client, clientSecret); err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if redirectURI != "" && redirectURI != ac.RedirectURI {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
		return
	}
	if !verifyPKCES256(codeVerifier, ac.CodeChallenge) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
		return
	}

	boundResource := ac.Resource
	if resource != "" {
		if !resourceMatches(resource, s.BaseURL(r)) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
			return
		}
		if boundResource != "" && normalizeResource(boundResource) != normalizeResource(resource) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource does not match authorization request")
			return
		}
		boundResource = resource
	}
	if boundResource == "" {
		boundResource = s.BaseURL(r) + "/mcp"
	}

	s.issueAndRespondTokens(w, client.ClientID, client.ClientName, strings.Fields(ac.Scope), boundResource)
}

func (s *Server) handleRefreshGrant(w http.ResponseWriter, r *http.Request, clientID, clientSecret string, params url.Values) {
	rawRefresh := strings.TrimSpace(params.Get("refresh_token"))
	if rawRefresh == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}
	rec, ok := s.store.GetRefreshToken(rawRefresh)
	if !ok || time.Now().After(rec.ExpiresAt) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token is invalid or expired")
		return
	}
	if clientID != "" && clientID != rec.ClientID {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client_id mismatch")
		return
	}
	client, ok := s.store.GetClient(rec.ClientID)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client no longer registered")
		return
	}
	if err := verifyClientSecret(client, clientSecret); err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}

	resource := rec.Resource
	if reqRes := strings.TrimSpace(params.Get("resource")); reqRes != "" {
		if !resourceMatches(reqRes, s.BaseURL(r)) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
			return
		}
		resource = reqRes
	}
	consumed, ok := s.store.ConsumeRefreshToken(rawRefresh)
	if !ok || time.Now().After(consumed.ExpiresAt) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh_token is invalid or expired")
		return
	}
	s.issueAndRespondTokens(w, client.ClientID, client.ClientName, consumed.Scopes, resource)
}

func (s *Server) issueAndRespondTokens(w http.ResponseWriter, clientID, clientName string, scopes []string, resource string) {
	if len(scopes) == 0 {
		scopes = []string{DefaultScope}
	}
	rawAccess, err := randomToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate access token")
		return
	}
	rawRefresh, err := randomToken(36)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to generate refresh token")
		return
	}

	now := time.Now().UTC()
	accessRec := &TokenRecord{
		TokenHash:  hashSecret(rawAccess),
		ClientID:   clientID,
		ClientName: clientName,
		Scopes:     scopes,
		Resource:   resource,
		IssuedAt:   now,
		ExpiresAt:  now.Add(s.accessTTL),
	}
	refreshRec := &TokenRecord{
		TokenHash:  hashSecret(rawRefresh),
		ClientID:   clientID,
		ClientName: clientName,
		Scopes:     scopes,
		Resource:   resource,
		IssuedAt:   now,
		ExpiresAt:  now.Add(s.refreshTTL),
	}
	if err := s.store.PutTokens(accessRec, refreshRec); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "failed to persist tokens")
		return
	}

	writeJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  rawAccess,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.accessTTL.Seconds()),
		RefreshToken: rawRefresh,
		Scope:        strings.Join(scopes, " "),
		ClientID:     clientID,
		ClientName:   clientName,
	})
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.allowTokenOpsRate() {
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many revocation requests; retry shortly")
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxOAuthFormBytes)
	}
	params, err := parseTokenParams(r)
	if err == nil {
		if tok := strings.TrimSpace(params.Get("token")); tok != "" {
			_ = s.store.RevokeToken(tok)
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) resolveClient(ctx context.Context, clientID string) (*Client, error) {
	if c, ok := s.store.GetClient(clientID); ok {
		return c, nil
	}
	// Support MCP Client ID Metadata Documents (CIMD): HTTPS URL serving client JSON metadata.
	if strings.HasPrefix(clientID, "https://") {
		return s.fetchCIMDClient(ctx, clientID)
	}
	return nil, errors.New("client not registered")
}

func (s *Server) fetchCIMDClient(ctx context.Context, clientURL string) (*Client, error) {
	u, err := url.Parse(clientURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path == "" || u.Path == "/" {
		return nil, errors.New("invalid CIMD client_id URL")
	}
	if !s.customCIMDHTTP {
		if err := validateCIMDHost(u.Hostname()); err != nil {
			return nil, errors.New("CIMD client_id host is not permitted")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientURL, nil)
	if err != nil {
		return nil, errors.New("invalid CIMD client_id URL")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		// Return a generic error without leaking raw internal dial errors or port states.
		return nil, errors.New("failed to fetch CIMD metadata")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("CIMD metadata fetch rejected")
	}
	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&doc); err != nil {
		return nil, errors.New("invalid CIMD metadata JSON")
	}
	if doc.ClientID != clientURL {
		return nil, errors.New("CIMD client_id mismatch")
	}
	if len(doc.RedirectURIs) == 0 {
		return nil, errors.New("CIMD metadata missing redirect_uris")
	}
	for _, ru := range doc.RedirectURIs {
		if !isValidRedirectURI(ru) {
			return nil, errors.New("CIMD metadata contains invalid redirect_uri")
		}
	}
	name := truncateUTF8(strings.TrimSpace(doc.ClientName), 64)
	if name == "" {
		name = u.Host
	}
	c := &Client{
		ClientID:                doc.ClientID,
		ClientName:              name,
		RedirectURIs:            doc.RedirectURIs,
		TokenEndpointAuthMethod: "none",
		CreatedAt:               time.Now().UTC(),
		Source:                  "cimd",
	}
	_ = s.store.PutClient(c)
	return c, nil
}

var (
	_, cimdCGNAT, _       = net.ParseCIDR("100.64.0.0/10")
	_, cimdZeroNet, _     = net.ParseCIDR("0.0.0.0/8")
	_, cimdBenchNet, _    = net.ParseCIDR("198.18.0.0/15")
	_, cimdIETFProto, _   = net.ParseCIDR("192.0.0.0/24")
	_, cimdTestNet1, _    = net.ParseCIDR("192.0.2.0/24")
	_, cimdTestNet2, _    = net.ParseCIDR("198.51.100.0/24")
	_, cimdTestNet3, _    = net.ParseCIDR("203.0.113.0/24")
	_, cimdClassE, _      = net.ParseCIDR("240.0.0.0/4")
	_, cimdIPv6Discard, _ = net.ParseCIDR("100::/64")
	_, cimdNAT64WK, _     = net.ParseCIDR("64:ff9b::/96")
	_, cimdNAT64Local, _  = net.ParseCIDR("64:ff9b:1::/48")
	_, cimdIPv6Doc, _     = net.ParseCIDR("2001:db8::/32")
	_, cimd6to4, _        = net.ParseCIDR("2002::/16")
	_, cimdTeredo, _      = net.ParseCIDR("2001:0::/32")
	_, cimdIPv4Compat, _  = net.ParseCIDR("::/96")
	_, cimdSIITTrans, _   = net.ParseCIDR("::ffff:0:0:0/96")
)

func isPublicSafeIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if !ip.IsGlobalUnicast() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() {
		return false
	}
	if ip.To4() != nil {
		if cimdCGNAT.Contains(ip) ||
			cimdZeroNet.Contains(ip) ||
			cimdBenchNet.Contains(ip) ||
			cimdIETFProto.Contains(ip) ||
			cimdTestNet1.Contains(ip) ||
			cimdTestNet2.Contains(ip) ||
			cimdTestNet3.Contains(ip) ||
			cimdClassE.Contains(ip) {
			return false
		}
	} else {
		if cimdIPv6Discard.Contains(ip) ||
			cimdNAT64WK.Contains(ip) ||
			cimdNAT64Local.Contains(ip) ||
			cimdIPv6Doc.Contains(ip) ||
			cimd6to4.Contains(ip) ||
			cimdTeredo.Contains(ip) ||
			cimdIPv4Compat.Contains(ip) ||
			cimdSIITTrans.Contains(ip) {
			return false
		}
	}
	return true
}

func validateCIMDHost(host string) error {
	h := strings.TrimRight(strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]")), ".")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".home.arpa") || strings.HasSuffix(h, ".ts.net") {
		return errors.New("disallowed host")
	}
	if ip := net.ParseIP(h); ip != nil {
		if !isPublicSafeIP(ip) {
			return errors.New("disallowed IP address")
		}
	}
	return nil
}

func newSafeCIMDHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   4 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errors.New("invalid dial address")
			}
			ip := net.ParseIP(strings.Trim(host, "[]"))
			if !isPublicSafeIP(ip) {
				return errors.New("blocked non-public destination IP")
			}
			return nil
		},
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if err := validateCIMDHost(host); err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("DNS resolution failed")
			}
			for _, ipAddr := range ips {
				if !isPublicSafeIP(ipAddr.IP) {
					return nil, errors.New("blocked non-public resolved IP")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout: 4 * time.Second,
	}
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("cross-scheme redirect blocked")
			}
			return validateCIMDHost(req.URL.Hostname())
		},
	}
}

func allowRateBucketLocked(tokens *float64, lastRef *time.Time, ratePerMin float64) bool {
	now := time.Now()
	elapsed := now.Sub(*lastRef).Seconds()
	*lastRef = now
	*tokens += elapsed * (ratePerMin / 60.0)
	if *tokens > ratePerMin {
		*tokens = ratePerMin
	}
	if *tokens < 1.0 {
		return false
	}
	*tokens -= 1.0
	return true
}

func (s *Server) allowDCRRate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return allowRateBucketLocked(&s.dcrTokens, &s.dcrLastRef, dcrRatePerMin)
}

func (s *Server) allowPairRate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return allowRateBucketLocked(&s.pairTokens, &s.pairLastRef, pairRatePerMin)
}

func (s *Server) allowTokenOpsRate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return allowRateBucketLocked(&s.tokenTokens, &s.tokenLastRef, tokenOpsRatePerMin)
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (s *Server) isRedirectAllowed(c *Client, redirectURI string) bool {
	if c.Source == "static" && len(c.RedirectURIs) == 0 {
		return isValidRedirectURI(redirectURI)
	}
	for _, allowed := range c.RedirectURIs {
		if allowed == redirectURI {
			return true
		}
	}
	return false
}

func (s *Server) prunePendingLocked() {
	now := time.Now()
	for k, v := range s.pending {
		if now.After(v.ExpiresAt) {
			delete(s.pending, k)
		}
	}
}

func (s *Server) pruneCodesLocked() {
	now := time.Now()
	for k, v := range s.codes {
		if now.After(v.ExpiresAt) {
			delete(s.codes, k)
		}
	}
}

func (s *Server) renderConsentPage(w http.ResponseWriter, pa *pendingAuth, errMsg string) {
	redirectHost := pa.RedirectURI
	if u, err := url.Parse(pa.RedirectURI); err == nil && u.Host != "" {
		redirectHost = u.Host
	}
	s.mu.RLock()
	isPass := s.isPassphrase
	s.mu.RUnlock()

	data := struct {
		Nonce        string
		ClientName   string
		ClientID     string
		RedirectHost string
		Scope        string
		Profile      string
		HostName     string
		IsPassphrase bool
		Error        string
	}{
		Nonce:        pa.Nonce,
		ClientName:   pa.ClientName,
		ClientID:     pa.ClientID,
		RedirectHost: redirectHost,
		Scope:        pa.Scope,
		Profile:      s.policyProfile,
		HostName:     hostnameOrDefault(),
		IsPassphrase: isPass,
		Error:        errMsg,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	// Note: intentionally omit form-action 'self' because Chromium enforces form-action
	// across HTTP 302 redirects, which would block the OAuth callback to external clients.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	_ = consentTmpl.Execute(w, data)
}

var consentTmpl = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Authorize Harmony MCP</title>
<style>
  :root {
    color-scheme: dark;
    --bg: #09090b;
    --surface: #111114;
    --surface-2: #18181c;
    --border: rgba(255, 255, 255, 0.09);
    --border-strong: rgba(255, 255, 255, 0.16);
    --text: #fafafa;
    --text-2: #a1a1aa;
    --text-3: #71717a;
    --sans: "Segoe UI Variable Text", "Segoe UI", -apple-system, BlinkMacSystemFont, Inter, sans-serif;
    --mono: "Cascadia Code", "JetBrains Mono", ui-monospace, SFMono-Regular, Consolas, monospace;
  }
  * { box-sizing: border-box; }
  body {
    font-family: var(--sans);
    background: var(--bg);
    color: var(--text);
    margin: 0;
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: 20px;
    -webkit-font-smoothing: antialiased;
  }
  .card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 14px;
    max-width: 420px;
    width: 100%;
    padding: 28px;
  }
  h1 { margin: 0 0 6px; font-size: 18px; font-weight: 600; letter-spacing: -0.02em; }
  .sub { color: var(--text-2); font-size: 13.5px; margin: 0 0 20px; line-height: 1.5; }
  .meta {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 12px 14px;
    font-size: 13px;
    margin-bottom: 16px;
  }
  .row { display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 5px 0; }
  .row + .row { border-top: 1px solid rgba(255,255,255,0.05); }
  .k { color: var(--text-3); }
  .v { color: var(--text); font-weight: 500; text-align: right; font-family: var(--mono); font-size: 12.5px; word-break: break-all; }
  .badge {
    display: inline-block;
    padding: 2px 8px;
    border-radius: 6px;
    font-size: 11px;
    font-weight: 600;
    text-transform: uppercase;
    background: rgba(239, 68, 68, 0.14);
    color: #fca5a5;
    border: 1px solid rgba(239, 68, 68, 0.28);
  }
  .warn {
    background: rgba(245, 158, 11, 0.08);
    border: 1px solid rgba(245, 158, 11, 0.22);
    color: #fcd34d;
    border-radius: 8px;
    padding: 10px 12px;
    font-size: 12.5px;
    margin-bottom: 18px;
    line-height: 1.45;
  }
  .err {
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.35);
    color: #fca5a5;
    border-radius: 8px;
    padding: 10px 12px;
    font-size: 13px;
    margin-bottom: 14px;
  }
  label { display: block; font-size: 12.5px; font-weight: 500; color: var(--text-2); margin-bottom: 6px; }
  input[type="password"], input[type="text"] {
    width: 100%;
    background: var(--bg);
    border: 1px solid var(--border-strong);
    color: var(--text);
    border-radius: 8px;
    padding: 10px 12px;
    font-family: var(--mono);
    font-size: 16px;
    letter-spacing: 0.1em;
    font-variant-numeric: tabular-nums;
    margin-bottom: 18px;
  }
  input:focus { outline: none; border-color: rgba(255,255,255,0.36); }
  .btns { display: flex; flex-direction: row-reverse; gap: 10px; }
  button {
    flex: 1;
    padding: 10px 14px;
    border-radius: 8px;
    font-family: var(--sans);
    font-size: 13.5px;
    font-weight: 500;
    cursor: pointer;
    border: 1px solid transparent;
    transition: background 120ms ease, border-color 120ms ease;
  }
  .approve { background: #fafafa; color: #09090b; }
  .approve:hover { background: #e4e4e7; }
  .deny { background: var(--surface-2); color: var(--text-2); border-color: var(--border); }
  .deny:hover { color: var(--text); border-color: var(--border-strong); }
</style>
</head>
<body>
<div class="card">
  <h1>Authorize computer access</h1>
  <p class="sub"><strong>{{.ClientName}}</strong> wants to connect to <strong>{{.HostName}}</strong> via Harmony MCP.</p>

  <div class="meta">
    <div class="row"><span class="k">Host PC</span><span class="v">{{.HostName}}</span></div>
    <div class="row"><span class="k">Client</span><span class="v">{{.ClientName}}</span></div>
    <div class="row"><span class="k">Redirect</span><span class="v">{{.RedirectHost}}</span></div>
    <div class="row"><span class="k">Profile</span><span class="v"><span class="badge">{{.Profile}}</span></span></div>
  </div>

  <div class="warn">
    Approving grants remote MCP access under the <strong>{{.Profile}}</strong> profile. Only approve if you started this request.
  </div>

  {{if .Error}}<div class="err">{{.Error}}</div>{{end}}

  <form method="POST" action="/oauth/authorize">
    <input type="hidden" name="nonce" value="{{.Nonce}}">
    <label for="pin">{{if .IsPassphrase}}Host passphrase{{else}}Pairing PIN (from terminal or tray){{end}}</label>
    <input id="pin" name="pin" type="{{if .IsPassphrase}}password{{else}}text{{end}}" autocomplete="off" autofocus placeholder="{{if .IsPassphrase}}Enter passphrase{{else}}482-915{{end}}">
    <div class="btns">
      <button class="approve" type="submit" name="decision" value="approve">Approve access</button>
      <button class="deny" type="submit" name="decision" value="deny">Deny</button>
    </div>
  </form>
</div>
</body>
</html>`))

func verifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

func verifyClientSecret(client *Client, providedSecret string) error {
	if client.TokenEndpointAuthMethod == "none" || client.ClientSecretHash == "" {
		return nil
	}
	if providedSecret == "" {
		return errors.New("client_secret required")
	}
	gotHash := hashSecret(providedSecret)
	if subtle.ConstantTimeCompare([]byte(gotHash), []byte(client.ClientSecretHash)) != 1 {
		return errors.New("invalid client_secret")
	}
	return nil
}

func extractClientAuth(r *http.Request, params url.Values) (clientID, clientSecret string) {
	if u, p, ok := r.BasicAuth(); ok {
		return u, p
	}
	return strings.TrimSpace(params.Get("client_id")), strings.TrimSpace(params.Get("client_secret"))
}

func parseTokenParams(r *http.Request) (url.Values, error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var raw map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&raw); err != nil {
			return nil, errors.New("invalid JSON body")
		}
		vals := url.Values{}
		for k, v := range raw {
			if s, ok := v.(string); ok {
				vals.Set(k, s)
			}
		}
		return vals, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, errors.New("invalid form body")
	}
	return r.PostForm, nil
}

func isValidRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" && u.Host != "" {
		return true
	}
	if scheme == "http" {
		host := strings.ToLower(u.Hostname())
		return host == "localhost" || host == "127.0.0.1" || host == "::1"
	}
	// Allow custom native mobile app schemes (e.g., com.google.gemini://oauth)
	return scheme != "javascript" && scheme != "data" && scheme != "file"
}

func normalizeResource(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func resourceMatches(resource, baseURL string) bool {
	res := normalizeResource(resource)
	base := normalizeResource(baseURL)
	return res == base || res == base+"/mcp"
}

func normalizePIN(s string, isPassphrase bool) string {
	if isPassphrase {
		return strings.TrimSpace(s)
	}
	// Strip dashes and spaces from 6-digit PIN so "123-456" and "123456" both work.
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return strings.TrimSpace(s)
}

func generatePairingPIN() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	raw := fmt.Sprintf("%06d", n.Int64())
	return raw[:3] + "-" + raw[3:], nil
}

func hostnameOrDefault() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "this-pc"
}

func redirectWithError(w http.ResponseWriter, r *http.Request, redirectURI, state, issuer, errCode, desc string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, errCode+": "+desc, http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set("error", errCode)
	q.Set("error_description", desc)
	if state != "" {
		q.Set("state", state)
	}
	if issuer != "" {
		q.Set("iss", issuer)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			allowedOrigin := originFromURL(s.BaseURL(r))
			if allowedOrigin != "" && strings.EqualFold(origin, allowedOrigin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Session-Id, MCP-Protocol-Version")
				w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func originFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
