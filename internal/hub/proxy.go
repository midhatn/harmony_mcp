package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/policy"
)

// ServeHTTP routes per-server MCP endpoints at /mcp/s/{name} to isolated proxied mcp.Servers.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if m == nil {
		http.NotFound(w, r)
		return
	}
	if m.pol != nil && m.pol.Paused() {
		http.Error(w, policy.ErrPaused.Error(), http.StatusServiceUnavailable)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/mcp/s/")
	name = strings.Trim(name, "/")
	if name == "" || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}

	handler, err := m.serverProxyHandler(r.Context(), name)
	if err != nil {
		if errors.Is(err, policy.ErrPaused) {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, policy.ErrToolDenied) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	handler.ServeHTTP(w, r)
}

func (m *Manager) policyCacheStamp(ms *managedServer) string {
	ms.mu.Lock()
	spawns := ms.spawnCount
	toolCnt := len(ms.tools)
	ms.mu.Unlock()
	profile := ""
	disabled := ""
	if m.pol != nil {
		cfg := m.pol.Config()
		profile = cfg.Profile
		disabled = strings.Join(cfg.DisabledTools, ",")
	}
	return fmt.Sprintf("%s|%s|%d|%d", profile, disabled, spawns, toolCnt)
}

func (m *Manager) serverProxyHandler(ctx context.Context, name string) (http.Handler, error) {
	ms, ok := m.getServer(name)
	if !ok {
		return nil, nil
	}
	if m.pol != nil {
		if err := m.pol.PreCheckTool("hub:" + ms.name); err != nil {
			return nil, err
		}
	}

	stamp := m.policyCacheStamp(ms)
	ms.proxyMu.Lock()
	if ms.proxyHandler != nil && ms.proxyCacheStamp == stamp {
		h := ms.proxyHandler
		ms.proxyMu.Unlock()
		return h, nil
	}
	ms.proxyMu.Unlock()

	toolList, err := m.ListServerTools(ctx, ms.name)
	if err != nil {
		return nil, err
	}

	proxySrv := mcp.NewServer(&mcp.Implementation{
		Name:        "harmony-mcp-hub-" + ms.name,
		Title:       "Harmony Hub · " + ms.name,
		Description: ms.cfg.Description,
		Version:     m.version,
	}, nil)

	for _, downstreamTool := range toolList {
		readOnly := downstreamTool.Annotations != nil && downstreamTool.Annotations.ReadOnlyHint
		if m.pol != nil && !m.pol.ToolAllowed("hub:"+ms.name+":"+downstreamTool.Name, readOnly) {
			continue
		}
		tlCopy := *downstreamTool
		if tlCopy.InputSchema == nil {
			tlCopy.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		tName := tlCopy.Name
		sName := ms.name
		proxySrv.AddTool(&tlCopy, func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			if req != nil && req.Params != nil && len(bytes.TrimSpace(req.Params.Arguments)) > 0 {
				raw := bytes.TrimSpace(req.Params.Arguments)
				if !bytes.Equal(raw, []byte("null")) {
					if err := json.Unmarshal(raw, &args); err != nil {
						return nil, &jsonrpc.Error{
							Code:    jsonrpc.CodeInvalidParams,
							Message: fmt.Sprintf("invalid JSON object arguments for %s/%s: %v", sName, tName, err),
						}
					}
				}
			}
			return m.CallTool(callCtx, sName, tName, args)
		})
	}

	h := mcp.NewStreamableHTTPHandler(
		func(_ *http.Request) *mcp.Server {
			return proxySrv
		},
		&mcp.StreamableHTTPOptions{
			Stateless:                  true,
			DisableLocalhostProtection: true,
		},
	)

	newStamp := m.policyCacheStamp(ms)
	ms.proxyMu.Lock()
	ms.proxyHandler = h
	ms.proxyCacheStamp = newStamp
	ms.proxyMu.Unlock()
	return h, nil
}
