package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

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
