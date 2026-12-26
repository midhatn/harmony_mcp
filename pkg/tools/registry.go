package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
)

// Dependencies bundles shared runtime services injected into every tool pack.
type Dependencies struct {
	Policy                    *policy.Engine
	Platform                  platform.Platform
	Transport                 string        // "http" or "stdio"
	PublicURL                 string        // optional external HTTPS base URL (used for icon URLs)
	QuranDBPath               string        // optional local offline canonical Quran corpus (Tanzil UTF-8/XML or HQUR v1 .q4qr)
	Headless                  bool          // when true, desktop GUI/window tools are hidden
	ProgressHeartbeatInterval time.Duration // optional interval for long-running shell notifications/progress heartbeats (default 30s)
	Tracker                   *ExecutionTracker
	OnActivity                func(toolName, label string)
	Registry                  *Registry // populated by Register, used by the batch tool
}

// ToolInvoker executes a registered tool with decoded JSON-style arguments.
type ToolInvoker func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error)

type registeredTool struct {
	invoker  ToolInvoker
	readOnly bool
}

// Registry maps tool names to their policy-wrapped invokers so meta-tools can dispatch calls.
type Registry struct {
	mu       sync.RWMutex
	invokers map[string]registeredTool
}

// NewRegistry creates an empty tool registry.
func NewRegistry() *Registry {
	return &Registry{invokers: make(map[string]registeredTool)}
}

func (r *Registry) add(name string, readOnly bool, inv ToolInvoker) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.invokers[name] = registeredTool{invoker: inv, readOnly: readOnly}
	r.mu.Unlock()
}

// invoke runs a registered tool by name. found is false when the tool is not registered
// (unknown name or hidden by the active policy profile). When readOnlyOnly is true,
// non-read-only tools are rejected before execution.
func (r *Registry) invoke(ctx context.Context, name string, args map[string]any, readOnlyOnly bool) (res *mcp.CallToolResult, found bool, err error) {
	if r == nil {
		return nil, false, nil
	}
	r.mu.RLock()
	entry, ok := r.invokers[name]
	r.mu.RUnlock()
	if !ok {
		return nil, false, nil
	}
	if readOnlyOnly && !entry.readOnly {
		return nil, true, fmt.Errorf("tool %q is not read-only; use batch for write or exec tools", name)
	}
	res, err = entry.invoker(ctx, args)
	return res, true, err
}

// IsGUITool reports whether a tool performs active screen/GUI computer use.
func IsGUITool(name string) bool {
	switch name {
	case "screen_capture", "mouse_action", "keyboard_action", "gui_batch",
		"ui_inspect", "ui_click", "window_manage", "app_launch":
		return true
	default:
		return false
	}
}

func activityLabel(ctx context.Context, tool *mcp.Tool) string {
	client := ClientNameFromContext(ctx)
	var verb string
	switch tool.Name {
	case "screen_capture":
		verb = "Viewing screen"
	case "screen_info":
		verb = "Checking displays"
	case "mouse_action":
		verb = "Moving mouse"
	case "keyboard_action":
		verb = "Typing / key input"
	case "gui_batch":
		verb = "Running GUI sequence"
	case "batch":
		verb = "Running tool batch"
	case "batch_read":
		verb = "Reading data in batch"
	case "ui_inspect":
		verb = "Inspecting UI"
	case "ui_click":
		verb = "Clicking UI element"
	case "window_list":
		verb = "Checking windows"
	case "window_manage":
		verb = "Managing window"
	case "app_launch":
		verb = "Opening app"
	case "shell_exec":
		verb = "Running command"
	case "shell_session_start", "shell_session_send", "shell_session_close":
		verb = "Interactive terminal"
	case "fs_read", "fs_write", "fs_edit", "fs_list", "fs_search", "fs_manage":
		verb = "Working with files"
	case "office_inspect", "office_read", "office_create", "office_edit":
		verb = "Working with Office documents"
	case "quran_grounding_rules", "quran_lookup_ayah", "quran_verify_quote", "quran_search_offline", "quran_metadata":
		verb = "Verifying Quran offline"
	case "clipboard_get", "clipboard_set":
		verb = "Using clipboard"
	case "notify":
		verb = "Sending notification"
	case "media_control":
		verb = "Adjusting media"
	default:
		if tool.Title != "" {
			verb = tool.Title
		} else {
			verb = tool.Name
		}
	}
	return client + " · " + verb
}

// BoolPtr returns a pointer to b (convenience for ToolAnnotations.DestructiveHint / OpenWorldHint).
func BoolPtr(b bool) *bool { return &b }

// stripDuplicateTitle removes the duplicated annotations.title (top-level Tool.Title wins per MCP spec)
// so tools/list carries every label once.
func stripDuplicateTitle(tool *mcp.Tool) *mcp.Tool {
	t := *tool
	if t.Annotations != nil {
		a := *t.Annotations
		a.Title = ""
		t.Annotations = &a
	}
	return &t
}

func clientIDFromContext(ctx context.Context) string {
	if ti := mcpauth.TokenInfoFromContext(ctx); ti != nil && ti.UserID != "" {
		return ti.UserID
	}
	return "local-stdio"
}

// decodeInvoker adapts a typed handler to raw map arguments for Registry dispatch.
// It mirrors the MCP SDK's typed input path (including JSON Schema validation of required
// fields) so subcalls dispatched by batch reject invalid arguments the same way direct calls do.
func decodeInvoker[In any](name string, run func(context.Context, In) (*mcp.CallToolResult, error)) ToolInvoker {
	rt := reflect.TypeFor[In]()
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	var resolved *jsonschema.Resolved
	var schemaErr error
	if rt != reflect.TypeFor[any]() {
		var schema *jsonschema.Schema
		schema, schemaErr = jsonschema.ForType(rt, &jsonschema.ForOptions{})
		if schemaErr == nil && schema != nil {
			resolved, schemaErr = schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
		}
	}

	return func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
		if schemaErr != nil {
			return nil, fmt.Errorf("invalid schema for %s: %w", name, schemaErr)
		}
		if args == nil {
			args = map[string]any{}
		}
		b, err := json.Marshal(args)
		if err != nil {
			return nil, fmt.Errorf("encode arguments for %s: %w", name, err)
		}
		if resolved != nil {
			var normalized any
			if err := json.Unmarshal(b, &normalized); err != nil {
				return nil, fmt.Errorf("invalid arguments for %s: %w", name, err)
			}
			if err := resolved.Validate(normalized); err != nil {
				return nil, fmt.Errorf("validating arguments for %s: %w", name, err)
			}
		}
		var input In
		if len(args) > 0 {
			if err := json.Unmarshal(b, &input); err != nil {
				return nil, fmt.Errorf("invalid arguments for %s: %w", name, err)
			}
		}
		return run(ctx, input)
	}
}

// Register adds a typed MCP tool wrapped with policy enforcement and structured audit logging.
// It omits outputSchema from tools/list (Harmony never uses it) and still returns both text JSON
// content and structured content.
func Register[In, Out any](
	srv *mcp.Server,
	deps Dependencies,
	tool *mcp.Tool,
	handler func(ctx context.Context, input In) (Out, error),
) {
	readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	if deps.Policy != nil && !deps.Policy.ToolAllowed(tool.Name, readOnly) {
		return
	}

	invoke := func(ctx context.Context, input In) (*mcp.CallToolResult, error) {
		start := time.Now()
		clientID := clientIDFromContext(ctx)

		argsSummary := ""
		if b, err := json.Marshal(input); err == nil {
			argsSummary = string(b)
		}

		if err := deps.Policy.CheckTool(tool.Name, readOnly); err != nil {
			deps.Policy.RecordAudit(policy.AuditEvent{
				ClientID:   clientID,
				Transport:  deps.Transport,
				Tool:       tool.Name,
				Args:       argsSummary,
				DurationMs: time.Since(start).Milliseconds(),
				OK:         false,
				Error:      err.Error(),
			})
			return nil, err
		}

		if deps.OnActivity != nil {
			deps.OnActivity(tool.Name, activityLabel(ctx, tool))
		}

		taskID, runCtx, finish := deps.Tracker.StartTask(ctx, tool.Name)
		if prevProg, ok := runCtx.Value(progressCtxKey{}).(ProgressFunc); ok && prevProg != nil {
			runCtx = WithProgress(runCtx, func(progress, total float64, message string) {
				deps.Tracker.UpdateTaskMessage(taskID, message)
				prevProg(progress, total, message)
			})
		} else if taskID != "" {
			runCtx = WithProgress(runCtx, func(_, _ float64, message string) {
				deps.Tracker.UpdateTaskMessage(taskID, message)
			})
		}

		out, err := handler(runCtx, input)
		finish(err)
		ev := policy.AuditEvent{
			ClientID:   clientID,
			Transport:  deps.Transport,
			Tool:       tool.Name,
			Args:       argsSummary,
			DurationMs: time.Since(start).Milliseconds(),
			OK:         err == nil,
		}
		if err != nil {
			ev.Error = err.Error()
		}
		deps.Policy.RecordAudit(ev)
		if err != nil {
			return nil, err
		}

		b, err := json.Marshal(out)
		if err != nil {
			return nil, fmt.Errorf("marshaling output: %w", err)
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(b)}},
			StructuredContent: json.RawMessage(b),
		}, nil
	}

	deps.Registry.add(tool.Name, readOnly, decodeInvoker(tool.Name, invoke))

	mcp.AddTool(srv, stripDuplicateTitle(tool), func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, any, error) {
		ctx = attachRequestProgress(ctx, req)
		res, err := invoke(ctx, input)
		return res, nil, err
	})
}

// RegisterRaw adds a typed MCP tool that returns a full *mcp.CallToolResult (e.g. ImageContent + TextContent),
// still wrapped with policy enforcement, kill-switch, rate limiting, and audit logging.
func RegisterRaw[In any](
	srv *mcp.Server,
	deps Dependencies,
	tool *mcp.Tool,
	handler func(ctx context.Context, input In) (*mcp.CallToolResult, error),
) {
	readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	if deps.Policy != nil && !deps.Policy.ToolAllowed(tool.Name, readOnly) {
		return
	}

	invoke := func(ctx context.Context, input In) (*mcp.CallToolResult, error) {
		start := time.Now()
		clientID := clientIDFromContext(ctx)

		argsSummary := ""
		if b, err := json.Marshal(input); err == nil {
			argsSummary = string(b)
		}

		if err := deps.Policy.CheckTool(tool.Name, readOnly); err != nil {
			deps.Policy.RecordAudit(policy.AuditEvent{
				ClientID:   clientID,
				Transport:  deps.Transport,
				Tool:       tool.Name,
				Args:       argsSummary,
				DurationMs: time.Since(start).Milliseconds(),
				OK:         false,
				Error:      err.Error(),
			})
			return nil, err
		}

		if deps.OnActivity != nil {
			deps.OnActivity(tool.Name, activityLabel(ctx, tool))
		}

		taskID, runCtx, finish := deps.Tracker.StartTask(ctx, tool.Name)
		if prevProg, ok := runCtx.Value(progressCtxKey{}).(ProgressFunc); ok && prevProg != nil {
			runCtx = WithProgress(runCtx, func(progress, total float64, message string) {
				deps.Tracker.UpdateTaskMessage(taskID, message)
				prevProg(progress, total, message)
			})
		} else if taskID != "" {
			runCtx = WithProgress(runCtx, func(_, _ float64, message string) {
				deps.Tracker.UpdateTaskMessage(taskID, message)
			})
		}

		res, err := handler(runCtx, input)
		finish(err)
		ev := policy.AuditEvent{
			ClientID:   clientID,
			Transport:  deps.Transport,
			Tool:       tool.Name,
			Args:       argsSummary,
			DurationMs: time.Since(start).Milliseconds(),
			OK:         err == nil,
		}
		if err != nil {
			ev.Error = err.Error()
		}
		deps.Policy.RecordAudit(ev)
		return res, err
	}

	deps.Registry.add(tool.Name, readOnly, decodeInvoker(tool.Name, invoke))

	mcp.AddTool(srv, stripDuplicateTitle(tool), func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, any, error) {
		ctx = attachRequestProgress(ctx, req)
		res, err := invoke(ctx, input)
		return res, nil, err
	})
}
