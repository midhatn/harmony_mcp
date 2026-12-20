package hub

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/pkg/tools"
)

type emptyHubInput struct{}

type hubListServersOutput struct {
	Servers []ServerStatus `json:"servers"`
}

type hubSearchToolsInput struct {
	Query  string `json:"query,omitempty" jsonschema:"Keyword query matching tool name, server name, or description (leave empty to list all)"`
	Server string `json:"server,omitempty" jsonschema:"Optional server name filter (from hub_list_servers)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum tools to return (default 12, max 50)"`
}

type hubSearchToolsOutput struct {
	Count int         `json:"count"`
	Tools []ToolMatch `json:"tools"`
}

type hubCallInput struct {
	Server    string         `json:"server" jsonschema:"Target stdio MCP server name (from hub_list_servers)"`
	Tool      string         `json:"tool" jsonschema:"Downstream tool name (from hub_search_tools)"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"Arguments object matching the downstream tool's input_schema"`
}

// RegisterMetaTools registers the compact 3-tool MCP Hub meta-router (~250 prompt tokens total)
// on the primary /mcp server so mobile LLMs can reach any local stdio MCP server without schema bloat.
func RegisterMetaTools(srv *mcp.Server, deps tools.Dependencies, mgr *Manager) {
	if mgr == nil || mgr.ServerCount() == 0 {
		return
	}

	tools.Register(srv, deps, &mcp.Tool{
		Name:        "hub_list_servers",
		Title:       "List Proxied Local MCP Servers",
		Description: "List configured local stdio MCP servers (Git, Playwright, Obsidian, Blender, SQLite, etc.) managed by the embedded Hub.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, _ emptyHubInput) (hubListServersOutput, error) {
		return hubListServersOutput{Servers: mgr.ListServers()}, nil
	})

	tools.Register(srv, deps, &mcp.Tool{
		Name:        "hub_search_tools",
		Title:       "Search Tools in Local MCP Hub",
		Description: "Search tools across local stdio MCP servers by keyword or server name and return compact input schemas ready for hub_call.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in hubSearchToolsInput) (hubSearchToolsOutput, error) {
		matches, err := mgr.SearchTools(ctx, in.Query, in.Server, in.Limit)
		if err != nil {
			return hubSearchToolsOutput{}, err
		}
		return hubSearchToolsOutput{Count: len(matches), Tools: matches}, nil
	})

	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:        "hub_call",
		Title:       "Call Tool on Local MCP Hub Server",
		Description: "Invoke a tool on a configured local stdio MCP server (subject to active policy profile, kill-switch, and audit log).",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(ctx context.Context, in hubCallInput) (*mcp.CallToolResult, error) {
		return mgr.CallTool(ctx, in.Server, in.Tool, in.Arguments)
	})
}
