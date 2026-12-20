package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServeHTTP routes per-server MCP endpoints at /mcp/s/{name} to isolated proxied mcp.Servers.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if m == nil {
		http.NotFound(w, r)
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
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	handler.ServeHTTP(w, r)
}

func (m *Manager) serverProxyHandler(ctx context.Context, name string) (http.Handler, error) {
	ms, ok := m.getServer(name)
	if !ok {
		return nil, nil
	}

	ms.proxyMu.Lock()
	if ms.proxyHandler != nil {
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
			if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
				_ = json.Unmarshal(req.Params.Arguments, &args)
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

	ms.proxyMu.Lock()
	ms.proxyHandler = h
	ms.proxyMu.Unlock()
	return h, nil
}
