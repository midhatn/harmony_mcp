// SPDX-License-Identifier: MIT

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/midhatn/harmony_mcp/internal/auth"
	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func setupHardeningHTTPServer(t *testing.T) (*httptest.Server, *EventBroker, string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	t.Cleanup(func() { _ = pol.Close() })

	tracker := tools.NewExecutionTracker()
	t.Cleanup(func() { _ = tracker.Close() })
	events := NewEventBroker()
	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Tracker:   tracker,
	})
	store, _ := auth.NewStore("")
	authSrv, err := auth.NewServer(auth.Options{
		Config:        cfg.Auth,
		PolicyProfile: cfg.Policy.Profile,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("auth.NewServer: %v", err)
	}

	ts := httptest.NewServer(NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{
		Events:  events,
		Tracker: tracker,
	}))
	t.Cleanup(ts.Close)

	pin, _ := authSrv.PairingSecret()
	pairBody, _ := json.Marshal(map[string]string{
		"pin":         pin,
		"client_name": "Harmony Android Test",
	})
	pairResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil || pairResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/pair failed: err=%v resp=%+v", err, pairResp)
	}
	defer pairResp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(pairResp.Body).Decode(&tok); err != nil || tok.AccessToken == "" {
		t.Fatalf("decode pair response: err=%v tok=%+v", err, tok)
	}
	return ts, events, tok.AccessToken
}

func TestSSEReconnectReplaysMissedEventsViaLastEventID(t *testing.T) {
	ts, events, bearer := setupHardeningHTTPServer(t)

	// 1. Initial connection receives connected + event #1, then disconnects.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel1()
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, ts.URL+"/api/v1/events", nil)
	req1.Header.Set("Authorization", "Bearer "+bearer)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("SSE connect 1: %v", err)
	}
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on SSE connect 1, got %d", resp1.StatusCode)
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		events.PublishActivity("shell_exec", "step-1")
	}()

	var lastID uint64
	sc1 := bufio.NewScanner(resp1.Body)
	for sc1.Scan() {
		line := sc1.Text()
		if strings.HasPrefix(line, "id: ") {
			idVal, pErr := strconv.ParseUint(strings.TrimPrefix(line, "id: "), 10, 64)
			if pErr == nil {
				lastID = idVal
			}
		}
		if strings.Contains(line, `"step-1"`) {
			break
		}
	}
	resp1.Body.Close()
	if lastID == 0 {
		t.Fatalf("expected monotonic SSE id: on first event")
	}

	// 2. While client is disconnected, emit events #2 and #3.
	events.PublishActivity("fs_read", "missed-during-disconnect-2")
	events.PublishPause(true)

	// 3. Reconnect with Last-Event-ID and confirm BOTH missed events replay cleanly.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, ts.URL+"/api/v1/events", nil)
	req2.Header.Set("Authorization", "Bearer "+bearer)
	req2.Header.Set("Last-Event-ID", strconv.FormatUint(lastID, 10))
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("SSE reconnect: %v", err)
	}
	defer resp2.Body.Close()

	var seenMissedActivity, seenMissedPause, seenOldStep1 bool
	sc2 := bufio.NewScanner(resp2.Body)
	for sc2.Scan() {
		line := sc2.Text()
		if strings.Contains(line, `"step-1"`) {
			seenOldStep1 = true
		}
		if strings.Contains(line, `"missed-during-disconnect-2"`) {
			seenMissedActivity = true
		}
		if strings.Contains(line, `"pause_changed"`) {
			seenMissedPause = true
			break
		}
	}
	if seenOldStep1 {
		t.Fatalf("reconnect replayed already-received event step-1")
	}
	if !seenMissedActivity || !seenMissedPause {
		t.Fatalf("expected missed events to replay on Last-Event-ID reconnect: activity=%v pause=%v", seenMissedActivity, seenMissedPause)
	}
}

func TestMCPMalformedJSONRPCAndOversizedBodyRejected(t *testing.T) {
	ts, _, bearer := setupHardeningHTTPServer(t)

	// 1. Malformed JSON-RPC payloads must return 4xx cleanly without panicking.
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "truncated_json", body: `{"jsonrpc":"2.0","id":1,"method":"tools/call"`},
		{name: "empty_body", body: ``},
		{name: "garbage_bytes", body: `not-json-at-all`},
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 || resp.StatusCode >= 500 {
			t.Fatalf("%s: expected 4xx on malformed JSON-RPC, got %d", tc.name, resp.StatusCode)
		}
	}

	// 2. Oversized POST body (> 16 MiB) must be rejected with 413 Request Entity Too Large.
	bigBody := bytes.Repeat([]byte("a"), maxMCPRequestBodyBytes+1024)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewReader(bigBody))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("oversized POST failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 Request Entity Too Large for >16 MiB POST, got %d", resp.StatusCode)
	}
}

func TestDashboardAndSVGSecurityHeaders(t *testing.T) {
	ts, _, _ := setupHardeningHTTPServer(t)

	// 1. /ui serves strict nonce-based CSP with zero inline onclick/oninput handlers.
	uiResp, err := http.Get(ts.URL + "/ui")
	if err != nil {
		t.Fatalf("GET /ui: %v", err)
	}
	var uiBuf bytes.Buffer
	_, _ = uiBuf.ReadFrom(uiResp.Body)
	uiResp.Body.Close()
	uiHTML := uiBuf.String()

	csp := uiResp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("expected strict nonce-based CSP on /ui, got %q", csp)
	}
	if uiResp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		uiResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		uiResp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers on /ui: %+v", uiResp.Header)
	}
	if strings.Contains(uiHTML, "onclick=") || strings.Contains(uiHTML, "oninput=") {
		t.Fatalf("/ui HTML still contains inline event handlers")
	}
	if strings.Contains(uiHTML, "__HARMONY_CSP_NONCE__") || !strings.Contains(uiHTML, `<script nonce="`) {
		t.Fatalf("/ui HTML missing rendered CSP script nonce")
	}

	// 2. /api/qr.svg and /icon.svg serve sandboxed CSP and nosniff.
	for _, ep := range []string{"/api/qr.svg", "/icon.svg"} {
		resp, err := http.Get(ts.URL + ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		resp.Body.Close()
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Fatalf("%s missing sandbox CSP or nosniff: %+v", ep, resp.Header)
		}
	}
}
