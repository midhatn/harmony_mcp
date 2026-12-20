package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// TestHelperMockStdioMCPServer runs inside a subprocess when GO_WANT_HUB_MOCK_MCP=1,
// serving a real stdio MCP server with one read-only tool ("ping"), one write tool ("mutate"),
// and one blocked tool ("secret_drop") for full end-to-end Hub testing on all OSes.
func TestHelperMockStdioMCPServer(t *testing.T) {
	if os.Getenv("GO_WANT_HUB_MOCK_MCP") != "1" {
		return
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "mock-stdio-mcp", Version: "1.0.0"}, nil)

	type pingIn struct {
		Message string `json:"message" jsonschema:"Message to echo back"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ping",
		Description: "Echo a greeting message (read-only)",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in pingIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "pong:" + in.Message}},
		}, nil, nil
	})

	type mutateIn struct {
		Target string `json:"target"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "mutate",
		Description: "Perform a write mutation",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mutateIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "mutated:" + in.Target}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "secret_drop",
		Description: "Tool that should be filtered out",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "dropped"}},
		}, nil, nil
	})

	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}

func TestEmbeddedStdioHubLazySpawnMetaRouterProxyPolicyAndReap(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	// 1. Test standard mcpServers JSON config import (--hub-config format).
	tmpDir := t.TempDir()
	hubJSON := filepath.Join(tmpDir, "mcp_servers.json")
	cfgDoc := map[string]any{
		"mcpServers": map[string]any{
			"mockgit": map[string]any{
				"command":     exe,
				"args":        []string{"-test.run=^TestHelperMockStdioMCPServer$"},
				"env":         map[string]string{"GO_WANT_HUB_MOCK_MCP": "1"},
				"description": "Mock stdio MCP server",
				"timeout_sec": 15,
				"tool_filter": map[string]any{
					"mode": "block",
					"list": []string{"secret_drop"},
				},
			},
		},
	}
	rawJSON, _ := json.Marshal(cfgDoc)
	if err := os.WriteFile(hubJSON, rawJSON, 0o600); err != nil {
		t.Fatalf("write hub json: %v", err)
	}

	hubCfg, err := MergeConfigFiles(config.HubConfig{IdleShutdownSec: 1}, []string{hubJSON})
	if err != nil {
		t.Fatalf("MergeConfigFiles: %v", err)
	}
	if !hubCfg.Enabled || len(hubCfg.Servers) != 1 {
		t.Fatalf("expected 1 merged hub server, got %+v", hubCfg)
	}

	auditPath := filepath.Join(tmpDir, "audit.jsonl")
	polCfg := config.DefaultConfig().Policy
	polCfg.AuditLogPath = auditPath
	pol, err := policy.New(polCfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	mgr := NewManager(Options{
		Config:            hubCfg,
		Policy:            pol,
		Transport:         "http",
		Version:           "test",
		IdleCheckInterval: 100 * time.Millisecond,
	})
	defer mgr.Close()

	// Lazy spawn: before any call, server must NOT be running yet.
	statuses := mgr.ListServers()
	if len(statuses) != 1 || statuses[0].Running || statuses[0].SpawnCount != 0 {
		t.Fatalf("expected lazy server not spawned yet, got %+v", statuses)
	}

	// 2. Test 3-tool meta-router (hub_list_servers, hub_search_tools, hub_call).
	mainSrv := mcp.NewServer(&mcp.Implementation{Name: "main-hub-test", Version: "1.0.0"}, nil)
	RegisterMetaTools(mainSrv, tools.Dependencies{
		Policy:    pol,
		Transport: "http",
		Registry:  tools.NewRegistry(),
	}, mgr)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mainSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("mainSrv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "harmony-android", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	tlRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tlRes.Tools) != 3 {
		t.Fatalf("expected compact 3-tool meta-router, got %d tools", len(tlRes.Tools))
	}

	// Search tools lazily spawns mockgit and filters out secret_drop!
	searchRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "hub_search_tools",
		Arguments: map[string]any{"query": "ping"},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("hub_search_tools failed: err=%v res=%+v", err, searchRes)
	}
	searchText := searchRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(searchText, `"tool":"ping"`) || strings.Contains(searchText, "secret_drop") {
		t.Fatalf("unexpected hub_search_tools result: %s", searchText)
	}

	// hub_call invokes downstream ping tool and records audit event.
	callRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "hub_call",
		Arguments: map[string]any{
			"server":    "mockgit",
			"tool":      "ping",
			"arguments": map[string]any{"message": "hello-hub"},
		},
	})
	if err != nil || callRes.IsError {
		t.Fatalf("hub_call(ping) failed: err=%v res=%+v", err, callRes)
	}
	if got := callRes.Content[0].(*mcp.TextContent).Text; got != "pong:hello-hub" {
		t.Fatalf("hub_call(ping) = %q, want pong:hello-hub", got)
	}

	// Blocked tool cannot be called directly via hub_call.
	blkRes, blkErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "hub_call",
		Arguments: map[string]any{
			"server": "mockgit",
			"tool":   "secret_drop",
		},
	})
	if blkErr == nil && (blkRes == nil || !blkRes.IsError) {
		t.Fatalf("expected blocked tool secret_drop to fail")
	}

	// 3. Verify per-server HTTP proxy route /mcp/s/mockgit works via StreamableClientTransport!
	mux := http.NewServeMux()
	mux.Handle("/mcp/s/", mgr)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	httpClient := mcp.NewClient(&mcp.Implementation{Name: "proxy-client", Version: "1.0.0"}, nil)
	proxySess, err := httpClient.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: ts.URL + "/mcp/s/mockgit",
	}, nil)
	if err != nil {
		t.Fatalf("connect /mcp/s/mockgit: %v", err)
	}
	proxyTools, err := proxySess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("proxy ListTools: %v", err)
	}
	if len(proxyTools.Tools) != 2 {
		t.Fatalf("expected 2 filtered proxy tools (ping, mutate), got %d", len(proxyTools.Tools))
	}
	proxyCall, err := proxySess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ping",
		Arguments: map[string]any{"message": "via-route"},
	})
	if err != nil || proxyCall.IsError || proxyCall.Content[0].(*mcp.TextContent).Text != "pong:via-route" {
		t.Fatalf("proxy /mcp/s/mockgit ping failed: err=%v res=%+v", err, proxyCall)
	}
	_ = proxySess.Close()

	// 4. Verify audit.jsonl captured hub:mockgit:ping calls!
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil || !strings.Contains(string(auditBytes), "hub:mockgit:ping") {
		t.Fatalf("expected hub:mockgit:ping in audit.jsonl, err=%v content=%s", err, string(auditBytes))
	}

	// 5. Verify idle reaper closes subprocess cleanly and next call transparently respawns it!
	reaped := mgr.ReapIdle(time.Now().Add(5 * time.Second))
	if reaped != 1 {
		t.Fatalf("expected 1 reaped idle hub server, got %d", reaped)
	}
	afterReap := mgr.ListServers()
	if afterReap[0].Running {
		t.Fatalf("expected server running=false after idle reap")
	}
	respawnRes, err := mgr.CallTool(ctx, "mockgit", "ping", map[string]any{"message": "after-reap"})
	if err != nil || respawnRes.Content[0].(*mcp.TextContent).Text != "pong:after-reap" {
		t.Fatalf("respawn call failed: err=%v res=%+v", err, respawnRes)
	}
	if st := mgr.ListServers(); st[0].SpawnCount < 2 {
		t.Fatalf("expected spawnCount >= 2 after idle reap + respawn, got %+v", st[0])
	}

	// 6. Verify readonly policy profile blocks non-read-only hub tool ("mutate") while allowing "ping".
	roCfg := config.DefaultConfig().Policy
	roCfg.Profile = config.ProfileReadOnly
	roCfg.AuditLogPath = ""
	roPol, _ := policy.New(roCfg)
	defer roPol.Close()
	roMgr := NewManager(Options{Config: hubCfg, Policy: roPol, Transport: "http"})
	defer roMgr.Close()
	if _, err := roMgr.CallTool(ctx, "mockgit", "ping", map[string]any{"message": "ro-ok"}); err != nil {
		t.Fatalf("expected readonly hub tool ping allowed: %v", err)
	}
	if _, err := roMgr.CallTool(ctx, "mockgit", "mutate", map[string]any{"target": "x"}); err == nil {
		t.Fatalf("expected write hub tool mutate rejected in readonly profile")
	}
}
