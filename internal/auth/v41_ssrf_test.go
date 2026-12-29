// SPDX-License-Identifier: MIT

package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/midhatn/harmony_mcp/internal/config"
)

func TestCIMDSSRFBlocksTrailingDotFQDNsAndNAT64IPv6(t *testing.T) {
	blockedHosts := []string{
		"localhost",
		"localhost.",
		"LOCALHOST..",
		"sub.localhost.",
		"printer.local.",
		"metadata.google.internal.",
		"router.home.arpa",
		"router.home.arpa.",
		"pc.tail.ts.net",
		"pc.tail.ts.net.",
		"127.0.0.1",
		"169.254.169.254",
		"192.0.2.1",
		"198.51.100.5",
		"203.0.113.9",
		"240.0.0.1",
		"[::1]",
		"[64:ff9b::169.254.169.254]",
		"[64:ff9b:1::127.0.0.1]",
		"[2001:db8::1]",
		"[2002:7f00:0001::1]",
		"[2001:0::1]",
		"[::127.0.0.1]",
		"[::ffff:0:7f00:1]",
	}
	for _, host := range blockedHosts {
		if err := validateCIMDHost(host); err == nil {
			t.Fatalf("expected validateCIMDHost(%q) to reject SSRF host, but got nil", host)
		}
	}

	if err := validateCIMDHost("example.com"); err != nil {
		t.Fatalf("expected public host example.com to be allowed, got %v", err)
	}

	blockedIPs := []string{
		"127.0.0.1",
		"169.254.169.254",
		"100.64.0.1",
		"192.0.2.1",
		"198.51.100.5",
		"203.0.113.9",
		"240.0.0.1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::127.0.0.1",
		"2001:db8::42",
		"2002:7f00:0001::1",
		"2001:0::1",
		"::127.0.0.1",
		"::ffff:0:7f00:1",
		"100::1",
	}
	for _, raw := range blockedIPs {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("bad test IP %q", raw)
		}
		if isPublicSafeIP(ip) {
			t.Fatalf("expected isPublicSafeIP(%q) == false", raw)
		}
	}
	if !isPublicSafeIP(net.ParseIP("93.184.216.34")) {
		t.Fatalf("expected public IPv4 93.184.216.34 to be allowed")
	}
}

func TestDCRSaturationDoesNotBlockPairTokenOrRevoke(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// Saturate all 128 DCR client slots.
	for i := 0; i < maxDCRClients; i++ {
		if err := store.PutClient(&Client{
			ClientID:                fmt.Sprintf("hmcp_dcr_%d", i),
			ClientName:              "DCR Spam",
			RedirectURIs:            []string{"https://client.example/cb"},
			TokenEndpointAuthMethod: "none",
			CreatedAt:               time.Now().UTC(),
			Source:                  "dcr",
		}); err != nil {
			t.Fatalf("PutClient(%d): %v", i, err)
		}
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
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Further DCR registration must still be rejected with 429.
	dcrBody, _ := json.Marshal(map[string]any{
		"client_name":   "Overflow DCR",
		"redirect_uris": []string{"https://overflow.example/cb"},
	})
	dcrResp, err := http.Post(ts.URL+"/oauth/register", "application/json", bytes.NewReader(dcrBody))
	if err != nil {
		t.Fatalf("POST /oauth/register: %v", err)
	}
	dcrResp.Body.Close()
	if dcrResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on saturated /oauth/register, got %d", dcrResp.StatusCode)
	}

	// 2. Direct QR pairing (/oauth/pair) MUST still succeed despite full DCR table!
	pin, _ := authSrv.PairingSecret()
	pairBody, _ := json.Marshal(map[string]any{
		"pin":         pin,
		"client_name": "Harmony Android",
	})
	pairResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil {
		t.Fatalf("POST /oauth/pair: %v", err)
	}
	if pairResp.StatusCode != http.StatusOK {
		pairResp.Body.Close()
		t.Fatalf("expected 200 on /oauth/pair even when DCR is saturated, got %d", pairResp.StatusCode)
	}
	var tok tokenResponse
	if err := json.NewDecoder(pairResp.Body).Decode(&tok); err != nil {
		pairResp.Body.Close()
		t.Fatalf("decode pair response: %v", err)
	}
	pairResp.Body.Close()

	// 3. Token refresh (/oauth/token) MUST still succeed despite full DCR table!
	refResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {tok.ClientID},
	})
	if err != nil {
		t.Fatalf("POST /oauth/token refresh: %v", err)
	}
	if refResp.StatusCode != http.StatusOK {
		refResp.Body.Close()
		t.Fatalf("expected 200 on /oauth/token refresh when DCR is saturated, got %d", refResp.StatusCode)
	}
	var tok2 tokenResponse
	_ = json.NewDecoder(refResp.Body).Decode(&tok2)
	refResp.Body.Close()

	// 4. Token revocation (/oauth/revoke) MUST still succeed despite full DCR table!
	revResp, err := http.PostForm(ts.URL+"/oauth/revoke", url.Values{"token": {tok2.AccessToken}})
	if err != nil {
		t.Fatalf("POST /oauth/revoke: %v", err)
	}
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /oauth/revoke when DCR is saturated, got %d", revResp.StatusCode)
	}

	// 5. Consent page must emit strict security headers (Cache-Control: no-store, nosniff, frame-ancestors 'none').
	authURL := ts.URL + "/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {"hmcp_dcr_0"},
		"redirect_uri":          {"https://client.example/cb"},
		"code_challenge":        {"test-challenge"},
		"code_challenge_method": {"S256"},
	}.Encode()
	consentResp, err := http.Get(authURL)
	if err != nil {
		t.Fatalf("GET /oauth/authorize: %v", err)
	}
	consentResp.Body.Close()
	if consentResp.Header.Get("Cache-Control") != "no-store" ||
		consentResp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		consentResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(consentResp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("unexpected consent security headers: %+v", consentResp.Header)
	}
}
