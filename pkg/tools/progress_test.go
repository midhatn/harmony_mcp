// SPDX-License-Identifier: MIT

package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

func TestClientNameFromContextUTF8AndTrackerCleanup(t *testing.T) {
	longArabic := strings.Repeat("هاتف_هارموني_", 10)
	mw := mcpauth.RequireBearerToken(func(_ context.Context, _ string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		return &mcpauth.TokenInfo{
			Expiration: time.Now().Add(time.Hour),
			Extra:      map[string]any{"client_name": longArabic},
		}, nil
	}, nil)

	var got string
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = ClientNameFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !utf8.ValidString(got) || len([]rune(got)) > 22 {
		t.Fatalf("ClientNameFromContext produced invalid/overlong UTF-8: status=%d got=%q (runes=%d)", rec.Code, got, len([]rune(got)))
	}

	tr := NewExecutionTracker()
	cleaned := false
	tr.RegisterCleanup(func() { cleaned = true })
	_ = tr.Close()
	if !cleaned {
		t.Fatalf("expected ExecutionTracker.Close() to invoke registered cleanup hook")
	}

	if got := EffectiveProgressHeartbeatInterval(0); got != 30*time.Second {
		t.Fatalf("EffectiveProgressHeartbeatInterval(0) = %v, want 30s", got)
	}
	if got := EffectiveProgressHeartbeatInterval(-5 * time.Second); got != 30*time.Second {
		t.Fatalf("EffectiveProgressHeartbeatInterval(-5s) = %v, want 30s", got)
	}
	if got := EffectiveProgressHeartbeatInterval(50 * time.Millisecond); got != 50*time.Millisecond {
		t.Fatalf("EffectiveProgressHeartbeatInterval(50ms) = %v, want 50ms", got)
	}
}
