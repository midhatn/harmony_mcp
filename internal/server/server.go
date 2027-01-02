package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/auth"
	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/hub"
	"github.com/midhatn/harmony_mcp/internal/lan"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
	"github.com/midhatn/harmony_mcp/pkg/tools/fs"
	"github.com/midhatn/harmony_mcp/pkg/tools/gui"
	"github.com/midhatn/harmony_mcp/pkg/tools/office"
	"github.com/midhatn/harmony_mcp/pkg/tools/quran"
	"github.com/midhatn/harmony_mcp/pkg/tools/shell"
	"github.com/midhatn/harmony_mcp/pkg/tools/system"
	"github.com/midhatn/harmony_mcp/pkg/tools/window"
)

// Version is overridden at build time via -ldflags.
var Version = "1.2.1-dev"

// HTTPOptions configures LAN/Tailnet host allowlisting, QR pairing metadata, Control SSE, and embedded Hub routes.
type HTTPOptions struct {
	AllowLAN        bool
	AllowTailnet    bool
	Stateful        bool
	StreamKeepAlive time.Duration
	LANURL          string
	TailscaleURL    string
	TLSFingerprint  string
	TLSCertSHA256   string
	Handle          string
	Headless        bool
	Hub             *hub.Manager
	Events          *EventBroker
	Tracker         *tools.ExecutionTracker
	OnCancelAll     func()
}

// NewMCPServer constructs the MCP server and registers all tool packs, resources, prompts, tasks, and optional Hub meta-router.
func NewMCPServer(deps tools.Dependencies, hubMgr ...*hub.Manager) *mcp.Server {
	if deps.Registry == nil {
		deps.Registry = tools.NewRegistry()
	}
	if deps.Tracker == nil {
		deps.Tracker = tools.NewExecutionTracker()
	}
	desc := "Zero-cloud Harmony MCP server for shell, files, native OOXML Office documents (.docx/.xlsx/.pptx), 100%-offline zero-corruption Quran verification tools, mobile-VLM screen vision (Set-of-Mark + dHash dedup + lossless WebP), UI automation, mouse/keyboard, window management, and embedded stdio MCP Hub."
	if deps.Headless {
		desc = "Headless Harmony MCP server for shell, interactive terminals, process management, filesystem & Office document operations, 100%-offline zero-corruption Quran verification tools, system info, and embedded stdio MCP Hub."
	}

	srv := mcp.NewServer(&mcp.Implementation{
		Name:        "harmony-mcp",
		Title:       "Harmony MCP",
		Description: desc,
		Version:     Version,
		WebsiteURL:  "https://github.com/midhatn/harmony_mcp",
		Icons:       serverIcons(deps.PublicURL),
	}, &mcp.ServerOptions{
		Instructions: "Harmony MCP host server. Provides shell execution & interactive sessions (with live progress and Job Object cleanup), process management, filesystem read/write/edit/search/manage, native Office document tools (office_inspect, office_read, office_create, office_edit for .docx/.xlsx/.pptx), 100%-offline Quran verification tools (quran_grounding_rules, quran_lookup_ayah, quran_verify_quote, quran_search_offline, quran_metadata — call quran_grounding_rules first and NEVER quote Quranic Arabic from memory), batch_read/batch turn-collapsing meta-tools, MCP resources (harmony://system/info, harmony://clipboard, harmony://windows), prompts (inspect_screen, summarize_workspace), cancellable tasks (tasks/get, tasks/cancel, tasks/list), and optional embedded stdio MCP Hub. On desktop hosts also provides mobile-VLM screen_capture (format=webp|png|jpeg, target_tokens, som=true, skip_if_unchanged=true, zoom_som_id), ui_inspect (format=compact), ui_click (som_id), mouse/keyboard input, gui_batch (som_click), window/app management, clipboard, notifications, and media control.",
		Capabilities: &mcp.ServerCapabilities{
			Experimental: map[string]any{
				"tasks": map[string]any{
					"get":    true,
					"cancel": true,
					"list":   true,
				},
			},
		},
		SetCacheable: func(_ context.Context, req mcp.Request, c *mcp.Cacheable) {
			switch req.(type) {
			case *mcp.ListToolsRequest, *mcp.ListResourcesRequest, *mcp.ListResourceTemplatesRequest, *mcp.ListPromptsRequest:
				c.TTLMs = 300000
				c.CacheScope = "private"
			}
		},
	})

	tools.RegisterBatch(srv, deps)
	shell.Register(srv, deps)
	fs.Register(srv, deps)
	office.Register(srv, deps)
	quran.Register(srv, deps)
	if !deps.Headless {
		gui.Register(srv, deps)
		window.Register(srv, deps)
	}
	system.Register(srv, deps)
	registerHarmonyPrimitives(srv, deps)
	if len(hubMgr) > 0 && hubMgr[0] != nil {
		hub.RegisterMetaTools(srv, deps, hubMgr[0])
	}
	return srv
}

// RunStdio serves the MCP protocol over stdin/stdout for local clients (Gemini CLI, Claude Desktop, Cursor, Antigravity).
func RunStdio(ctx context.Context, srv *mcp.Server) error {
	return srv.Run(ctx, &mcp.StdioTransport{})
}

// NewHTTPHandler builds the HTTP router with default fail-closed localhost host allowlist.
func NewHTTPHandler(mcpSrv *mcp.Server, authSrv *auth.Server, pol *policy.Engine) http.Handler {
	return NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{})
}

// NewHTTPHandlerWithOptions builds the full HTTP router combining OAuth 2.1 + /oauth/pair,
// Streamable HTTP /mcp, per-server Hub routes /mcp/s/{name}, Bearer Control SSE + control API, and loopback /ui.
func NewHTTPHandlerWithOptions(mcpSrv *mcp.Server, authSrv *auth.Server, pol *policy.Engine, opts HTTPOptions) http.Handler {
	mux := http.NewServeMux()
	if opts.Events == nil {
		opts.Events = NewEventBroker()
	}

	// 1. OAuth 2.1 + RFC 9728 / RFC 8414 discovery + POST /oauth/pair (with strict Host allowlist).
	hostGuard := func(next http.Handler) http.Handler {
		return allowedHostMiddleware(authSrv, opts, next)
	}
	authSrv.RegisterRoutesWithMiddleware(mux, hostGuard)

	// Per-router random CSRF token and CSP script nonce for local loopback /ui admin routes.
	csrfToken := generateDashboardCSRFToken()
	cspNonce := generateDashboardCSRFToken()[:32]
	dashboardCSP := fmt.Sprintf("default-src 'self'; script-src 'nonce-%s'; style-src 'unsafe-inline'; img-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'", cspNonce)
	renderedDashboardHTML := strings.NewReplacer(
		"__HARMONY_CSRF_TOKEN__", csrfToken,
		"__HARMONY_CSP_NONCE__", cspNonce,
	).Replace(localDashboardHTML)

	// 2. Streamable HTTP MCP endpoint protected by OAuth 2.1 Bearer verification + strict Host allowlist.
	streamOpts := &mcp.StreamableHTTPOptions{
		Stateless:                  !opts.Stateful,
		DisableLocalhostProtection: true,
	}
	if opts.StreamKeepAlive != 0 {
		streamOpts.StreamKeepAlive = opts.StreamKeepAlive
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(_ *http.Request) *mcp.Server {
			return mcpSrv
		},
		streamOpts,
	)
	mux.Handle("/mcp", allowedHostMiddleware(authSrv, opts, authSrv.RequireBearerMiddleware(maxPostBodyMiddleware(maxMCPRequestBodyBytes, mcpHandler))))

	// 3. Per-server embedded stdio MCP Hub routes (/mcp/s/{name}), Bearer + Host protected.
	if opts.Hub != nil {
		mux.Handle("/mcp/s/", allowedHostMiddleware(authSrv, opts, authSrv.RequireBearerMiddleware(maxPostBodyMiddleware(maxMCPRequestBodyBytes, opts.Hub))))
	}

	// 4. Bearer-authenticated Control SSE + remote kill-switch / cancel_all + Hub server listing.
	mux.Handle("/api/v1/events", allowedHostMiddleware(authSrv, opts, authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opts.Events.ServeSSE(w, r, pol, opts.Tracker)
	}))))

	mux.Handle("/api/v1/control", allowedHostMiddleware(authSrv, opts, authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if pol != nil && pol.Profile() == config.ProfileReadOnly {
			http.Error(w, "forbidden: control actions are disabled in readonly profile", http.StatusForbidden)
			return
		}
		var req struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		action := strings.ToLower(strings.TrimSpace(req.Action))
		w.Header().Set("Content-Type", "application/json")
		switch action {
		case "cancel_all":
			cancelled := opts.Tracker.CancelAll()
			if opts.OnCancelAll != nil {
				opts.OnCancelAll()
			}
			opts.Events.PublishCancelledAll(cancelled)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":         "ok",
				"action":         "cancel_all",
				"cancelled_jobs": cancelled,
			})
		case "pause":
			pol.SetPaused(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"action": "pause",
				"paused": pol.Paused(),
			})
		case "resume":
			// Remote Bearer clients must NEVER be able to disarm the host Emergency Kill-Switch.
			http.Error(w, "forbidden: remote clients cannot disarm the host kill-switch; resume from the local dashboard or system tray", http.StatusForbidden)
			return
		default:
			http.Error(w, "unsupported action: must be cancel_all or pause", http.StatusBadRequest)
		}
	}))))

	mux.Handle("/api/v1/hub/servers", allowedHostMiddleware(authSrv, opts, authSrv.RequireBearerMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var servers []hub.ServerStatus
		if opts.Hub != nil {
			servers = opts.Hub.ListServers()
		}
		if servers == nil {
			servers = []hub.ServerStatus{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": servers})
	}))))

	// 5. Health check and icon/favicon routes.
	registerIconRoutes(mux)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"name":     "harmony-mcp",
			"version":  Version,
			"paused":   pol.Paused(),
			"headless": opts.Headless,
		})
	})

	// 6. Local-only admin dashboard, live QR SVG, and control APIs (strictly blocked outside loopback).
	mux.Handle("/ui", loopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", dashboardCSP)
		_, _ = w.Write([]byte(renderedDashboardHTML))
	})))

	mux.Handle("/api/qr.svg", loopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri := pairURIFromOptions(r, authSrv, opts)
		svg, err := lan.RenderSVGQR(uri)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		_, _ = w.Write([]byte(svg))
	})))

	mux.Handle("/api/status", loopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		pin, isPass := authSrv.PairingSecret()
		if isPass {
			pin = "(custom passphrase configured)"
		}
		clientsCount, accessCount, refreshCount := authSrv.Store().Stats()
		var hubServers []hub.ServerStatus
		if opts.Hub != nil {
			hubServers = opts.Hub.ListServers()
		}
		primaryURL := primaryEndpointURL(r, authSrv, opts)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":         Version,
			"handle":          opts.Handle,
			"headless":        opts.Headless,
			"profile":         pol.Profile(),
			"paused":          pol.Paused(),
			"active_jobs":     opts.Tracker.ActiveCount(),
			"public_url":      authSrv.PublicURL(),
			"lan_url":         opts.LANURL,
			"tailscale_url":   opts.TailscaleURL,
			"tls_fingerprint": opts.TLSFingerprint,
			"tls_cert_sha256": opts.TLSCertSHA256,
			"mcp_url":         mcpURLFromPublic(primaryURL),
			"pair_uri":        pairURIFromOptions(r, authSrv, opts),
			"pairing_pin":     pin,
			"clients":         authSrv.Store().ListClients(),
			"clients_count":   clientsCount,
			"access_tokens":   accessCount,
			"refresh_tokens":  refreshCount,
			"hub_servers":     hubServers,
			"recent_audit":    pol.RecentAudit(50),
		})
	})))

	mux.Handle("/api/pause", localDashboardWriteGuard(csrfToken, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Paused bool `json:"paused"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		pol.SetPaused(req.Paused)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"paused": pol.Paused()})
	})))

	mux.Handle("/api/cancel", localDashboardWriteGuard(csrfToken, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cancelled := opts.Tracker.CancelAll()
		if opts.OnCancelAll != nil {
			opts.OnCancelAll()
		}
		opts.Events.PublishCancelledAll(cancelled)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"cancelled_jobs": cancelled})
	})))

	mux.Handle("/api/revoke", localDashboardWriteGuard(csrfToken, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := authSrv.Store().RevokeAll(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "revoked"})
	})))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if isDirectLoopback(r) {
			http.Redirect(w, r, "/ui", http.StatusFound)
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; frame-ancestors 'none'")
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><title>Harmony MCP</title><link rel="icon" type="image/png" href="/icon.png"><link rel="icon" type="image/svg+xml" href="/icon.svg"><link rel="apple-touch-icon" href="/icon.png"></head><body>Harmony MCP (%s)</body></html>`, Version)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":    "harmony-mcp",
			"version": Version,
			"mcp":     "/mcp",
		})
	})

	return withRequestLog(mux)
}

func primaryEndpointURL(r *http.Request, authSrv *auth.Server, opts HTTPOptions) string {
	if opts.LANURL != "" {
		return opts.LANURL
	}
	if opts.TailscaleURL != "" {
		return opts.TailscaleURL
	}
	if pub := authSrv.PublicURL(); pub != "" {
		return pub
	}
	if r != nil {
		return authSrv.BaseURL(r)
	}
	return ""
}

func pairURIFromOptions(r *http.Request, authSrv *auth.Server, opts HTTPOptions) string {
	pin, isPass := authSrv.PairingSecret()
	if isPass {
		pin = "" // Never embed user's static passphrase inside a QR code automatically.
	}
	host, _ := os.Hostname()
	return lan.BuildPairURI(lan.PairURIParams{
		URL:          primaryEndpointURL(r, authSrv, opts),
		PIN:          pin,
		Fingerprint:  opts.TLSFingerprint,
		CertSHA256:   opts.TLSCertSHA256,
		Handle:       opts.Handle,
		TailscaleURL: opts.TailscaleURL,
		Name:         host,
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func withRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip noisy local dashboard polling logs.
		if r.URL.Path == "/api/status" || r.URL.Path == "/healthz" || r.URL.Path == "/api/qr.svg" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		fmt.Fprintf(os.Stderr, "[%s] %s %s -> %d (%s)\n",
			time.Now().Format("15:04:05"),
			r.Method,
			r.URL.Path,
			rec.status,
			time.Since(start).Round(time.Millisecond),
		)
	})
}

func mcpURLFromPublic(pub string) string {
	if pub == "" {
		return ""
	}
	return strings.TrimRight(pub, "/") + "/mcp"
}

const maxMCPRequestBodyBytes = 16 * 1024 * 1024 // 16 MiB cap on JSON-RPC POST bodies

// maxPostBodyMiddleware bounds JSON-RPC POST request bodies to prevent memory exhaustion
// from oversized or malformed payloads while leaving GET SSE streams untouched.
func maxPostBodyMiddleware(limit int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			if r.ContentLength > limit {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// allowedHostMiddleware prevents DNS rebinding while permitting loopback, the configured public
// tunnel hostname, and (when enabled) private RFC1918/CGNAT LAN IPs, *.local, and *.ts.net hosts.
func allowedHostMiddleware(authSrv *auth.Server, opts HTTPOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqHost := r.Host
		if h, _, err := net.SplitHostPort(reqHost); err == nil {
			reqHost = h
		}
		var pubHost string
		if pub := authSrv.PublicURL(); pub != "" {
			if u, err := url.Parse(pub); err == nil {
				pubHost = u.Hostname()
			}
		}
		if !lan.IsAllowedHost(reqHost, pubHost, opts.AllowLAN, opts.AllowTailnet) {
			http.Error(w, "forbidden: invalid Host header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackOnly ensures admin endpoints can NEVER be accessed via tunnels or remote LAN hosts.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isDirectLoopback(r) {
			http.Error(w, "forbidden: local dashboard is only accessible directly on 127.0.0.1", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func generateDashboardCSRFToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// localDashboardWriteGuard protects state-changing local dashboard admin routes
// (/api/pause, /api/cancel, /api/revoke) against cross-origin browser CSRF.
func localDashboardWriteGuard(csrfToken string, requireJSON bool, next http.Handler) http.Handler {
	return loopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
			http.Error(w, "forbidden: cross-site request blocked", http.StatusForbidden)
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !isSameLoopbackOrigin(origin, r) {
				http.Error(w, "forbidden: cross-origin request blocked", http.StatusForbidden)
				return
			}
		}
		if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
			if !isSameLoopbackOrigin(ref, r) {
				http.Error(w, "forbidden: cross-origin referer blocked", http.StatusForbidden)
				return
			}
		}
		tok := strings.TrimSpace(r.Header.Get("X-Harmony-Dashboard-Token"))
		if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(csrfToken)) != 1 {
			http.Error(w, "forbidden: missing or invalid dashboard CSRF token", http.StatusForbidden)
			return
		}
		if requireJSON {
			ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
			if !strings.HasPrefix(ct, "application/json") {
				http.Error(w, "forbidden: Content-Type must be application/json", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	}))
}

func isSameLoopbackOrigin(rawURL string, r *http.Request) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	wantScheme := "http"
	if r.TLS != nil {
		wantScheme = "https"
	}
	if !strings.EqualFold(u.Scheme, wantScheme) {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func isDirectLoopback(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("X-Real-IP") != "" ||
		r.Header.Get("Forwarded") != "" ||
		r.Header.Get("CF-Connecting-IP") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	reqHost := r.Host
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	reqHost = strings.ToLower(strings.Trim(reqHost, "[]"))
	return reqHost == "127.0.0.1" || reqHost == "localhost" || reqHost == "::1"
}

const localDashboardHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="harmony-csrf" content="__HARMONY_CSRF_TOKEN__">
<title>Harmony MCP</title>
<style>
  :root {
    --bg: #ffffff;
    --fg: #111111;
    --muted: #666666;
    --line: #e5e5e5;
    --ok: #15803d;
    --err: #b91c1c;
    --sans: "Segoe UI", -apple-system, BlinkMacSystemFont, Arial, sans-serif;
    --mono: "Cascadia Mono", Consolas, ui-monospace, Menlo, monospace;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --bg: #111111;
      --fg: #eeeeee;
      --muted: #888888;
      --line: #262626;
      --ok: #4ade80;
      --err: #f87171;
    }
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    background: var(--bg);
    color: var(--fg);
    font-family: var(--sans);
    font-size: 13.5px;
    line-height: 1.5;
  }
  main {
    max-width: 820px;
    margin: 36px auto;
    padding: 0 20px;
  }
  header {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 16px;
    padding-bottom: 12px;
    border-bottom: 1px solid var(--line);
  }
  h1 {
    margin: 0;
    font-size: 15px;
    font-weight: 600;
    font-family: var(--mono);
  }
  .status { font-family: var(--mono); font-size: 12px; color: var(--ok); margin-left: 10px; }
  .status.paused { color: var(--err); }
  .actions { display: flex; gap: 14px; }
  button {
    padding: 0;
    border: none;
    background: none;
    color: var(--fg);
    font-family: var(--mono);
    font-size: 12px;
    cursor: pointer;
    text-decoration: underline;
    text-underline-offset: 3px;
  }
  button:hover { opacity: 0.7; }
  button.danger { color: var(--err); }

  .top-grid {
    display: flex;
    gap: 24px;
    align-items: flex-start;
    margin: 18px 0 24px;
    flex-wrap: wrap;
  }
  .qr-box {
    flex: 0 0 180px;
    text-align: center;
  }
  .qr-box img {
    width: 180px;
    height: 180px;
    border: 1px solid var(--line);
    border-radius: 8px;
    background: #fff;
    display: block;
  }
  .qr-cap { font-size: 11px; color: var(--muted); font-family: var(--mono); margin-top: 6px; }
  dl {
    flex: 1 1 380px;
    margin: 0;
    display: grid;
    grid-template-columns: 115px 1fr;
    row-gap: 8px;
    column-gap: 14px;
    font-size: 13px;
  }
  dt { color: var(--muted); }
  dd {
    margin: 0;
    font-family: var(--mono);
    display: flex;
    align-items: baseline;
    gap: 10px;
    min-width: 0;
    word-break: break-all;
  }
  .copy { color: var(--muted); font-size: 11.5px; flex-shrink: 0; }

  .log-bar {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    padding-bottom: 8px;
    border-bottom: 1px solid var(--line);
    margin-bottom: 4px;
  }
  .log-bar span { font-size: 12px; color: var(--muted); font-family: var(--mono); }
  input {
    border: none;
    border-bottom: 1px solid var(--line);
    background: transparent;
    color: var(--fg);
    font-family: var(--mono);
    font-size: 12px;
    padding: 2px 0;
    width: 180px;
    outline: none;
  }
  input:focus { border-bottom-color: var(--fg); }

  table { width: 100%; border-collapse: collapse; font-family: var(--mono); font-size: 12px; }
  td {
    padding: 7px 8px 7px 0;
    border-bottom: 1px solid var(--line);
    vertical-align: top;
  }
  tr:last-child td { border-bottom: none; }
  .t { color: var(--muted); white-space: nowrap; width: 70px; }
  .s-ok { color: var(--ok); white-space: nowrap; width: 38px; }
  .s-err { color: var(--err); white-space: nowrap; width: 38px; }
  .n { white-space: nowrap; width: 160px; }
  .d { color: var(--muted); text-align: right; white-space: nowrap; width: 62px; padding-right: 12px; }
  .a { color: var(--muted); word-break: break-word; }
  .a.err { color: var(--err); }
  .empty { padding: 20px 0; color: var(--muted); font-family: var(--mono); font-size: 12px; }
</style>
</head>
<body>
<main>
  <header>
    <div>
      <h1 style="display:inline">harmony-mcp</h1>
      <span id="handleTag" class="status" style="color:var(--muted)">@pc</span>
      <span id="status" class="status">running</span>
    </div>
    <div class="actions">
      <button id="pauseBtn" type="button">pause</button>
      <button id="cancelBtn" class="danger" type="button">stop jobs</button>
      <button id="revokeBtn" class="danger" type="button">revoke</button>
    </div>
  </header>

  <div class="top-grid">
    <div class="qr-box">
      <img id="qrImg" src="/api/qr.svg" alt="Harmony Pairing QR">
      <div class="qr-cap">scan in Harmony Android</div>
    </div>
    <dl>
      <dt>endpoint</dt>
      <dd><span id="mcpUrl">-</span><button class="copy" id="cUrl" type="button">copy</button></dd>
      <dt>pairing pin</dt>
      <dd><span id="pin">-</span><button class="copy" id="cPin" type="button">copy</button></dd>
      <dt>pair uri</dt>
      <dd><span id="pairUri">-</span><button class="copy" id="cUri" type="button">copy</button></dd>
      <dt>tls fp</dt>
      <dd id="fp">-</dd>
      <dt>hub servers</dt>
      <dd id="hubInfo">none</dd>
      <dt>session</dt>
      <dd id="meta">-</dd>
    </dl>
  </div>

  <div class="log-bar">
    <span id="logLabel">activity (0)</span>
    <input id="q" type="search" placeholder="filter...">
  </div>
  <table>
    <tbody id="auditBody">
      <tr><td class="empty">no tool calls yet</td></tr>
    </tbody>
  </table>
</main>
<script nonce="__HARMONY_CSP_NONCE__">
let paused = false;
let rows = [];
let lastPairUri = '';
const esc = s => String(s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

async function copyEl(id, btnId) {
  const v = document.getElementById(id).textContent.trim();
  if (!v || v === '-') return;
  try {
    await navigator.clipboard.writeText(v);
    const b = document.getElementById(btnId);
    b.textContent = 'copied';
    setTimeout(() => b.textContent = 'copy', 1000);
  } catch (e) {}
}

function renderAudit() {
  const q = (document.getElementById('q').value || '').trim().toLowerCase();
  const list = q ? rows.filter(e =>
    (e.tool || '').toLowerCase().includes(q) ||
    (e.args || '').toLowerCase().includes(q) ||
    (e.error || '').toLowerCase().includes(q)
  ) : rows;
  document.getElementById('logLabel').textContent = 'activity (' + list.length + ')';
  const tb = document.getElementById('auditBody');
  if (!list.length) {
    tb.innerHTML = '<tr><td class="empty">' + (q ? 'no matches' : 'no tool calls yet') + '</td></tr>';
    return;
  }
  tb.innerHTML = list.map(e => {
    const t = new Date(e.ts).toLocaleTimeString([], { hour12: false });
    const sc = e.ok ? 's-ok' : 's-err';
    const st = e.ok ? 'ok' : 'err';
    const detail = e.error ? esc(e.error) : esc(e.args || '');
    return '<tr>' +
      '<td class="t">' + esc(t) + '</td>' +
      '<td class="' + sc + '">' + st + '</td>' +
      '<td class="n">' + esc(e.tool) + '</td>' +
      '<td class="d">' + e.duration_ms + 'ms</td>' +
      '<td class="a' + (e.error ? ' err' : '') + '">' + detail + '</td>' +
    '</tr>';
  }).join('');
}

async function refresh() {
  try {
    const d = await (await fetch('/api/status')).json();
    paused = !!d.paused;
    document.getElementById('handleTag').textContent = '@' + (d.handle || 'pc') + (d.headless ? ' (headless)' : '');
    const st = document.getElementById('status');
    st.textContent = paused ? 'paused' : 'running';
    st.className = 'status' + (paused ? ' paused' : '');
    document.getElementById('pauseBtn').textContent = paused ? 'resume' : 'pause';
    document.getElementById('mcpUrl').textContent = d.mcp_url || 'localhost only';
    document.getElementById('pin').textContent = d.pairing_pin || '-';
    document.getElementById('pairUri').textContent = d.pair_uri || '-';
    document.getElementById('fp').textContent = d.tls_fingerprint || '(none / tunnel TLS)';
    const hubs = d.hub_servers || [];
    document.getElementById('hubInfo').textContent = hubs.length
      ? hubs.map(h => h.name + (h.running ? ' (on)' : ' (lazy)')).join(', ')
      : 'none';
    document.getElementById('meta').textContent =
      (d.profile || '-') + '  /  ' + (d.clients_count || 0) + ' clients  /  ' + (d.access_tokens || 0) + ' tokens  /  ' + (d.active_jobs || 0) + ' active jobs';
    if (d.pair_uri && d.pair_uri !== lastPairUri) {
      lastPairUri = d.pair_uri;
      document.getElementById('qrImg').src = '/api/qr.svg?t=' + Date.now();
    }
    rows = (d.recent_audit || []).slice().reverse();
    renderAudit();
  } catch (e) {}
}

const csrfToken = (document.querySelector('meta[name="harmony-csrf"]') || {}).content || '';

async function togglePause() {
  await fetch('/api/pause', { method: 'POST', headers: {'Content-Type':'application/json', 'X-Harmony-Dashboard-Token': csrfToken}, body: JSON.stringify({ paused: !paused }) });
  refresh();
}
async function cancelAll() {
  await fetch('/api/cancel', { method: 'POST', headers: {'X-Harmony-Dashboard-Token': csrfToken} });
  refresh();
}
async function revokeAll() {
  if (!confirm('Revoke all paired clients and tokens?')) return;
  await fetch('/api/revoke', { method: 'POST', headers: {'X-Harmony-Dashboard-Token': csrfToken} });
  refresh();
}
document.getElementById('pauseBtn').addEventListener('click', togglePause);
document.getElementById('cancelBtn').addEventListener('click', cancelAll);
document.getElementById('revokeBtn').addEventListener('click', revokeAll);
document.getElementById('cUrl').addEventListener('click', () => copyEl('mcpUrl', 'cUrl'));
document.getElementById('cPin').addEventListener('click', () => copyEl('pin', 'cPin'));
document.getElementById('cUri').addEventListener('click', () => copyEl('pairUri', 'cUri'));
document.getElementById('q').addEventListener('input', renderAudit);
refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>`
