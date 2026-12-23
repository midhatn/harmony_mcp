package system

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/internal/sanitize"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// Register adds system information, clipboard, notification, media, power tools, and read-only MCP resources.
// In headless mode, desktop-only tools (clipboard, notifications, media, power) are omitted.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	registerSystemInfo(srv, deps)
	if !deps.Headless {
		registerClipboardGet(srv, deps)
		registerClipboardSet(srv, deps)
		registerNotify(srv, deps)
		registerMediaControl(srv, deps)
		registerSystemPower(srv, deps)
	}
	registerResources(srv, deps)
}

type emptyInput struct{}

type systemInfoOutput struct {
	Info          *platform.SystemInfo `json:"system"`
	PolicyProfile string               `json:"policy_profile"`
}

func registerSystemInfo(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "system_info",
		Title:       "Get System Info",
		Description: "Return host machine details including OS, CPU, memory, fixed disks, uptime, local IP addresses, and active policy profile.",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Get System Info",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, _ emptyInput) (systemInfoOutput, error) {
		info, err := deps.Platform.SystemInfo(ctx)
		if err != nil {
			return systemInfoOutput{}, err
		}
		return systemInfoOutput{
			Info:          info,
			PolicyProfile: deps.Policy.Profile(),
		}, nil
	})
}

type clipboardGetOutput struct {
	Text string `json:"text"`
}

func registerClipboardGet(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "clipboard_get",
		Title:       "Read Clipboard",
		Description: "Read the current text contents of the host computer's clipboard.",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Read Clipboard",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, _ emptyInput) (clipboardGetOutput, error) {
		text, err := deps.Platform.ClipboardGet(ctx)
		if err != nil {
			return clipboardGetOutput{}, err
		}
		return clipboardGetOutput{Text: sanitize.Text(text)}, nil
	})
}

type clipboardSetInput struct {
	Text string `json:"text" jsonschema:"Text content to copy into the host clipboard"`
}

type clipboardSetOutput struct {
	Length int    `json:"length"`
	Status string `json:"status"`
}

func registerClipboardSet(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "clipboard_set",
		Title:       "Write Clipboard",
		Description: "Write text into the host computer's clipboard.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Write Clipboard",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in clipboardSetInput) (clipboardSetOutput, error) {
		if err := deps.Platform.ClipboardSet(ctx, in.Text); err != nil {
			return clipboardSetOutput{}, err
		}
		return clipboardSetOutput{Length: len(in.Text), Status: "copied"}, nil
	})
}

type notifyInput struct {
	Title   string `json:"title,omitempty" jsonschema:"Notification title (default: PC Control)"`
	Message string `json:"message" jsonschema:"Notification body text to display on the host desktop"`
}

type notifyOutput struct {
	Status string `json:"status"`
}

func registerNotify(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "notify",
		Title:       "Send Desktop Notification",
		Description: "Display a native Windows toast notification on the host computer.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Send Desktop Notification",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in notifyInput) (notifyOutput, error) {
		if err := deps.Platform.Notify(ctx, in.Title, in.Message); err != nil {
			return notifyOutput{}, err
		}
		return notifyOutput{Status: "sent"}, nil
	})
}

type mediaControlInput struct {
	Action string `json:"action" jsonschema:"Action: play_pause, next, prev, stop, mute, volume_up, or volume_down"`
	Steps  int    `json:"steps,omitempty" jsonschema:"Number of volume steps for volume_up/volume_down (default 1, max 50)"`
}

type mediaControlOutput struct {
	Action string `json:"action"`
	Status string `json:"status"`
}

func registerMediaControl(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "media_control",
		Title:       "Control Volume & Media",
		Description: "Control host audio volume (mute, volume_up, volume_down) and media playback (play_pause, next, prev, stop).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Control Volume & Media",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in mediaControlInput) (mediaControlOutput, error) {
		if err := deps.Platform.MediaControl(ctx, in.Action, in.Steps); err != nil {
			return mediaControlOutput{}, err
		}
		return mediaControlOutput{Action: in.Action, Status: "ok"}, nil
	})
}

type systemPowerInput struct {
	Action     string `json:"action" jsonschema:"Action: lock (lock Windows screen), sleep (put PC to sleep), or brightness (set laptop display brightness)"`
	Brightness int    `json:"brightness,omitempty" jsonschema:"Display brightness percentage 0-100 (required when action=brightness)"`
}

type systemPowerOutput struct {
	Action string `json:"action"`
	Status string `json:"status"`
}

func registerSystemPower(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "system_power",
		Title:       "Control PC Power & Brightness",
		Description: "Lock the Windows screen, put the PC to sleep, or set laptop display brightness (0-100%).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Control PC Power & Brightness",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in systemPowerInput) (systemPowerOutput, error) {
		if err := deps.Platform.PowerAction(ctx, in.Action, in.Brightness); err != nil {
			return systemPowerOutput{}, err
		}
		return systemPowerOutput{Action: in.Action, Status: "ok"}, nil
	})
}

func registerResources(srv *mcp.Server, deps tools.Dependencies) {
	srv.AddResource(&mcp.Resource{
		URI:         "host://system/summary",
		Name:        "system-summary",
		Title:       "Host System Summary",
		Description: "Live JSON snapshot of host OS, memory, disks, and network.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if err := deps.Policy.CheckResource("resource:system_summary", "system_info", true); err != nil {
			return nil, err
		}
		info, err := deps.Platform.SystemInfo(ctx)
		if err != nil {
			return nil, err
		}
		b, err := json.MarshalIndent(info, "", "  ")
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
		URI:         "host://clipboard/text",
		Name:        "clipboard-text",
		Title:       "Host Clipboard Text",
		Description: "Current text stored in the host computer's clipboard.",
		MIMEType:    "text/plain",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if err := deps.Policy.CheckResource("resource:clipboard", "clipboard_get", true); err != nil {
			return nil, err
		}
		text, err := deps.Platform.ClipboardGet(ctx)
		if err != nil {
			return nil, err
		}
		cleaned := sanitize.Text(text)
		if maxBytes := deps.Policy.Config().MaxOutputBytes; maxBytes > 0 {
			cleaned = policy.TruncateUTF8Bytes(cleaned, maxBytes, "...(truncated)")
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "text/plain", Text: cleaned},
			},
		}, nil
	})
}
