// SPDX-License-Identifier: MIT

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	// BackendAuto selects the native user-level service manager for the current OS.
	BackendAuto = "auto"
	// BackendSystemd manages a Linux systemd user service (~/.config/systemd/user/harmony-mcp.service).
	BackendSystemd = "systemd"
	// BackendLaunchd manages a macOS LaunchAgent (~/Library/LaunchAgents/com.harmony.mcp.plist).
	BackendLaunchd = "launchd"
	// BackendWindowsTask manages a least-privilege Windows Task Scheduler entry via schtasks.
	BackendWindowsTask = "schtasks"
	// BackendWindowsStartup manages a user-level Startup folder script (%APPDATA%\...\Startup\harmony-mcp.cmd).
	BackendWindowsStartup = "startup"

	DefaultServiceName = "harmony-mcp"
	DefaultLaunchLabel = "com.harmony.mcp"
	DefaultTaskName    = "HarmonyMCP"
)

// StartOptions describes the validated flags forwarded to `harmony-mcp start` by the service unit.
type StartOptions struct {
	ConfigPath string
	LAN        bool
	TLS        bool
	Tunnel     string
	Handle     string
	Host       string
	Port       int
	Profile    string
	Headless   bool
	Stateful   bool
	Tray       bool
	HubConfig  string
	QuranDB    string
}

// Spec fully describes a user-level autostart service configuration.
type Spec struct {
	BinaryPath  string
	StartArgs   []string
	WorkingDir  string
	PathEnv     string
	LogDir      string
	UserID      string
	ServiceName string
	LaunchLabel string
	TaskName    string
}

// InstallResult reports the outcome of installing a user-level autostart service.
type InstallResult struct {
	Backend   string   `json:"backend"`
	UnitPath  string   `json:"unit_path"`
	Activated bool     `json:"activated"`
	DryRun    bool     `json:"dry_run,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	Rendered  string   `json:"rendered,omitempty"`
}

// Status reports the current installation and runtime state of the user-level autostart service.
type Status struct {
	Backend   string `json:"backend"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Enabled   bool   `json:"enabled"`
	UnitPath  string `json:"unit_path,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// CommandRunner executes external OS service-control binaries (systemctl, launchctl, schtasks, login shell).
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// Env captures OS/environment parameters used to resolve user-level service paths and invoke controllers.
type Env struct {
	GOOS          string
	HomeDir       string
	XDGConfigHome string
	AppData       string
	LocalAppData  string
	Username      string
	UID           int
	Runner        CommandRunner
}

// DefaultEnv constructs an Env populated from the current process environment.
func DefaultEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("resolve user home directory: %w", err)
	}
	var username string
	if u, uErr := user.Current(); uErr == nil && strings.TrimSpace(u.Username) != "" {
		username = strings.TrimSpace(u.Username)
	} else if runtime.GOOS == "windows" {
		un := strings.TrimSpace(os.Getenv("USERNAME"))
		if un != "" {
			if dom := strings.TrimSpace(os.Getenv("USERDOMAIN")); dom != "" {
				username = dom + `\` + un
			} else {
				username = un
			}
		}
	}
	return Env{
		GOOS:          runtime.GOOS,
		HomeDir:       home,
		XDGConfigHome: strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")),
		AppData:       strings.TrimSpace(os.Getenv("APPDATA")),
		LocalAppData:  strings.TrimSpace(os.Getenv("LOCALAPPDATA")),
		Username:      username,
		UID:           os.Getuid(),
		Runner:        execRunner{},
	}, nil
}

func (e Env) runner() CommandRunner {
	if e.Runner != nil {
		return e.Runner
	}
	return execRunner{}
}

func (e Env) goos() string {
	if e.GOOS != "" {
		return e.GOOS
	}
	return runtime.GOOS
}

// BuildStartArgs validates opts and builds the argument slice starting with "start".
func BuildStartArgs(opts StartOptions) ([]string, error) {
	args := []string{"start"}

	if opts.ConfigPath != "" {
		if err := rejectControlChars("config", opts.ConfigPath); err != nil {
			return nil, err
		}
		args = append(args, "--config", opts.ConfigPath)
	}
	if opts.LAN {
		args = append(args, "--lan")
	}
	if opts.TLS {
		args = append(args, "--tls")
	}
	if opts.Tunnel != "" {
		prov := strings.ToLower(strings.TrimSpace(opts.Tunnel))
		switch prov {
		case "none", "tailscale-serve", "tailscale", "ngrok", "cloudflared":
		default:
			return nil, fmt.Errorf("invalid --tunnel %q: must be none, tailscale-serve, tailscale, ngrok, or cloudflared", opts.Tunnel)
		}
		args = append(args, "--tunnel", prov)
	}
	if opts.Handle != "" {
		h := strings.TrimPrefix(strings.TrimSpace(opts.Handle), "@")
		if err := validateSafeIdentifier("handle", h); err != nil {
			return nil, err
		}
		args = append(args, "--handle", h)
	}
	if opts.Host != "" {
		host := strings.TrimSpace(opts.Host)
		if err := rejectControlChars("host", host); err != nil {
			return nil, err
		}
		if strings.ContainsAny(host, " \t") {
			return nil, fmt.Errorf("invalid --host %q: must not contain whitespace", opts.Host)
		}
		args = append(args, "--host", host)
	}
	if opts.Port != 0 {
		if opts.Port < 1 || opts.Port > 65535 {
			return nil, fmt.Errorf("invalid --port %d: must be 1-65535", opts.Port)
		}
		args = append(args, "--port", strconv.Itoa(opts.Port))
	}
	if opts.Profile != "" {
		prof := strings.ToLower(strings.TrimSpace(opts.Profile))
		switch prof {
		case "full", "balanced", "readonly":
		default:
			return nil, fmt.Errorf("invalid --profile %q: must be full, balanced, or readonly", opts.Profile)
		}
		args = append(args, "--profile", prof)
	}
	if opts.Headless {
		args = append(args, "--headless")
	}
	if opts.Stateful {
		args = append(args, "--stateful")
	}
	if opts.Tray {
		args = append(args, "--tray")
	}
	if opts.HubConfig != "" {
		if err := rejectControlChars("hub-config", opts.HubConfig); err != nil {
			return nil, err
		}
		args = append(args, "--hub-config", opts.HubConfig)
	}
	if opts.QuranDB != "" {
		if err := rejectControlChars("quran-db", opts.QuranDB); err != nil {
			return nil, err
		}
		args = append(args, "--quran-db", opts.QuranDB)
	}
	return args, nil
}

// ResolveBackend selects the effective backend for the target OS.
func ResolveBackend(goos, requested string) (string, error) {
	req := strings.ToLower(strings.TrimSpace(requested))
	if req == "" || req == BackendAuto {
		switch goos {
		case "linux":
			return BackendSystemd, nil
		case "darwin":
			return BackendLaunchd, nil
		case "windows":
			return BackendWindowsTask, nil
		default:
			return "", fmt.Errorf("unsupported operating system %q for autostart service", goos)
		}
	}
	switch req {
	case BackendSystemd, BackendLaunchd, BackendWindowsTask, BackendWindowsStartup:
		return req, nil
	default:
		return "", fmt.Errorf("unsupported service backend %q: must be auto, systemd, launchd, schtasks, or startup", requested)
	}
}

func (s Spec) withDefaults() Spec {
	out := s
	if strings.TrimSpace(out.ServiceName) == "" {
		out.ServiceName = DefaultServiceName
	}
	if strings.TrimSpace(out.LaunchLabel) == "" {
		out.LaunchLabel = DefaultLaunchLabel
	}
	if strings.TrimSpace(out.TaskName) == "" {
		out.TaskName = DefaultTaskName
	}
	if len(out.StartArgs) == 0 {
		out.StartArgs = []string{"start"}
	}
	return out
}

func rejectControlChars(field, val string) error {
	for i := 0; i < len(val); i++ {
		c := val[i]
		if c == 0 || c == '\r' || c == '\n' {
			return fmt.Errorf("%s contains forbidden control character (0x%02x)", field, c)
		}
		if c < 0x20 && c != '\t' {
			return fmt.Errorf("%s contains forbidden control character (0x%02x)", field, c)
		}
	}
	return nil
}

func validateSafeIdentifier(field, val string) error {
	if val == "" {
		return fmt.Errorf("%s cannot be empty", field)
	}
	if len(val) > 128 {
		return fmt.Errorf("%s exceeds maximum length (128)", field)
	}
	if strings.Contains(val, "..") || strings.HasPrefix(val, ".") || strings.HasPrefix(val, "-") {
		return fmt.Errorf("invalid %s %q", field, val)
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("invalid %s %q: only ASCII letters, digits, '.', '_', '-' are allowed", field, val)
		}
	}
	return nil
}

// isAbsCrossPlatform returns true for Unix absolute paths ("/...") and Windows absolute/UNC paths ("C:\...", "C:/...", "\\host\share").
func isAbsCrossPlatform(p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	if len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return filepath.IsAbs(p)
}

// ValidateSpec verifies that spec is safe against path traversal, newline injection, and malformed arguments.
func ValidateSpec(spec Spec) error {
	s := spec.withDefaults()
	if strings.TrimSpace(s.BinaryPath) == "" {
		return errors.New("binary path is required")
	}
	if err := rejectControlChars("binary path", s.BinaryPath); err != nil {
		return err
	}
	if !isAbsCrossPlatform(s.BinaryPath) {
		return fmt.Errorf("binary path %q must be an absolute path", s.BinaryPath)
	}
	if err := validateSafeIdentifier("service name", s.ServiceName); err != nil {
		return err
	}
	if err := validateSafeIdentifier("launchd label", s.LaunchLabel); err != nil {
		return err
	}
	if err := validateSafeIdentifier("task name", s.TaskName); err != nil {
		return err
	}
	if s.WorkingDir != "" {
		if err := rejectControlChars("working directory", s.WorkingDir); err != nil {
			return err
		}
		if !isAbsCrossPlatform(s.WorkingDir) {
			return fmt.Errorf("working directory %q must be an absolute path", s.WorkingDir)
		}
	}
	if s.PathEnv != "" {
		if err := rejectControlChars("PATH", s.PathEnv); err != nil {
			return err
		}
	}
	if s.LogDir != "" {
		if err := rejectControlChars("log directory", s.LogDir); err != nil {
			return err
		}
		if !isAbsCrossPlatform(s.LogDir) {
			return fmt.Errorf("log directory %q must be an absolute path", s.LogDir)
		}
	}
	if s.UserID != "" {
		if err := rejectControlChars("user ID", s.UserID); err != nil {
			return err
		}
	}
	for i, arg := range s.StartArgs {
		if err := rejectControlChars(fmt.Sprintf("start arg[%d]", i), arg); err != nil {
			return err
		}
	}
	return nil
}

// SystemdUnitPath returns the user-level systemd unit file path (~/.config/systemd/user/<name>.service).
func SystemdUnitPath(env Env, serviceName string) (string, error) {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	if err := validateSafeIdentifier("service name", serviceName); err != nil {
		return "", err
	}
	base := strings.TrimSpace(env.XDGConfigHome)
	if base == "" {
		if strings.TrimSpace(env.HomeDir) == "" {
			return "", errors.New("home directory is required for systemd user unit path")
		}
		base = filepath.Join(env.HomeDir, ".config")
	}
	return filepath.Join(base, "systemd", "user", serviceName+".service"), nil
}

// LaunchdPlistPath returns the macOS user LaunchAgent plist path (~/Library/LaunchAgents/<label>.plist).
func LaunchdPlistPath(env Env, label string) (string, error) {
	if label == "" {
		label = DefaultLaunchLabel
	}
	if err := validateSafeIdentifier("launchd label", label); err != nil {
		return "", err
	}
	if strings.TrimSpace(env.HomeDir) == "" {
		return "", errors.New("home directory is required for launchd plist path")
	}
	return filepath.Join(env.HomeDir, "Library", "LaunchAgents", label+".plist"), nil
}

// WindowsTaskXMLPath returns the user-only path storing the Windows Task Scheduler XML definition.
func WindowsTaskXMLPath(env Env, serviceName string) (string, error) {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	if err := validateSafeIdentifier("service name", serviceName); err != nil {
		return "", err
	}
	base := strings.TrimSpace(env.LocalAppData)
	if base == "" {
		base = strings.TrimSpace(env.AppData)
	}
	if base == "" {
		if strings.TrimSpace(env.HomeDir) == "" {
			return "", errors.New("APPDATA, LOCALAPPDATA, or home directory is required for Windows task XML path")
		}
		base = filepath.Join(env.HomeDir, "AppData", "Local")
	}
	return filepath.Join(base, serviceName, serviceName+"-task.xml"), nil
}

// WindowsStartupScriptPath returns the user-only Windows Startup folder launcher path (%APPDATA%\...\Startup\<name>.cmd).
func WindowsStartupScriptPath(env Env, serviceName string) (string, error) {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	if err := validateSafeIdentifier("service name", serviceName); err != nil {
		return "", err
	}
	base := strings.TrimSpace(env.AppData)
	if base == "" {
		if strings.TrimSpace(env.HomeDir) == "" {
			return "", errors.New("APPDATA or home directory is required for Windows Startup script path")
		}
		base = filepath.Join(env.HomeDir, "AppData", "Roaming")
	}
	return filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", serviceName+".cmd"), nil
}
