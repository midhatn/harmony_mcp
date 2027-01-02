package auth

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/midhatn/harmony_mcp/internal/config"
)

func TestFullOAuth21MCPFlow(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	authSrv, err := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileFull,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	mux := http.NewServeMux()
	authSrv.RegisterRoutes(mux)
	mux.Handle("/mcp", authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})))

	ts := httptest.NewServer(mux)
	defer ts.Close()
	authSrv.SetPublicURL(ts.URL)

	// 1. Unauthenticated /mcp returns 401 with RFC 9728 resource_metadata hint.
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	wwwAuth := resp.Header.Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, "resource_metadata=") {
		t.Fatalf("expected WWW-Authenticate resource_metadata, got %q", wwwAuth)
	}

	// 2. Fetch RFC 9728 Protected Resource Metadata.
	resp, err = http.Get(ts.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatalf("GET protected resource metadata: %v", err)
	}
	var prm map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&prm); err != nil {
		t.Fatalf("decode prm: %v", err)
	}
	resp.Body.Close()
	if prm["resource"] != ts.URL+"/mcp" {
		t.Fatalf("unexpected resource %v", prm["resource"])
	}

	// 3. Fetch RFC 8414 Auth Server Metadata.
	resp, err = http.Get(ts.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatalf("GET auth server metadata: %v", err)
	}
	var asm map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&asm); err != nil {
		t.Fatalf("decode asm: %v", err)
	}
	resp.Body.Close()
	if asm["registration_endpoint"] != ts.URL+"/oauth/register" {
		t.Fatalf("unexpected registration_endpoint %v", asm["registration_endpoint"])
	}

	// 4. Dynamic Client Registration (RFC 7591).
	redirectURI := "https://gemini.google.com/oauth/callback"
	dcrBody, _ := json.Marshal(map[string]any{
		"client_name":                "Gemini App",
		"redirect_uris":              []string{redirectURI},
		"token_endpoint_auth_method": "none",
	})
	resp, err = http.Post(ts.URL+"/oauth/register", "application/json", bytes.NewReader(dcrBody))
	if err != nil {
		t.Fatalf("POST /oauth/register: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 from DCR, got %d", resp.StatusCode)
	}
	var dcrResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&dcrResp)
	resp.Body.Close()
	clientID, _ := dcrResp["client_id"].(string)
	if clientID == "" {
		t.Fatalf("empty client_id from DCR")
	}

	// 5. Initiate /oauth/authorize with PKCE S256 + RFC 8707 resource.
	verifier := "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := ts.URL + "/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"state":                 {"xyz123"},
		"scope":                 {"pc:control"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {ts.URL + "/mcp"},
	}.Encode()

	resp, err = http.Get(authURL)
	if err != nil {
		t.Fatalf("GET /oauth/authorize: %v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 consent page, got %d", resp.StatusCode)
	}
	m := regexp.MustCompile(`name="nonce" value="([^"]+)"`).FindSubmatch(htmlBytes)
	if len(m) < 2 {
		t.Fatalf("nonce not found in consent HTML")
	}
	nonce := string(m[1])

	// 6. Approve with Pairing PIN (disable redirect following to capture code & iss).
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	pin, _ := authSrv.PairingSecret()
	form := url.Values{
		"nonce":    {nonce},
		"decision": {"approve"},
		"pin":      {pin},
	}
	resp, err = noRedirectClient.PostForm(ts.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatalf("POST /oauth/authorize: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect on approval, got %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "xyz123" || loc.Query().Get("iss") != ts.URL {
		t.Fatalf("unexpected callback params: %s", loc.String())
	}

	// 7. Exchange code for tokens with valid PKCE verifier.
	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {ts.URL + "/mcp"},
	})
	if err != nil {
		t.Fatalf("POST /oauth/token: %v", err)
	}
	if tokResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(tokResp.Body)
		t.Fatalf("expected 200 token response, got %d: %s", tokResp.StatusCode, string(b))
	}
	var toks tokenResponse
	_ = json.NewDecoder(tokResp.Body).Decode(&toks)
	tokResp.Body.Close()
	if toks.AccessToken == "" || toks.RefreshToken == "" {
		t.Fatalf("missing access or refresh token")
	}

	// 8. Authenticated /mcp succeeds!
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+toks.AccessToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("authed /mcp: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on authed /mcp, got %d", resp.StatusCode)
	}

	// 9. Refresh token rotation works and invalidates old refresh token.
	refResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {toks.RefreshToken},
		"client_id":     {clientID},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on refresh, got %d", refResp.StatusCode)
	}
	var toks2 tokenResponse
	_ = json.NewDecoder(refResp.Body).Decode(&toks2)
	refResp.Body.Close()
	if toks2.AccessToken == "" || toks2.RefreshToken == toks.RefreshToken {
		t.Fatalf("expected rotated refresh token")
	}

	// Reusing old refresh token must fail.
	refReuse, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {toks.RefreshToken},
		"client_id":     {clientID},
	})
	refReuse.Body.Close()
	if refReuse.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when reusing rotated refresh token, got %d", refReuse.StatusCode)
	}

	// 10. Revoking access token blocks subsequent calls.
	_, _ = http.PostForm(ts.URL+"/oauth/revoke", url.Values{"token": {toks2.AccessToken}})
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{}`))
	req2.Header.Set("Authorization", "Bearer "+toks2.AccessToken)
	resp2, _ := http.DefaultClient.Do(req2)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revocation, got %d", resp2.StatusCode)
	}
}

func TestDirectOAuthPairSingleUse(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	authSrv, err := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileFull,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	mux := http.NewServeMux()
	authSrv.RegisterRoutes(mux)
	mux.Handle("/mcp", authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})))

	ts := httptest.NewServer(mux)
	defer ts.Close()

	pin1, isPass := authSrv.PairingSecret()
	if isPass || pin1 == "" {
		t.Fatalf("expected random pairing PIN, got pin=%q isPass=%v", pin1, isPass)
	}

	// Wrong PIN must fail with 401.
	badBody, _ := json.Marshal(map[string]any{"pin": "000-000", "client_name": "Harmony Android"})
	badResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatalf("POST /oauth/pair bad: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad PIN, got %d", badResp.StatusCode)
	}

	// Valid PIN (stripped dash format also accepted) succeeds and returns Bearer + refresh tokens.
	goodBody, _ := json.Marshal(map[string]any{
		"pin":         strings.ReplaceAll(pin1, "-", ""),
		"client_name": "Harmony Android",
	})
	resp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(goodBody))
	if err != nil {
		t.Fatalf("POST /oauth/pair good: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("expected 200 on /oauth/pair, got %d: %s", resp.StatusCode, string(b))
	}
	var tok tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		resp.Body.Close()
		t.Fatalf("decode pair response: %v", err)
	}
	resp.Body.Close()
	if tok.AccessToken == "" || tok.RefreshToken == "" || tok.ClientID == "" || tok.ClientName != "Harmony Android" {
		t.Fatalf("unexpected pair token response: %+v", tok)
	}

	// PIN must have rotated immediately (strictly single-use).
	pin2, _ := authSrv.PairingSecret()
	if pin2 == pin1 {
		t.Fatalf("expected single-use PIN to rotate after successful /oauth/pair")
	}

	// Replaying old PIN must fail with 401!
	replayResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(goodBody))
	if err != nil {
		t.Fatalf("POST /oauth/pair replay: %v", err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when replaying single-use PIN, got %d", replayResp.StatusCode)
	}

	// Issued token verifies cleanly and populates client_name in TokenInfo.Extra.
	ti, err := authSrv.VerifyToken(t.Context(), tok.AccessToken, nil)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if got, _ := ti.Extra["client_name"].(string); got != "Harmony Android" {
		t.Fatalf("expected TokenInfo.Extra[client_name]=Harmony Android, got %q", got)
	}

	// Token grants access to /mcp.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	mcpResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp with paired token: %v", err)
	}
	mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /mcp with paired token, got %d", mcpResp.StatusCode)
	}
}

func TestOAuthSecurityNoXForwardedPoisoningNoWildcardCORSCIMDAndLockout(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	authSrv, err := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileBalanced,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	mux := http.NewServeMux()
	authSrv.RegisterRoutes(mux)
	mux.Handle("/mcp", authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. X-Forwarded-Host / X-Forwarded-Proto must NOT poison discovery metadata!
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/.well-known/oauth-authorization-server", nil)
	req.Header.Set("X-Forwarded-Host", "evil.attacker.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://evil.attacker.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET asm: %v", err)
	}
	var asm map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&asm)
	resp.Body.Close()
	if iss, _ := asm["issuer"].(string); strings.Contains(iss, "evil.attacker.example") {
		t.Fatalf("X-Forwarded-Host poisoned issuer: %q", iss)
	}
	if acao := resp.Header.Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("expected no ACAO header for cross-origin request, got %q", acao)
	}

	// 2. Wildcard CORS must never be emitted on /oauth/pair, /oauth/register, or /mcp.
	for _, ep := range []string{"/oauth/pair", "/oauth/register", "/mcp"} {
		r, _ := http.NewRequest(http.MethodOptions, ts.URL+ep, nil)
		r.Header.Set("Origin", "https://evil.example")
		w, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("OPTIONS %s: %v", ep, err)
		}
		w.Body.Close()
		if got := w.Header.Get("Access-Control-Allow-Origin"); got == "*" || got == "https://evil.example" {
			t.Fatalf("endpoint %s leaked ACAO %q", ep, got)
		}
	}

	// 3. Unauthenticated CIMD SSRF to loopback must be blocked without leaking internal dial error details.
	ssrfURL := ts.URL + "/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {"https://127.0.0.1:1/cimd.json"},
		"redirect_uri":          {"https://client.example/cb"},
		"code_challenge":        {"abc"},
		"code_challenge_method": {"S256"},
	}.Encode()
	ssrfResp, err := http.Get(ssrfURL)
	if err != nil {
		t.Fatalf("GET CIMD SSRF: %v", err)
	}
	ssrfBody, _ := io.ReadAll(ssrfResp.Body)
	ssrfResp.Body.Close()
	if ssrfResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on CIMD loopback SSRF, got %d", ssrfResp.StatusCode)
	}
	if strings.Contains(string(ssrfBody), "connectex") || strings.Contains(string(ssrfBody), "connection refused") {
		t.Fatalf("CIMD SSRF leaked raw dial error oracle: %q", string(ssrfBody))
	}

	// 4. CIMD must validate redirect_uris (reject javascript: redirect URI).
	cimdMock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id":     "https://" + r.Host + "/cimd.json",
			"client_name":   "Evil CIMD",
			"redirect_uris": []string{"javascript:alert(1)"},
		})
	}))
	defer cimdMock.Close()
	cimdSrv, _ := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileBalanced,
		Store:         store,
		HTTPClient:    cimdMock.Client(),
	})
	if _, err := cimdSrv.fetchCIMDClient(t.Context(), cimdMock.URL+"/cimd.json"); err == nil {
		t.Fatalf("expected CIMD with javascript: redirect_uri to be rejected")
	}

	// 5. /oauth/authorize shares global 5-attempt lockout & PIN rotation across fresh nonces!
	dcrBody, _ := json.Marshal(map[string]any{
		"client_name":                strings.Repeat("عميل_عربي_", 20),
		"redirect_uris":              []string{"http://127.0.0.1:9999/cb"},
		"token_endpoint_auth_method": "none",
	})
	dcrResp, err := http.Post(ts.URL+"/oauth/register", "application/json", bytes.NewReader(dcrBody))
	if err != nil || dcrResp.StatusCode != http.StatusCreated {
		t.Fatalf("DCR failed: err=%v resp=%+v", err, dcrResp)
	}
	var dcr map[string]any
	_ = json.NewDecoder(dcrResp.Body).Decode(&dcr)
	dcrResp.Body.Close()
	cid, _ := dcr["client_id"].(string)
	if cn, _ := dcr["client_name"].(string); !utf8.ValidString(cn) {
		t.Fatalf("DCR client_name truncation produced invalid UTF-8: %q", cn)
	}

	getNonce := func() string {
		t.Helper()
		u := ts.URL + "/oauth/authorize?" + url.Values{
			"response_type":         {"code"},
			"client_id":             {cid},
			"redirect_uri":          {"http://127.0.0.1:9999/cb"},
			"code_challenge":        {"test-challenge"},
			"code_challenge_method": {"S256"},
		}.Encode()
		r, err := http.Get(u)
		if err != nil {
			t.Fatalf("GET authorize: %v", err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		m := regexp.MustCompile(`name="nonce" value="([^"]+)"`).FindSubmatch(b)
		if len(m) < 2 {
			t.Fatalf("nonce missing in consent HTML")
		}
		return string(m[1])
	}

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	origPIN, _ := authSrv.PairingSecret()

	// Burn 5 wrong tries across TWO separate nonces (3 on nonce1 + 2 on nonce2).
	n1 := getNonce()
	for i := 0; i < 3; i++ {
		r, _ := noRedir.PostForm(ts.URL+"/oauth/authorize", url.Values{"nonce": {n1}, "decision": {"approve"}, "pin": {"000-001"}})
		r.Body.Close()
	}
	n2 := getNonce()
	for i := 0; i < 2; i++ {
		r, _ := noRedir.PostForm(ts.URL+"/oauth/authorize", url.Values{"nonce": {n2}, "decision": {"approve"}, "pin": {"000-002"}})
		r.Body.Close()
	}

	// PIN must have rotated and global lockout must block nonce3 even with the current PIN!
	if newPIN, _ := authSrv.PairingSecret(); newPIN == origPIN {
		t.Fatalf("expected PIN to rotate after 5 global failures across /oauth/authorize nonces")
	}
	n3 := getNonce()
	curPIN, _ := authSrv.PairingSecret()
	lockResp, err := noRedir.PostForm(ts.URL+"/oauth/authorize", url.Values{"nonce": {n3}, "decision": {"approve"}, "pin": {curPIN}})
	if err != nil {
		t.Fatalf("POST locked authorize: %v", err)
	}
	lockResp.Body.Close()
	if lockResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests during global lockout, got %d", lockResp.StatusCode)
	}
}

func TestExternalRevokeInvalidatesLiveStoreAndDoesNotResurrect(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "oauth_state.dat")

	liveStore, err := NewStore(statePath)
	if err != nil {
		t.Fatalf("NewStore(live): %v", err)
	}
	if err := liveStore.PutClient(&Client{ClientID: "c1", ClientName: "Phone", Source: "pair", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("PutClient: %v", err)
	}
	accessRaw := "access-token-live-123"
	refreshRaw := "refresh-token-live-456"
	now := time.Now().UTC()
	if err := liveStore.PutTokens(
		&TokenRecord{TokenHash: hashSecret(accessRaw), ClientID: "c1", IssuedAt: now, ExpiresAt: now.Add(time.Hour)},
		&TokenRecord{TokenHash: hashSecret(refreshRaw), ClientID: "c1", IssuedAt: now, ExpiresAt: now.Add(time.Hour)},
	); err != nil {
		t.Fatalf("PutTokens: %v", err)
	}

	// Simulate `harmony-mcp revoke` CLI running in a separate process.
	cliStore, err := NewStore(statePath)
	if err != nil {
		t.Fatalf("NewStore(cli): %v", err)
	}
	if err := cliStore.RevokeAll(); err != nil {
		t.Fatalf("cliStore.RevokeAll: %v", err)
	}

	// Live server store must IMMEDIATELY see the external revocation!
	if _, ok := liveStore.GetAccessToken(accessRaw); ok {
		t.Fatalf("live store accepted access token after external CLI revoke")
	}
	if _, ok := liveStore.ConsumeRefreshToken(refreshRaw); ok {
		t.Fatalf("live store accepted refresh token after external CLI revoke")
	}
	if _, ok := liveStore.GetClient("c1"); ok {
		t.Fatalf("live store retained revoked client after external CLI revoke")
	}
}

func TestBaseURLHonorsDirectTLSLANOverTunnelPublicURL(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	authSrv, err := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileFull,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	const tunnelURL = "https://desktop.tail123.ts.net"
	authSrv.SetPublicURL(tunnelURL)

	// 1. Direct LAN TLS connection must advertise its own https://<r.Host>, not the tunnel PublicURL.
	lanReq := httptest.NewRequest(http.MethodGet, "https://192.168.1.42:8765/.well-known/oauth-authorization-server", nil)
	lanReq.TLS = &tls.ConnectionState{}
	lanReq.Host = "192.168.1.42:8765"
	if got := authSrv.BaseURL(lanReq); got != "https://192.168.1.42:8765" {
		t.Fatalf("expected direct TLS LAN BaseURL https://192.168.1.42:8765, got %q", got)
	}

	mux := http.NewServeMux()
	authSrv.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, lanReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for LAN discovery, got %d", rec.Code)
	}
	var asm map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&asm); err != nil {
		t.Fatalf("decode LAN asm: %v", err)
	}
	if asm["issuer"] != "https://192.168.1.42:8765" || asm["token_endpoint"] != "https://192.168.1.42:8765/oauth/token" {
		t.Fatalf("LAN discovery leaked tunnel URL: issuer=%v token_endpoint=%v", asm["issuer"], asm["token_endpoint"])
	}

	prmReq := httptest.NewRequest(http.MethodGet, "https://192.168.1.42:8765/.well-known/oauth-protected-resource/mcp", nil)
	prmReq.TLS = &tls.ConnectionState{}
	prmReq.Host = "192.168.1.42:8765"
	prmRec := httptest.NewRecorder()
	mux.ServeHTTP(prmRec, prmReq)
	var prm map[string]any
	if err := json.NewDecoder(prmRec.Body).Decode(&prm); err != nil {
		t.Fatalf("decode LAN prm: %v", err)
	}
	if prm["resource"] != "https://192.168.1.42:8765/mcp" {
		t.Fatalf("expected LAN protected resource https://192.168.1.42:8765/mcp, got %v", prm["resource"])
	}

	// 2. Plain-HTTP loopback tunnel request (r.TLS == nil) must advertise the configured tunnel PublicURL.
	tunnelReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:41234/.well-known/oauth-authorization-server", nil)
	tunnelReq.Host = "127.0.0.1:41234"
	if got := authSrv.BaseURL(tunnelReq); got != tunnelURL {
		t.Fatalf("expected tunnel PublicURL %q for plain-HTTP tunnel request, got %q", tunnelURL, got)
	}

	// 3. Direct TLS IPv6 host works cleanly; unsafe/injected Host headers fall back to PublicURL.
	v6Req := httptest.NewRequest(http.MethodGet, "https://[::1]:8765/mcp", nil)
	v6Req.TLS = &tls.ConnectionState{}
	v6Req.Host = "[::1]:8765"
	if got := authSrv.BaseURL(v6Req); got != "https://[::1]:8765" {
		t.Fatalf("expected IPv6 TLS BaseURL https://[::1]:8765, got %q", got)
	}
	for _, badHost := range []string{"", "evil.com/path", "user@192.168.1.42:8765", "192.168.1.42:8765?x=1"} {
		badReq := httptest.NewRequest(http.MethodGet, "https://127.0.0.1:8765/mcp", nil)
		badReq.TLS = &tls.ConnectionState{}
		badReq.Host = badHost
		if got := authSrv.BaseURL(badReq); got != tunnelURL {
			t.Fatalf("expected unsafe Host %q to fall back to %q, got %q", badHost, tunnelURL, got)
		}
	}
}

func TestRefreshGrantDoesNotBurnTokenOnValidationFailure(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	authSrv, err := NewServer(Options{
		Config:        config.DefaultConfig().Auth,
		PolicyProfile: config.ProfileFull,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	const (
		cid     = "confidential-client-1"
		csecret = "super-secret-client-key-123"
		rawRef  = "valid-refresh-token-do-not-burn"
	)
	now := time.Now().UTC()
	if err := store.PutClient(&Client{
		ClientID:                cid,
		ClientSecretHash:        hashSecret(csecret),
		ClientName:              "Confidential Test Client",
		TokenEndpointAuthMethod: "client_secret_post",
		CreatedAt:               now,
		Source:                  "static",
	}); err != nil {
		t.Fatalf("PutClient: %v", err)
	}
	if err := store.PutTokens(nil, &TokenRecord{
		TokenHash:  hashSecret(rawRef),
		ClientID:   cid,
		ClientName: "Confidential Test Client",
		Scopes:     []string{DefaultScope},
		IssuedAt:   now,
		ExpiresAt:  now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("PutTokens: %v", err)
	}

	mux := http.NewServeMux()
	authSrv.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	authSrv.SetPublicURL(ts.URL)

	postRefresh := func(form url.Values) (*http.Response, map[string]any) {
		t.Helper()
		resp, err := http.PostForm(ts.URL+"/oauth/token", form)
		if err != nil {
			t.Fatalf("POST /oauth/token: %v", err)
		}
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		return resp, body
	}

	// 1. Wrong client_id -> 401 invalid_client (must NOT consume refresh_token).
	r1, b1 := postRefresh(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rawRef},
		"client_id":     {"wrong-client"},
		"client_secret": {csecret},
	})
	if r1.StatusCode != http.StatusUnauthorized || b1["error"] != "invalid_client" {
		t.Fatalf("wrong client_id: expected 401 invalid_client, got %d %v", r1.StatusCode, b1)
	}

	// 2. Wrong client_secret -> 401 invalid_client (must NOT consume refresh_token).
	r2, b2 := postRefresh(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rawRef},
		"client_id":     {cid},
		"client_secret": {"wrong-secret"},
	})
	if r2.StatusCode != http.StatusUnauthorized || b2["error"] != "invalid_client" {
		t.Fatalf("wrong client_secret: expected 401 invalid_client, got %d %v", r2.StatusCode, b2)
	}

	// 3. Mismatched resource -> 400 invalid_target (must NOT consume refresh_token).
	r3, b3 := postRefresh(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rawRef},
		"client_id":     {cid},
		"client_secret": {csecret},
		"resource":      {"https://evil.example.com/mcp"},
	})
	if r3.StatusCode != http.StatusBadRequest || b3["error"] != "invalid_target" {
		t.Fatalf("mismatched resource: expected 400 invalid_target, got %d %v", r3.StatusCode, b3)
	}

	// 4. Legitimate refresh with the EXACT SAME refresh_token MUST still succeed!
	r4, b4 := postRefresh(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rawRef},
		"client_id":     {cid},
		"client_secret": {csecret},
		"resource":      {ts.URL + "/mcp"},
	})
	if r4.StatusCode != http.StatusOK || b4["access_token"] == "" || b4["refresh_token"] == "" {
		t.Fatalf("legitimate refresh after failed validations failed: status=%d body=%v", r4.StatusCode, b4)
	}

	// 5. Replaying the already-rotated refresh_token MUST fail with invalid_grant (single-use rotation preserved).
	r5, b5 := postRefresh(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rawRef},
		"client_id":     {cid},
		"client_secret": {csecret},
	})
	if r5.StatusCode != http.StatusBadRequest || b5["error"] != "invalid_grant" {
		t.Fatalf("replayed refresh token: expected 400 invalid_grant, got %d %v", r5.StatusCode, b5)
	}
}
