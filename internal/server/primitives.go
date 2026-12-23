// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/internal/sanitize"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// TaskGetParams holds parameters for MCP tasks/get.
type TaskGetParams struct {
	mcp.ParamsBase
	TaskID    string `json:"taskId"`
	AltTaskID string `json:"task_id,omitempty"`
}

// TaskCancelParams holds parameters for MCP tasks/cancel.
type TaskCancelParams struct {
	mcp.ParamsBase
	TaskID    string `json:"taskId"`
	AltTaskID string `json:"task_id,omitempty"`
}

// TaskListParams holds parameters for MCP tasks/list.
type TaskListParams struct {
	mcp.ParamsBase
}

// TaskResult is returned by MCP tasks/get and tasks/cancel.
type TaskResult struct {
	mcp.ResultBase
	TaskID        string           `json:"taskId"`
	Tool          string           `json:"tool,omitempty"`
	Status        tools.TaskStatus `json:"status"`
	StatusMessage string           `json:"statusMessage,omitempty"`
	CreatedAt     time.Time        `json:"createdAt"`
	LastUpdatedAt time.Time        `json:"lastUpdatedAt"`
}

// TaskListResult is returned by MCP tasks/list.
type TaskListResult struct {
	mcp.ResultBase
	Tasks []tools.TaskSnapshot `json:"tasks"`
}

func resolveTaskID(primary, alt string) string {
	if s := strings.TrimSpace(primary); s != "" {
		return s
	}
	return strings.TrimSpace(alt)
}

func snapshotToTaskResult(snap tools.TaskSnapshot) *TaskResult {
	return &TaskResult{
		TaskID:        snap.TaskID,
		Tool:          snap.Tool,
		Status:        snap.Status,
		StatusMessage: snap.StatusMessage,
		CreatedAt:     snap.CreatedAt,
		LastUpdatedAt: snap.LastUpdatedAt,
	}
}

// registerHarmonyPrimitives registers 2026-07-28 MCP resources (harmony://system/info,
// harmony://clipboard, harmony://windows), prompts (inspect_screen, summarize_workspace),
// and cancellable task endpoints (tasks/get, tasks/cancel, tasks/list).
func registerHarmonyPrimitives(srv *mcp.Server, deps tools.Dependencies) {
	registerHarmonyResources(srv, deps)
	registerHarmonyPrompts(srv, deps)
	registerHarmonyTasks(srv, deps)
}

func registerHarmonyResources(srv *mcp.Server, deps tools.Dependencies) {
	srv.AddResource(&mcp.Resource{
		URI:         "harmony://system/info",
		Name:        "harmony-system-info",
		Title:       "Harmony System Info",
		Description: "Live JSON snapshot of host OS, architecture, CPU, memory, disks, local IPs, server version, and policy profile.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if deps.Policy != nil {
			if err := deps.Policy.CheckResource("resource:harmony_system_info", "system_info", true); err != nil {
				return nil, err
			}
		}
		info, err := deps.Platform.SystemInfo(ctx)
		if err != nil {
			return nil, err
		}
		profile := ""
		if deps.Policy != nil {
			profile = deps.Policy.Profile()
		}
		payload := map[string]any{
			"version":        Version,
			"headless":       deps.Headless,
			"policy_profile": profile,
			"system":         info,
		}
		b, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "application/json", Text: string(b)},
			},
		}, nil
	})

	if deps.Headless {
		return
	}

	srv.AddResource(&mcp.Resource{
		URI:         "harmony://clipboard",
		Name:        "harmony-clipboard",
		Title:       "Harmony Clipboard",
		Description: "Sanitized text contents of the host clipboard (Cf/Cc invisible spoofing characters stripped).",
		MIMEType:    "text/plain",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if deps.Policy != nil {
			if err := deps.Policy.CheckResource("resource:harmony_clipboard", "clipboard_get", true); err != nil {
				return nil, err
			}
		}
		text, err := deps.Platform.ClipboardGet(ctx)
		if err != nil {
			return nil, err
		}
		cleaned := sanitize.Text(text)
		if deps.Policy != nil {
			if maxBytes := deps.Policy.Config().MaxOutputBytes; maxBytes > 0 {
				cleaned = policy.TruncateUTF8Bytes(cleaned, maxBytes, "...(truncated)")
			}
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "text/plain", Text: cleaned},
			},
		}, nil
	})

	srv.AddResource(&mcp.Resource{
		URI:         "harmony://windows",
		Name:        "harmony-windows",
		Title:       "Harmony Open Windows",
		Description: "Sanitized JSON list of visible top-level desktop windows on the host.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if deps.Policy != nil {
			if err := deps.Policy.CheckResource("resource:harmony_windows", "window_list", true); err != nil {
				return nil, err
			}
		}
		wins, err := deps.Platform.ListWindows(ctx, "")
		if err != nil {
			return nil, err
		}
		sanitized := make([]platform.WindowInfo, len(wins))
		for i, w := range wins {
			w.Title = sanitize.Label(w.Title)
			w.Process = sanitize.Label(w.Process)
			sanitized[i] = w
		}
		b, err := json.MarshalIndent(sanitized, "", "  ")
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "application/json", Text: string(b)},
			},
		}, nil
	})
}

func registerHarmonyPrompts(srv *mcp.Server, deps tools.Dependencies) {
	srv.AddPrompt(&mcp.Prompt{
		Name:        "inspect_screen",
		Title:       "Inspect Host Screen",
		Description: "Capture the host screen with Set-of-Mark overlays and inspect interactive UI controls before taking action.",
		Arguments: []*mcp.PromptArgument{
			{
				Name:        "goal",
				Description: "What the user wants to inspect or accomplish on the host desktop.",
				Required:    false,
			},
			{
				Name:        "target_tokens",
				Description: "Optional 32x32 visual-token budget for screen_capture (e.g. 112).",
				Required:    false,
			},
			{
				Name:        "format",
				Description: "Optional screenshot format: webp, png, or jpeg.",
				Required:    false,
			},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		if deps.Policy != nil {
			if err := deps.Policy.CheckTool("prompt:inspect_screen", true); err != nil {
				return nil, err
			}
		}
		args := map[string]string{}
		if req != nil && req.Params != nil && req.Params.Arguments != nil {
			args = req.Params.Arguments
		}
		goal := sanitize.Label(strings.TrimSpace(args["goal"]))
		targetTokens := sanitize.Label(strings.TrimSpace(args["target_tokens"]))
		if targetTokens == "" {
			targetTokens = "112"
		}
		format := strings.ToLower(sanitize.Label(strings.TrimSpace(args["format"])))
		if format == "" {
			format = "webp"
		}

		var sb strings.Builder
		sb.WriteString("Inspect the current host desktop state carefully before performing any state-changing action.\n")
		if goal != "" {
			fmt.Fprintf(&sb, "Goal: %s\n", goal)
		}
		fmt.Fprintf(&sb, "1. Call screen_capture with som=true, compact=true, target_tokens=%s, format=%q.\n", targetTokens, format)
		sb.WriteString("2. If dense text or unlabeled controls need clarity, call ui_inspect(format=\"compact\") or screen_capture(zoom_som_id=<id>).\n")
		sb.WriteString("3. Summarize the active window and visible interactive targets by their [som_id] before clicking or typing.")

		return &mcp.GetPromptResult{
			Description: "Guided Set-of-Mark desktop inspection workflow",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: sb.String()},
				},
			},
		}, nil
	})

	srv.AddPrompt(&mcp.Prompt{
		Name:        "summarize_workspace",
		Title:       "Summarize Host Workspace",
		Description: "Summarize host system specs, active desktop windows, and an optional workspace directory.",
		Arguments: []*mcp.PromptArgument{
			{
				Name:        "path",
				Description: "Optional workspace directory path to inspect using fs_list / fs_read.",
				Required:    false,
			},
		},
	}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		if deps.Policy != nil {
			if err := deps.Policy.CheckTool("prompt:summarize_workspace", true); err != nil {
				return nil, err
			}
		}
		var targetPath string
		if req != nil && req.Params != nil && req.Params.Arguments != nil {
			targetPath = sanitize.Label(strings.TrimSpace(req.Params.Arguments["path"]))
		}

		var sb strings.Builder
		sb.WriteString("Summarize the host machine workspace using the live context below.\n")
		if deps.Policy == nil || deps.Policy.ToolAllowed("system_info", true) {
			if info, err := deps.Platform.SystemInfo(ctx); err == nil && info != nil {
				fmt.Fprintf(&sb, "Host: %s (%s/%s, %d CPUs, %d MB RAM, cwd=%s)\n",
					sanitize.Label(info.Hostname), info.OS, info.Arch, info.NumCPU, info.TotalMemoryMB, sanitize.Label(info.WorkingDir))
			}
		}
		if !deps.Headless && (deps.Policy == nil || deps.Policy.ToolAllowed("window_list", true)) {
			if wins, err := deps.Platform.ListWindows(ctx, ""); err == nil && len(wins) > 0 {
				sb.WriteString("Open windows:\n")
				limit := min(len(wins), 12)
				for i := 0; i < limit; i++ {
					w := wins[i]
					fmt.Fprintf(&sb, "- %s (%s)\n", sanitize.Label(w.Title), sanitize.Label(w.Process))
				}
			}
		}
		if targetPath != "" {
			fmt.Fprintf(&sb, "Inspect the workspace directory %q with fs_list and summarize key project files and current status.", targetPath)
		} else {
			sb.WriteString("Use harmony://system/info and fs_list on the active working directory if more file context is needed.")
		}

		return &mcp.GetPromptResult{
			Description: "Grounded host workspace summary prompt",
			Messages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: sb.String()},
				},
			},
		}, nil
	})
}

func registerHarmonyTasks(srv *mcp.Server, deps tools.Dependencies) {
	tracker := deps.Tracker

	_ = mcp.AddReceivingCustomMethod(srv, "tasks/get",
		func(_ context.Context, _ *mcp.ServerSession, params *TaskGetParams) (*TaskResult, error) {
			if deps.Policy != nil {
				if err := deps.Policy.CheckTool("tasks/get", true); err != nil {
					return nil, err
				}
			}
			var taskID string
			if params != nil {
				taskID = resolveTaskID(params.TaskID, params.AltTaskID)
			}
			if taskID == "" {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: "taskId is required",
				}
			}
			snap, ok := tracker.GetTask(taskID)
			if !ok {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: fmt.Sprintf("unknown taskId %q", taskID),
				}
			}
			return snapshotToTaskResult(snap), nil
		})

	_ = mcp.AddReceivingCustomMethod(srv, "tasks/cancel",
		func(_ context.Context, _ *mcp.ServerSession, params *TaskCancelParams) (*TaskResult, error) {
			if deps.Policy != nil {
				if err := deps.Policy.CheckTool("tasks/cancel", false); err != nil {
					return nil, err
				}
			}
			var taskID string
			if params != nil {
				taskID = resolveTaskID(params.TaskID, params.AltTaskID)
			}
			if taskID == "" {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: "taskId is required",
				}
			}
			snap, ok := tracker.CancelTask(taskID)
			if !ok {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: fmt.Sprintf("unknown taskId %q", taskID),
				}
			}
			return snapshotToTaskResult(snap), nil
		})

	_ = mcp.AddReceivingCustomMethod(srv, "tasks/list",
		func(_ context.Context, _ *mcp.ServerSession, _ *TaskListParams) (*TaskListResult, error) {
			if deps.Policy != nil {
				if err := deps.Policy.CheckTool("tasks/list", true); err != nil {
					return nil, err
				}
			}
			return &TaskListResult{Tasks: tracker.ListTasks()}, nil
		})
}
