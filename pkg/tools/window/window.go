package window

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/internal/sanitize"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func sanitizeWindowInfo(w platform.WindowInfo) platform.WindowInfo {
	w.Title = sanitize.Label(w.Title)
	w.Process = sanitize.Label(w.Process)
	return w
}

func sanitizeWindowList(wins []platform.WindowInfo) []platform.WindowInfo {
	if len(wins) == 0 {
		return wins
	}
	out := make([]platform.WindowInfo, len(wins))
	for i, w := range wins {
		out[i] = sanitizeWindowInfo(w)
	}
	return out
}

// Register adds window management, application launching tools, and the host://windows/open resource.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	registerWindowList(srv, deps)
	registerWindowManage(srv, deps)
	registerAppLaunch(srv, deps)
	registerResources(srv, deps)
}

type windowListInput struct {
	Filter           string   `json:"filter,omitempty" jsonschema:"Optional case-insensitive substring filter on window title or process name"`
	ExcludeProcesses []string `json:"exclude_processes,omitempty" jsonschema:"Optional process names to exclude from returned window list"`
}

type windowListOutput struct {
	Count   int                   `json:"count"`
	Windows []platform.WindowInfo `json:"windows"`
}

func registerWindowList(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "window_list",
		Title:       "List Open Windows",
		Description: "List all visible top-level desktop windows with their handle, title, process name, PID, bounds, and active/minimized/maximized state.",
		Annotations: &mcp.ToolAnnotations{
			Title:         "List Open Windows",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in windowListInput) (windowListOutput, error) {
		wins, err := deps.Platform.ListWindows(ctx, in.Filter)
		if err != nil {
			return windowListOutput{}, err
		}
		wins = sanitizeWindowList(platform.FilterWindowsExcluding(wins, in.ExcludeProcesses))
		return windowListOutput{Count: len(wins), Windows: wins}, nil
	})
}

type windowManageInput struct {
	Handle        uint64 `json:"handle,omitempty" jsonschema:"Window handle (from window_list)"`
	TitleContains string `json:"title_contains,omitempty" jsonschema:"Case-insensitive substring matching window title or process name (used if handle is omitted)"`
	Action        string `json:"action" jsonschema:"Action: focus, minimize, maximize, restore, close, or move_resize"`
	X             int    `json:"x,omitempty" jsonschema:"Target X position (for move_resize)"`
	Y             int    `json:"y,omitempty" jsonschema:"Target Y position (for move_resize)"`
	Width         int    `json:"width,omitempty" jsonschema:"Target width in pixels (for move_resize)"`
	Height        int    `json:"height,omitempty" jsonschema:"Target height in pixels (for move_resize)"`
}

type windowManageOutput struct {
	Action string               `json:"action"`
	Window *platform.WindowInfo `json:"window"`
}

func registerWindowManage(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "window_manage",
		Title:       "Manage Window",
		Description: "Focus, minimize, maximize, restore, move/resize, or close an open window by handle or title substring.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Manage Window",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in windowManageInput) (windowManageOutput, error) {
		win, err := deps.Platform.ManageWindow(ctx, platform.WindowManageRequest{
			Handle:        in.Handle,
			TitleContains: in.TitleContains,
			Action:        in.Action,
			X:             in.X,
			Y:             in.Y,
			Width:         in.Width,
			Height:        in.Height,
		})
		if err != nil {
			return windowManageOutput{}, err
		}
		if win != nil {
			cp := sanitizeWindowInfo(*win)
			win = &cp
		}
		return windowManageOutput{Action: in.Action, Window: win}, nil
	})
}

type appLaunchInput struct {
	Target     string `json:"target" jsonschema:"Application name, executable path, file path, folder path, or URL to open (e.g. notepad, calc, chrome, https://google.com)"`
	Args       string `json:"args,omitempty" jsonschema:"Optional command-line arguments"`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"Optional working directory"`
}

type appLaunchOutput struct {
	Target string `json:"target"`
	Status string `json:"status"`
}

func registerAppLaunch(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "app_launch",
		Title:       "Launch Application or URL",
		Description: "Launch an installed desktop application, executable, document, folder, or web URL on the host computer.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Launch Application or URL",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(ctx context.Context, in appLaunchInput) (appLaunchOutput, error) {
		target := strings.TrimSpace(in.Target)
		if target == "" {
			return appLaunchOutput{}, errors.New("target is required")
		}
		if err := validateAppLaunchPolicy(deps.Policy, target, in.Args, in.WorkingDir); err != nil {
			return appLaunchOutput{}, err
		}
		if err := deps.Platform.LaunchApp(ctx, target, in.Args, in.WorkingDir); err != nil {
			return appLaunchOutput{}, err
		}
		return appLaunchOutput{Target: target, Status: "launched"}, nil
	})
}

var blockedLaunchInterpreters = map[string]struct{}{
	"cmd":        {},
	"powershell": {},
	"pwsh":       {},
	"sh":         {},
	"bash":       {},
	"zsh":        {},
	"dash":       {},
	"fish":       {},
	"csh":        {},
	"tcsh":       {},
	"ksh":        {},
	"wscript":    {},
	"cscript":    {},
	"mshta":      {},
	"rundll32":   {},
	"regsvr32":   {},
	"certutil":   {},
	"bitsadmin":  {},
	"osascript":  {},
}

var blockedScriptExts = map[string]struct{}{
	".bat": {},
	".cmd": {},
	".ps1": {},
	".vbs": {},
	".vbe": {},
	".js":  {},
	".jse": {},
	".wsf": {},
	".wsh": {},
	".hta": {},
	".sh":  {},
}

func validateAppLaunchPolicy(pol *policy.Engine, target, args, workingDir string) error {
	if pol == nil {
		return nil
	}
	if strings.HasPrefix(target, `\\`) || strings.HasPrefix(target, `//`) {
		return fmt.Errorf("%w: UNC/network share targets are not permitted in app_launch", policy.ErrPathDenied)
	}
	if strings.TrimSpace(workingDir) != "" {
		if err := pol.CheckPath(workingDir, false); err != nil {
			return err
		}
	}

	// Enforce command safety rules (balanced denylist + kill-switch + readonly profile).
	fullCmd := strings.TrimSpace(target + " " + args)
	if err := pol.CheckCommand(fullCmd); err != nil {
		return err
	}

	// Handle URI schemes explicitly (only http/https/mailto/file allowed).
	if strings.Contains(target, "://") || (strings.Contains(target, ":") && !looksLikeWindowsDrive(target)) {
		u, err := url.Parse(target)
		if err == nil && u.Scheme != "" {
			scheme := strings.ToLower(u.Scheme)
			switch scheme {
			case "http", "https", "mailto":
				return nil
			case "file":
				localPath := u.Path
				if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
					return fmt.Errorf("%w: remote file:// host %q is not permitted", policy.ErrPathDenied, u.Host)
				}
				return pol.CheckPath(filepath.FromSlash(localPath), false)
			default:
				return fmt.Errorf("%w: URI scheme %q is not permitted in app_launch", policy.ErrCmdDenied, scheme)
			}
		}
	}

	// Reject shell/script interpreters when shell_exec is disabled or under balanced profile.
	isRestrictedShell := pol.Profile() == config.ProfileBalanced || !pol.ToolAllowed("shell_exec", false)
	if isRestrictedShell && isShellOrScriptTarget(target) {
		return fmt.Errorf("%w: launching shell or script interpreter %q via app_launch is not permitted under active policy", policy.ErrToolDenied, target)
	}

	// Enforce allowed_paths / denied_paths for filesystem paths (or existing local files).
	if looksLikeFilesystemPath(target) {
		if err := pol.CheckPath(target, false); err != nil {
			return err
		}
	}
	// Also check any path-like tokens passed in args against CheckPath (blocks opening denied files via notepad, etc.).
	for _, tok := range splitLaunchArgs(args) {
		if strings.HasPrefix(tok, `\\`) || strings.HasPrefix(tok, `//`) {
			return fmt.Errorf("%w: UNC/network share argument %q is not permitted in app_launch", policy.ErrPathDenied, tok)
		}
		if looksLikeFilesystemPath(tok) && !strings.HasPrefix(tok, "-") {
			if err := pol.CheckPath(tok, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func splitLaunchArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	hasTok := false
	for _, r := range s {
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			hasTok = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			hasTok = true
			continue
		}
		if (r == ' ' || r == '\t') && !inSingle && !inDouble {
			if hasTok {
				out = append(out, cur.String())
				cur.Reset()
				hasTok = false
			}
			continue
		}
		cur.WriteRune(r)
		hasTok = true
	}
	if hasTok {
		out = append(out, cur.String())
	}
	return out
}

func looksLikeWindowsDrive(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':'
}

func looksLikeFilesystemPath(target string) bool {
	if strings.ContainsAny(target, `/\`) || looksLikeWindowsDrive(target) ||
		strings.HasPrefix(target, ".") || strings.HasPrefix(target, "~") {
		return true
	}
	if _, err := os.Stat(target); err == nil {
		return true
	}
	return false
}

func isShellOrScriptTarget(target string) bool {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(target, `\`, `/`)))
	ext := strings.ToLower(filepath.Ext(base))
	if _, badExt := blockedScriptExts[ext]; badExt {
		return true
	}
	stem := strings.TrimSuffix(base, ".exe")
	stem = strings.TrimSuffix(stem, ".com")
	_, blocked := blockedLaunchInterpreters[stem]
	return blocked
}

func registerResources(srv *mcp.Server, deps tools.Dependencies) {
	srv.AddResource(&mcp.Resource{
		URI:         "host://windows/open",
		Name:        "open-windows",
		Title:       "Open Desktop Windows",
		Description: "Live JSON list of visible top-level windows on the host desktop.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if err := deps.Policy.CheckResource("resource:open_windows", "window_list", true); err != nil {
			return nil, err
		}
		wins, err := deps.Platform.ListWindows(ctx, "")
		if err != nil {
			return nil, err
		}
		wins = sanitizeWindowList(wins)
		b, err := json.MarshalIndent(wins, "", "  ")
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
